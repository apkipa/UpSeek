"""Empirical benchmark of visual query prompts, fusion strategies, and tau clustering.

Compares:
  Part A: 8 query/fusion strategies against the live Qdrant index across G1/G2/G3
  Part B: Stage-1 (`MAD <= 3.0`) + Stage-2 (`Medoid-Ball`) tau sweep on `#4 [750s..900s]`
  Part C: Full re-encoding ablation (`ALL NO-PROMPT` vs `BOTH DOC-PROMPT` vs `PROD ASYM`)
          across external cover, zoom-60%, sub-image crops, cross-modal Chinese text
          retrieval, and `redis_p05/p11` terminal OCR crops.

Never embeds private local paths.

Usage:
    python/.venv/bin/python3 testdata/test_visual_query_ablation.py \
        --external-cover /path/to/cover.png --external-vid 4 --external-sec 793.45
"""
from __future__ import annotations

import argparse
import base64
import datetime
import hashlib
import heapq
import hmac
import io
import json
import os
import subprocess
import time
import urllib.request
from dataclasses import dataclass
from pathlib import Path

import av
import numpy as np
from PIL import Image

DOC_PROMPT = "Describe the visual content of this video frame."
CROP_PROMPT = "Find the video frame that contains this cropped region."
TEXT_PROMPT = "Find the video frame that matches this description: "
MATCH_IMAGE_PROMPT = "Find the video frame that matches this image."
HYBRID_PROMPT = "Find the video frame that matches this image or contains this cropped region."

COLLECTION = "visual_frames_wemm_2b_2048d"
RRF_K = 60


@dataclass(frozen=True)
class QuerySample:
    """One visual query sample with known source video and ground-truth time window."""

    group: str
    sample_id: str
    target_vid: int
    target_sec: float | None  # None for archived S3 covers whose exact frame ts is unknown
    tol_sec: float
    image: Image.Image


def s3_download(
    *,
    endpoint: str,
    bucket: str,
    ak: str,
    sk: str,
    region: str,
    key: str,
    out_path: Path | None = None,
) -> bytes | None:
    """Download an object from S3/SeaweedFS using AWS SigV4 without extra dependencies."""
    host = endpoint.replace("http://", "").replace("https://", "").rstrip("/")
    now = datetime.datetime.now(datetime.timezone.utc)
    amz_date = now.strftime("%Y%m%dT%H%M%SZ")
    date_stamp = now.strftime("%Y%m%d")
    uri = f"/{bucket}/{key}"
    payload_hash = hashlib.sha256(b"").hexdigest()
    canonical_headers = f"host:{host}\nx-amz-content-sha256:{payload_hash}\nx-amz-date:{amz_date}\n"
    signed_headers = "host;x-amz-content-sha256;x-amz-date"
    canonical_request = f"GET\n{uri}\n\n{canonical_headers}\n{signed_headers}\n{payload_hash}"
    cred_scope = f"{date_stamp}/{region}/s3/aws4_request"
    string_to_sign = (
        f"AWS4-HMAC-SHA256\n{amz_date}\n{cred_scope}\n"
        f"{hashlib.sha256(canonical_request.encode()).hexdigest()}"
    )

    def sign(k: bytes, msg: str) -> bytes:
        return hmac.new(k, msg.encode(), hashlib.sha256).digest()

    k_signing = sign(sign(sign(sign(("AWS4" + sk).encode(), date_stamp), region), "s3"), "aws4_request")
    sig = hmac.new(k_signing, string_to_sign.encode(), hashlib.sha256).hexdigest()
    auth = f"AWS4-HMAC-SHA256 Credential={ak}/{cred_scope}, SignedHeaders={signed_headers}, Signature={sig}"
    req = urllib.request.Request(
        f"{endpoint.rstrip('/')}{uri}",
        headers={
            "x-amz-date": amz_date,
            "x-amz-content-sha256": payload_hash,
            "Authorization": auth,
        },
    )
    with urllib.request.urlopen(req, timeout=120) as resp:
        if out_path is None:
            return resp.read()
        with out_path.open("wb") as f:
            while True:
                chunk = resp.read(1 << 20)
                if not chunk:
                    break
                f.write(chunk)
    return None


def cas_key(sha256_hex: str) -> str:
    h = sha256_hex.strip().lower()
    return f"blobs/{h[:2]}/{h}"


def fetch_archived_videos(mysql_container: str) -> dict[int, dict]:
    """Query MySQL video_item metadata for videos whose visual index is READY."""
    out = subprocess.check_output(
        [
            "docker",
            "exec",
            mysql_container,
            "mysql",
            "-N",
            "-uroot",
            "-pupseek",
            "upseek",
            "-e",
            "SELECT id, duration_sec, LOWER(HEX(video_hash)), COALESCE(LOWER(HEX(cover_hash)), '') "
            "FROM video_item WHERE visual_status = 'READY' ORDER BY id;",
        ],
        text=True,
    )
    videos: dict[int, dict] = {}
    for line in out.strip().splitlines():
        parts = line.split("\t")
        if len(parts) < 4:
            continue
        vid = int(parts[0])
        videos[vid] = {
            "vid": vid,
            "duration_sec": int(parts[1]),
            "video_hash": parts[2],
            "cover_hash": parts[3],
        }
    return videos


def post_json(url: str, body: dict, timeout: float = 120.0) -> dict:
    req = urllib.request.Request(
        url,
        data=json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
    )
    with urllib.request.urlopen(req, timeout=timeout) as resp:
        return json.loads(resp.read())


def encode_image_uri(im: Image.Image, fmt: str = "JPEG", quality: int = 90, max_side: int = 640) -> str:
    """Resize long side <= max_side and encode as data-URI mirroring production pipelines."""
    w, h = im.size
    if max(w, h) > max_side:
        scale = max_side / float(max(w, h))
        im = im.resize(
            (max(1, int(round(w * scale))), max(1, int(round(h * scale)))),
            Image.Resampling.BICUBIC,
        )
    buf = io.BytesIO()
    im.convert("RGB").save(buf, format=fmt, quality=quality)
    mime = "image/webp" if fmt.upper() == "WEBP" else "image/jpeg"
    return f"data:{mime};base64,{base64.b64encode(buf.getvalue()).decode()}"


