FROM python:3.12-slim-bookworm
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg ca-certificates tzdata && rm -rf /var/lib/apt/lists/* \
 && pip install --no-cache-dir 'requests>=2.32.5,<3' 'waitress>=3.0.2,<4' 'pywebpush>=2.0.3,<3' \
 && useradd --uid 10001 --create-home studio && mkdir /data && chown studio:studio /data
WORKDIR /app
COPY test_connections.py connections.py coursekit.py study.py test_study.py sources.py jobs.py server.py publish.py first.json brief.md test_hub.py ./
COPY web ./web
ENV DATA=/data PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
USER studio
EXPOSE 8787
CMD ["python","server.py"]
