FROM python:3.13-slim-bookworm

RUN apt-get update && apt-get install -y --no-install-recommends nmap curl \
    && rm -rf /var/lib/apt/lists/*

RUN useradd -m -u 10001 toolrunner
WORKDIR /app

COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt

COPY app ./app

RUN mkdir -p /ctf-workspace && chown -R toolrunner:toolrunner /ctf-workspace /app
USER toolrunner

EXPOSE 8080
CMD ["uvicorn", "app.server:app", "--host", "0.0.0.0", "--port", "8080"]

# СОХРАНИ ЭТОТ ФАЙЛ КАК tool-runner/Dockerfile (без расширения .txt)
