"""
ДОПУЩЕНИЕ MVP: детерминированный hashing-эмбеддинг вместо sentence-transformer.
Signed hashing trick, 256 бакетов.
СОХРАНИ КАК agent/app/memory/embedding.py"""
import hashlib
import re
import math

DIM = 256
_TOKEN_RE = re.compile(r"[a-zа-яё0-9]+", re.IGNORECASE)


def embed(text: str):
    vec = [0.0] * DIM
    tokens = _TOKEN_RE.findall(text.lower())
    if not tokens:
        return vec
    for tok in tokens:
        h = hashlib.sha256(tok.encode("utf-8")).digest()
        bucket = int.from_bytes(h[:4], "big") % DIM
        sign = 1.0 if h[4] % 2 == 0 else -1.0
        vec[bucket] += sign
    norm = math.sqrt(sum(v * v for v in vec)) or 1.0
    return [v / norm for v in vec]


def to_pgvector_literal(vec) -> str:
    return "[" + ",".join(f"{v:.6f}" for v in vec) + "]"