def embed_items(visual_url: str, items: list[dict], batch_size: int = 32, dim: int = 2048) -> np.ndarray:
    """Encode image/text items via :8102 /v1/embeddings in batches."""
    all_vecs: list[np.ndarray] = []
    for start in range(0, len(items), batch_size):
        chunk = items[start : start + batch_size]
        res = post_json(
            f"{visual_url.rstrip('/')}/v1/embeddings",
            {"model": "WeMM-Embedding-2B", "input": chunk, "dimensions": dim},
        )
        for item in sorted(res["data"], key=lambda d: d["index"]):
            v = np.asarray(item["embedding"], dtype=np.float32)
            norm = float(np.linalg.norm(v))
            if norm > 0:
                v = v / norm
            all_vecs.append(v)
    return np.vstack(all_vecs) if all_vecs else np.zeros((0, dim), dtype=np.float32)


def qdrant_query(
    qdrant_url: str,
    collection: str,
    vec: np.ndarray,
    limit: int,
    vid: int | None = None,
) -> list[dict]:
    body: dict = {"query": vec.tolist(), "limit": limit, "with_payload": True}
    if vid is not None:
        body["filter"] = {"must": [{"key": "video_item_id", "match": {"value": vid}}]}
    res = post_json(f"{qdrant_url.rstrip('/')}/collections/{collection}/points/query", body)
    return res["result"]["points"]


def _grab_frames_with_ts(video_path: Path, target_secs: list[float]) -> dict[float, tuple[float, Image.Image]]:
    """Decode keyframe-seeked frames near target_secs, returning `{target_sec: (actual_ts, image)}`."""
    out: dict[float, tuple[float, Image.Image]] = {}
    container = av.open(str(video_path))
    try:
        st = container.streams.video[0]
        st.thread_type = "AUTO"
        tb = float(st.time_base)
        for sec in target_secs:
            container.seek(int(max(0.0, sec - 1.5) / tb), stream=st)
            for fr in container.decode(st):
                if fr.pts is None:
                    continue
                ts = float(fr.pts * tb)
                if ts >= sec - 0.05:
                    out[sec] = (ts, fr.to_image().convert("RGB"))
                    break
    finally:
        container.close()
    return out


def grab_frames_batch(video_path: Path, target_secs: list[float]) -> dict[float, Image.Image]:
    """Decode keyframe-seeked frames near target_secs cleanly via PyAV."""
    return {sec: im for sec, (_, im) in _grab_frames_with_ts(video_path, target_secs).items()}


def normalize_rows(m: np.ndarray) -> np.ndarray:
    """L2-normalize every row of a 2D embedding matrix."""
    norms = np.linalg.norm(m, axis=1, keepdims=True)
    return m / np.maximum(norms, 1e-12)


def make_crop(im: Image.Image, box: tuple[float, float, float, float]) -> Image.Image:
    w, h = im.size
    return im.crop((int(box[0] * w), int(box[1] * h), int(box[2] * w), int(box[3] * h)))


def point_matches_time(payload: dict, target_sec: float, tol_sec: float) -> bool:
    lo, hi = target_sec - tol_sec, target_sec + tol_sec
    rep = float(payload.get("rep_sec", -1.0))
    if lo <= rep <= hi:
        return True
    for iv in payload.get("intervals") or []:
        if float(iv["end_sec"]) >= lo and float(iv["start_sec"]) <= hi:
            return True
    return False


def rank_points_for_sample(
    points: list[dict],
    target_vid: int,
    target_sec: float | None,
    tol_sec: float,
) -> dict:
    """Compute video-level rank, top-1 video match, and intra-video target time rank."""
    vid_order: list[int] = []
    seen_vids: set[int] = set()
    vid_points: list[dict] = []

    for pt in points:
        pl = pt["payload"]
        v = int(pl["video_item_id"])
        if v not in seen_vids:
            seen_vids.add(v)
            vid_order.append(v)
        if v == target_vid:
            vid_points.append(pt)

    vid_rank = (vid_order.index(target_vid) + 1) if target_vid in seen_vids else None
    top_vid = vid_order[0] if vid_order else None
    top_rep = float(points[0]["payload"]["rep_sec"]) if points else None
    top_score = float(points[0]["score"]) if points else None

    time_rank = None
    best_time_score = None
    if target_sec is not None:
        for idx, pt in enumerate(vid_points, 1):
            if point_matches_time(pt["payload"], target_sec, tol_sec):
                time_rank = idx
                best_time_score = float(pt["score"])
                break

    vid_best_rep = float(vid_points[0]["payload"]["rep_sec"]) if vid_points else None
    vid_best_score = float(vid_points[0]["score"]) if vid_points else None

    return {
        "vid_rank": vid_rank,
        "top_vid": top_vid,
        "top_rep_sec": top_rep,
        "top_score": top_score,
        "vid_best_rep_sec": vid_best_rep,
        "vid_best_score": vid_best_score,
        "time_rank": time_rank,
        "best_time_score": best_time_score,
    }


def fuse_rrf(points_a: list[dict], points_b: list[dict], k: int = RRF_K) -> list[dict]:
    """Reciprocal Rank Fusion over two Qdrant result lists keyed by point ID."""
    fused: dict[str, dict] = {}
    for rank, pt in enumerate(points_a, 1):
        pid = pt["id"]
        entry = fused.setdefault(pid, {"id": pid, "payload": pt["payload"], "score": 0.0})
        entry["score"] += 1.0 / (k + rank)
    for rank, pt in enumerate(points_b, 1):
        pid = pt["id"]
        entry = fused.setdefault(pid, {"id": pid, "payload": pt["payload"], "score": 0.0})
        entry["score"] += 1.0 / (k + rank)
    out = list(fused.values())
    out.sort(key=lambda item: (-item["score"], item["id"]))
    return out


