"""SenseVoiceSmall + FSMN-VAD 对照实验（vs MOSS-Transcribe-Diarize 基线）。

用法: uv run python testdata/test_sensevoice.py [vlog_doc|talk_show|gaming_variety] [--spk]
- 整段音频直接喂 AutoModel（VAD 内部切，无我们 TBD-10 的硬切/接缝合并）
- 输出 sentence_info -> cue 列表 {start_ms,end_ms,spk,text}
- 与缓存 MOSS 基线做字级 CER 对比（jieba 无关，纯字符编辑距离）
"""
import json, os, sys, time, re
import difflib

CACHE = {
    "vlog_doc":       dict(wav="/tmp/_merge_base.wav",         base="/tmp/_merge_base.json"),
    "talk_show":      dict(wav="/tmp/_merge_base_c5e77ed7.wav", base="/tmp/_merge_base_c5e77ed7.json"),
}

def load_base(path):
    d = json.load(open(path))
    cues = d if isinstance(d, list) else d.get("cues", [])
    return cues

def norm_text(t):
    return re.sub(r"[\s，。？！、；：“”‘’（）…—\-,.?!;:\"'()<>|\[\]{}《》]", "", t or "")

def cer(a, b):
    """char error rate via difflib opcodes on normalized strings"""
    if not a and not b: return 0.0
    sm = difflib.SequenceMatcher(None, a, b, autojunk=False)
    ins = dels = subs = 0
    for op, i1, i2, j1, j2 in sm.get_opcodes():
        if op == "replace": subs += max(i2-i1, j2-j1)
        elif op == "delete": dels += i2-i1
        elif op == "insert": ins += j2-j1
    return (ins+dels+subs), len(a), (ins+dels+subs)/max(len(a),1)

def main():
    ds = sys.argv[1] if len(sys.argv) > 1 else "talk_show"
    use_spk = "--spk" in sys.argv
    wav, base_path = CACHE[ds]["wav"], CACHE[ds]["base"]

    from funasr import AutoModel
    # 注意：不开 spk_model 时 FunASR 只返回合并 text 无 sentence_info；cam++ 同时产出全局说话人标签
    kw = dict(model="iic/SenseVoiceSmall", vad_model="fsmn-vad",
              punc_model="ct-punc", spk_model="cam++", device="cuda:0", disable_update=True)
    model = AutoModel(**kw)

    t0 = time.time()
    res = model.generate(input=wav, batch_size_s=300, cache={})
    dt = time.time() - t0

    info = res[0].get("sentence_info") or []
    if not info:  # fallback: single dict result
        info = [dict(start=0, end=int(os.path.getsize(wav)/32), spk=0, text=res[0].get("text",""))]

    cues = [dict(start_ms=int(s["start"]), end_ms=int(s["end"]),
                 spk=f"S{int(s.get('spk',0)):02d}", text=s.get("text","")) for s in info]

    out = f"/tmp/_sv_{ds}{'_spk' if use_spk else ''}.json"
    json.dump(cues, open(out,"w"), ensure_ascii=False, indent=1)

    dur_s = cues[-1]["end_ms"]/1000 if cues else 0
    print(f"\n== SenseVoice {ds}: {len(cues)} cues, span 0..{dur_s:.1f}s, infer {dt:.1f}s ({dur_s/dt:.1f}x rt) -> {out}")
    for c in cues[:15]:
        print(f"  {c['start_ms']/1000:7.1f}-{c['end_ms']/1000:7.1f} [{c['spk']}] {c['text'][:60]}")

    base = load_base(base_path)
    a = norm_text("".join(c["text"] for c in base))
    b = norm_text("".join(c["text"] for c in cues))
    errs, n, r = cer(a, b)
    print(f"\n== vs MOSS baseline ({len(base)} cues): base_chars={len(a)} sv_chars={len(b)} "
          f"edit_errs={errs} CER~{r*100:.1f}%")
    print(f"  base tail: ...{''.join(c['text'] for c in base)[-40:]}")
    print(f"  sv   tail: ...{''.join(c['text'] for c in cues)[-40:]}")

if __name__ == "__main__":
    main()
