"""Тесты менеджера: доступ по владельцу и разбор compose-проектов."""

import asyncio
import importlib.util
import os
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def load_manager(tmp_path, monkeypatch):
    env = {
        "TELEGRAM_TOKEN": "123:test",
        "TELEGRAM_CHAT_ID": "111",
    }
    for key, value in env.items():
        monkeypatch.setenv(key, value)
    monkeypatch.setenv("MANAGER_PROJECTS", "")
    spec = importlib.util.spec_from_file_location("manager_under_test", os.path.join(ROOT, "manager.py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    module.BASE_DIR = str(tmp_path)
    return module


class Reply:
    def __init__(self):
        self.texts = []

    async def reply_text(self, text):
        self.texts.append(text)


class Msg:
    def __init__(self):
        self.replies = Reply()

    async def reply_text(self, text):
        await self.replies.reply_text(text)


class Chat:
    def __init__(self, chat_id):
        self.id = chat_id


class Update:
    def __init__(self, chat_id):
        self.effective_chat = Chat(chat_id)
        self.message = Msg()


class Context:
    def __init__(self, args=None):
        self.args = args or []


def test_owner_only_and_status(tmp_path, monkeypatch):
    manager = load_manager(tmp_path, monkeypatch)
    monkeypatch.setattr(manager, "status_all", lambda: {"immich-server": "Running"})

    owner_update = Update(111)
    asyncio.run(manager.status_command(owner_update, Context()))
    assert owner_update.message.replies.texts == ["immich-server: Running"]

    foreign = Update(222)
    asyncio.run(manager.status_command(foreign, Context()))
    assert foreign.message.replies.texts == []

    asyncio.run(manager.start_command(foreign, Context()))
    assert foreign.message.replies.texts == []


def test_manager_projects_parsing(tmp_path, monkeypatch):
    a = tmp_path / "a.yml"
    b = tmp_path / "b.yml"
    c = tmp_path / "c.yml"
    for path in (a, b, c):
        path.write_text("services: {}\n")
    manager = load_manager(tmp_path, monkeypatch)
    monkeypatch.setenv("MANAGER_PROJECTS", f"{a}:{b};{c};{tmp_path / 'missing.yml'}")
    groups = manager.manager_projects()
    assert groups == [[str(a), str(b)], [str(c)]]
    cmd = manager.compose_cmd([str(a), str(b)], ["ps"])
    assert cmd == ["docker", "compose", "-f", str(a), "-f", str(b), "ps"]


def test_update_has_no_remove_orphans(tmp_path, monkeypatch):
    manager = load_manager(tmp_path, monkeypatch)
    calls = []
    monkeypatch.setattr(manager, "docker_available", lambda: True)
    monkeypatch.setattr(manager, "manager_projects", lambda: [["/x/a.yml"], ["/y/b.yml"]])
    monkeypatch.setattr(manager, "send_telegram", lambda message: None)

    def fake_run(args, files=None, **kwargs):
        calls.append(list(args))
        return None

    monkeypatch.setattr(manager, "run_compose", fake_run)
    manager.safe_container_update()
    assert calls == [["pull"], ["up", "-d"], ["pull"], ["up", "-d"]]
    assert all("--remove-orphans" not in call for call in calls)
