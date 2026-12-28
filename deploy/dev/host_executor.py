"""Run the development Executor in the current macOS login session."""

import os
import plistlib
import subprocess
import sys
import tempfile
import time
from pathlib import Path


class HostExecutor:
    def __init__(self, stack, workdir):
        if sys.platform != "darwin" or os.getuid() == 0:
            raise RuntimeError("Host Executor requires a non-root macOS login session")
        self.workdir = Path(workdir).expanduser().resolve()
        self.stack = stack
        self.root = stack.state / "native"
        self.binary = self.root / "zeroloop-executor"
        self.node = self.root / "executor"
        self.label = f"local.zeroloop.{stack.project}.executor"
        self.domain = f"gui/{os.getuid()}"
        self.service = f"{self.domain}/{self.label}"
        self.renew = f"https://127.0.0.1:{stack.base + 2}"

    def loaded(self):
        return subprocess.run(["launchctl", "print", self.service], stdout=subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL).returncode == 0

    def stop(self):
        if self.loaded():
            subprocess.run(["launchctl", "bootout", self.service], check=True)
            for _ in range(50):
                if not self.loaded():
                    return
                time.sleep(.1)
            raise RuntimeError("Host Executor has not stopped")

    def prepare(self, repo):
        if not self.workdir.is_dir():
            raise RuntimeError("Executor working directory must be a directory")
        self.root.mkdir(exist_ok=True, mode=0o700)
        subprocess.run(["go", "build", "-o", self.binary, "./cmd/zeroloop-executor"], cwd=repo, check=True,
                       env=dict(os.environ, GOOS="darwin", GOARCH={"arm64": "arm64", "x86_64": "amd64"}[os.uname().machine]))
        self.stop()
        # Migrate the existing identity and dispatch journal together, only
        # after stopping the old process. Never run two copies of one node.
        old = self.stack.compose("ps", "-aq", "executor", text=True, stdout=subprocess.PIPE).stdout.strip()
        if old:
            self.stack.compose("stop", "executor")
            if not self.node.exists():
                with tempfile.TemporaryDirectory(dir=self.root) as tmp:
                    for name in ("executor", "outbox"):
                        subprocess.run(["docker", "cp", f"{old}:/runtime/{name}", tmp], check=True)
                    for name in ("certificate.pem", "key.pem", "current.key"):
                        if not (Path(tmp) / "executor" / name).is_file():
                            raise RuntimeError(f"Missing existing Executor file: {name}")
                    for name in ("outbox", "executor"):
                        (Path(tmp) / name).rename(self.root / name)

    def start(self, invite):
        edge = self.stack.edge_files
        if not (self.node / "certificate.pem").exists():
            ticket = invite()
            subprocess.run([self.binary, "redeem", "-enroll-url", self.renew, "-ca", edge / "redemption-ca.pem",
                            "-invite-id", ticket["ID"], "-out-dir", self.node],
                           input=ticket["Token"], text=True, check=True)
        args = [self.binary, "-url", f"https://127.0.0.1:{self.stack.base + 1}",
                "-cert", self.node / "certificate.pem", "-key", self.node / "key.pem",
                "-ca", edge / "web-ca.pem", "-worker-trust", edge / "trust.json",
                "-renew-url", self.renew, "-renew-ca", edge / "redemption-ca.pem",
                "-node-ca", edge / "enroll-ca.pem", "-binding-root", edge / "binding-public.pem",
                "-hpke-key", self.node / "current.key",
                "-shell-dir", self.workdir, "-outbox", self.root / "outbox"]
        plist = self.root / "executor.plist"
        plist.write_bytes(plistlib.dumps({
            "Label": self.label, "ProgramArguments": list(map(str, args)), "RunAtLoad": True,
            "WorkingDirectory": str(self.workdir), "Umask": 0o077,
            "EnvironmentVariables": {"PATH": os.environ["PATH"], "HOME": str(Path.home())},
            "StandardOutPath": str(self.root / "executor.log"), "StandardErrorPath": str(self.root / "executor.log"),
        }))
        subprocess.run(["launchctl", "bootstrap", self.domain, plist], check=True)
