import importlib.util
import sqlite3
from contextlib import closing
from pathlib import Path

import pytest

module = Path(__file__).resolve().parents[1] / "deploy/homeapp/ideas_snapshot.py"
spec = importlib.util.spec_from_file_location("ideas_snapshot", module)
backup = importlib.util.module_from_spec(spec)
spec.loader.exec_module(backup)


def test_restored_idea_is_a_consistent_point_in_time(tmp_path):
    original = tmp_path / "live.sqlite"
    saved = tmp_path / "saved.sqlite"
    with closing(sqlite3.connect(original)) as db:
        db.execute("PRAGMA journal_mode=WAL")
        db.execute("CREATE TABLE ideas(id INTEGER,kind TEXT,note TEXT,archived INTEGER)")
        db.execute("INSERT INTO ideas VALUES(1,'project','Демонстрация',0)")
        db.commit()
        db.execute("UPDATE ideas SET archived=1")
        backup.snapshot(original, saved)
        db.commit()
    with closing(sqlite3.connect(saved)) as source, closing(sqlite3.connect(":memory:")) as restored:
        source.backup(restored)
        assert restored.execute("PRAGMA integrity_check").fetchone() == ("ok",)
        assert restored.execute("SELECT * FROM ideas").fetchall() == [(1, "project", "Демонстрация", 0)]
    assert saved.stat().st_mode & 0o077 == 0


def test_reject_link_in_writable_volume(tmp_path):
    data = tmp_path / "db"
    data.touch()
    link = tmp_path / "link"
    link.symlink_to(data)
    with pytest.raises(ValueError):
        backup.snapshot(link, tmp_path / "output")
