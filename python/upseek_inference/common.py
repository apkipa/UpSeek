"""Shared helpers: GPU monitor, media source resolution, audio decode."""
import asyncio
import base64
import contextlib
import io
import os
import threading
import time
import urllib.request

import httpx

import av
import numpy as np
import pynvml
from PIL import Image

_NVML_OK = False


def nvml_init():
    global _NVML_OK
    if not _NVML_OK:
        pynvml.nvmlInit()
        _NVML_OK = True


def gpu_handle(index=0):
    nvml_init()
    return pynvml.nvmlDeviceGetHandleByIndex(index)


class GpuMon(threading.Thread):
    def __init__(self, interval=0.1):
        super().__init__(daemon=True)
        self.interval = interval
        self.samples = []
        self._done = threading.Event()
        self._gpu = gpu_handle()

    def run(self):
        while not self._done.is_set():
            u = pynvml.nvmlDeviceGetUtilizationRates(self._gpu)
            mem = pynvml.nvmlDeviceGetMemoryInfo(self._gpu).used // 2**20
            dec = None
            try:
                d = pynvml.nvmlDeviceGetDecoderUtilization(self._gpu)
                dec = d[0] if isinstance(d, (tuple, list)) else d
            except Exception:
                pass
            self.samples.append((u.gpu, mem, dec))
            time.sleep(self.interval)

    def stop(self):
        self._done.set()
        self.join()

    def stats(self):
        if not self.samples:
            return {}
        out = {
            "gpu_util_mean": round(float(np.mean([s[0] for s in self.samples])), 1),
            "vram_peak_mib": int(max(s[1] for s in self.samples)),
        }
        decs = [s[2] for s in self.samples if s[2]]
        if decs:
            out["dec_util_mean"] = round(float(np.mean(decs)), 1)
        return out


