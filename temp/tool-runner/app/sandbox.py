"""Sandboxed subprocess: timeout + CPU/RSS/PID лимиты. Никогда shell=True.
СОХРАНИ КАК tool-runner/app/sandbox.py"""
import resource
import subprocess


def _limit_resources(max_cpu_seconds, max_rss_mb, max_pids):
    def _setter():
        resource.setrlimit(resource.RLIMIT_CPU, (max_cpu_seconds, max_cpu_seconds))
        resource.setrlimit(resource.RLIMIT_AS, (max_rss_mb * 1024 * 1024, max_rss_mb * 1024 * 1024))
        try:
            resource.setrlimit(resource.RLIMIT_NPROC, (max_pids, max_pids))
        except (ValueError, OSError):
            pass
    return _setter


def run_sandboxed(argv, timeout_seconds, max_cpu_seconds, max_rss_mb, max_pids, cwd):
    try:
        proc = subprocess.run(
            argv, cwd=cwd, timeout=timeout_seconds, capture_output=True, text=True,
            preexec_fn=_limit_resources(max_cpu_seconds, max_rss_mb, max_pids),
            env={"PATH": "/usr/bin:/bin"},
        )
        return {"returncode": proc.returncode, "stdout": proc.stdout[-20000:],
                "stderr": proc.stderr[-4000:], "timed_out": False}
    except subprocess.TimeoutExpired as e:
        return {"returncode": None,
                "stdout": (e.stdout or "")[-20000:] if isinstance(e.stdout, str) else "",
                "stderr": "process killed: exceeded timeout", "timed_out": True}
