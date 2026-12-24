"""Export only the two active VLESS transports from the local VLESS Manager."""
import json
import os
import sqlite3
import tempfile
import uuid
from contextlib import closing
from pathlib import Path
from urllib.parse import urlsplit

from cryptography.fernet import Fernet

ROOT = Path("/etc/vless-manager")
SETTINGS = Path("/etc/orbit-export")


def collect(root):
    with closing(sqlite3.connect((root / "clients.db").as_uri() + "?mode=ro", uri=True)) as db:
        active = {row[0].lower() for row in db.execute(
            "SELECT uuid FROM clients WHERE status='active' AND uuid IS NOT NULL"
        )}
    with closing(sqlite3.connect((root / "panel/panel.db").as_uri() + "?mode=ro", uri=True)) as db:
        rows = db.execute("""
            SELECT p.node_id, p.id, p.created_at, p.username, p.wifi_vless_url, p.mobile_vless_url
            FROM proxy_users p JOIN nodes n ON p.node_id=n.id
            WHERE n.is_active=1 AND p.has_wifi=1 AND p.has_mobile=1
            ORDER BY p.username
        """).fetchall()
    accounts = []
    for node, uid, created, name, home, mobile in rows:
        if not all(link and urlsplit(link).scheme == "vless" and
                   (urlsplit(link).username or "").lower() in active for link in (home, mobile)):
            continue
        # A re-created account must not inherit the previous owner's Orbit subscription.
        ref = uuid.uuid5(uuid.NAMESPACE_URL, f"orbit://vless/{node}/{uid}/{created}").hex
        accounts.append({"ref": ref, "name": name, "home": home, "lte": mobile})
    return {"version": 1, "accounts": accounts}


def export():
    key = Fernet((SETTINGS / "key").read_bytes().strip())
    target = Path("/srv/dist") / (SETTINGS / "filename").read_text().strip()
    encrypted = key.encrypt(json.dumps(collect(ROOT)).encode())
    with tempfile.NamedTemporaryFile(dir=target.parent, delete=False) as tmp:
        tmp.write(encrypted)
    try:
        os.replace(tmp.name, target)
    finally:
        Path(tmp.name).unlink(missing_ok=True)


if __name__ == "__main__":
    export()
