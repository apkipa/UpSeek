import base64
import unittest

import httpx
import numpy as np

from upseek_inference import api_visual


class _DummyVisualEngine:
    model_id = "tencent/WeMM-Embedding-2B"
    MAX_SEQ = 32768
    load_stats: dict = {}

    def embed(self, items, dim=2048, batch_size=16, cancel=None):
        vecs = [np.linspace(-0.5, 0.5, dim, dtype=np.float32) + i for i in range(len(items))]
        return vecs, {"prompt_tokens": 12 * len(items)}


class TestVisualEmbeddingsEncodingFormat(unittest.IsolatedAsyncioTestCase):
    async def _post(self, payload: dict) -> tuple[int, dict]:
        api_visual.app.state.engine = _DummyVisualEngine()
        api_visual.app.state.http = httpx.AsyncClient()
        try:
            transport = httpx.ASGITransport(app=api_visual.app)
            async with httpx.AsyncClient(transport=transport, base_url="http://test") as client:
                resp = await client.post("/v1/embeddings", json=payload)
                return resp.status_code, resp.json()
        finally:
            await api_visual.app.state.http.aclose()

    async def test_base64_little_endian_float32_matches_float_output(self):
        dim = 2048
        st_f, out_f = await self._post({"input": ["frame a", "frame b"], "dimensions": dim, "encoding_format": "float"})
        self.assertEqual(st_f, 200)
        st_b, out_b = await self._post({"input": ["frame a", "frame b"], "dimensions": dim, "encoding_format": "base64"})
        self.assertEqual(st_b, 200)

        self.assertEqual(len(out_b["data"]), 2)
        for idx in range(2):
            b64 = out_b["data"][idx]["embedding"]
            self.assertIsInstance(b64, str)
            raw = base64.b64decode(b64)
            self.assertEqual(len(raw), dim * 4)
            decoded = np.frombuffer(raw, dtype="<f4")
            expected = np.asarray(out_f["data"][idx]["embedding"], dtype=np.float32)
            np.testing.assert_allclose(decoded, expected, rtol=0, atol=0)


if __name__ == "__main__":
    unittest.main()
