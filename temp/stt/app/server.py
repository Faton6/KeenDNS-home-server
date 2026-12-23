"""STT faster-whisper — транскрипция голосовых Telegram-сообщений (ru, CPU).
СОХРАНИ КАК stt/app/server.py"""
import os
import tempfile

from fastapi import FastAPI, UploadFile, File, HTTPException
from faster_whisper import WhisperModel

MODEL_SIZE = os.environ.get("WHISPER_MODEL_SIZE", "small")
MODEL_CACHE = os.environ.get("WHISPER_MODEL_CACHE", "/app/models")

app = FastAPI(title="hermes-stt")
_model = None


def get_model():
    global _model
    if _model is None:
        _model = WhisperModel(MODEL_SIZE, device="cpu", compute_type="int8", download_root=MODEL_CACHE)
    return _model


@app.get("/health")
def health():
    return {"status": "ok", "model_size": MODEL_SIZE}


@app.post("/transcribe")
async def transcribe(file: UploadFile = File(...)):
    if file.size is not None and file.size > 25 * 1024 * 1024:
        raise HTTPException(413, "audio file too large (max 25MB)")
    suffix = os.path.splitext(file.filename or "audio.ogg")[1] or ".ogg"
    with tempfile.NamedTemporaryFile(suffix=suffix, delete=True) as tmp:
        content = await file.read()
        tmp.write(content)
        tmp.flush()
        model = get_model()
        segments, info = model.transcribe(tmp.name, language="ru", beam_size=5)
        text = " ".join(seg.text.strip() for seg in segments)
    return {"text": text.strip(), "language": info.language, "duration": info.duration}
