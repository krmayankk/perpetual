"""Where agents run code: one container per run, with no network and none of our keys.

Agent files are only ever touched from inside the container. Writing them from the host
would let an agent plant a symlink and have us write somewhere else.
"""
from __future__ import annotations

import hashlib
import json
import os
import subprocess
from pathlib import Path

IMAGE = "perpetual-sandbox:1"
MAX_BYTES = 200_000   # read from the container
MAX_SHOWN = 20_000    # given to the model

EDIT = """
import json, sys
a = json.load(sys.stdin)
s = open(a["path"], encoding="utf-8").read()
n = s.count(a["old"])
if n != 1:
    sys.exit(f"old text found {n} times in {a['path']}; it must appear exactly once")
open(a["path"], "w", encoding="utf-8").write(s.replace(a["old"], a["new"]))
print("edited", a["path"])
"""


def _docker(*args, **kw) -> subprocess.CompletedProcess:
    return subprocess.run(["docker", *args], capture_output=True, **kw)


def build_image() -> None:
    if _docker("image", "inspect", IMAGE).returncode:
        print("Building the sandbox image (first run only)...", flush=True)
        here = Path(__file__).parent
        subprocess.run(["docker", "build", "-t", IMAGE, "-f", here / "sandbox.Dockerfile", here],
                       check=True)


def label(home: Path) -> str:
    """Containers are labelled by data folder, so two copies of the harness never collide."""
    return "perpetual.home=" + hashlib.sha256(str(home.resolve()).encode()).hexdigest()[:16]


def remove_all(home: Path, run: int | None = None) -> None:
    """The blunt half of the kill switch. Needs no cooperation from the engine or the agent."""
    filters = ["--filter", f"label={label(home)}"]
    if run is not None:
        filters += ["--filter", f"label=perpetual.run={run}"]
    ids = _docker("ps", "-aq", *filters, check=True).stdout.decode().split()
    if ids:
        _docker("rm", "-f", *ids)


class Sandbox:
    def __init__(self, home: Path, run: int):
        self.work = home / "work" / f"run-{run}"
        self.work.mkdir(parents=True, exist_ok=True)
        started = _docker(
            "run", "-d", "--rm", "--init", "--network", "none",
            "--label", label(home), "--label", f"perpetual.run={run}",
            "--user", f"{os.getuid()}:{os.getgid()}",
            "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
            "--pids-limit", "512", "--memory", "2g", "--cpus", "2",
            "--read-only", "--tmpfs", "/tmp:exec,size=512m", "-e", "HOME=/tmp",
            "-v", f"{self.work.resolve()}:/work", "-w", "/work",
            IMAGE, "sleep", "infinity")
        if started.returncode:
            raise RuntimeError(started.stderr.decode().strip())
        self.id = started.stdout.decode().strip()

    def _exec(self, *command: str, stdin: bytes = b"") -> tuple[int, str]:
        p = subprocess.run(["docker", "exec", "-i", self.id, *command], input=stdin,
                           stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        text = p.stdout.decode("utf-8", "replace")
        if len(text) > MAX_SHOWN:
            half = MAX_SHOWN // 2
            text = f"{text[:half]}\n[... {len(text) - 2 * half} characters cut ...]\n{text[-half:]}"
        return p.returncode, text

    def run(self, command: str, seconds: int = 120) -> tuple[int, str]:
        # Output is capped inside the container, so a runaway command cannot fill our memory.
        code, text = self._exec(
            "bash", "-o", "pipefail", "-c",
            f'timeout -k 5 {int(seconds)} bash -c "$0" 2>&1 | head -c {MAX_BYTES}', command)
        return code, text + (f"\n[stopped after {seconds} seconds]" if code == 124 else "")

    def write(self, path: str, content: str) -> tuple[int, str]:
        code, text = self._exec("sh", "-c", 'mkdir -p "$(dirname "$0")" && cat > "$0"', path,
                                stdin=content.encode())
        return code, text or f"wrote {path} ({len(content)} characters)"

    def edit(self, path: str, old: str, new: str) -> tuple[int, str]:
        return self._exec("python3", "-c", EDIT,
                          stdin=json.dumps({"path": path, "old": old, "new": new}).encode())

    def remove(self) -> None:
        _docker("rm", "-f", self.id)
