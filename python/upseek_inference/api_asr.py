"""ASR stateless inference API (MOSS-Transcribe-Diarize).

Contract (DESIGN_v2 §6.4):
  POST /v1/asr/transcriptions
    Primary (production Worker push):
      Content-Type: multipart/form-data
        - file:     binary audio stream (mka / mp4 / wav)
        - hotwords: JSON string array, e.g. '["创作者", "术语"]'
    Secondary (local dev / benchmark compatibility):
      Content-Type: application/json
        {"audio_url": "file:///...", "hotwords": ["..."]}
    resp: {"segments": [{"start_ms": 1240, "end_ms": 3560, "spk": "S01", "text": "..."}]}
  No speech -> {"segments": [], "stats": {...}}; missing audio track is a Go-side concern."""
import asyncio
import contextlib
import email.message
import email.parser
import email.policy
import json
import logging
import tempfile
import threading
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

import httpx
from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field, ValidationError
from starlette.requests import ClientDisconnect

from .asr_engine import AsrEngine
from .common import (
    InferenceCancelled,
    check_cancel,
    decode_audio_16k,
    disconnect_watcher,
    fetch_media_async,
    vram_used_mib,
    with_cancel,
)

log = logging.getLogger("uvicorn")  # uvicorn-configured handler; own logger would drop INFO


@asynccontextmanager
async def lifespan(app: FastAPI):
    app.state.http = httpx.AsyncClient(
        timeout=60.0, follow_redirects=True,
        headers={"User-Agent": "upseek-inference/0.1"})
    try:
        eng = await asyncio.to_thread(AsrEngine)
    except BaseException:
        await app.state.http.aclose()
        app.state.http = None
        raise
    app.state.engine = eng
    yield
    app.state.engine = None
    await app.state.http.aclose()
    app.state.http = None


app = FastAPI(title="UpSeek ASR Inference", version="0.1.0", lifespan=lifespan)


class TranscribeRequest(BaseModel):
    audio_url: str = Field(default="", description="http(s) URL, file:// URI, or local path (JSON mode)")
    hotwords: list[str] = Field(default_factory=list, description="creator.name + tags, short terms only")
    max_new_tokens: int = Field(default=32768, ge=1)
    max_sec: float | None = Field(default=None, gt=0, description="dev-only: truncate input audio")
    include_raw: bool = Field(default=False, description="dev-only: also return raw model text")


MAX_MULTIPART_BYTES = 512 * 1024 * 1024
MAX_PART_HEADER_BYTES = 16 * 1024
MAX_FIELD_BYTES = 1024 * 1024
SPOOL_MAX_MEMORY_BYTES = 8 * 1024 * 1024


def _extract_boundary(content_type: str) -> bytes:
    msg = email.message.Message()
    msg["Content-Type"] = content_type
    boundary = msg.get_param("boundary")
    if not boundary or not isinstance(boundary, str):
        raise HTTPException(400, "invalid multipart/form-data: missing boundary")
    return boundary.encode("latin-1", errors="strict")


def _apply_form_field(fields: dict[str, object], name: str, raw: bytes) -> None:
    text = raw.decode("utf-8", errors="replace").strip()
    if name == "hotwords":
        if text and text != "null":
            try:
                parsed = json.loads(text)
            except json.JSONDecodeError as e:
                raise HTTPException(400, f"invalid hotwords JSON: {e}")
            if not isinstance(parsed, list) or not all(isinstance(x, str) for x in parsed):
                raise HTTPException(400, "hotwords must be a JSON array of strings")
            fields["hotwords"] = parsed
    elif name in ("max_new_tokens", "max_sec", "include_raw") and text:
        fields[name] = text


