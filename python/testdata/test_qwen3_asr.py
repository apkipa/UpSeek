# /// script
# requires-python = ">=3.12"
# dependencies = [
#   "torch>=2.10",
#   "transformers @ git+https://github.com/huggingface/transformers.git",
#   "accelerate>=1.0",
#   "av>=14.0",
#   "librosa>=0.10",
#   "soundfile>=0.13",
#   "soxr>=0.5",
#   "nagisa>=0.3",
#   "numpy>=2.0",
#   "nvidia-ml-py>=12.0",
# ]
#
# [[tool.uv.index]]
# name = "pytorch-cu128"
# url = "https://download.pytorch.org/whl/cu128"
# explicit = true
#
# [tool.uv.sources]
# torch = { index = "pytorch-cu128" }
# ///
"""Benchmark Qwen3-ASR-1.7B-hf (+ Qwen3-ForcedAligner-0.6B-hf) on local GPU slices.

Run with an isolated env that provides transformers >= 5.13 / git-main without
modifying the production python/.venv (which pins transformers==5.9.0):

    $SCRATCH/qwen_env/bin/python testdata/test_qwen3_asr.py
"""
from __future__ import annotations

import argparse
import glob
import json
import os
import re
import threading
import time
from dataclasses import dataclass
from pathlib import Path

# Allow running cleanly even if caller inherited HF_HUB_OFFLINE=1
os.environ.pop("HF_HUB_OFFLINE", None)
os.environ.setdefault("TOKENIZERS_PARALLELISM", "false")

import av
import numpy as np
import pynvml
import soundfile as sf
import torch
from transformers import (
    AutoModelForMultimodalLM,
    AutoModelForTokenClassification,
    AutoProcessor,
)
from transformers.models.qwen3_asr.processing_qwen3_asr import FORCED_ALIGNER_LANGUAGES

PYTHON_ROOT = Path(__file__).resolve().parent.parent
LOCAL_PATHS_FILE = PYTHON_ROOT / "testdata" / "local_paths.json"
AUDIO_EXTS = ("*.m4a", "*.wav", "*.flac", "*.mp4")
TARGET_SR = 16000
SLICE_DIR = Path("/tmp")


@dataclass(frozen=True)
class BenchCase:
    """Audio slice specification and prompt variants for a single benchmark case."""

    case_id: str
    vid: str
    start_sec: float
    end_sec: float | None
    variants: tuple[tuple[str, str | None], ...]
    note: str


BENCH_CASES: tuple[BenchCase, ...] = (
    BenchCase(
        case_id="vrchat_future_base",
        vid="vrchat_live",
        start_sec=525.0,
        end_sec=585.0,
        variants=(
            ("zero_shot", None),
            ("hotword", "Vocabulary: Kizuna AI, 绊爱, Future Base."),
        ),
        note="Kizuna AI Japanese MC + 'Future Base' announcement + J-Pop live singing (MOSS misheard 'Future Dance')",
    ),
    BenchCase(
        case_id="vrchat_opening",
        vid="vrchat_live",
        start_sec=0.0,
        end_sec=60.0,
        variants=(("zero_shot", None),),
        note="Concert opening greeting + crowd/BGM (MOSS hallucinated '3秒虚拟')",
    ),
    BenchCase(
        case_id="vrchat_again",
        vid="vrchat_live",
        start_sec=1500.0,
        end_sec=1590.0,
        variants=(("zero_shot", None),),
        note="Concert final MC + 'Again' ballad singing",
    ),
    BenchCase(
        case_id="anime_pv",
        vid="anime_pv",
        start_sec=0.0,
        end_sec=None,
        variants=(
            ("zero_shot", None),
            ("hotword", "Vocabulary: 碧蓝航线, 绊爱, Kizuna AI."),
        ),
        note="Japanese PV + English brand phrases + high BGM (0..12s & 46..71.4s non-speech)",
    ),
    BenchCase(
        case_id="talk_show",
        vid="talk_show",
        start_sec=0.0,
        end_sec=None,
        variants=(("zero_shot", None),),
        note="Multi-speaker Chinese dialogue + 84..110.2s pure BGM tail",
    ),
    BenchCase(
        case_id="vlog_doc",
        vid="vlog_doc",
        start_sec=0.0,
        end_sec=180.0,
        variants=(
            ("zero_shot", None),
            ("hotword", "Vocabulary: 日结, 三和大神."),
        ),
        note="High-density fast-cut Chinese documentary narration (matches test_asr_moss.py:566)",
    ),
)

