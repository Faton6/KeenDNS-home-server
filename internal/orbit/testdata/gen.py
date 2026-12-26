#!/usr/bin/env python3
"""Сгенерировать Fernet-фикстуру каталога VLESS Manager для тестов internal/orbit.

Запуск (из корня репо, с cryptography в venv):
    /tmp/ha-venv/bin/python internal/orbit/testdata/gen.py

Пишет testdata/fixture.json рядом со скриптом: key, token, issued.
Документ: {"version":1,"accounts":[{"ref":"<32hex>","name":"Test",
"home":"vless://…tls…","lte":"vless://…reality…"}]}.
"""
import json
import time
from pathlib import Path

from cryptography.fernet import Fernet

ACCOUNT = {
    "ref": "0123456789abcdef0123456789abcdef",
    "name": "Test",
    "home": "vless://11111111-1111-4111-8111-111111111111@home.example.org:443?security=tls&type=tcp",
    "lte": (
        "vless://22222222-2222-4222-8222-222222222222@lte.example.org:443"
        "?security=reality&flow=xtls-rprx-vision"
        "&pbk=9SL1IaCPY1kj5ZZ79Dbwz5ZBt2FFtiWDkIGh0UmWKyI&sid=1234"
    ),
}
PLAINTEXT = json.dumps({"version": 1, "accounts": [ACCOUNT]}, separators=(",", ":")).encode("utf-8")


def main() -> None:
    key = Fernet.generate_key()
    issued = int(time.time())
    token = Fernet(key).encrypt_at_time(PLAINTEXT, issued)
    assert Fernet(key).extract_timestamp(token) == issued
    assert json.loads(Fernet(key).decrypt(token, ttl=1800)) == {"version": 1, "accounts": [ACCOUNT]}
    fixture = {
        "key": key.decode("ascii"),
        "token": token.decode("ascii"),
        "issued": issued,
    }
    out = Path(__file__).resolve().parent / "fixture.json"
    out.write_text(json.dumps(fixture, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(out)


if __name__ == "__main__":
    main()