def run_part_a(
    *,
    visual_url: str,
    qdrant_url: str,
    videos: dict[int, dict],
    video_files: dict[int, Path],
    cover_bytes: dict[int, bytes],
    external_cover: Path | None,
    external_vid: int,
    external_sec: float,
) -> dict:
    """Run all 8 query/fusion strategies over G1/G2/G3 samples and S3 archived covers."""
    # Timestamp plan across archived videos (verified visual_status='READY')
    frame_plan: dict[int, list[float]] = {
        1: [45.0, 140.0],
        3: [15.0, 22.0, 35.0, 52.0],
        4: [100.0, 200.0, 555.0, 793.45, 1150.0, 1600.0],
        5: [60.0, 180.0, 240.0, 300.0],
    }
    decoded: dict[tuple[int, float], Image.Image] = {}
    for vid, secs in frame_plan.items():
        if vid in video_files:
            for ts, im in grab_frames_batch(video_files[vid], secs).items():
                decoded[(vid, ts)] = im

    samples: list[QuerySample] = []

    # G1: External cover + 60% center-zoomed FOV shots (JPEG q=85 re-encoded like web thumbnails)
    if external_cover is not None and external_cover.exists():
        samples.append(
            QuerySample(
                group="G1_zoom_cover",
                sample_id=f"ext_cover_v{external_vid}@{external_sec:.2f}",
                target_vid=external_vid,
                target_sec=external_sec,
                tol_sec=2.0,
                image=Image.open(external_cover).convert("RGB"),
            )
        )
    zoom_specs = [
        (3, 22.0),
        (3, 35.0),
        (4, 200.0),
        (4, 555.0),
        (4, 793.45),
        (4, 1150.0),
        (4, 1600.0),
        (5, 60.0),
        (5, 180.0),
        (5, 300.0),
    ]
    for vid, sec in zoom_specs:
        if (vid, sec) in decoded:
            crop = make_crop(decoded[(vid, sec)], (0.20, 0.20, 0.80, 0.80))
            samples.append(QuerySample("G1_zoom_cover", f"zoom60_v{vid}@{int(sec)}", vid, sec, 2.0, crop))

    # G1_s3_covers: archived S3 cover_hash video-level recall
    for vid, raw in sorted(cover_bytes.items()):
        im = Image.open(io.BytesIO(raw)).convert("RGB")
        samples.append(QuerySample("G1_s3_covers", f"s3_cover_v{vid}", vid, None, 2.0, im))

    # G2: Whole-frame screenshots (100% FOV)
    whole_specs = [
        (1, 45.0),
        (1, 140.0),
        (3, 15.0),
        (3, 35.0),
        (3, 52.0),
        (4, 100.0),
        (4, 555.0),
        (4, 793.45),
        (4, 1150.0),
        (5, 60.0),
        (5, 240.0),
    ]
    for vid, sec in whole_specs:
        if (vid, sec) in decoded:
            samples.append(QuerySample("G2_whole_frame", f"whole_v{vid}@{int(sec)}", vid, sec, 2.0, decoded[(vid, sec)]))

    # G3: True sub-image crops (25% and 12.25% areas focused on central/active subjects)
    crop_specs = [
        (1, 45.0, (0.25, 0.15, 0.75, 0.65), "c50"),
        (3, 22.0, (0.25, 0.15, 0.75, 0.65), "c50"),
        (3, 35.0, (0.20, 0.10, 0.70, 0.60), "c50"),
        (4, 555.0, (0.30, 0.18, 0.65, 0.53), "c35"),
        (4, 793.45, (0.32, 0.18, 0.67, 0.53), "c35"),
        (4, 1150.0, (0.28, 0.15, 0.78, 0.65), "c50"),
        (4, 1600.0, (0.32, 0.18, 0.67, 0.53), "c35"),
        (5, 60.0, (0.25, 0.20, 0.75, 0.70), "c50"),
        (5, 180.0, (0.30, 0.25, 0.65, 0.60), "c35"),
        (5, 300.0, (0.25, 0.25, 0.75, 0.75), "c50"),
    ]
    for vid, sec, box, tag in crop_specs:
        if (vid, sec) in decoded:
            crop = make_crop(decoded[(vid, sec)], box)
            samples.append(QuerySample("G3_sub_crop", f"{tag}_v{vid}@{int(sec)}", vid, sec, 2.0, crop))

    uris = [encode_image_uri(s.image, fmt="JPEG", quality=90, max_side=640) for s in samples]

    # Encode all 5 single-prompt embeddings per sample (record API batch latency)
    prompts = {
        "S1_prod_crop": CROP_PROMPT,
        "S2_sym_doc": DOC_PROMPT,
        "S3_raw_image": None,
        "S4_match_image": MATCH_IMAGE_PROMPT,
        "S5_hybrid_prompt": HYBRID_PROMPT,
    }
    vecs_by_prompt: dict[str, np.ndarray] = {}
    lat_ms: dict[str, float] = {}
    for sname, ptext in prompts.items():
        items = [{"image": u} if ptext is None else {"image": u, "text": ptext} for u in uris]
        t0 = time.perf_counter()
        vecs_by_prompt[sname] = embed_items(visual_url, items, batch_size=16)
        lat_ms[sname] = round((time.perf_counter() - t0) * 1000.0 / max(1, len(items)), 1)

    # Measure batch=2 latency for dual-prompt encoding (matching production single-query batch=2)
    t_b2 = time.perf_counter()
    _ = embed_items(
        visual_url,
        [{"image": uris[0], "text": DOC_PROMPT}, {"image": uris[0], "text": CROP_PROMPT}],
        batch_size=2,
    )
    lat_ms["batch2_dual_single_query"] = round((time.perf_counter() - t_b2) * 1000.0, 1)

    t_b1 = time.perf_counter()
    _ = embed_items(visual_url, [{"image": uris[0], "text": CROP_PROMPT}], batch_size=1)
    lat_ms["batch1_single_query"] = round((time.perf_counter() - t_b1) * 1000.0, 1)

    vecs_lerp_50 = normalize_rows(0.5 * vecs_by_prompt["S2_sym_doc"] + 0.5 * vecs_by_prompt["S1_prod_crop"])
    vecs_lerp_65 = normalize_rows(0.35 * vecs_by_prompt["S2_sym_doc"] + 0.65 * vecs_by_prompt["S1_prod_crop"])

    strategies: dict[str, np.ndarray | None] = {
        "S1_prod_crop": vecs_by_prompt["S1_prod_crop"],
        "S2_sym_doc": vecs_by_prompt["S2_sym_doc"],
        "S3_raw_image": vecs_by_prompt["S3_raw_image"],
        "S4_match_image": vecs_by_prompt["S4_match_image"],
        "S5_hybrid_prompt": vecs_by_prompt["S5_hybrid_prompt"],
        "S6_vec_lerp_50": vecs_lerp_50,
        "S7_vec_lerp_65_crop": vecs_lerp_65,
        "S8_dual_rrf": None,
    }

    # Precompute Qdrant global (limit=1000) & intra-video (limit=5000) results for vector strategies
    global_cache: dict[tuple[str, int], list[dict]] = {}
    intra_cache: dict[tuple[str, int], list[dict]] = {}

    for sname, mat in strategies.items():
        if mat is None:
            continue
        for idx, s in enumerate(samples):
            global_cache[(sname, idx)] = qdrant_query(qdrant_url, COLLECTION, mat[idx], limit=1000)
            intra_cache[(sname, idx)] = qdrant_query(
                qdrant_url, COLLECTION, mat[idx], limit=5000, vid=s.target_vid
            )

    per_sample_rows: list[dict] = []
    agg_summary: dict[str, dict[str, dict]] = {}

    for sname in strategies:
        agg_summary[sname] = {}
        for idx, s in enumerate(samples):
            if sname == "S8_dual_rrf":
                g_pts = fuse_rrf(global_cache[("S2_sym_doc", idx)], global_cache[("S1_prod_crop", idx)])
                i_pts = fuse_rrf(intra_cache[("S2_sym_doc", idx)], intra_cache[("S1_prod_crop", idx)])
            else:
                g_pts = global_cache[(sname, idx)]
                i_pts = intra_cache[(sname, idx)]

            g_stat = rank_points_for_sample(g_pts, s.target_vid, s.target_sec, s.tol_sec)
            i_stat = rank_points_for_sample(i_pts, s.target_vid, s.target_sec, s.tol_sec)

            row = {
                "strategy": sname,
                "group": s.group,
                "sample_id": s.sample_id,
                "target_vid": s.target_vid,
                "target_sec": s.target_sec,
                "video_top1": g_stat["vid_rank"] == 1,
                "vid_rank": g_stat["vid_rank"],
                "top_vid": g_stat["top_vid"],
                "intra_time_rank": i_stat["time_rank"],
                "vid_best_rep_sec": i_stat["vid_best_rep_sec"],
                "vid_best_score": round(i_stat["vid_best_score"], 4) if i_stat["vid_best_score"] else None,
                "best_time_score": round(i_stat["best_time_score"], 4) if i_stat["best_time_score"] else None,
            }
            per_sample_rows.append(row)

            grp_acc = agg_summary[sname].setdefault(
                s.group,
                {"n": 0, "video_top1": 0, "time_ranks": [], "global_top1_hits": 0},
            )
            grp_acc["n"] += 1
            if row["video_top1"]:
                grp_acc["video_top1"] += 1
            if s.target_sec is not None:
                r = row["intra_time_rank"] if row["intra_time_rank"] is not None else 9999
                grp_acc["time_ranks"].append(r)
                if g_stat["time_rank"] == 1:
                    grp_acc["global_top1_hits"] += 1

    # Summarize stats cleanly
    summary_table: dict[str, dict] = {}
    for sname, grps in agg_summary.items():
        summary_table[sname] = {}
        for gname, d in grps.items():
            ranks = d["time_ranks"]
            entry: dict = {
                "n": d["n"],
                "video_top1": f"{d['video_top1']}/{d['n']}",
            }
            if ranks:
                entry.update(
                    {
                        "time_top1": sum(1 for r in ranks if r == 1),
                        "time_top3": sum(1 for r in ranks if r <= 3),
                        "time_top5": sum(1 for r in ranks if r <= 5),
                        "mean_rank": round(float(np.mean(ranks)), 2),
                        "median_rank": round(float(np.median(ranks)), 1),
                        "worst_rank": max(ranks),
                    }
                )
            summary_table[sname][gname] = entry

    return {
        "latency_ms": lat_ms,
        "summary_table": summary_table,
        "external_cover_rows": [r for r in per_sample_rows if r["sample_id"].startswith("ext_cover")],
        "per_sample_rows": per_sample_rows,
    }


