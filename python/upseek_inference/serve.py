"""Launcher: run each stateless inference app as its own process.

    uv run python -m upseek_inference.serve asr    [--port 8101]
    uv run python -m upseek_inference.serve visual [--port 8102]

Two processes share one GPU (~5.8 GiB static weights combined, verified).

TODO(GPU contention governance): admission control and per-process VRAM caps are deferred.
Both services may run concurrently (parallel pipeline branches); today that is
bounded by Go consumers (prefetch=1) + per-engine locks, peaking ~10 GiB of
15.9 GiB. Client-disconnect cooperative cancellation is implemented (dead
clients free the lock at the next checkpoint); still missing before raising
consumer concurrency or ASR MAX_SEQ (KV cache grows 896 MiB -> ~3.5 GiB at
32K): per-process VRAM caps (set_per_process_memory_fraction +
expandable_segments), queue-depth admission control (semaphore / 503 busy),
and possibly MPS / green-context SM isolation if query-path tail latency
matters."""
import argparse
import os

import uvicorn

DEFAULT_PORTS = {"asr": 8101, "visual": 8102}


def main():
    env_port = os.environ.get("UPSEEK_INFER_PORT")
    p = argparse.ArgumentParser(prog="upseek-inference")
    p.add_argument("app", choices=sorted(DEFAULT_PORTS), help="which inference app to serve")
    p.add_argument("--host", default=os.environ.get("UPSEEK_INFER_HOST") or "127.0.0.1")
    p.add_argument("--port", type=int, default=None)
    p.add_argument("--log-level", default=os.environ.get("UPSEEK_INFER_LOG_LEVEL") or "info")
    a = p.parse_args()
    if a.port is None and env_port:
        try:
            a.port = int(env_port)
        except ValueError:
            p.error(f"invalid UPSEEK_INFER_PORT: {env_port!r}")
    uvicorn.run(
        f"upseek_inference.api_{a.app}:app",
        host=a.host,
        port=a.port or DEFAULT_PORTS[a.app],
        log_level=a.log_level,
    )


if __name__ == "__main__":
    main()
