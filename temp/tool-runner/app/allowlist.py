"""Allowlist CTF-тулинга. MVP: только nmap. Никогда shell=True.
СОХРАНИ КАК tool-runner/app/allowlist.py"""
import re
import shutil

TARGET_RE = re.compile(
    r"^(?:(?:\d{1,3}\.){3}\d{1,3}(?:/\d{1,2})?|[a-zA-Z0-9][a-zA-Z0-9\.\-]{0,253}[a-zA-Z0-9])$"
)
ALLOWED_NMAP_FLAGS = {"-sV", "-Pn", "-T3", "-T2", "--top-ports"}
ALLOWED_TOOLS = {"nmap"}


def resolve_binary(name: str) -> str:
    if name not in ALLOWED_TOOLS:
        raise PermissionError(f"tool '{name}' not in allowlist")
    path = shutil.which(name)
    if not path:
        raise RuntimeError(f"binary '{name}' not found in container PATH")
    return path


def validate_target(target: str) -> str:
    target = target.strip()
    if not TARGET_RE.match(target):
        raise ValueError(f"invalid target format: {target!r}")
    return target


def validate_nmap_args(extra_args):
    validated = []
    i = 0
    while i < len(extra_args):
        arg = extra_args[i]
        if arg == "--top-ports":
            if i + 1 >= len(extra_args) or not extra_args[i + 1].isdigit():
                raise ValueError("--top-ports requires a numeric value")
            n = int(extra_args[i + 1])
            if n < 1 or n > 1000:
                raise ValueError("--top-ports must be between 1 and 1000")
            validated.extend([arg, extra_args[i + 1]])
            i += 2
            continue
        if arg not in ALLOWED_NMAP_FLAGS:
            raise ValueError(f"nmap flag not allowlisted: {arg!r}")
        validated.append(arg)
        i += 1
    return validated


def load_targets_allowlist(path: str):
    try:
        with open(path, "r", encoding="utf-8") as f:
            return {l.strip() for l in f if l.strip() and not l.strip().startswith("#")}
    except FileNotFoundError:
        return set()
