import time
import unittest

import numpy as np
from upseek_inference.asr_engine import detect_token_loop, parse_transcript
from upseek_inference.common import trim_trailing_silence


class TestTrimTrailingSilence(unittest.TestCase):
    def test_empty_and_full_silence_short_circuit(self):
        self.assertEqual(trim_trailing_silence(np.zeros(0, dtype=np.float32)).size, 0)
        self.assertEqual(trim_trailing_silence(np.zeros(16000 * 5, dtype=np.float32)).size, 0)
        rng = np.random.default_rng(42)
        sub_floor = (rng.normal(size=16000 * 3) * 2e-4).astype(np.float32)
        self.assertEqual(trim_trailing_silence(sub_floor).size, 0)

    def test_preserves_quiet_speech_and_trims_silent_tail(self):
        # -49.7 dBFS speech (~0.00327 RMS) followed by 2s of digital silence
        t = np.arange(16000 * 2, dtype=np.float32) / 16000.0
        quiet_voice = (np.sin(2 * np.pi * 220.0 * t) * (0.0033 * np.sqrt(2))).astype(np.float32)
        tail = np.zeros(16000 * 2, dtype=np.float32)
        wav = np.concatenate([quiet_voice, tail])

        out = trim_trailing_silence(wav)
        # 2.0s voice + 0.1s margin = 2.1s (33,600 samples), t=0 untouched
        self.assertEqual(out.size, int(2.1 * 16000))
        np.testing.assert_array_equal(out[: quiet_voice.size], quiet_voice)

    def test_trims_low_level_fade_out_without_shifting_leading_silence(self):
        # 2.0s leading silence + 3.0s normal audio (RMS ~0.30) + 2.5s -55 dBFS residual tail
        lead = np.zeros(16000 * 2, dtype=np.float32)
        t = np.arange(16000 * 3, dtype=np.float32) / 16000.0
        body = (np.sin(2 * np.pi * 440.0 * t) * (0.30 * np.sqrt(2))).astype(np.float32)
        rng = np.random.default_rng(7)
        fade_tail = (rng.normal(size=int(2.5 * 16000)) * 0.0017).astype(np.float32)
        wav = np.concatenate([lead, body, fade_tail])

        out = trim_trailing_silence(wav)
        # Must keep the 2.0s lead + 3.0s body + 0.1s margin = 5.1s
        self.assertEqual(out.size, int(5.1 * 16000))
        np.testing.assert_array_equal(out[: lead.size + body.size], wav[: lead.size + body.size])

    def test_sparse_speech_not_diluted_by_long_room_tone(self):
        # 2s loud speech (RMS ~0.25) + 60s room tone (RMS ~0.0016, above 1e-3 floor)
        t = np.arange(16000 * 2, dtype=np.float32) / 16000.0
        speech = (np.sin(2 * np.pi * 300.0 * t) * (0.25 * np.sqrt(2))).astype(np.float32)
        rng = np.random.default_rng(9)
        room = (rng.normal(size=16000 * 60) * 0.0016).astype(np.float32)
        wav = np.concatenate([speech, room])

        out = trim_trailing_silence(wav)
        self.assertEqual(out.size, int(2.1 * 16000))


class TestParseTranscript(unittest.TestCase):
    def test_standard_labelled_segments(self):
        raw = "[0.45][S01]你有什么问题啊[1.32][1.35][S02]医生 我总有些奇怪的想法[3.89]"
        self.assertEqual(
            parse_transcript(raw),
            [
                {"start_ms": 450, "end_ms": 1320, "spk": "S01", "text": "你有什么问题啊"},
                {"start_ms": 1350, "end_ms": 3890, "spk": "S02", "text": "医生 我总有些奇怪的想法"},
            ],
        )

    def test_missing_speaker_falls_back_to_default_speaker(self):
        raw = "[0.0]單一說話者片段[2.0][2.0]下一段[3.0]"
        self.assertEqual(
            parse_transcript(raw),
            [
                {"start_ms": 0, "end_ms": 2000, "spk": "S01", "text": "單一說話者片段"},
                {"start_ms": 2000, "end_ms": 3000, "spk": "S01", "text": "下一段"},
            ],
        )
        self.assertEqual(parse_transcript(raw, default_speaker=None), [])

    def test_numeric_and_literal_brackets_inside_text_preserved(self):
        raw = "[0.0][S01]第[2024]年，编号[001]继续[4.0][5.0][笑声]你好 [[6.5]"
        self.assertEqual(
            parse_transcript(raw),
            [
                {"start_ms": 0, "end_ms": 4000, "spk": "S01", "text": "第[2024]年，编号[001]继续"},
                {"start_ms": 5000, "end_ms": 6500, "spk": "S01", "text": "[笑声]你好 ["},
            ],
        )

    def test_timestamp_smaller_than_start_preserved_in_text(self):
        raw = "[10.0][S01]引用条目[1.0][12.0][12.5][S01]下一句[14.0]"
        self.assertEqual(
            parse_transcript(raw),
            [
                {"start_ms": 10000, "end_ms": 12000, "spk": "S01", "text": "引用条目[1.0]"},
                {"start_ms": 12500, "end_ms": 14000, "spk": "S01", "text": "下一句"},
            ],
        )

    def test_degenerate_empty_marker_stream_never_emits_fake_text_and_runs_linear(self):
        # Issue #63 / HF #27 pattern, both truncated mid-speaker and ending on a `[ts]`
        loop_on_ts = "".join(f"[{i * 0.06:.2f}][S0{(i % 2) + 1}]" for i in range(2000)) + "[120.00]"
        t0 = time.perf_counter()
        segs = parse_transcript(loop_on_ts)
        elapsed_ms = (time.perf_counter() - t0) * 1000
        self.assertEqual(segs, [])
        self.assertLess(elapsed_ms, 100.0)

    def test_untimestamped_hallucinations_rejected(self):
        self.assertEqual(
            parse_transcript("I'm sorry, I can't assist with that request."),
            [],
        )
        self.assertEqual(parse_transcript("泠鸢yousa"), [])

    def test_mid_stream_and_empty_prefix_resync(self):
        mid_slice = (
            "25.39][S01]山峦像茶杯上的云烟[29.41]"
            "[29.78][S01]颜色越来越浅[32.71]"
            "[33.28][S01]你越走越远[35.21]"
        )
        self.assertEqual(
            parse_transcript(mid_slice),
            [
                {"start_ms": 29780, "end_ms": 32710, "spk": "S01", "text": "颜色越来越浅"},
                {"start_ms": 33280, "end_ms": 35210, "spk": "S01", "text": "你越走越远"},
            ],
        )
        noisy_prefix = "[0.00][S01][0.06][S02]正文一[2.00][2.50][3.00][S01]正文二[4.50]"
        self.assertEqual(
            parse_transcript(noisy_prefix),
            [
                {"start_ms": 60, "end_ms": 2000, "spk": "S02", "text": "正文一"},
                {"start_ms": 3000, "end_ms": 4500, "spk": "S01", "text": "正文二"},
            ],
        )