def vram_used_mib():
    return int(pynvml.nvmlDeviceGetMemoryInfo(gpu_handle()).used // 2**20)


class InferenceCancelled(Exception):
    """Raised inside engines when the caller's cancel Event fires mid-request."""


def check_cancel(cancel: "threading.Event | None"):
    if cancel is not None and cancel.is_set():
        raise InferenceCancelled()


def acquire_with_cancel(lock: threading.Lock, cancel: "threading.Event | None",
                        poll_s: float = 0.2):
    """Lock acquire that aborts if `cancel` is set while waiting, so dead
    clients never consume a GPU slot."""
    while not lock.acquire(timeout=poll_s):
        check_cancel(cancel)


async def disconnect_watcher(request, cancel: threading.Event, poll_s: float = 0.1):
    """Set `cancel` when the HTTP client disconnects. Exits when `cancel` is
    set by either side or the task is cancelled."""
    try:
        while not cancel.is_set():
            if await request.is_disconnected():
                cancel.set()
                return
            await asyncio.sleep(poll_s)
    except asyncio.CancelledError:
        pass


async def with_cancel(awaitable, cancel: "threading.Event | None", poll_s: float = 0.05):
    """Await `awaitable`; if `cancel` fires first, cancel the task — aborting
    real async I/O mid-flight (e.g. an httpx GET socket read) — and raise
    InferenceCancelled. For to_thread work the thread finishes in background."""
    task = asyncio.ensure_future(awaitable)
    while True:
        if task.done():
            return task.result()
        if cancel is not None and cancel.is_set():
            task.cancel()
            with contextlib.suppress(BaseException):
                await task
            raise InferenceCancelled()
        await asyncio.sleep(poll_s)


async def fetch_media_async(source: str, client: "httpx.AsyncClient | None" = None,
                            timeout: float = 60.0) -> bytes:
    """Async variant of fetch_media_bytes. http(s) goes through httpx so task
    cancellation aborts the socket read; file:// / bare paths via to_thread.
    Pass the app's shared `client` for keep-alive reuse; None creates a
    one-shot client (tests/tools)."""
    if source.startswith("http://") or source.startswith("https://"):
        if client is None:
            async with httpx.AsyncClient(timeout=timeout, follow_redirects=True,
                                         headers={"User-Agent": "upseek-inference/0.1"}) as client:
                r = await client.get(source)
                r.raise_for_status()
                return r.content
        r = await client.get(source)
        r.raise_for_status()
        return r.content
    return await asyncio.to_thread(fetch_media_bytes, source)


def fetch_media_bytes(source: str, timeout: float = 60.0) -> bytes:
    """Resolve `audio_url` / image field to raw bytes.

    Accepts http(s):// URLs (e.g. SeaweedFS fid), file:// URIs, or bare local
    paths (dev convenience)."""
    if source.startswith("http://") or source.startswith("https://"):
        req = urllib.request.Request(source, headers={"User-Agent": "upseek-inference/0.1"})
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return r.read()
    if source.startswith("file://"):
        source = source[len("file://"):]
    with open(source, "rb") as f:
        return f.read()


def decode_audio_16k(source, max_sec=None):
    """Decode any container/audio stream to 16kHz mono float32 via PyAV.

    `source` may be a filesystem path, bytes, or a file-like object.
    Returns (wav float32, duration_s, decode_wall_s)."""
    t0 = time.time()
    if isinstance(source, (bytes, bytearray)):
        source = io.BytesIO(source)
    c = av.open(source, mode="r")
    if not c.streams.audio:
        c.close()
        return np.zeros(0, dtype=np.float32), 0.0, time.time() - t0
    s = c.streams.audio[0]
    resampler = av.AudioResampler(format="fltp", layout="mono", rate=16000)
    chunks = []
    tot_samples = 0
    limit = int(max_sec * 16000) if max_sec else None
    for frame in c.decode(s):
        for rf in resampler.resample(frame):
            arr = rf.to_ndarray()[0]
            chunks.append(arr)
            tot_samples += len(arr)
        if limit and tot_samples >= limit:
            break
    if not (limit and tot_samples >= limit):
        for rf in resampler.resample(None):
            chunks.append(rf.to_ndarray()[0])
    c.close()
    wav = np.concatenate(chunks).astype(np.float32, copy=False) if chunks else np.zeros(0, dtype=np.float32)
    if limit and len(wav) > limit:
        wav = wav[:limit]
    return wav, len(wav) / 16000.0, time.time() - t0


def trim_trailing_silence(
    wav: np.ndarray,
    sr: int = 16000,
    silence_floor_rms: float = 1e-3,
) -> np.ndarray:
    """Short-circuit全片静音并裁剪尾部静音/残响底噪（保留最多 100ms 尾余量，不动片头）。

    - Whole-clip silence guard: if no 100ms window reaches `silence_floor_rms`
      (-60 dBFS), returns an empty array so callers skip GPU inference entirely
      (prevents Qwen-Omni silence refusal boilerplate & noise loops, #31/#59/#63).
    - Adaptive tail trim: computes `clip(max(P95(voiced), voiced[-4]) * 0.015, 5e-4, 5e-3)`
      and trims trailing quiet windows down to <=100ms margin without touching
      t=0, preserving exact leading timestamps while avoiding MOSS trailing-silence
      marker collapse (#61) and music+fade-out step-0 EOS flips."""
    if wav.size == 0:
        return wav[:0]
    win = max(1, sr // 10)  # 100ms window (1600 samples @ 16kHz)
    n_full = wav.size // win
    if n_full == 0:
        rms_val = float(np.sqrt(np.mean(wav * wav, dtype=np.float64)))
        return wav if rms_val >= silence_floor_rms else wav[:0]

    frames = wav[: n_full * win].reshape(n_full, win)
    rms = np.sqrt(np.mean(frames * frames, axis=1, dtype=np.float64))
    rem = wav[n_full * win :]
    rem_rms = float(np.sqrt(np.mean(rem * rem, dtype=np.float64))) if rem.size > 0 else 0.0

    peak_rms = max(float(rms.max()), rem_rms)
    if peak_rms < silence_floor_rms:
        return wav[:0]

    voiced = np.sort(rms[rms >= silence_floor_rms])
    if voiced.size > 0:
        sustained_peak = float(voiced[-1 - min(3, voiced.size - 1)])
        ref_rms = max(float(np.percentile(voiced, 95)), sustained_peak)
    else:
        ref_rms = peak_rms
    tail_thresh = float(np.clip(ref_rms * 0.015, 5e-4, 5e-3))

    if rem.size > 0 and rem_rms >= tail_thresh:
        return wav

    active = np.flatnonzero(rms >= tail_thresh)
    if active.size == 0:
        return wav[:0]
    keep_samples = min(wav.size, (int(active[-1]) + 2) * win)
    return wav[:keep_samples]


def decode_image_field(value) -> Image.Image:
    """Decode an `image` field: pre-fetched bytes, data URI (contract),
    file:// / bare path, http(s) URL, or bare base64 payload
    (SiliconFlow-compatible)."""
    if isinstance(value, (bytes, bytearray)):
        return Image.open(io.BytesIO(value)).convert("RGB")
    if value.startswith("data:"):
        header, _, b64 = value.partition(",")
        if ";base64" not in header:
            raise ValueError("image data URI must be base64 encoded")
        return Image.open(io.BytesIO(base64.b64decode(b64))).convert("RGB")
    if "://" in value or os.path.exists(value):
        return Image.open(io.BytesIO(fetch_media_bytes(value))).convert("RGB")
    try:
        return Image.open(io.BytesIO(base64.b64decode(value, validate=True))).convert("RGB")
    except Exception as e:
        raise ValueError(f"image field is neither data URI, URL, path nor base64: {e}")
