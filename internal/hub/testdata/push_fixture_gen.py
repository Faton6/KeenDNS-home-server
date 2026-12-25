#!/usr/bin/env python3
"""Генератор push_fixture.json для теста паритета pushPublicKey.

Ключ EC P-256 в PEM PKCS8 (как DATA/push.pem в hub) и его публичный ключ —
несжатая точка X9.62 (0x04 || X || Y) в base64url без '=' — ровно так его
отдаёт study.push_key() в hub/study.py.

Запуск: python push_fixture_gen.py  (пишет push_fixture.json рядом с собой).
"""
import base64
import json
from pathlib import Path

from cryptography.hazmat.primitives import serialization as ser
from cryptography.hazmat.primitives.asymmetric import ec


def main() -> None:
    key = ec.generate_private_key(ec.SECP256R1())
    pem = key.private_bytes(
        ser.Encoding.PEM, ser.PrivateFormat.PKCS8, ser.NoEncryption()
    ).decode()
    raw = key.public_key().public_bytes(
        ser.Encoding.X962, ser.PublicFormat.UncompressedPoint
    )
    fixture = {
        "pem": pem,
        "public_key": base64.urlsafe_b64encode(raw).decode().rstrip("="),
    }
    out = Path(__file__).with_name("push_fixture.json")
    out.write_text(json.dumps(fixture, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    main()