class TestDetectTokenLoop(unittest.TestCase):
    def test_healthy_sequence_returns_none(self):
        ids = list(range(1, 257))
        self.assertIsNone(detect_token_loop(ids, lambda x: " ".join(map(str, x))))

    def test_periodic_phrase_loop_keeps_single_copy(self):
        prefix = list(range(100, 156))  # 56 normal tokens
        phrase = list(range(10, 30))    # 20-token phrase
        tail = prefix + phrase * 10     # 256 tokens total
        trim_n = detect_token_loop(tail, lambda _: "")
        self.assertEqual(trim_n, 180)
        kept = tail[:-trim_n]
        self.assertEqual(kept, prefix + phrase)

    def test_incrementing_empty_timestamp_loop_detected(self):
        # Distinct token IDs (non-periodic) that decode to empty `[ts][Sxx]` markers
        vocab = {
            1000 + idx: (f"[{idx * 0.06:.2f}]" if idx % 2 == 0 else f"[S0{(idx % 3) + 1}]")
            for idx in range(256)
        }
        tail = [1000 + idx for idx in range(256)]
        trim_n = detect_token_loop(tail, lambda ids: "".join(vocab[i] for i in ids))
        self.assertEqual(trim_n, 256)

    def test_speech_followed_by_empty_marker_loop_preserves_speech_and_fused_bracket(self):
        # Simulate Qwen's fused `][` token (id 1457) at the boundary `[9.80][10.00]`
        pieces = ["[0.50]", "[S01]", "大家好", "[9.80", "][", "10.00]", "[S01]"]
        for i in range(1, 150):
            pieces.append(f"[{10.0 + i * 0.06:.2f}]" if i % 2 == 1 else f"[S0{(i % 2) + 1}]")
        vocab = {2000 + idx: tok for idx, tok in enumerate(pieces)}
        tail = [2000 + idx for idx in range(len(pieces))]
        decode = lambda ids: "".join(vocab[i] for i in ids)

        trim_n = detect_token_loop(tail, decode)
        self.assertIsNotNone(trim_n)
        kept_text = decode(tail[:-trim_n])
        self.assertEqual(
            parse_transcript(kept_text),
            [{"start_ms": 500, "end_ms": 9800, "spk": "S01", "text": "大家好"}],
        )

    def test_mid_segment_window_of_real_lyrics_not_flagged(self):
        segs = ["25.39][S01]山峦像茶杯上的云烟[29.41]"]
        for i in range(1, 12):
            t0 = 26.0 + i * 3.5
            segs.append(f"[{t0:.2f}][S01]第{i}句歌词内容[{t0 + 2.8:.2f}]")
        lyric_window = "".join(segs)
        self.assertGreaterEqual(lyric_window.count("["), 24)
        ids = list(range(3000, 3256))
        self.assertIsNone(detect_token_loop(ids, lambda _: lyric_window))

    def test_digit_recitation_not_falsely_flagged(self):
        text = "[0.00][S01]" + "".join(str((i * 7 + 3) % 10) for i in range(240)) + "[18.00]"
        ids = list(range(500, 756))
        self.assertIsNone(detect_token_loop(ids, lambda _: text))


if __name__ == "__main__":
    unittest.main()