def cluster_medoid_ball(vecs: np.ndarray, tau: float) -> list[tuple[int, list[int]]]:
    """Exact greedy Medoid-Ball matching golang/internal/cluster/cluster.go."""
    n = len(vecs)
    if n == 0:
        return []
    sim = (vecs @ vecs.T).astype(np.float64)
    np.fill_diagonal(sim, 1.0)

    clusters = [{"medoid": i, "members": [i], "alive": True} for i in range(n)]
    sums = np.ones(n, dtype=np.float64)

    min_sim = 2.0 * tau * tau - 1.0 - 0.02
    heap_pairs: list[tuple[float, int, int]] = []
    for i in range(n):
        for j in range(i + 1, n):
            s = float(sim[i, j])
            if s >= min_sim:
                heapq.heappush(heap_pairs, (-s, i, j))

    while heap_pairs:
        _, a, b = heapq.heappop(heap_pairs)
        if not clusters[a]["alive"] or not clusters[b]["alive"]:
            continue
        ca_m = clusters[a]["members"]
        cb_m = clusters[b]["members"]
        sub_sim = sim[np.ix_(ca_m, cb_m)]
        add_a = sub_sim.sum(axis=1)
        add_b = sub_sim.sum(axis=0)

        best = -1
        best_sum = -1.0
        for idx, x in enumerate(ca_m):
            cand = float(sums[x] + add_a[idx])
            if cand > best_sum:
                best, best_sum = x, cand
        for idx, y in enumerate(cb_m):
            cand = float(sums[y] + add_b[idx])
            if cand > best_sum:
                best, best_sum = y, cand

        merged = ca_m + cb_m
        if float(sim[merged, best].min()) < tau:
            continue

        for idx, x in enumerate(ca_m):
            sums[x] += float(add_a[idx])
        for idx, y in enumerate(cb_m):
            sums[y] += float(add_b[idx])
        clusters[a]["alive"] = False
        clusters[b]["alive"] = False
        u = len(clusters)
        clusters.append({"medoid": best, "members": merged, "alive": True})
        for c in range(u):
            if not clusters[c]["alive"]:
                continue
            s = float(sim[best, clusters[c]["medoid"]])
            if s >= min_sim:
                heapq.heappush(heap_pairs, (-s, u, c))

    return [(int(c["medoid"]), [int(m) for m in c["members"]]) for c in clusters if c["alive"]]


