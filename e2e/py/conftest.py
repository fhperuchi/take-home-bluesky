"""Fixtures: build bskystore once, run it on a free port in a temp folder, and give tests a boto3 client."""
import os
import signal
import socket
import subprocess
import time
import uuid
from pathlib import Path

import boto3
import pytest
from botocore.config import Config

REPO = Path(__file__).resolve().parents[2]

# Dummy credentials and no config files: a real AWS account is never contacted.
for var in ("AWS_PROFILE", "AWS_SESSION_TOKEN", "AWS_ENDPOINT_URL"):
    os.environ.pop(var, None)
os.environ.update(
    AWS_CONFIG_FILE=os.devnull,
    AWS_SHARED_CREDENTIALS_FILE=os.devnull,
    AWS_EC2_METADATA_DISABLED="true",
    AWS_ACCESS_KEY_ID="test",
    AWS_SECRET_ACCESS_KEY="test",
    AWS_REGION="us-east-1",
)


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


class Server:
    """One bskystore process with its own data folder; can be killed and restarted on the same data."""

    def __init__(self, binary, workdir):
        self.binary = binary
        self.data = workdir / "data"
        self.log = workdir / "server.log"
        self.port = free_port()
        self.endpoint = f"http://127.0.0.1:{self.port}"
        self.proc = None

    def start(self, timeout=10):
        with open(self.log, "ab") as log:
            self.proc = subprocess.Popen(
                [str(self.binary), "-addr", f"127.0.0.1:{self.port}", "-data", str(self.data), "-min-free", "0"],
                stderr=log,
                stdout=log,
            )
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if self.proc.poll() is not None:
                raise RuntimeError(f"server exited with {self.proc.returncode}:\n{self.tail()}")
            try:
                socket.create_connection(("127.0.0.1", self.port), timeout=0.2).close()
                return
            except OSError:
                time.sleep(0.05)
        raise RuntimeError(f"server did not start in {timeout}s:\n{self.tail()}")

    def kill9(self):
        self.proc.send_signal(signal.SIGKILL)
        self.proc.wait(timeout=10)
        assert self.proc.returncode == -signal.SIGKILL

    def restart_after_kill9(self):
        self.kill9()
        self.start()

    def stop(self):
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            try:
                self.proc.wait(timeout=10)
            except subprocess.TimeoutExpired:
                self.proc.kill()
                self.proc.wait()

    def tail(self, lines=20):
        if not self.log.exists():
            return ""
        return "\n".join(self.log.read_text(errors="replace").splitlines()[-lines:])

    def client(self):
        return boto3.client(
            "s3",
            endpoint_url=self.endpoint,
            config=Config(s3={"addressing_style": "path"}, retries={"max_attempts": 1, "mode": "standard"}),
        )


@pytest.fixture(scope="session")
def binary(tmp_path_factory):
    out = tmp_path_factory.mktemp("bin") / "bskystore"
    subprocess.run(["go", "build", "-o", str(out), "."], cwd=REPO, check=True)
    return out


def _server(binary, workdir, request):
    server = Server(binary, workdir)
    server.start()
    yield server
    server.stop()
    if request.session.testsfailed:
        print(f"\n--- server log ({server.log}) ---\n{server.tail()}")


@pytest.fixture(scope="session")
def server(binary, tmp_path_factory, request):
    """Shared server for tests that do not kill it."""
    yield from _server(binary, tmp_path_factory.mktemp("shared"), request)


@pytest.fixture
def own_server(binary, tmp_path, request):
    """A server only this test uses, so it can kill -9 it."""
    yield from _server(binary, tmp_path, request)


@pytest.fixture(scope="session")
def s3(server):
    return server.client()


@pytest.fixture
def bucket(s3):
    """A fresh bucket per test, so tests do not depend on each other."""
    name = f"t-{uuid.uuid4().hex[:16]}"
    s3.create_bucket(Bucket=name)
    return name