_SENTENCE_SPLIT_RE = re.compile(r"(?<=[。！？!?])|\.(?=\s|$)|\n+")


def resolve_audio(vid: str) -> Path:
    """Resolve dataset ID to an audio-bearing media path via local_paths.json."""
    cfg = json.loads(LOCAL_PATHS_FILE.read_text(encoding="utf-8"))["videos"]
    raw_path = next(v["path"] for v in cfg if v["id"] == vid)
    path = Path(raw_path)
    if not path.is_absolute():
        path = PYTHON_ROOT / path
    if path.is_dir():
        for pattern in AUDIO_EXTS:
            hits = sorted(glob.glob(str(path / pattern)))
            if hits:
                return Path(hits[0])
    if not path.exists():
        raise FileNotFoundError(f"Audio path not found for vid={vid}: {path}")
    return path


def extract_slice_wav(
    src_path: Path,
    out_wav: Path,
    start_sec: float = 0.0,
    end_sec: float | None = None,
) -> float:
    """Decode audio sequentially via PyAV to 16kHz mono PCM16 WAV for [start_sec, end_sec]."""
    start_idx = max(0, int(round(start_sec * TARGET_SR)))
    end_idx = int(round(end_sec * TARGET_SR)) if end_sec is not None else None

    container = av.open(str(src_path))
    try:
        stream = next((s for s in container.streams if s.type == "audio"), None)
        if stream is None:
            raise RuntimeError(f"No audio stream in {src_path}")
        stream.thread_type = "AUTO"
        resampler = av.AudioResampler(format="fltp", layout="mono", rate=TARGET_SR)

        kept: list[np.ndarray] = []
        cursor = 0
        reached_end = False

        def push_resampled(resampled_frames: list) -> bool:
            nonlocal cursor
            for rf in resampled_frames:
                arr = rf.to_ndarray()[0]
                n = len(arr)
                if n == 0:
                    continue
                seg_start = cursor
                seg_end = cursor + n
                cursor = seg_end
                if seg_end <= start_idx:
                    continue
                if end_idx is not None and seg_start >= end_idx:
                    return True
                lo = max(0, start_idx - seg_start)
                hi = n if end_idx is None else min(n, end_idx - seg_start)
                if hi > lo:
                    kept.append(arr[lo:hi].copy())
                if end_idx is not None and cursor >= end_idx:
                    return True
            return False

        for frame in container.decode(stream):
            if push_resampled(resampler.resample(frame)):
                reached_end = True
                break
        if not reached_end:
            push_resampled(resampler.resample(None))
    finally:
        container.close()

    wav = np.concatenate(kept).astype(np.float32, copy=False) if kept else np.zeros(0, dtype=np.float32)
    sf.write(str(out_wav), wav, TARGET_SR, subtype="PCM_16")
    return len(wav) / float(TARGET_SR)