def run_part_b(
    *,
    visual_url: str,
    vr_path: Path,
    ext_cover: Image.Image,
    target_sec: float,
    start_sec: float = 750.0,
    end_sec: float = 900.0,
) -> dict:
    """Decode [750s..900s] from archived #4 stream, Stage-1 fold, and sweep tau."""
    container = av.open(str(vr_path))
    anchors: list[tuple[float, float, Image.Image]] = []
    decoded_count = 0
    try:
        st = container.streams.video[0]
        st.thread_type = "AUTO"
        tb = float(st.time_base)
        container.seek(int(max(0.0, start_sec - 2.0) / tb), stream=st)

        anchor_gray: np.ndarray | None = None
        cur_start = 0.0
        cur_end = 0.0
        cur_im: Image.Image | None = None
        have = False

        def finalize(end_ts: float) -> None:
            nonlocal cur_start, cur_end, cur_im, have
            if not have or cur_im is None:
                return
            if cur_end <= cur_start:
                end_ts = min(end_ts, cur_start + 5.0)
            cur_end = max(cur_start, end_ts)
            anchors.append((cur_start, cur_end, cur_im))

        for fr in container.decode(st):
            if fr.pts is None:
                continue
            ts = float(fr.pts * tb)
            if ts < start_sec:
                continue
            if ts > end_sec:
                break
            decoded_count += 1
            gray_fr = fr.reformat(width=64, height=64, format="gray8")
            gray = gray_fr.to_ndarray().astype(np.float32).reshape(-1)
            if not have:
                anchor_gray = gray.copy()
                cur_start, cur_end = ts, ts
                cur_im = fr.to_image().convert("RGB")
                have = True
                continue
            assert anchor_gray is not None
            mad = float(np.mean(np.abs(gray - anchor_gray)))
            if mad <= 3.0 and (ts - cur_start) <= 10.0:
                if ts > cur_end:
                    cur_end = ts
                continue
            finalize(ts)
            anchor_gray = gray.copy()
            cur_start, cur_end = ts, ts
            cur_im = fr.to_image().convert("RGB")

        finalize(end_sec)
    finally:
        container.close()

    doc_items = [
        {"image": encode_image_uri(im, fmt="WEBP", quality=80, max_side=640), "text": DOC_PROMPT}
        for _, _, im in anchors
    ]
    anchor_vecs = embed_items(visual_url, doc_items, batch_size=32)

    q_uri = encode_image_uri(ext_cover, fmt="JPEG", quality=90, max_side=640)
    q_vecs = embed_items(
        visual_url,
        [{"image": q_uri, "text": CROP_PROMPT}, {"image": q_uri, "text": DOC_PROMPT}],
        batch_size=2,
    )
    q_crop, q_doc = q_vecs[0], q_vecs[1]
    q_lerp = q_crop * 0.5 + q_doc * 0.5
    q_lerp = q_lerp / float(np.linalg.norm(q_lerp))

    taus = [0.960, 0.970, 0.975, 0.980, 0.985, 0.990, 1.000]
    sweep_rows: list[dict] = []
    lo, hi = target_sec - 1.5, target_sec + 1.5

    for tau in taus:
        clusters = cluster_medoid_ball(anchor_vecs, tau)
        med_indices = [m for m, _ in clusters]
        med_vecs = anchor_vecs[med_indices]

        def cluster_hits_target(members: list[int], med_idx: int) -> bool:
            if lo <= anchors[med_idx][0] <= hi:
                return True
            for m in members:
                if anchors[m][1] >= lo and anchors[m][0] <= hi:
                    return True
            return False

        target_flags = [cluster_hits_target(mem, med) for med, mem in clusters]

        def eval_query(scores: np.ndarray) -> tuple[int | None, float | None, float]:
            order = np.argsort(-scores)
            top_med = med_indices[int(order[0])]
            top_ts = anchors[top_med][0]
            for r, cidx in enumerate(order, 1):
                if target_flags[int(cidx)]:
                    return r, float(scores[int(cidx)]), top_ts
            return None, None, top_ts

        sc_crop = med_vecs @ q_crop
        sc_doc = med_vecs @ q_doc
        sc_lerp = med_vecs @ q_lerp
        r_crop, s_crop, top_crop = eval_query(sc_crop)
        r_doc, s_doc, top_doc = eval_query(sc_doc)
        r_lerp, s_lerp, top_lerp = eval_query(sc_lerp)

        # RRF over slice clusters
        o_doc = np.argsort(-sc_doc)
        o_crop = np.argsort(-sc_crop)
        rrf_scores = np.zeros(len(clusters), dtype=np.float64)
        for r, cidx in enumerate(o_doc, 1):
            rrf_scores[int(cidx)] += 1.0 / (RRF_K + r)
        for r, cidx in enumerate(o_crop, 1):
            rrf_scores[int(cidx)] += 1.0 / (RRF_K + r)
        r_rrf, s_rrf, top_rrf = eval_query(rrf_scores)

        sweep_rows.append(
            {
                "tau": tau,
                "anchors": len(anchors),
                "clusters": len(clusters),
                "max_cluster_size": max(len(mem) for _, mem in clusters) if clusters else 0,
                "S1_crop_rank": r_crop,
                "S1_top1_ts": round(top_crop, 2),
                "S2_doc_rank": r_doc,
                "S2_top1_ts": round(top_doc, 2),
                "S6_lerp50_rank": r_lerp,
                "S6_top1_ts": round(top_lerp, 2),
                "S8_rrf_rank": r_rrf,
                "S8_top1_ts": round(top_rrf, 2),
                "target_score_doc": round(s_doc, 4) if s_doc is not None else None,
            }
        )

    return {
        "slice_sec": [start_sec, end_sec],
        "decoded_frames": decoded_count,
        "surviving_anchors": len(anchors),
        "sweep": sweep_rows,
    }


