"""UpSeek stateless inference service.

Two independent FastAPI apps sharing one GPU box:
  - api_visual: POST /v1/embeddings            (WeMM-Embedding-2B multimodal vectors)
  - api_asr:    POST /v1/asr/transcriptions  (MOSS-Transcribe-Diarize ASR+diarization)

Per DESIGN_AND_RESEARCH.md the Python side is a 100% stateless inference
server: frame extraction / medoid clustering / Qdrant / Bleve / MQ are all
Go-side concerns and intentionally NOT exposed here.
"""

__version__ = "0.1.0"