async def stream_multipart_request(
    content_type: str,
    chunks: AsyncIterator[bytes],
    cancel: threading.Event | None = None,
) -> tuple[tempfile.SpooledTemporaryFile, TranscribeRequest]:
    """Stream multipart/form-data directly into a SpooledTemporaryFile without
    buffering the full body in RAM or invoking email.parser on binary audio."""
    boundary = _extract_boundary(content_type)
    dash_boundary = b"--" + boundary
    delim = b"\r\n" + dash_boundary
    keep = len(delim) + 4

    spool = tempfile.SpooledTemporaryFile(max_size=SPOOL_MAX_MEMORY_BYTES)
    try:
        total = 0
        buf = bytearray()
        it = chunks.__aiter__()

        async def read_more() -> bool:
            nonlocal total
            check_cancel(cancel)
            try:
                chunk = await it.__anext__()
            except StopAsyncIteration:
                return False
            if not chunk:
                return True
            total += len(chunk)
            if total > MAX_MULTIPART_BYTES:
                raise HTTPException(413, "multipart payload exceeds 512 MiB limit")
            buf.extend(chunk)
            return True

        while len(buf) < len(dash_boundary) + 4:
            if not await read_more():
                break
        if total == 0:
            raise HTTPException(400, "empty multipart body")

        start = buf.find(dash_boundary)
        if start < 0:
            raise HTTPException(400, "invalid multipart/form-data payload")
        pos = start + len(dash_boundary)
        if buf[pos:pos + 2] == b"--":
            raise HTTPException(400, "missing 'file' part in multipart/form-data")
        if buf[pos:pos + 2] != b"\r\n":
            raise HTTPException(400, "invalid multipart boundary line")
        del buf[:pos + 2]

        saw_file = False
        fields: dict[str, object] = {}
        header_parser = email.parser.BytesHeaderParser(policy=email.policy.default)

        while True:
            while True:
                hdr_end = buf.find(b"\r\n\r\n")
                if hdr_end >= 0:
                    break
                if len(buf) > MAX_PART_HEADER_BYTES:
                    raise HTTPException(400, "multipart part header too large")
                if not await read_more():
                    raise HTTPException(400, "truncated multipart part header")

            raw_headers = bytes(buf[:hdr_end + 4])
            del buf[:hdr_end + 4]
            hdr_msg = header_parser.parsebytes(raw_headers)
            disp = hdr_msg.get_content_disposition()
            part_name = hdr_msg.get_param("name", header="content-disposition") if disp == "form-data" else None

            field_buf = bytearray() if part_name and part_name != "file" else None
            if part_name == "file":
                spool.seek(0)
                spool.truncate()
                saw_file = True

            while True:
                idx = buf.find(delim)
                if idx >= 0:
                    while len(buf) < idx + len(delim) + 2:
                        if not await read_more():
                            raise HTTPException(400, "truncated multipart closing boundary")
                    suffix = bytes(buf[idx + len(delim):idx + len(delim) + 2])
                    if suffix not in (b"\r\n", b"--"):
                        # False prefix match; flush past idx + 2 and continue scanning.
                        chunk_out = bytes(buf[:idx + 2])
                        del buf[:idx + 2]
                        if part_name == "file":
                            spool.write(chunk_out)
                        elif field_buf is not None:
                            if len(field_buf) + len(chunk_out) > MAX_FIELD_BYTES:
                                raise HTTPException(413, f"form field '{part_name}' too large")
                            field_buf.extend(chunk_out)
                        continue

                    chunk_out = bytes(buf[:idx])
                    del buf[:idx + len(delim) + 2]
                    if part_name == "file":
                        spool.write(chunk_out)
                    elif field_buf is not None:
                        if len(field_buf) + len(chunk_out) > MAX_FIELD_BYTES:
                            raise HTTPException(413, f"form field '{part_name}' too large")
                        field_buf.extend(chunk_out)
                    if field_buf is not None and isinstance(part_name, str):
                        _apply_form_field(fields, part_name, bytes(field_buf))
                    is_final = suffix == b"--"
                    break

                if len(buf) > keep:
                    flush_len = len(buf) - keep
                    chunk_out = bytes(buf[:flush_len])
                    del buf[:flush_len]
                    if part_name == "file":
                        spool.write(chunk_out)
                    elif field_buf is not None:
                        if len(field_buf) + len(chunk_out) > MAX_FIELD_BYTES:
                            raise HTTPException(413, f"form field '{part_name}' too large")
                        field_buf.extend(chunk_out)

                if not await read_more():
                    raise HTTPException(400, "truncated multipart body")

            if is_final:
                break

        if not saw_file:
            raise HTTPException(400, "missing 'file' part in multipart/form-data")
        try:
            req = TranscribeRequest(**fields)
        except ValidationError as e:
            raise HTTPException(422, e.errors())
        spool.seek(0)
        return spool, req
    except BaseException:
        spool.close()
        raise