def _sample_interval_frames(video_path: Path, step_sec: float = 10.0) -> list[tuple[float, Image.Image]]:
    """Decode one frame every `step_sec` seconds sequentially, returning `(slot_sec, image)`."""
    frames: list[tuple[float, Image.Image]] = []
    container = av.open(str(video_path))
    try:
        st = container.streams.video[0]
        st.thread_type = "AUTO"
        tb = float(st.time_base)
        nxt = 0.0
        for fr in container.decode(st):
            if fr.pts is None:
                continue
            ts = float(fr.pts * tb)
            if ts >= nxt - 0.02:
                frames.append((round(nxt, 1), fr.to_image().convert("RGB")))
                nxt += step_sec
    finally:
        container.close()
    return frames


def _summarize_exact_ranks(cand_vecs: np.ndarray, query_vecs: np.ndarray, gt_indices: list[int]) -> dict:
    """Rank exact ground-truth frame indices by cosine similarity and summarize Top-1/Top-3/Mean."""
    ranks: list[int] = []
    for qi, gt in enumerate(gt_indices):
        sims = cand_vecs @ query_vecs[qi]
        order = np.argsort(-sims)
        ranks.append(int(np.where(order == gt)[0][0]) + 1)
    return {
        "n": len(ranks),
        "top1": sum(1 for r in ranks if r == 1),
        "top3": sum(1 for r in ranks if r <= 3),
        "mean_rank": round(float(np.mean(ranks)), 2) if ranks else None,
        "worst_rank": max(ranks) if ranks else None,
        "ranks": ranks,
    }


def _eval_text_pool(
    cand_vecs: np.ndarray,
    query_vecs: np.ndarray,
    cand_vids: list[int],
    text_cases: list[tuple[str, int]],
) -> dict:
    """Measure cross-modal video-level Top-1 and positive-vs-best-other margin."""
    vid_top1 = 0
    margins: list[float] = []
    for qi, (_, want_vid) in enumerate(text_cases):
        sims = cand_vecs @ query_vecs[qi]
        best_idx = int(np.argmax(sims))
        if cand_vids[best_idx] == want_vid:
            vid_top1 += 1
        best_want = max(float(sims[i]) for i, v in enumerate(cand_vids) if v == want_vid)
        best_other = max(float(sims[i]) for i, v in enumerate(cand_vids) if v != want_vid)
        margins.append(best_want - best_other)
    return {
        "n": len(text_cases),
        "vid_top1": f"{vid_top1}/{len(text_cases)}",
        "avg_margin": round(float(np.mean(margins)), 4),
        "min_margin": round(float(min(margins)), 4),
    }


