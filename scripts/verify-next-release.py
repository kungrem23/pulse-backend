#!/usr/bin/env python3
"""Run backend acceptance on task-owned PostgreSQL/MinIO, including real restart.
Requires Docker, Go and Python 3. Never reads .env or uses application volumes.
"""
import json
import os
from pathlib import Path
import socket
import subprocess
import time
import urllib.request
import uuid

ROOT = Path(__file__).resolve().parent.parent
PREFIX = "pulse-next-" + uuid.uuid4().hex[:12]
PG, S3 = PREFIX + "-pg", PREFIX + "-s3"
VOLUMES = [PREFIX + "-pg-data", PREFIX + "-s3-data"]
CREATED_CONTAINERS, CREATED_VOLUMES = [], []


def run(args, **kwargs):
    return subprocess.run(args, check=True, cwd=ROOT, **kwargs)


def port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


try:
    pg_port, s3_port = port(), port()
    for volume in VOLUMES:
        run(["docker", "volume", "create", "--label", "pulse.task=next-release", volume], stdout=subprocess.DEVNULL)
        CREATED_VOLUMES.append(volume)
    common = ["docker", "run", "-d", "--label", "pulse.task=next-release"]
    run(common + ["--name", PG, "-p", f"127.0.0.1:{pg_port}:5432", "-v", VOLUMES[0] + ":/var/lib/postgresql", "-e", "POSTGRES_USER=pulse_test", "-e", "POSTGRES_PASSWORD=pulse_test", "postgres:18-alpine"], stdout=subprocess.DEVNULL)
    CREATED_CONTAINERS.append(PG)
    run(common + ["--name", S3, "-p", f"127.0.0.1:{s3_port}:9000", "-v", VOLUMES[1] + ":/data", "-e", "MINIO_ROOT_USER=pulse-test", "-e", "MINIO_ROOT_PASSWORD=pulse-test-secret", "coollabsio/minio:RELEASE.2025-10-15T17-29-55Z", "server", "/data"], stdout=subprocess.DEVNULL)
    CREATED_CONTAINERS.append(S3)
    for attempt in range(100):
        ready = subprocess.run(["docker", "exec", PG, "pg_isready", "-U", "pulse_test"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{s3_port}/minio/health/ready", timeout=1) as response:
                ready = ready and response.status == 200
        except OSError:
            ready = False
        if ready:
            break
        time.sleep(0.2)
    else:
        raise RuntimeError("isolated stores did not become ready")
    run(["docker", "exec", S3, "mc", "alias", "set", "test", "http://127.0.0.1:9000", "pulse-test", "pulse-test-secret"], stdout=subprocess.DEVNULL)
    run(["docker", "exec", S3, "mc", "mb", "--ignore-existing", "test/pulse-test"], stdout=subprocess.DEVNULL)
    env = os.environ.copy()
    env.update({"PULSE_TEST_DATABASE_URL": f"postgres://pulse_test:pulse_test@127.0.0.1:{pg_port}/postgres?sslmode=disable", "S3_ENDPOINT": f"http://127.0.0.1:{s3_port}", "S3_PUBLIC_ENDPOINT": f"http://127.0.0.1:{s3_port}", "S3_BUCKET": "pulse-test", "S3_ACCESS_KEY": "pulse-test", "S3_SECRET_KEY": "pulse-test-secret", "S3_REGION": "us-east-1"})
    env.pop("PULSE_RESTART_TEST_POSTGRES", None)
    env.pop("PULSE_RESTART_TEST_MINIO", None)
    print("Running race/integration on isolated stores", flush=True)
    run(["go", "test", "-count=1", "-race", "-tags=integration", "./..."], env=env)
    env.update({"PULSE_RESTART_TEST_POSTGRES": PG, "PULSE_RESTART_TEST_MINIO": S3})
    print("Running real backend/PostgreSQL/MinIO restart acceptance", flush=True)
    run(["go", "test", "-count=1", "-race", "-tags=integration", "./internal/transport/http/tests", "-run", "^TestNextReleaseProcessAndStorageRestart$", "-v"], env=env)
finally:
    for name in reversed(CREATED_CONTAINERS):
        subprocess.run(["docker", "rm", "-f", name], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    for volume in reversed(CREATED_VOLUMES):
        subprocess.run(["docker", "volume", "rm", volume], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
