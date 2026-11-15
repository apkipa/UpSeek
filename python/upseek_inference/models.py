"""Pinned HuggingFace model specs and offline-first snapshot preflight.

`serve` engines always run strictly offline (`HF_HUB_OFFLINE=1` +
`local_files_only=True`) and bind to the verified commit SHAs below so
`trust_remote_code` modules never drift silently. Invoke this module before
starting `serve` (done automatically by `dev.sh`) to verify local snapshots in
<0.1s or download missing weights on a fresh machine:

    uv run python -m upseek_inference.models            # ensure both models
    uv run python -m upseek_inference.models asr        # ensure one model
    uv run python -m upseek_inference.models --check    # verify cache only
"""
from __future__ import annotations

import argparse
from dataclasses import dataclass
import os
import sys

ASR_MODEL_ID = "OpenMOSS-Team/MOSS-Transcribe-Diarize"
ASR_MODEL_REVISION = "704aa4a9c304e8520be88901e0d1960158ef5b15"

VISUAL_MODEL_ID = "tencent/WeMM-Embedding-2B"
VISUAL_MODEL_REVISION = "bbd6cd4bf52cfc6716f752a2df80b2706720bd95"


@dataclass(frozen=True)
class ModelSpec:
    name: str
    repo_id: str
    revision: str
    required_files: tuple[str, ...]


MODELS: dict[str, ModelSpec] = {
    "asr": ModelSpec(
        name="asr",
        repo_id=ASR_MODEL_ID,
        revision=ASR_MODEL_REVISION,
        required_files=(
            "config.json",
            "model-00000-of-00001.safetensors",
            "configuration_moss_transcribe_diarize.py",
            "modeling_moss_transcribe_diarize.py",
            "processing_moss_transcribe_diarize.py",
        ),
    ),
    "visual": ModelSpec(
        name="visual",
        repo_id=VISUAL_MODEL_ID,
        revision=VISUAL_MODEL_REVISION,
        required_files=(
            "config.json",
            "modules.json",
            "model.safetensors",
            "modeling_st_wemm.py",
            "modeling_wemm_embedding.py",
        ),
    ),
}


def _has_required_files(snapshot_dir: str, required_files: tuple[str, ...]) -> bool:
    return all(os.path.exists(os.path.join(snapshot_dir, rel)) for rel in required_files)


def ensure_model(spec: ModelSpec, *, check_only: bool = False) -> str:
    from huggingface_hub import constants as hf_constants
    from huggingface_hub import snapshot_download

    try:
        snap = snapshot_download(
            spec.repo_id,
            revision=spec.revision,
            local_files_only=True,
        )
        if _has_required_files(snap, spec.required_files):
            return snap
    except Exception:
        pass

    if check_only or hf_constants.HF_HUB_OFFLINE:
        reason = "--check" if check_only else "HF_HUB_OFFLINE=1"
        raise RuntimeError(
            f"missing local snapshot for {spec.repo_id}@{spec.revision[:12]} ({reason}); "
            f"run `cd python && uv run python -m upseek_inference.models {spec.name}` online first"
        )

    print(
        f"==> downloading model {spec.repo_id} @ {spec.revision[:12]}",
        flush=True,
    )
    snap = snapshot_download(
        spec.repo_id,
        revision=spec.revision,
    )
    if not _has_required_files(snap, spec.required_files):
        missing = [f for f in spec.required_files if not os.path.exists(os.path.join(snap, f))]
        raise RuntimeError(
            f"incomplete snapshot for {spec.repo_id}@{spec.revision[:12]}, missing: {', '.join(missing)}"
        )
    return snap


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(prog="python -m upseek_inference.models")
    p.add_argument(
        "targets",
        nargs="*",
        metavar="MODEL",
        help=f"models to ensure ({', '.join(MODELS)}; default: all)",
    )
    p.add_argument(
        "--check",
        action="store_true",
        help="only verify local cache without downloading",
    )
    args = p.parse_args(argv)
    for name in args.targets:
        if name not in MODELS:
            p.error(f"unknown model {name!r} (choose from {', '.join(MODELS)})")
    names = args.targets or list(MODELS.keys())
    try:
        for name in names:
            ensure_model(MODELS[name], check_only=args.check)
    except Exception as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