def run_part_c(
    *,
    visual_url: str,
    video_files: dict[int, Path],
    external_cover: Path | None,
    external_vid: int,
    external_sec: float,
    testdata_dir: Path,
) -> dict:
    """Run full re-encoding ablation comparing `ALL NO-PROMPT` vs prompted baselines."""
    result: dict = {"pool1_archived": None, "pool2_terminal_ocr": None}

    if all(vid in video_files for vid in (3, 4, 5)):
        plan: dict[int, list[float]] = {
            3: [5.0, 15.0, 22.0, 28.0, 35.0, 42.0, 52.0, 62.0],
            4: [
                30.0, 100.0, 200.0, 305.0, 503.6, 553.5, 761.9, 775.0, 780.9, 788.9,
                792.37, 792.95, 793.45, 793.97, 797.27, 799.13, 804.0, 804.9, 865.4, 880.4, 882.1,
                943.9, 1150.0, 1362.3, 1445.0, 1562.6, 1600.0, 1700.0,
            ],
            5: [15.0, 45.0, 60.0, 95.0, 140.0, 180.0, 220.0, 260.0, 300.0, 330.0],
        }
        cand_meta: list[tuple[int, float, float]] = []
        cand_ims: list[Image.Image] = []
        for vid, secs in plan.items():
            frames = _grab_frames_with_ts(video_files[vid], secs)
            for s in secs:
                if s in frames:
                    ts, im = frames[s]
                    cand_meta.append((vid, round(ts, 2), s))
                    cand_ims.append(im)

        cand_uris = [encode_image_uri(im, fmt="WEBP", quality=80, max_side=640) for im in cand_ims]
        d_noprompt = embed_items(visual_url, [{"image": u} for u in cand_uris], batch_size=32)
        d_docprompt = embed_items(
            visual_url, [{"image": u, "text": DOC_PROMPT} for u in cand_uris], batch_size=32
        )

        def find_cand_idx(vid: int, sec: float) -> int:
            return next(i for i, m in enumerate(cand_meta) if m[0] == vid and m[2] == sec)

        ext_summary: dict | None = None
        if external_cover is not None and external_cover.exists():
            ext_im = Image.open(external_cover).convert("RGB")
            ext_uri = encode_image_uri(ext_im, fmt="JPEG", quality=90, max_side=640)
            q_ext = embed_items(
                visual_url,
                [
                    {"image": ext_uri},
                    {"image": ext_uri, "text": DOC_PROMPT},
                    {"image": ext_uri, "text": CROP_PROMPT},
                ],
                batch_size=3,
            )
            q_ext_lerp = normalize_rows((0.5 * q_ext[1] + 0.5 * q_ext[2]).reshape(1, -1))[0]

            def eval_ext_pool(cand_vecs: np.ndarray, qvec: np.ndarray) -> dict:
                sims = cand_vecs @ qvec
                order = np.argsort(-sims)
                top1_v, top1_ts, _ = cand_meta[int(order[0])]
                for r, idx in enumerate(order, 1):
                    v, ts, _ = cand_meta[int(idx)]
                    if v == external_vid and (external_sec - 1.5) <= ts <= (external_sec + 1.5):
                        return {
                            "rank": r,
                            "pool_size": len(cand_ims),
                            "score": round(float(sims[idx]), 4),
                            "top1": f"v{top1_v}@{top1_ts}s",
                            "top1_score": round(float(sims[order[0]]), 4),
                        }
                return {"rank": None, "pool_size": len(cand_ims)}

            ext_summary = {
                "ALL_NO_PROMPT": eval_ext_pool(d_noprompt, q_ext[0]),
                "BOTH_DOC_PROMPT": eval_ext_pool(d_docprompt, q_ext[1]),
                "PROD_ASYM": eval_ext_pool(d_docprompt, q_ext[2]),
                "PROD_INDEX_LERP50": eval_ext_pool(d_docprompt, q_ext_lerp),
            }

        targets = [
            (3, 22.0), (3, 35.0),
            (4, 200.0), (4, 553.5), (4, 793.45), (4, 1150.0),
            (5, 60.0), (5, 180.0),
        ]
        gt_indices = [find_cand_idx(v, s) for v, s in targets]
        zoom_uris = [
            encode_image_uri(make_crop(cand_ims[idx], (0.20, 0.20, 0.80, 0.80)), fmt="JPEG", quality=85)
            for idx in gt_indices
        ]
        crop_boxes = [(0.32, 0.18, 0.67, 0.53), (0.25, 0.15, 0.75, 0.65)]
        sub_uris = [
            encode_image_uri(make_crop(cand_ims[idx], crop_boxes[k % 2]), fmt="JPEG", quality=85)
            for k, idx in enumerate(gt_indices)
        ]

        qz_no = embed_items(visual_url, [{"image": u} for u in zoom_uris], batch_size=16)
        qz_doc = embed_items(visual_url, [{"image": u, "text": DOC_PROMPT} for u in zoom_uris], batch_size=16)
        qz_crop = embed_items(visual_url, [{"image": u, "text": CROP_PROMPT} for u in zoom_uris], batch_size=16)
        qz_lerp = normalize_rows(0.5 * qz_doc + 0.5 * qz_crop)

        qs_no = embed_items(visual_url, [{"image": u} for u in sub_uris], batch_size=16)
        qs_crop = embed_items(visual_url, [{"image": u, "text": CROP_PROMPT} for u in sub_uris], batch_size=16)
        qs_doc = embed_items(visual_url, [{"image": u, "text": DOC_PROMPT} for u in sub_uris], batch_size=16)
        qs_lerp = normalize_rows(0.5 * qs_doc + 0.5 * qs_crop)

        text_cases = [
            ("Hello Kitty 和 My Melody 粉色舞台上的虚拟偶像", 4),
            ("二次元白发舰娘角色立绘展示", 3),
            ("戴头套抢劫银行枪战第一人称画面", 5),
            ("舞台中央双手比剪刀手眨眼的女孩", 4),
            ("绊爱联动碧蓝航线游戏界面与周边商品", 3),
            ("着火燃烧的汽车爆炸街头夜景", 5),
        ]
        qt_raw = embed_items(visual_url, [t for t, _ in text_cases], batch_size=16)
        qt_inst = embed_items(visual_url, [TEXT_PROMPT + t for t, _ in text_cases], batch_size=16)
        cand_vids = [m[0] for m in cand_meta]

        result["pool1_archived"] = {
            "pool_frames": len(cand_ims),
            "external_cover": ext_summary,
            "zoom_60": {
                "ALL_NO_PROMPT": _summarize_exact_ranks(d_noprompt, qz_no, gt_indices),
                "BOTH_DOC_PROMPT": _summarize_exact_ranks(d_docprompt, qz_doc, gt_indices),
                "PROD_ASYM": _summarize_exact_ranks(d_docprompt, qz_crop, gt_indices),
                "PROD_INDEX_LERP50": _summarize_exact_ranks(d_docprompt, qz_lerp, gt_indices),
            },
            "sub_crop": {
                "ALL_NO_PROMPT": _summarize_exact_ranks(d_noprompt, qs_no, gt_indices),
                "NO_PROMPT_DOC_PLUS_CROP_Q": _summarize_exact_ranks(d_noprompt, qs_crop, gt_indices),
                "BOTH_DOC_PROMPT": _summarize_exact_ranks(d_docprompt, qs_doc, gt_indices),
                "PROD_ASYM": _summarize_exact_ranks(d_docprompt, qs_crop, gt_indices),
                "PROD_INDEX_LERP50": _summarize_exact_ranks(d_docprompt, qs_lerp, gt_indices),
            },
            "text_to_frame": {
                "ALL_NO_PROMPT": _eval_text_pool(d_noprompt, qt_raw, cand_vids, text_cases),
                "NO_PROMPT_DOC_PLUS_TEXT_INSTR": _eval_text_pool(d_noprompt, qt_inst, cand_vids, text_cases),
                "DOC_PROMPT_PLUS_RAW_TEXT": _eval_text_pool(d_docprompt, qt_raw, cand_vids, text_cases),
                "PROD": _eval_text_pool(d_docprompt, qt_inst, cand_vids, text_cases),
            },
        }

    p05 = testdata_dir / "redis_p05.mp4"
    p11 = testdata_dir / "redis_p11.mp4"
    if p05.exists() and p11.exists():
        frames_p2: list[Image.Image] = []
        meta_p2: list[tuple[int, float]] = []
        for vi, path in enumerate((p05, p11)):
            for slot_sec, im in _sample_interval_frames(path, step_sec=10.0):
                frames_p2.append(im)
                meta_p2.append((vi, slot_sec))

        ocr_crops = [
            (0, 250.0, (0.00, 0.00, 0.75, 0.75)),
            (0, 250.0, (0.00, 0.00, 0.45, 0.50)),
            (0, 120.0, (0.00, 0.08, 0.62, 0.80)),
            (0, 120.0, (0.05, 0.15, 0.55, 0.55)),
            (1, 60.0, (0.00, 0.00, 0.55, 0.55)),
            (1, 60.0, (0.00, 0.30, 0.45, 0.62)),
            (1, 180.0, (0.00, 0.15, 0.50, 0.68)),
            (1, 180.0, (0.00, 0.55, 0.50, 0.85)),
            (0, 0.0, (0.30, 0.30, 0.70, 0.70)),
            (0, 0.0, (0.60, 0.00, 1.00, 0.35)),
        ]
        f_uris = [encode_image_uri(im, fmt="WEBP", quality=80, max_side=640) for im in frames_p2]
        d2_no = embed_items(visual_url, [{"image": u} for u in f_uris], batch_size=32)
        d2_doc = embed_items(visual_url, [{"image": u, "text": DOC_PROMPT} for u in f_uris], batch_size=32)

        gt_p2 = [meta_p2.index((vi, sec)) for vi, sec, _ in ocr_crops]
        c_uris = [
            encode_image_uri(make_crop(frames_p2[idx], bx), fmt="JPEG", quality=90, max_side=640)
            for idx, (_, _, bx) in zip(gt_p2, ocr_crops)
        ]
        q2_no = embed_items(visual_url, [{"image": u} for u in c_uris], batch_size=16)
        q2_doc = embed_items(visual_url, [{"image": u, "text": DOC_PROMPT} for u in c_uris], batch_size=16)
        q2_crop = embed_items(visual_url, [{"image": u, "text": CROP_PROMPT} for u in c_uris], batch_size=16)

        result["pool2_terminal_ocr"] = {
            "pool_frames": len(frames_p2),
            "ALL_NO_PROMPT": _summarize_exact_ranks(d2_no, q2_no, gt_p2),
            "NO_PROMPT_DOC_PLUS_CROP_Q": _summarize_exact_ranks(d2_no, q2_crop, gt_p2),
            "BOTH_DOC_PROMPT": _summarize_exact_ranks(d2_doc, q2_doc, gt_p2),
            "PROD_ASYM": _summarize_exact_ranks(d2_doc, q2_crop, gt_p2),
        }

    return result


