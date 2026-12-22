"""Run the Go services in the local development container."""

import asyncio
import json
import os
import signal
from pathlib import Path

STACK = Path("/stack")
RUNTIME = Path("/runtime")
BIN = Path("/zeroloop-bin")
CA = str(STACK / "web-ca.pem")
KEY_SOCKET = RUNTIME / "keys/service.sock"


async def relay(reader, writer, port):
    async def pipe(source, target):
        while data := await source.read(65536):
            target.write(data)
            await target.drain()
        if target.can_write_eof():
            target.write_eof()

    try:
        upstream, downstream = await asyncio.open_connection("127.0.0.1", port)
        try:
            await asyncio.gather(pipe(reader, downstream), pipe(upstream, writer))
        finally:
            downstream.close()
    except (ConnectionError, OSError):
        pass
    finally:
        writer.close()


async def supervise(name, args, secret_names=(), *, role=None, requires=()):
    while True:
        if all(path.exists() for path in requires):
            secrets = json.loads((STACK / "secrets.json").read_text())
            env = dict(os.environ, SSL_CERT_FILE=CA)
            env.update({key: secrets[key] for key in secret_names if key})
            if role:
                env["ZEROLOOP_KEY_SERVICE_TOKEN"] = secrets[f"KEY_SERVICE_{role.upper()}"]
            if name == "key-service":
                env["ZEROLOOP_VAULT_TOKEN"] = (STACK / "vault-service-token").read_text().strip()
            with (RUNTIME / "logs" / f"{name}.log").open("ab", buffering=0) as log:
                proc = await asyncio.create_subprocess_exec(
                    str(BIN / f"zeroloop-{name}"), *map(str, args), env=env, stdout=log, stderr=log
                )
                try:
                    await proc.wait()
                except asyncio.CancelledError:
                    if proc.returncode is None:
                        proc.terminate()
                        await proc.wait()
                    raise
        await asyncio.sleep(1)


async def main():
    os.umask(0o077)
    for name in ("logs", "store", "notify", "keys", "workers", "executor", "tasks"):
        (RUNTIME / name).mkdir(exist_ok=True, mode=0o700)
    store_socket = RUNTIME / "store/store.sock"
    for socket in (store_socket, RUNTIME / "notify/notify.sock", KEY_SOCKET):
        socket.unlink(missing_ok=True)
    cfg = json.loads((STACK / "center.json").read_text())
    deployment = json.loads((STACK / "deployment.json").read_text())
    worker = STACK / "worker"
    executor = STACK / "executor"
    servers = []
    for internal_port, relay_port in zip(deployment["browser_ports"], (28443, 28447, 28448), strict=True):
        servers.append(await asyncio.start_server(
            lambda r, w, p=internal_port: relay(r, w, p), "0.0.0.0", relay_port
        ))

    services = [
        supervise("store", ["-dir", "/runtime/store"]),
        supervise("notify", ["-dir", "/runtime/notify"]),
        supervise("center", ["-config", STACK / "center.json"], ("CENTER_OIDC_SECRET",),
                  requires=(store_socket, RUNTIME / "notify/notify.sock")),
        supervise("key-service", ["-config", STACK / "key-service.json"],
                  ("KEY_SERVICE_VIEWER", "KEY_SERVICE_WORKER", "KEY_SERVICE_EXECUTOR"),
                  requires=(STACK / "vault-service-token", store_socket)),
        supervise("viewer", ["-listen", deployment["viewer_listen"], "-origin", cfg["viewer_origin"],
                             "-tls-cert", STACK / "web.pem", "-tls-key", STACK / "web-key.pem",
                             "-oidc-issuer", cfg["oidc_issuer"], "-oidc-client-id", "zeroloop-viewer-dev",
                             "-embed-origin", cfg["web_origin"], "-key-service-socket", KEY_SOCKET],
                  ("ZEROLOOP_VIEWER_OIDC_SECRET",), role="viewer", requires=(KEY_SOCKET,)),
        supervise("worker", ["-url", f"https://{cfg['worker']['address']}", "-cert", worker / "certificate.pem",
                             "-key", worker / "key.pem", "-ca", CA, "-sign-key", worker / "sign-key.pem",
                             "-key-service-socket", KEY_SOCKET, "-state-dir", "/runtime/workers",
                             "-config", STACK / "model.toml"],
                  (deployment["model_key_env"],), role="worker",
                  requires=(worker / "certificate.pem", KEY_SOCKET)),
        supervise("executor", ["-url", f"https://{cfg['executor']['address']}", "-cert", executor / "certificate.pem",
                               "-key", executor / "key.pem", "-ca", CA, "-worker-trust", worker / "trust.json",
                               "-key-service-socket", KEY_SOCKET, "-config", STACK / "tasks.json",
                               "-shell-dir", "/runtime/tasks", "-replay-file", "/runtime/executor/replay.json"],
                  role="executor", requires=(executor / "certificate.pem", worker / "trust.json", KEY_SOCKET)),
    ]

    tasks = asyncio.gather(*services)
    asyncio.get_running_loop().add_signal_handler(signal.SIGTERM, tasks.cancel)
    try:
        await tasks
    except asyncio.CancelledError:
        pass
    finally:
        for server in servers:
            server.close()
            await server.wait_closed()


if __name__ == "__main__":
    asyncio.run(main())
