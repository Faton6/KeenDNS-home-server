"""VLESS Manager catalogue. Only encrypted snapshots persist in the Orbit DB."""
import json
import os
import re
import secrets
import threading
import time
from pathlib import Path
from urllib.parse import urlsplit

import httpx
from fastapi import HTTPException

from routes import vless

URL = os.getenv("ORBIT_CATALOG_URL", "")
KEY_FILE = Path(os.getenv("ORBIT_CATALOG_KEY", "/etc/orbit/catalog.key"))
MAX_AGE = 1800
POLL_SECONDS = 300
LOCK = threading.Lock()
SCHEMA = """
CREATE TABLE IF NOT EXISTS trusted_snapshot(
    id INTEGER PRIMARY KEY CHECK(id=1), payload BLOB, issued INTEGER, checked INTEGER, failed INTEGER
);
CREATE TABLE IF NOT EXISTS trusted_links(
    uid INTEGER PRIMARY KEY REFERENCES users ON DELETE CASCADE, ref TEXT UNIQUE NOT NULL
);
"""


def fetch():
    parsed = urlsplit(URL)
    if parsed.scheme != "https" or not parsed.hostname or parsed.username:
        raise ValueError("Invalid catalogue URL")
    with httpx.stream("GET", URL, params={"request": secrets.token_hex(8)},
                      headers={"Cache-Control": "no-cache", "Accept-Encoding": "identity"},
                      timeout=10, trust_env=False) as response:
        response.raise_for_status()
        data = bytearray()
        for part in response.iter_bytes():
            data.extend(part)
            if len(data) > 2_000_000:
                raise ValueError("Oversized catalogue")
    return bytes(data)


def decode(payload):
    from cryptography.fernet import Fernet
    cipher = Fernet(KEY_FILE.read_bytes().strip())
    document = json.loads(cipher.decrypt(payload, ttl=MAX_AGE))
    if document["version"] != 1 or not isinstance(document["accounts"], list):
        raise ValueError("Unsupported catalogue")
    accounts = {}
    for entry in document["accounts"]:
        ref = entry["ref"]
        name = entry["name"].strip()
        if not re.fullmatch("[a-f0-9]{32}", ref) or ref in accounts or not 1 <= len(name) <= 60:
            raise ValueError("Invalid account")
        home = vless(entry["home"])
        lte = vless(entry["lte"])
        if home["streamSettings"]["security"] != "tls" or lte["streamSettings"]["security"] != "reality":
            raise ValueError("Unexpected transport")
        accounts[ref] = {"name": name, "home": home, "lte": lte}
    return cipher.extract_timestamp(payload), accounts


def refresh(db):
    if not URL or not LOCK.acquire(blocking=False):
        return False
    try:
        try:
            payload = fetch()
            issued, _ = decode(payload)
        except Exception:
            # Do not log upstream URLs, response bodies, or URI parser exceptions.
            payload = None
        with db() as c:
            previous = c.execute("SELECT issued FROM trusted_snapshot WHERE id=1").fetchone()
            now = int(time.time())
            if payload is None or (previous and previous[0] and issued < previous[0]):
                c.execute("""INSERT INTO trusted_snapshot(id,checked,failed) VALUES(1,?,1)
                             ON CONFLICT(id) DO UPDATE SET checked=excluded.checked,failed=1""", (now,))
                return False
            c.execute("INSERT OR REPLACE INTO trusted_snapshot VALUES(1,?,?,?,0)", (payload,issued,now))
            return True
    finally:
        LOCK.release()


def read(c):
    row = c.execute("SELECT * FROM trusted_snapshot WHERE id=1").fetchone()
    info = {"configured": bool(URL), "issued": row["issued"] if row else None,
            "checked": row["checked"] if row else None, "failed": bool(row and row["failed"]),
            "available": False}
    if not URL or not row or not row["payload"]:
        return info, {}
    try:
        _, accounts = decode(row["payload"])
    except Exception:
        info["failed"] = True
        return info, {}
    info["available"] = True
    return info, accounts


def require_account(c, ref):
    info, accounts = read(c)
    if not info["available"]:
        raise HTTPException(503, "Каталог VPN недоступен. Обновите его и повторите попытку.")
    if ref not in accounts:
        raise HTTPException(404, "Профиль отключён или отсутствует в VLESS Manager")
    return accounts[ref]


def link_user(c, uid, name, ref, data):
    if ref and data:
        raise HTTPException(400, "Выберите один источник подключения")
    if not data:
        if not ref:
            # Backward compatibility with the name-only Homarr widget.
            _, accounts = read(c)
            matches = [k for k, a in accounts.items() if a["name"].casefold() == name.casefold()]
            if len(matches) != 1:
                raise HTTPException(400, "Выберите пользователя из каталога VPN")
            ref = matches[0]
        account = require_account(c, ref)
        if c.execute("SELECT 1 FROM trusted_links WHERE ref=? AND uid<>?", (ref,uid)).fetchone():
            raise HTTPException(409, "Для этого профиля уже выпущена подписка")
        name = name or account["name"]
        endpoint = "{}"
    else:
        if not name:
            raise HTTPException(400, "Укажите имя пользователя")
        endpoint = json.dumps(vless(data))
    if uid:
        c.execute("UPDATE users SET name=?,endpoint=? WHERE id=?", (name,endpoint,uid))
        c.execute("DELETE FROM trusted_links WHERE uid=?", (uid,))
    else:
        uid = c.execute("INSERT INTO users(name,token,endpoint) VALUES(?,?,?)",
                        (name, secrets.token_urlsafe(32),endpoint)).lastrowid
    if ref:
        c.execute("INSERT INTO trusted_links(uid,ref) VALUES(?,?)", (uid,ref))


def address(node):
    return node["settings"]["vnext"][0]["address"]
