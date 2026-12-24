#!/usr/bin/env python3
"""Build, deploy, and verify the customer growth use case."""

import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
from uuid import uuid4

from verifier.jdbc_https import verify


CASE_DIR = Path(__file__).resolve().parent
REPO_DIR = CASE_DIR.parents[1]
FIXTURE_USER = "analyst"
FIXTURE_PASSWORD = "growth+fixture"


def generate_certificates(work_dir):
    commands = (
        ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-sha256", "-days", "1",
         "-subj", "/CN=ClickHouse MCP E2E CA", "-addext", "basicConstraints=critical,CA:TRUE",
         "-keyout", "ca.key", "-out", "ca.crt"],
        ["req", "-newkey", "rsa:2048", "-nodes", "-sha256", "-subj", "/CN=localhost",
         "-keyout", "server.key", "-out", "server.csr"],
        ["x509", "-req", "-in", "server.csr", "-CA", "ca.crt", "-CAkey", "ca.key",
         "-CAcreateserial", "-days", "1", "-sha256", "-extfile", "server.ext", "-out", "server.crt"],
    )
    (work_dir / "server.ext").write_text("subjectAltName=DNS:localhost\nextendedKeyUsage=serverAuth\n")
    for args in commands:
        result = subprocess.run(["openssl", *args], cwd=work_dir, capture_output=True, text=True, timeout=30)
        if result.returncode:
            raise RuntimeError(result.stderr.strip())
    # The container runs ClickHouse as an unprivileged user. The host work directory is private.
    (work_dir / "server.key").chmod(0o644)


def ensure_image(image):
    inspect = ["docker", "image", "inspect", "--format", "{{.Architecture}}", image]
    result = subprocess.run(inspect, capture_output=True, text=True, timeout=30)
    if result.returncode:
        if os.environ.get("GITHUB_ACTIONS") == "true":
            subprocess.run(["docker", "pull", image], check=True, timeout=300)
        else:
            mirror = Path.home() / "mirror-pull.sh"
            if not mirror.is_file():
                raise RuntimeError(f"Load {image} with ~/mirror-pull.sh before running the use case")
            subprocess.run([mirror, image], check=True, timeout=900)
        result = subprocess.run(inspect, check=True, capture_output=True, text=True, timeout=30)
    return result.stdout.strip()


def run(work_dir):
    env = dict(os.environ, CLICKHOUSE_MCP_E2E_DIR=str(work_dir),
               CLICKHOUSE_MCP_E2E_USER=FIXTURE_USER, CLICKHOUSE_MCP_E2E_PASSWORD=FIXTURE_PASSWORD)
    project = "clickhouse-mcp-e2e-" + uuid4().hex[:10]
    command = ["docker", "compose", "--project-name", project, "--file", str(CASE_DIR / "docker-compose.yaml")]

    def compose(*args, **kwargs):
        return subprocess.run([*command, *args], env=env, timeout=120, text=True, **kwargs)

    image = compose("config", "--images", check=True, capture_output=True).stdout.strip()
    arch = ensure_image(image)
    binary = work_dir / "mcp-clickhouse"
    if prebuilt := os.environ.get("CLICKHOUSE_MCP_E2E_BINARY"):
        print(f"Testing the supplied MCP binary with {image}", flush=True)
        shutil.copy2(prebuilt, binary)
    else:
        print(f"Building the MCP binary for {image} (linux/{arch})", flush=True)
        build_env = dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0")
        subprocess.run(["make", "build", f"BIN={binary}"],
                       cwd=REPO_DIR, env=build_env, check=True, timeout=300)
    generate_certificates(work_dir)

    try:
        compose("up", "--detach", "--wait", "--wait-timeout", "90", "--pull", "never", check=True)
        compose("exec", "-T", "clickhouse", "clickhouse", "client", "--multiquery",
                "--user", FIXTURE_USER, "--password", FIXTURE_PASSWORD, check=True,
                input=(CASE_DIR / "deploy" / "clickhouse" / "init.sql").read_text())
        verify(compose, FIXTURE_USER, FIXTURE_PASSWORD)
    except (RuntimeError, subprocess.SubprocessError):
        compose("logs", "--tail", "40", "clickhouse", check=False)
        raise
    finally:
        compose("down", "--volumes", "--timeout", "10", check=True)


def main():
    try:
        # A path under the home directory is shared with the default Colima VM.
        with TemporaryDirectory(prefix=".clickhouse-mcp-e2e-", dir=Path.home()) as directory:
            run(Path(directory))
    except (OSError, RuntimeError, subprocess.SubprocessError) as error:
        print(f"E2E failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
