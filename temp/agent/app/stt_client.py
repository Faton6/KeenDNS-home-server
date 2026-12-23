"""HTTP-клиент к STT-сервису (faster-whisper).
СОХРАНИ КАК agent/app/stt_client.py"""
import httpx

from app.config import config


async def transcribe(audio_bytes: bytes, filename: str = "audio.ogg") -> str:
    async with httpx.AsyncClient(timeout=60.0) as client:
        files = {"file": (filename, audio_bytes, "audio/ogg")}
        resp = await client.post(f"{config.STT_URL}/transcribe", files=files)
        resp.raise_for_status()
        return resp.json()["text"]


async def ping() -> bool:
    try:
        async with httpx.AsyncClient(timeout=3.0) as client:
            resp = await client.get(f"{config.STT_URL}/health")
            return resp.status_code == 200
    except Exception:
        return False
