"""Multimodal embedding API (WeMM-Embedding-2B), OpenAI/SiliconFlow-shaped.

Contract (DESIGN_v2 §6.4):
  POST /v1/embeddings
    req:  {"input": string | {"image"|"text", ...} | [mixed items],
           "dimensions": 2048, "encoding_format": "float"|"base64"}
          Items may be bare strings (auto -> {"text"}), {"image": ...},
          {"text": ...}, or fused {"image": ..., "text": "<task prompt>"}
          (superset: fused item needed for instruction-guided image queries).
    resp: {"object": "list", "data": [{"object": "embedding", "index": i,
           "embedding": [..]|"<base64-fp32>"}], "model": ...,
           "usage": {prompt_tokens, completion_tokens, total_tokens},
           "stats": ...}

Frame extraction, medoid clustering, and Qdrant upsert are Go-side stages
(VISUAL Worker + Master settlement) and intentionally absent here. Local
MaxBatchSize = 32 per the Go EmbeddingProvider contract; this endpoint accepts
up to 64 and sub-batches internally at 16 (measured saturation point)."""
import asyncio
import base64
import contextlib
import logging
import threading
from contextlib import asynccontextmanager

import httpx
import numpy as np
from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import JSONResponse
from pydantic import BaseModel, Field, field_validator

from .common import (
    InferenceCancelled,
    check_cancel,
    decode_image_field,
    disconnect_watcher,
    fetch_media_async,
    vram_used_mib,
    with_cancel,
)
from .visual_engine import MRL_DIMS, VisualEngine

MAX_ITEMS = 64
log = logging.getLogger("uvicorn")  # uvicorn-configured handler; own logger would drop INFO


@asynccontextmanager
async def lifespan(app: FastAPI):
    app.state.http = httpx.AsyncClient(
        timeout=60.0, follow_redirects=True,
        headers={"User-Agent": "upseek-inference/0.1"})
    try:
        eng = await asyncio.to_thread(VisualEngine)
    except BaseException:
        await app.state.http.aclose()
        app.state.http = None
        raise
    app.state.engine = eng
    yield
    app.state.engine = None
    await app.state.http.aclose()
    app.state.http = None


app = FastAPI(title="UpSeek Visual Embedding Inference", version="0.1.0", lifespan=lifespan)


class EmbedItem(BaseModel):
    image: str | None = Field(default=None, description="data:image/...;base64, bare base64, file://, or http(s)")
    text: str | None = Field(default=None, description="task prompt / instruction text")


class EmbedRequest(BaseModel):
    model: str | None = None
    # Superset of OpenAI/SiliconFlow: single string, single object, or mixed
    # array (bare strings are auto-wrapped as {"text": s})
    input: str | EmbedItem | list[str | EmbedItem]
    dimensions: int = Field(default=2048)
    encoding_format: str = Field(default="float", pattern="^(float|base64)$")

    @field_validator("input", mode="before")
    @classmethod
    def _norm_input(cls, v):
        if isinstance(v, str):
            return [{"text": v}]
        if isinstance(v, dict):
            return [v]
        if isinstance(v, list):
            return [{"text": x} if isinstance(x, str) else x for x in v]
        return v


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
        "mrl_dims": list(MRL_DIMS),
        "max_seq": getattr(eng, "MAX_SEQ", 32768),
        "max_batch_size": 32,
        "load": eng.load_stats,
        "vram_used_mib": vram_used_mib(),
    }


async def _resolve_image(i: int, value, client):
    """http(s) image fields are fetched async (task-cancel aborts the socket
    read, and multi-URL inputs fetch concurrently); other forms pass through
    for thread-side decode."""
    if value is not None and (value.startswith("http://") or value.startswith("https://")):
        try:
            return await fetch_media_async(value, client)
        except InferenceCancelled:
            raise
        except Exception as e:
            raise HTTPException(400, f"input[{i}].image fetch failed: {e}")
    return value


def _embed_work(eng: VisualEngine, req: EmbedRequest, resolved, cancel: threading.Event):
    items = []
    for i, it in enumerate(req.input):
        check_cancel(cancel)
        if it.image is None and it.text is None:
            raise HTTPException(400, f"input[{i}] needs at least one of image/text")
        entry = {"text": it.text or ""}
        if it.image is not None:
            try:
                entry["image"] = decode_image_field(resolved[i])
            except Exception as e:
                raise HTTPException(400, f"input[{i}].image decode failed: {e}")
        items.append(entry)
    try:
        return eng.embed(items, dim=req.dimensions, batch_size=16, cancel=cancel)
    except InferenceCancelled:
        raise
    except Exception as e:
        raise HTTPException(500, f"embedding inference failed: {e}")


@app.post("/v1/embeddings")
async def embeddings(req: EmbedRequest, request: Request):
    eng = getattr(request.app.state, "engine", None)
    if eng is None:
        raise HTTPException(503, "model is still loading")
    if req.model and req.model.rsplit("/", 1)[-1] != eng.model_id.rsplit("/", 1)[-1]:
        raise HTTPException(400, f"model mismatch: serving {eng.model_id}")
    if req.dimensions not in MRL_DIMS:
        raise HTTPException(400, f"dimensions must be one of {MRL_DIMS}")
    if not req.input:
        raise HTTPException(422, "input must not be empty")
    if len(req.input) > MAX_ITEMS:
        raise HTTPException(400, f"input has {len(req.input)} items, max {MAX_ITEMS} per request")

    cancel = threading.Event()
    watcher = asyncio.create_task(disconnect_watcher(request, cancel))
    # gather propagates the first child error while siblings keep running —
    # keep the child handles so failure paths cancel+drain them too.
    futs = [asyncio.ensure_future(
                _resolve_image(i, it.image, request.app.state.http))
            for i, it in enumerate(req.input)]
    try:
        resolved = await with_cancel(asyncio.gather(*futs), cancel)
        vecs, stats = await with_cancel(
            asyncio.to_thread(_embed_work, eng, req, resolved, cancel), cancel)
    except InferenceCancelled:
        log.info("embeddings cancelled: client disconnected")
        raise HTTPException(499, "client disconnected")
    except BaseException:
        for f in futs:
            f.cancel()
        await asyncio.gather(*futs, return_exceptions=True)
        raise
    finally:
        cancel.set()
        watcher.cancel()
        with contextlib.suppress(asyncio.CancelledError):
            await watcher

    data = []
    if req.encoding_format == "base64":
        for i, v in enumerate(vecs):
            data.append({
                "object": "embedding",
                "index": i,
                "embedding": base64.b64encode(np.asarray(v, dtype="<f4").tobytes()).decode("ascii"),
            })
    else:
        for i, v in enumerate(vecs):
            data.append({"object": "embedding", "index": i, "embedding": v.tolist()})

    pt = int(stats.pop("prompt_tokens", 0))
    return {
        "object": "list",
        "data": data,
        "model": eng.model_id,
        "dimensions": req.dimensions,
        "usage": {"prompt_tokens": pt, "completion_tokens": 0, "total_tokens": pt},
        "stats": stats,
    }
