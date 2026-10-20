"""ASR stateless inference API (MOSS-Transcribe-Diarize).

Contract (DESIGN_AND_RESEARCH.md §7.6.3):
  POST /v1/asr/transcriptions
    req:  {"audio_url": "http://seaweedfs:8080/{audio_fid}", "hotwords": ["..."]}
    resp: {"segments": [{"start_ms": 1240, "end_ms": 3560, "spk": "S01", "text": "..."}]}
  No speech -> {"segments": [], "stats": {...}}; missing audio track is a Go-side concern.

Dev conveniences beyond the contract: `audio_url` also accepts `file://` or a
bare local path; `max_sec` truncates input for quick checks; responses carry an
additive `stats` object (Go ignores unknown fields)."""
import asyncio
import contextlib
import logging
import threading
from contextlib import asynccontextmanager

import httpx
from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field

from .asr_engine import MODEL_ID, AsrEngine
from .common import (
    InferenceCancelled,
    check_cancel,
    decode_audio_16k,
    disconnect_watcher,
    fetch_media_async,
    vram_used_mib,
    with_cancel,
)

_engine = None
log = logging.getLogger("uvicorn")  # uvicorn-configured handler; own logger would drop INFO


@asynccontextmanager
async def lifespan(app: FastAPI):
    global _engine
    app.state.http = httpx.AsyncClient(
        timeout=60.0, follow_redirects=True,
        headers={"User-Agent": "upseek-inference/0.1"})
    try:
        _engine = await asyncio.to_thread(AsrEngine)
    except BaseException:
        await app.state.http.aclose()
        app.state.http = None
        raise
    app.state.engine = _engine
    yield
    _engine = None
    app.state.engine = None
    await app.state.http.aclose()
    app.state.http = None


app = FastAPI(title="UpSeek ASR Inference", version="0.1.0", lifespan=lifespan)


class TranscribeRequest(BaseModel):
    audio_url: str = Field(description="http(s) URL, file:// URI, or local path of the audio/media file")
    hotwords: list[str] = Field(default_factory=list, description="creator.name + tags, short terms only")
    max_new_tokens: int = Field(default=32768, ge=1)
    max_sec: float | None = Field(default=None, gt=0, description="dev-only: truncate input audio")
    include_raw: bool = Field(default=False, description="dev-only: also return raw model text")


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


def _transcribe_work(eng: AsrEngine, req: TranscribeRequest, media: bytes, cancel: threading.Event):
    check_cancel(cancel)
    try:
        wav, dur, t_dec = decode_audio_16k(media, max_sec=req.max_sec)
    except Exception as e:
        raise HTTPException(400, f"cannot decode audio: {e}")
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
async def transcribe(req: TranscribeRequest, request: Request):
    eng = getattr(request.app.state, "engine", None)
    if eng is None:
        raise HTTPException(503, "model is still loading")
    cancel = threading.Event()
    watcher = asyncio.create_task(disconnect_watcher(request, cancel))
    try:
        try:
            media = await with_cancel(
                fetch_media_async(req.audio_url, request.app.state.http), cancel)
        except InferenceCancelled:
            raise
        except Exception as e:
            raise HTTPException(400, f"cannot fetch audio_url: {e}")
        return await with_cancel(
            asyncio.to_thread(_transcribe_work, eng, req, media, cancel), cancel)
    except InferenceCancelled:
        log.info("transcribe cancelled: client disconnected")
        raise HTTPException(499, "client disconnected")
    finally:
        cancel.set()
        watcher.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await watcher
