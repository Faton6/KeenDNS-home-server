FROM python:3.11-slim-bookworm

RUN apt-get update && apt-get install -y --no-install-recommends curl \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -m -u 10000 agent
WORKDIR /app

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

COPY docs ./docs
COPY app ./app

RUN mkdir -p /app/projects && chown -R agent:agent /app
USER agent

EXPOSE 8000
CMD ["python", "-m", "app.main"]

# СОХРАНИ КАК agent/Dockerfile
