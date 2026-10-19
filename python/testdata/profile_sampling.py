"""Profile: where does sampling time go — 9p I/O, sequential decode, or seek?"""
import json
import time

import av

vids = {v["id"]: v["path"] for v in json.load(open("testdata/local_paths.json"))["videos"]}


def io_read(path, mb=50):
    """Pure read throughput of first N MB."""
    t0 = time.time()
    n = 0
    with open(path, "rb") as f:
        while chunk := f.read(1 << 20):
            n += len(chunk)
            if n >= mb << 20:
                break
    return time.time() - t0, n / 1e6


def seq_decode(path, seconds):
    """Sequential decode from start until `seconds` pts."""
    c = av.open(path)
    s = c.streams.video[0]
    t0, n, last = time.time(), 0, 0.0
    for fr in c.decode(s):
        n += 1
        last = float(fr.pts * fr.time_base) if fr.pts is not None else (fr.time or 0)
        if last >= seconds:
            break
    c.close()
    return time.time() - t0, n, last


def seek_decode(path, targets):
    """Seek to each target ts then decode forward until pts >= target."""
    c = av.open(path)
    s = c.streams.video[0]
    t0, got, decoded = time.time(), 0, 0
    for ts in targets:
        c.seek(int(ts / s.time_base), stream=s)
        for fr in c.decode(s):
            decoded += 1
            pts = float(fr.pts * fr.time_base) if fr.pts is not None else (fr.time or 0)
            if pts >= ts - 0.1:
                got += 1
                break
    c.close()
    return time.time() - t0, got, decoded


for vid in ["gaming_variety", "vlog_doc", "anime_pv"]:
    p = vids[vid]
    io_t, mb = io_read(p)
    print(f"{vid:>16} | io_read {mb:.0f}MB in {io_t:.2f}s = {mb/io_t:.0f} MB/s", flush=True)
    sq_t, sq_n, sq_pts = seq_decode(p, 60)
    print(f"{vid:>16} | seq decode first ~{sq_pts:.0f}s: {sq_n} frames in {sq_t:.2f}s", flush=True)
    sk_t, sk_got, sk_dec = seek_decode(p, [10, 200, 400, 600, 800, 1000])
    print(f"{vid:>16} | seek x6 targets: got {sk_got}, decoded {sk_dec} frames in {sk_t:.2f}s", flush=True)
