"""Клиент к LM Studio (OpenAI-compatible). Единственный egress к Windows-хосту.
СОХРАНИ КАК agent/app/llm_client.py"""
import json
import httpx

from app.config import config


class LLMClient:
    def __init__(self):
        self.base_url = config.LLM_BASE_URL.rstrip("/")
        self.api_key = config.LLM_API_KEY
        self.model = config.LLM_MODEL

    async def chat(self, messages, temperature=0.2, response_format_json=False, timeout=60.0):
        payload = {"model": self.model, "messages": messages, "temperature": temperature}
        if response_format_json:
            payload["response_format"] = {"type": "json_object"}
        headers = {"Content-Type": "application/json"}
        if self.api_key:
            headers["Authorization"] = f"Bearer {self.api_key}"
        async with httpx.AsyncClient(timeout=timeout) as client:
            resp = await client.post(f"{self.base_url}/chat/completions", json=payload, headers=headers)
            resp.raise_for_status()
            data = resp.json()
            return data["choices"][0]["message"]["content"]

    async def chat_json(self, messages, timeout=60.0):
        raw = await self.chat(messages, response_format_json=True, timeout=timeout)
        try:
            return json.loads(raw)
        except json.JSONDecodeError:
            start, end = raw.find("{"), raw.rfind("}")
            if start != -1 and end != -1:
                return json.loads(raw[start:end + 1])
            raise

    async def ping(self, timeout=3.0) -> bool:
        try:
            async with httpx.AsyncClient(timeout=timeout) as client:
                resp = await client.get(f"{self.base_url}/models")
                return resp.status_code == 200
        except Exception:
            return False


llm_client = LLMClient()
