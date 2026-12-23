FROM python:3.11-slim-bookworm

RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg curl \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -m -u 10002 stt
WORKDIR /app

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

COPY app ./app

RUN mkdir -p /app/models && chown -R stt:stt /app
USER stt

ENV WHISPER_MODEL_SIZE=small
ENV WHISPER_MODEL_CACHE=/app/models

EXPOSE 8090
CMD ["uvicorn", "app.server:app", "--host", "0.0.0.0", "--port", "8090"]

# СОХРАНИ КАК stt/Dockerfile