def gpu_used_mib(handle) -> int:
    """Return current GPU memory used in MiB from NVML."""
    return int(pynvml.nvmlDeviceGetMemoryInfo(handle).used // (1024 * 1024))


class GpuMon:
    """Lightweight NVML poller tracking peak VRAM and utilization during an inference call."""

    def __init__(self, handle) -> None:
        self._handle = handle
        self._stop = False
        self.peak_mib = gpu_used_mib(handle)
        self.max_util = 0
        self._thread = threading.Thread(target=self._poll, daemon=True)
        self._thread.start()

    def _poll(self) -> None:
        while not self._stop:
            mem = gpu_used_mib(self._handle)
            util = int(pynvml.nvmlDeviceGetUtilizationRates(self._handle).gpu)
            self.peak_mib = max(self.peak_mib, mem)
            self.max_util = max(self.max_util, util)
            time.sleep(0.01)

    def stop(self) -> tuple[int, int]:
        self._stop = True
        self._thread.join(timeout=1.0)
        return self.peak_mib, self.max_util


def split_sentences(text: str) -> list[str]:
    """Split transcript into readable sentence clauses on CJK/ASCII terminal punctuation."""
    parts = [p.strip() for p in _SENTENCE_SPLIT_RE.split(text) if p and p.strip()]
    return parts if parts else ([text.strip()] if text.strip() else [])


def group_words_to_cues(
    transcript: str,
    word_items: list[dict],
    align_processor,
    align_lang: str | None,
) -> tuple[list[dict], bool]:
    """Group ForcedAligner word timestamps back onto punctuated sentence clauses."""
    if not transcript.strip() or not word_items:
        return [], True

    clauses = split_sentences(transcript)
    counts = [
        len(align_processor.split_words_for_alignment(clause, language=align_lang))
        for clause in clauses
    ]
    cues: list[dict] = []
    cursor = 0
    n_words = len(word_items)

    for idx, (clause, cnt) in enumerate(zip(clauses, counts)):
        if cursor >= n_words:
            break
        end_pos = n_words if idx == len(clauses) - 1 else min(n_words, cursor + cnt)
        if end_pos <= cursor:
            continue
        span = word_items[cursor:end_pos]
        start_ms = int(round(span[0]["start_time"] * 1000))
        end_ms = int(round(span[-1]["end_time"] * 1000))
        cues.append({"start_ms": start_ms, "end_ms": end_ms, "text": clause})
        cursor = end_pos

    monotonic = all(
        c["start_ms"] <= c["end_ms"]
        and (i == 0 or cues[i - 1]["start_ms"] <= c["start_ms"])
        for i, c in enumerate(cues)
    )
    return cues, monotonic


def run_single_variant(
    *,
    wav_path: Path,
    dur_s: float,
    prompt: str | None,
    asr_processor,
    asr_model,
    align_processor,
    align_model,
    nvml_handle,
    max_new_tokens: int,
) -> dict:
    """Execute one Qwen3-ASR pass plus optional ForcedAligner pass and collect telemetry."""
    if torch.cuda.is_available():
        torch.cuda.reset_peak_memory_stats()

    mon = GpuMon(nvml_handle)

    inputs = asr_processor.apply_transcription_request(
        audio=str(wav_path),
        prompt=prompt,
    ).to(asr_model.device, asr_model.dtype)
    prompt_len = int(inputs["input_ids"].shape[1])

    torch.cuda.synchronize()
    t0 = time.perf_counter()
    with torch.inference_mode():
        output_ids = asr_model.generate(
            **inputs,
            max_new_tokens=max_new_tokens,
            do_sample=False,
        )
    torch.cuda.synchronize()
    asr_sec = time.perf_counter() - t0

    generated_ids = output_ids[:, prompt_len:]
    gen_tokens = int(generated_ids.shape[1])
    parsed_raw = asr_processor.decode(generated_ids, return_format="parsed")
    parsed = parsed_raw[0] if isinstance(parsed_raw, list) else parsed_raw
    language = parsed.get("language")
    transcript = (parsed.get("transcription") or "").strip()

    align_sec = 0.0
    align_error: str | None = None
    word_items: list[dict] = []
    cues: list[dict] = []
    monotonic = True
    word_monotonic = True
    align_lang_used: str | None = None

    if align_model is not None and align_processor is not None and transcript:
        align_lang = language if language in FORCED_ALIGNER_LANGUAGES else None
        align_lang_used = align_lang
        try:
            align_inputs, word_lists = align_processor.prepare_forced_aligner_inputs(
                audio=str(wav_path),
                transcript=transcript,
                language=align_lang,
            )
            if word_lists and word_lists[0]:
                align_inputs = align_inputs.to(align_model.device, align_model.dtype)
                torch.cuda.synchronize()
                ta0 = time.perf_counter()
                with torch.inference_mode():
                    align_out = align_model(**align_inputs)
                torch.cuda.synchronize()
                align_sec = time.perf_counter() - ta0

                decoded = align_processor.decode_forced_alignment(
                    logits=align_out.logits,
                    input_ids=align_inputs["input_ids"],
                    word_lists=word_lists,
                    timestamp_token_id=align_model.config.timestamp_token_id,
                )
                word_items = decoded[0] if decoded else []
                word_monotonic = all(
                    w["start_time"] <= w["end_time"]
                    and (i == 0 or word_items[i - 1]["start_time"] <= w["start_time"])
                    for i, w in enumerate(word_items)
                )
                cues, monotonic = group_words_to_cues(
                    transcript, word_items, align_processor, align_lang
                )
        except Exception as exc:
            align_error = f"{type(exc).__name__}: {exc}"

    peak_nvml_mib, max_util = mon.stop()
    peak_torch_mib = int(torch.cuda.max_memory_allocated() // (1024 * 1024))
    total_sec = asr_sec + align_sec
    tok_per_s = gen_tokens / max(asr_sec, 1e-6)
    rtfx_asr = dur_s / max(asr_sec, 1e-6)
    rtfx_total = dur_s / max(total_sec, 1e-6)

    return {
        "prompt": prompt,
        "duration_s": round(dur_s, 3),
        "prompt_tokens": prompt_len,
        "gen_tokens": gen_tokens,
        "asr_sec": round(asr_sec, 3),
        "align_sec": round(align_sec, 3),
        "total_sec": round(total_sec, 3),
        "tok_per_s": round(tok_per_s, 1),
        "rtfx_asr": round(rtfx_asr, 1),
        "rtfx_total": round(rtfx_total, 1),
        "peak_nvml_mib": peak_nvml_mib,
        "peak_torch_mib": peak_torch_mib,
        "max_gpu_util": max_util,
        "language": language,
        "align_lang_used": align_lang_used,
        "align_error": align_error,
        "word_count": len(word_items),
        "word_monotonic": word_monotonic,
        "cue_monotonic": monotonic,
        "first_cue_s": round(cues[0]["start_ms"] / 1000.0, 3) if cues else None,
        "last_cue_end_s": round(cues[-1]["end_ms"] / 1000.0, 3) if cues else None,
        "transcript": transcript,
        "cues": cues,
    }


def warmup_models(asr_processor, asr_model, align_processor, align_model) -> None:
    """Run one tiny dummy pass on GPU so CUDA kernels do not skew Case 1 timing."""
    dummy_wav = np.zeros(TARGET_SR * 2, dtype=np.float32)
    dummy_wav[:TARGET_SR] = 0.01 * np.sin(
        2.0 * np.pi * 440.0 * np.arange(TARGET_SR, dtype=np.float32) / TARGET_SR
    )
    inputs = asr_processor.apply_transcription_request(audio=dummy_wav).to(
        asr_model.device, asr_model.dtype
    )
    with torch.inference_mode():
        _ = asr_model.generate(**inputs, max_new_tokens=16, do_sample=False)
    if align_model is not None and align_processor is not None:
        a_inputs, word_lists = align_processor.prepare_forced_aligner_inputs(
            audio=dummy_wav, transcript="测试", language="Chinese"
        )
        a_inputs = a_inputs.to(align_model.device, align_model.dtype)
        with torch.inference_mode():
            a_out = align_model(**a_inputs)
        _ = align_processor.decode_forced_alignment(
            logits=a_out.logits,
            input_ids=a_inputs["input_ids"],
            word_lists=word_lists,
            timestamp_token_id=align_model.config.timestamp_token_id,
        )
    torch.cuda.synchronize()


def main() -> None:
    parser = argparse.ArgumentParser(description="Benchmark Qwen3-ASR + ForcedAligner on local slices.")
    parser.add_argument("--model", default="Qwen/Qwen3-ASR-1.7B-hf", help="HF ASR model id or path")
    parser.add_argument(
        "--aligner", default="Qwen/Qwen3-ForcedAligner-0.6B-hf", help="HF ForcedAligner id or path"
    )
    parser.add_argument("--no-aligner", action="store_true", help="Skip loading ForcedAligner")
    parser.add_argument("--cases", default="", help="Comma-separated subset of case IDs")
    parser.add_argument("--save-json", default="/tmp/qwen3_asr_bench.json", help="JSON output path")
    parser.add_argument("--max-new-tokens", type=int, default=4096, help="Max decode tokens per slice")
    args = parser.parse_args()

    selected_ids = {c.strip() for c in args.cases.split(",") if c.strip()}
    cases = [c for c in BENCH_CASES if not selected_ids or c.case_id in selected_ids]
    if not cases:
        raise SystemExit(f"No matching cases for --cases={args.cases!r}")

    pynvml.nvmlInit()
    try:
        handle = pynvml.nvmlDeviceGetHandleByIndex(0)
        gpu_name = pynvml.nvmlDeviceGetName(handle)
        if isinstance(gpu_name, bytes):
            gpu_name = gpu_name.decode()
        vram_baseline_mib = gpu_used_mib(handle)
        print(f"GPU: {gpu_name} | idle used VRAM: {vram_baseline_mib} MiB", flush=True)

        # Extract all WAV slices upfront so both ASR and MOSS reuse identical waveforms
        slice_paths: dict[str, tuple[Path, float]] = {}
        for case in cases:
            src = resolve_audio(case.vid)
            wav_path = SLICE_DIR / f"_qwen3_slice_{case.case_id}.wav"
            dur_s = extract_slice_wav(src, wav_path, case.start_sec, case.end_sec)
            slice_paths[case.case_id] = (wav_path, dur_s)
            print(
                f"Prepared slice [{case.case_id}]: src={case.vid} "
                f"[{case.start_sec:.1f}s..{case.end_sec if case.end_sec is not None else 'end'}] "
                f"-> {wav_path} ({dur_s:.2f}s)",
                flush=True,
            )

        print(f"\nLoading ASR model: {args.model} (bfloat16)...", flush=True)
        t_load0 = time.perf_counter()
        asr_processor = AutoProcessor.from_pretrained(args.model)
        asr_model = AutoModelForMultimodalLM.from_pretrained(
            args.model, dtype=torch.bfloat16, device_map="cuda:0"
        )
        asr_model.eval()
        torch.cuda.synchronize()
        asr_load_sec = time.perf_counter() - t_load0
        vram_after_asr_mib = gpu_used_mib(handle)
        torch_after_asr_mib = int(torch.cuda.memory_allocated() // (1024 * 1024))
        print(
            f"ASR loaded in {asr_load_sec:.2f}s | NVML used={vram_after_asr_mib} MiB "
            f"(+{vram_after_asr_mib - vram_baseline_mib} MiB) | torch allocated={torch_after_asr_mib} MiB",
            flush=True,
        )

        align_processor = None
        align_model = None
        align_load_sec = 0.0
        vram_after_aligner_mib = vram_after_asr_mib
        torch_after_aligner_mib = torch_after_asr_mib

        if not args.no_aligner:
            print(f"Loading ForcedAligner: {args.aligner} (bfloat16)...", flush=True)
            t_al0 = time.perf_counter()
            align_processor = AutoProcessor.from_pretrained(args.aligner)
            align_model = AutoModelForTokenClassification.from_pretrained(
                args.aligner, dtype=torch.bfloat16, device_map="cuda:0"
            )
            align_model.eval()
            torch.cuda.synchronize()
            align_load_sec = time.perf_counter() - t_al0
            vram_after_aligner_mib = gpu_used_mib(handle)
            torch_after_aligner_mib = int(torch.cuda.memory_allocated() // (1024 * 1024))
            print(
                f"Aligner loaded in {align_load_sec:.2f}s | NVML used={vram_after_aligner_mib} MiB "
                f"(+{vram_after_aligner_mib - vram_after_asr_mib} MiB) | "
                f"torch allocated={torch_after_aligner_mib} MiB",
                flush=True,
            )

        warmup_models(asr_processor, asr_model, align_processor, align_model)
        print("Warm-up complete.", flush=True)

        results: list[dict] = []
        for case in cases:
            wav_path, dur_s = slice_paths[case.case_id]
            for variant_name, prompt in case.variants:
                res = run_single_variant(
                    wav_path=wav_path,
                    dur_s=dur_s,
                    prompt=prompt,
                    asr_processor=asr_processor,
                    asr_model=asr_model,
                    align_processor=align_processor,
                    align_model=align_model,
                    nvml_handle=handle,
                    max_new_tokens=args.max_new_tokens,
                )
                entry = {
                    "case_id": case.case_id,
                    "vid": case.vid,
                    "start_sec": case.start_sec,
                    "end_sec": case.end_sec,
                    "variant": variant_name,
                    "wav_path": str(wav_path),
                    **res,
                }
                results.append(entry)

                print(
                    f"\n=== {case.case_id} [{variant_name}] dur={res['duration_s']:.2f}s "
                    f"lang={res['language']} ===",
                    flush=True,
                )
                print(
                    f"  prompt_tok={res['prompt_tokens']} gen_tok={res['gen_tokens']} | "
                    f"asr={res['asr_sec']:.2f}s ({res['tok_per_s']:.1f} tok/s, {res['rtfx_asr']:.1f}x RT) | "
                    f"align={res['align_sec']:.2f}s | total={res['total_sec']:.2f}s ({res['rtfx_total']:.1f}x RT) | "
                    f"peak_vram={res['peak_nvml_mib']} MiB (torch={res['peak_torch_mib']} MiB) util={res['max_gpu_util']}%",
                    flush=True,
                )
                print(f"  transcript: {res['transcript']}", flush=True)
                if res["align_error"]:
                    print(f"  align_error: {res['align_error']}", flush=True)
                elif res["cues"]:
                    print(
                        f"  cues={len(res['cues'])} words={res['word_count']} "
                        f"word_mono={res['word_monotonic']} cue_mono={res['cue_monotonic']} "
                        f"span={res['first_cue_s']:.2f}s..{res['last_cue_end_s']:.2f}s",
                        flush=True,
                    )
                    for cue in res["cues"]:
                        print(
                            f"    [{cue['start_ms']/1000.0:6.2f} -> {cue['end_ms']/1000.0:6.2f}] {cue['text']}",
                            flush=True,
                        )

        payload = {
            "gpu": gpu_name,
            "asr_model": args.model,
            "aligner_model": None if args.no_aligner else args.aligner,
            "vram": {
                "baseline_nvml_mib": vram_baseline_mib,
                "after_asr_nvml_mib": vram_after_asr_mib,
                "after_asr_torch_mib": torch_after_asr_mib,
                "after_aligner_nvml_mib": vram_after_aligner_mib,
                "after_aligner_torch_mib": torch_after_aligner_mib,
                "asr_load_sec": round(asr_load_sec, 2),
                "align_load_sec": round(align_load_sec, 2),
            },
            "runs": results,
        }
        out_path = Path(args.save_json)
        out_path.write_text(json.dumps(payload, ensure_ascii=False, indent=2), encoding="utf-8")
        print(f"\nSaved JSON report -> {out_path}", flush=True)
    finally:
        pynvml.nvmlShutdown()


if __name__ == "__main__":
    main()