def main() -> None:
    parser = argparse.ArgumentParser(description="Ablate visual query prompts, fusion, zero-prompt mode, and Medoid tau.")
    parser.add_argument("--visual-url", default="http://127.0.0.1:8102")
    parser.add_argument("--qdrant-url", default="http://127.0.0.1:6333")
    parser.add_argument("--s3-endpoint", default="http://127.0.0.1:8333")
    parser.add_argument("--s3-bucket", default="upseek")
    parser.add_argument("--s3-ak", default="upseek")
    parser.add_argument("--s3-sk", default="upseeksecret")
    parser.add_argument("--s3-region", default="us-east-1")
    parser.add_argument("--mysql-container", default="upseek-mysql-1")
    parser.add_argument("--external-cover", default="", help="Optional external cover image path")
    parser.add_argument("--external-vid", type=int, default=4)
    parser.add_argument("--external-sec", type=float, default=793.45)
    parser.add_argument("--testdata-dir", default=str(Path(__file__).resolve().parent), help="Directory containing optional redis_p05/p11.mp4")
    parser.add_argument("--skip-part-c", action="store_true", help="Skip Part C full zero-prompt re-encoding ablation")
    parser.add_argument("--save-json", default="", help="Optional JSON report output path")
    args = parser.parse_args()

    videos = fetch_archived_videos(args.mysql_container)
    needed_video_ids = [1, 3, 4, 5]
    tmp_files: list[Path] = []
    video_files: dict[int, Path] = {}
    cover_bytes: dict[int, bytes] = {}

    try:
        for vid in sorted(videos):
            ch = videos[vid]["cover_hash"]
            if ch:
                raw = s3_download(
                    endpoint=args.s3_endpoint,
                    bucket=args.s3_bucket,
                    ak=args.s3_ak,
                    sk=args.s3_sk,
                    region=args.s3_region,
                    key=cas_key(ch),
                )
                if raw:
                    cover_bytes[vid] = raw
            if vid in needed_video_ids and videos[vid]["video_hash"]:
                out = Path(f"/tmp/_vis_ablate_v{vid}.mp4")
                tmp_files.append(out)
                s3_download(
                    endpoint=args.s3_endpoint,
                    bucket=args.s3_bucket,
                    ak=args.s3_ak,
                    sk=args.s3_sk,
                    region=args.s3_region,
                    key=cas_key(videos[vid]["video_hash"]),
                    out_path=out,
                )
                video_files[vid] = out

        ext_path = Path(args.external_cover) if args.external_cover else None
        part_a = run_part_a(
            visual_url=args.visual_url,
            qdrant_url=args.qdrant_url,
            videos=videos,
            video_files=video_files,
            cover_bytes=cover_bytes,
            external_cover=ext_path,
            external_vid=args.external_vid,
            external_sec=args.external_sec,
        )

        print("=== Part A: Latency (ms) ===")
        print(json.dumps(part_a["latency_ms"], indent=2))
        print("\n=== Part A: Group Summary across Live Qdrant (5,648 points) ===")
        print(json.dumps(part_a["summary_table"], indent=2, ensure_ascii=False))
        print("\n=== Part A: External Cover Intra-Video Rank & Top Hit ===")
        for row in part_a["external_cover_rows"]:
            print(" ", row)

        part_b = None
        if ext_path is not None and ext_path.exists() and args.external_vid in video_files:
            ext_im = Image.open(ext_path).convert("RGB")
            part_b = run_part_b(
                visual_url=args.visual_url,
                vr_path=video_files[args.external_vid],
                ext_cover=ext_im,
                target_sec=args.external_sec,
            )
            print("\n=== Part B: Medoid-Ball Tau Sweep on #4 [750s..900s] ===")
            print(
                f"Decoded={part_b['decoded_frames']} frames -> "
                f"Stage-1 surviving anchors={part_b['surviving_anchors']}"
            )
            for row in part_b["sweep"]:
                print(" ", row)

        part_c = None
        if not args.skip_part_c:
            part_c = run_part_c(
                visual_url=args.visual_url,
                video_files=video_files,
                external_cover=ext_path,
                external_vid=args.external_vid,
                external_sec=args.external_sec,
                testdata_dir=Path(args.testdata_dir),
            )
            print("\n=== Part C: Full Re-Encoding Zero-Prompt Ablation ===")
            print(json.dumps(part_c, indent=2, ensure_ascii=False))

        if args.save_json:
            Path(args.save_json).write_text(
                json.dumps({"part_a": part_a, "part_b": part_b, "part_c": part_c}, ensure_ascii=False, indent=2),
                encoding="utf-8",
            )
            print(f"\nSaved JSON -> {args.save_json}")
    finally:
        for p in tmp_files:
            if p.exists():
                p.unlink()


if __name__ == "__main__":
    main()
