"""Run one trust domain of the local development deployment."""

import asyncio
import json
import os
import shutil
import signal
import sys
from pathlib import Path

STACK = Path("/stack")
RUNTIME = Path("/runtime")
BIN = Path("/zeroloop-bin")
CA = STACK / "web-ca.pem"
KEY_SOCKET = RUNTIME / "keys/service.sock"
ENROLL_SOCKET = RUNTIME / "enrollment-gateway/service.sock"


async def relay(reader, writer, host, port):
    async def copy(source, target):
        while data := await source.read(65536):
            target.write(data)
            await target.drain()
        if target.can_write_eof():
            target.write_eof()

    try:
        upstream, downstream = await asyncio.open_connection(host, port)
        try:
            await asyncio.gather(copy(reader, downstream), copy(upstream, writer))
        finally:
            downstream.close()
    except (ConnectionError, OSError):
        pass
    finally:
        writer.close()


async def listen(bind, port, host, upstream):
    return await asyncio.start_server(lambda r, w: relay(r, w, host, upstream), bind, port)


async def supervise(name, args, secrets=(), *, role=None, requires=(), settings=None):
    while True:
        if all(path.exists() for path in requires):
            env = dict(os.environ, SSL_CERT_FILE=str(CA))
            if settings:
                env.update(settings)
            if secrets or role:
                credentials = json.loads((STACK / "secrets.json").read_text())
                env.update({key: credentials[key] for key in secrets if key})
                if role:
                    env["ZEROLOOP_KEY_SERVICE_TOKEN"] = credentials[f"KEY_SERVICE_{role.upper()}"]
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


def private_dirs(*names):
    for name in names:
        path = RUNTIME / name
        path.mkdir(exist_ok=True, mode=0o700)
        path.chmod(0o700)


