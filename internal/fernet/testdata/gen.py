#!/usr/bin/env python3
"""Сгенерировать Fernet-фикстуру для тестов internal/fernet.

Запуск (из корня репо, с cryptography в venv):
    /tmp/ha-venv/bin/python internal/fernet/testdata/gen.py

Пишет testdata/fixture.json рядом со скриптом.
"""
import base64
import json
from pathlib import Path

from cryptography.fernet import Fernet

PLAINTEXT = b'{"version":1,"accounts":[]}'


def main() -> None:
    key = Fernet.generate_key()
    token = Fernet(key).encrypt(PLAINTEXT)
    raw = base64.urlsafe_b64decode(token)
    assert raw[0] == 0x80, f"unexpected version byte: {raw[0]:#x}"
    timestamp = int.from_bytes(raw[1:9], "big")
    fixture = {
        "key": key.decode("ascii"),
        "token": token.decode("ascii"),
        "plaintext": PLAINTEXT.decode("utf-8"),
        "timestamp": timestamp,
    }
    out = Path(__file__).resolve().parent / "fixture.json"
    out.write_text(json.dumps(fixture, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(out)


if __name__ == "__main__":
    main()
