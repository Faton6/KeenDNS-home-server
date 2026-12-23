"""Run from prepare.sh inside its private staging directory."""

import os
import sqlite3
import sys
from contextlib import closing
from pathlib import Path


def snapshot(source: Path, target: Path):
    if source.is_symlink() or not source.is_file():
        raise ValueError("missing or unsafe ideas database")
    with closing(sqlite3.connect(source.as_uri() + "?mode=ro", uri=True)) as src:
        src.execute("PRAGMA trusted_schema=OFF")
        with closing(sqlite3.connect(target)) as dst:
            target.chmod(0o600)
            src.backup(dst)
            dst.execute("PRAGMA trusted_schema=OFF")
            if dst.execute("PRAGMA integrity_check").fetchone() != ("ok",):
                raise ValueError("ideas integrity failure")
            dst.execute("SELECT id, kind, archived FROM ideas LIMIT 1").fetchone()


if __name__ == "__main__":
    os.umask(0o077)
    snapshot(Path("/var/lib/homeapp/ideas/ideas.sqlite"), Path(sys.argv[1]) / "ideas.sqlite")