async def main(role):
    os.umask(0o077)
    private_dirs("logs")
    servers = []
    catalog = STACK / "llm-catalog.json"
    llm_env = {"ZEROLOOP_LLM_CATALOG": str(catalog)} if catalog.exists() else {}
    if role == "center":
        cfg = json.loads((STACK / "center.json").read_text())
        if os.getenv("ZEROLOOP_IMAGE_ARCHIVE") == "/runtime/chat-images":
            private_dirs("chat-images")
        base = int(cfg["web"]["address"].split(":")[1])
        for offset in range(4):
            servers.append(await listen("0.0.0.0", 28443 + offset, "127.0.0.1", base + offset))
        servers.append(await listen("127.0.0.1", base + 4, "app", 28447))
        if llm_env:
            llm_env["ZEROLOOP_LLM_KEY_FILE"] = str(STACK / "llm.key")
        services = [supervise("center", ["-config", STACK / "center.json"], ("CENTER_OIDC_SECRET",),
                              settings=llm_env, requires=(RUNTIME / "store/store.sock", ENROLL_SOCKET))]
    elif role == "executor":
        private_dirs("executor", "tasks", "outbox")
        executor = RUNTIME / "executor"
        services = [supervise("executor", ["-url", "https://center:28444", "-cert", executor / "certificate.pem",
                     "-key", executor / "key.pem", "-ca", CA, "-worker-trust", STACK / "trust.json",
                     "-renew-url", "https://center:28445", "-renew-ca", STACK / "redemption-ca.pem",
                     "-node-ca", STACK / "enroll-ca.pem",
                     "-binding-root", STACK / "binding-public.pem", "-hpke-key", executor / "current.key",
                     "-shell-dir", "/runtime/tasks", "-outbox", "/runtime/outbox"],
                     requires=(executor / "certificate.pem", STACK / "trust.json"))]
    else:
        private_dirs("store", "keys", "workers", "enrollment-gateway", "enrollment-admin", "enrollment", "enrollment-store")
        cfg = json.loads((STACK / "center.json").read_text())
        deployment = json.loads((STACK / "deployment.json").read_text())
        base = deployment["browser_ports"][0]
        worker = STACK / "worker"
        # The configuration mount is read-only. Renew the persistent bootstrap copy.
        worker_cert = RUNTIME / "workers/bootstrap/certificate.pem"
        if not worker_cert.exists() and (worker / "certificate.pem").exists():
            worker_cert.parent.mkdir(mode=0o700, exist_ok=True)
            shutil.copyfile(worker / "certificate.pem", worker_cert)
        store_socket = RUNTIME / "store/store.sock"
        enrollment_store = RUNTIME / "enrollment-store/store.sock"
        for socket in (store_socket, enrollment_store, KEY_SOCKET, ENROLL_SOCKET, RUNTIME / "enrollment-admin/api.sock"):
            socket.unlink(missing_ok=True)
        for offset in (4, 5):
            servers.append(await listen("0.0.0.0", 28443 + offset, "127.0.0.1", base + offset))
        servers.append(await listen("0.0.0.0", 28449, "127.0.0.1", base + 6))
        servers.append(await listen("127.0.0.1", base + 3, "center", 28446))
        if deployment["fixture_model"]:
            from fixture_model import start_fixture
            start_fixture()
        worker_mode = []
        if deployment.get("worker_dev"):
            worker_mode = ["-dev"]
        elif deployment.get("migrate_worker_state"):
            worker_mode = ["-migrate-workspace-state"]
        image_model = deployment.get("image_model")
        viewer_image_args, viewer_image_env, worker_image_env = [], {}, {}
        if image_model:
            viewer_image_args = ["-image-origin", cfg["web_origin"], "-message-origin", cfg["web_origin"]]
            viewer_image_env = {"ZEROLOOP_IMAGE_ARCHIVE": "/runtime/chat-images"}
        if deployment.get("legacy_model", True) and image_model:
            worker_image_env = {
                "ZEROLOOP_IMAGE_MODEL": image_model["name"],
                "ZEROLOOP_IMAGE_MODEL_URL": image_model["url"],
            }
        if deployment.get("legacy_model", True):
            worker_mode.extend(["-config", STACK / "model.toml"])
        services = [
            supervise("store", ["-dir", "/runtime/store", "-enrollment-socket", enrollment_store]),
            supervise("enrollment", ["-config", STACK / "enrollment.json"],
                      ("ENROLLMENT_OIDC_SECRET", "KEY_SERVICE_AUTHORITY"), requires=(enrollment_store,)),
            supervise("key-service", ["-config", STACK / "key-service.json"],
                      ("KEY_SERVICE_VIEWER", "KEY_SERVICE_WORKER", "KEY_SERVICE_AUTHORITY"),
                      requires=(STACK / "vault-service-token", store_socket)),
            supervise("viewer", ["-listen", deployment["viewer_listen"], "-origin", cfg["viewer_origin"],
                                 "-tls-cert", STACK / "web.pem", "-tls-key", STACK / "web-key.pem",
                                 "-oidc-issuer", cfg["oidc_issuer"], "-oidc-client-id", "zeroloop-viewer-dev",
                                 "-embed-origin", cfg["web_origin"], "-key-service-socket", KEY_SOCKET,
                                 *viewer_image_args],
                      ("ZEROLOOP_VIEWER_OIDC_SECRET",), role="viewer", requires=(KEY_SOCKET,), settings=viewer_image_env),
            supervise("worker", ["-url", f"https://{cfg['worker']['address']}", "-cert", worker_cert,
                                 "-renew-url", "https://center:28445", "-renew-ca", STACK / "redemption-ca.pem",
                                 "-node-ca", STACK / "enroll-ca.pem",
                                 "-key", worker / "key.pem", "-ca", CA, "-sign-key", worker / "sign-key.pem",
                                 "-key-service-socket", KEY_SOCKET, "-binding-root", STACK / "binding-public.pem",
                                 "-state-dir", "/runtime/workers", *worker_mode],
                      (deployment["model_key_env"],), role="worker", settings=worker_image_env | llm_env,
                      requires=(worker / "certificate.pem", worker_cert, KEY_SOCKET)),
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
    asyncio.run(main(sys.argv[1]))