def parse_multipart_request(content_type: str, body: bytes) -> tuple[bytes, TranscribeRequest]:
    """Synchronous compatibility wrapper around stream_multipart_request."""
    async def _one_chunk():
        if body:
            yield body

    spool, req = asyncio.run(stream_multipart_request(content_type, _one_chunk()))
    try:
        return spool.read(), req
    finally:
        spool.close()


@app.get("/healthz")
def healthz():
    return {"status": "ok"}


@app.get("/readyz")
def readyz(request: Request):
    eng = getattr(request.app.state, "engine", None)
    if eng is None:
        return JSONResponse({"ready": False}, status_code=503)
    return {
        "ready": True,
        "model": eng.model_id,
        "max_seq": eng.MAX_SEQ,
        "load": eng.load_stats,
        "vram_used_mib": vram_used_mib(),
    }


def _transcribe_work(eng: AsrEngine, req: TranscribeRequest, media, cancel: threading.Event):
    try:
        check_cancel(cancel)
        try:
            wav, dur, t_dec = decode_audio_16k(media, max_sec=req.max_sec)
        except Exception as e:
            raise HTTPException(400, f"cannot decode audio: {e}")
    finally:
        if hasattr(media, "close"):
            with contextlib.suppress(Exception):
                media.close()
    check_cancel(cancel)
    if wav.size == 0:
        return {"segments": [], "stats": {"duration_s": round(dur, 2),
                                          "audio_decode_ms": round(t_dec * 1000, 1)}}
    try:
        result = eng.transcribe(
            wav, dur, decode_ms=t_dec * 1000,
            hotwords=req.hotwords or None, max_new_tokens=req.max_new_tokens,
            cancel=cancel,
        )
    except InferenceCancelled:
        raise
    except ValueError as e:
        raise HTTPException(413, str(e))
    except Exception as e:
        raise HTTPException(500, f"asr inference failed: {e}")
    resp = {"segments": result["segments"], "stats": result["stats"]}
    if req.include_raw:
        resp["raw_text"] = result["raw_text"]
    return resp


@app.post("/v1/asr/transcriptions")
async def transcribe(request: Request):
    eng = getattr(request.app.state, "engine", None)
    if eng is None:
        raise HTTPException(503, "model is still loading")

    content_type = request.headers.get("content-type", "")
    is_multipart = content_type.lower().startswith("multipart/form-data")

    # Starlette's request.is_disconnected() calls request._receive() directly and
    # discards non-disconnect ASGI messages, so disconnect_watcher MUST NOT start
    # until the request body stream has been completely consumed.
    cancel = threading.Event()
    watcher: asyncio.Task | None = None
    media_file: tempfile.SpooledTemporaryFile | None = None
    handed_off = False
    try:
        try:
            if is_multipart:
                media_file, req = await stream_multipart_request(content_type, request.stream(), cancel)
                media: object = media_file
            else:
                raw_body = await request.body()
        except ClientDisconnect as e:
            raise InferenceCancelled() from e

        watcher = asyncio.create_task(disconnect_watcher(request, cancel))

        if not is_multipart:
            if len(raw_body) > MAX_FIELD_BYTES:
                raise HTTPException(413, "JSON request body too large")
            try:
                data = json.loads(raw_body) if raw_body else {}
                req = TranscribeRequest(**data)
            except (json.JSONDecodeError, ValidationError) as e:
                raise HTTPException(422, str(e))
            if not req.audio_url:
                raise HTTPException(422, "audio_url is required for application/json requests")
            try:
                media = await with_cancel(
                    fetch_media_async(req.audio_url, request.app.state.http), cancel)
            except InferenceCancelled:
                raise
            except Exception as e:
                raise HTTPException(400, f"cannot fetch audio_url: {e}")

        handed_off = True
        return await with_cancel(
            asyncio.to_thread(_transcribe_work, eng, req, media, cancel), cancel)
    except InferenceCancelled:
        log.info("transcribe cancelled: client disconnected")
        raise HTTPException(499, "client disconnected")
    finally:
        if media_file is not None and not handed_off:
            with contextlib.suppress(Exception):
                media_file.close()
        cancel.set()
        if watcher is not None:
            watcher.cancel()
            with contextlib.suppress(asyncio.CancelledError):
                await watcher
