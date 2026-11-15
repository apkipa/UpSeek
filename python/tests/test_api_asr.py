import asyncio
import io
import unittest
import wave

from upseek_inference import api_asr


class _DummyEngine:
    model_id = "dummy"
    MAX_SEQ = 1024
    load_stats: dict = {}


def _empty_wav_bytes() -> bytes:
    buf = io.BytesIO()
    with wave.open(buf, "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(16000)
        w.writeframes(b"")
    return buf.getvalue()


class TestAsrMultipartStreaming(unittest.IsolatedAsyncioTestCase):
    async def test_streaming_multipart_not_corrupted_by_disconnect_watcher(self):
        boundary = "abcd1234" * 7 + "efgh"
        wav_bytes = _empty_wav_bytes()
        chunks = [
            (
                f"--{boundary}\r\n"
                'Content-Disposition: form-data; name="hotwords"\r\n\r\n'
                '["兰音Reine"]\r\n'
                f"--{boundary}\r\n"
                'Content-Disposition: form-data; name="file"; filename="audio.m4s"\r\n'
                "Content-Type: application/octet-stream\r\n\r\n"
            ).encode(),
            wav_bytes[:20],
            wav_bytes[20:] + f"\r\n--{boundary}--\r\n".encode(),
        ]

        idx = 0

        async def slow_receive():
            nonlocal idx
            if idx == 0:
                idx += 1
                return {"type": "http.request", "body": chunks[0], "more_body": True}
            await asyncio.sleep(0.12)
            if idx < len(chunks):
                chunk = chunks[idx]
                idx += 1
                return {"type": "http.request", "body": chunk, "more_body": idx < len(chunks)}
            await asyncio.sleep(10)
            return {"type": "http.disconnect"}

        sent = []

        async def send(msg):
            sent.append(msg)

        api_asr.app.state.engine = _DummyEngine()
        scope = {
            "type": "http",
            "asgi": {"version": "3.0"},
            "http_version": "1.1",
            "method": "POST",
            "scheme": "http",
            "path": "/v1/asr/transcriptions",
            "raw_path": b"/v1/asr/transcriptions",
            "query_string": b"",
            "headers": [(b"content-type", f"multipart/form-data; boundary={boundary}".encode())],
            "client": ("127.0.0.1", 12345),
            "server": ("127.0.0.1", 8101),
        }
        await api_asr.app(scope, slow_receive, send)
        status = next(m["status"] for m in sent if m["type"] == "http.response.start")
        body = b"".join(m.get("body", b"") for m in sent if m["type"] == "http.response.body")
        self.assertEqual(status, 200, body.decode("utf-8", errors="replace"))

    async def test_client_disconnect_mid_multipart_returns_499(self):
        boundary = "abcd1234" * 7 + "efgh"
        first_chunk = (
            f"--{boundary}\r\n"
            'Content-Disposition: form-data; name="file"; filename="audio.m4s"\r\n\r\n'
            "PARTIAL"
        ).encode()

        step = 0

        async def disconnecting_receive():
            nonlocal step
            step += 1
            if step == 1:
                return {"type": "http.request", "body": first_chunk, "more_body": True}
            return {"type": "http.disconnect"}

        sent = []

        async def send(msg):
            sent.append(msg)

        api_asr.app.state.engine = _DummyEngine()
        scope = {
            "type": "http",
            "asgi": {"version": "3.0"},
            "http_version": "1.1",
            "method": "POST",
            "scheme": "http",
            "path": "/v1/asr/transcriptions",
            "raw_path": b"/v1/asr/transcriptions",
            "query_string": b"",
            "headers": [(b"content-type", f"multipart/form-data; boundary={boundary}".encode())],
            "client": ("127.0.0.1", 12345),
            "server": ("127.0.0.1", 8101),
        }
        await api_asr.app(scope, disconnecting_receive, send)
        status = next(m["status"] for m in sent if m["type"] == "http.response.start")
        self.assertEqual(status, 499)


if __name__ == "__main__":
    unittest.main()
