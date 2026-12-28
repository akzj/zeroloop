#!/usr/bin/env python3
"""Exercise the private HTTPS contracts using real host processes, with no shared client sockets."""

import argparse
import base64
import json
import os
import secrets
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from contextlib import ExitStack
from datetime import datetime, timedelta, timezone
from pathlib import Path

sys.dont_write_bytecode = True

from dev import AGENT, EXECUTOR, ROOT, WORKER, WORKSPACE, Stack, write_json
from e2e import send_text, wait_for
from fixture_model import start_fixture

REPLACEMENT_WORKER = "replacement-worker"
PASSWORD = "zeroloop-e2e-password"
PASSWORD_HASH = '$2a$10$qgCh93qe0kj3eBcObf2hJepfLJuC/PGUWaeJS4mcYBcXFB5ElNsue'


def local_address(host):
    with socket.socket() as s:
        s.bind((host, 0))
        return f"{host}:{s.getsockname()[1]}"


def openssl(*args):
    proc = subprocess.run(["openssl", *map(str, args)], capture_output=True, text=True, timeout=15)
    if proc.returncode:
        raise RuntimeError(proc.stderr)


class PKI:
    def __init__(self, path, name, key_algorithm="ed25519"):
        self.path = path
        self.key_algorithm = key_algorithm
        self.cert = path / f"{name}-ca.pem"
        self.key = path / f"{name}-ca-key.pem"
        openssl("req", "-x509", "-newkey", self.key_algorithm, "-nodes", "-keyout", self.key, "-out", self.cert,
                "-subj", f"/CN={name}", "-days", 1, "-addext", "keyUsage=critical,keyCertSign,cRLSign")

    def leaf(self, name, san, usage):
        cert, key = self.path / f"{name}.pem", self.path / f"{name}-key.pem"
        csr, ext = self.path / f"{name}.csr", self.path / f"{name}.ext"
        openssl("req", "-new", "-newkey", self.key_algorithm, "-nodes", "-keyout", key, "-out", csr, "-subj", f"/CN={name}")
        ext.write_text("basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\n"
                       f"extendedKeyUsage={usage}\nsubjectAltName={san}\n")
        openssl("x509", "-req", "-in", csr, "-CA", self.cert, "-CAkey", self.key,
                "-set_serial", str(secrets.randbits(120)), "-out", cert, "-days", 1, "-extfile", ext)
        return str(cert), str(key)


def age_node_certificate(node_dir, pki, role, node):
    """Create an already-renewable leaf for the same enrolled key."""
    directory = node_dir / "renewal-fixture"
    directory.mkdir(mode=0o700)
    csr = directory / "renewal.csr"
    cert = node_dir / "certificate.pem"
    openssl("req", "-new", "-key", node_dir / "key.pem", "-out", csr, "-subj", f"/CN={role}-renewal")
    (directory / "renewal-index").touch()
    (directory / "renewal-serial").write_text(secrets.token_hex(16) + "\n")
    config = directory / "renewal.cnf"
    config.write_text(f"""[ca]
default_ca = fixture
[fixture]
database = {directory / "renewal-index"}
serial = {directory / "renewal-serial"}
new_certs_dir = {directory}
policy = subject
[subject]
commonName = supplied
[leaf]
basicConstraints = critical,CA:FALSE
keyUsage = critical,digitalSignature
extendedKeyUsage = clientAuth
subjectAltName = URI:spiffe://zeroloop.test/{role}/{node}
""")
    now = datetime.now(timezone.utc)
    openssl("ca", "-config", config, "-batch", "-notext", "-md", "default", "-cert", pki.cert,
            "-keyfile", pki.key, "-extensions", "leaf", "-in", csr, "-out", cert,
            "-startdate", (now - timedelta(hours=2)).strftime("%Y%m%d%H%M%SZ"),
            "-enddate", (now + timedelta(minutes=2)).strftime("%Y%m%d%H%M%SZ"))
    return cert.read_bytes()


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


def run(state, dex):
    cfg, bins, logs = (state / name for name in ("config", "bin", "logs"))
    for directory in (cfg, bins, logs):
        directory.mkdir(mode=0o700)
    names = ("store", "enrollment", "key-service", "center", "viewer", "worker", "executor")
    subprocess.run(["go", "build", "-o", str(bins) + "/", *("./cmd/zeroloop-" + name for name in names)],
                   cwd=ROOT, check=True, timeout=180)
    dirs = {name: state / name for name in (*names, "replacement", "stream-center")}
    for directory in dirs.values():
        directory.mkdir(mode=0o700)

    with ExitStack() as resources:
        def start(name, command, env=None):
            log = resources.enter_context((logs / f"{name}.log").open("ab", buffering=0))
            process = subprocess.Popen(list(map(str, command)), env=env, stdout=log, stderr=log)
            resources.callback(stop, process)
            return process

        def binary(name):
            return bins / f"zeroloop-{name}"

        def cli(name, *args, stdin=None, check=True):
            return subprocess.run([str(binary(name)), *map(str, args)], input=stdin, text=True,
                                  capture_output=True, check=check, timeout=25)

        public_pki = PKI(cfg, "web", key_algorithm="rsa:2048")
        services_pki = PKI(cfg, "services")
        enrollment_pki = PKI(cfg, "nodes")
        public_hosts = {name: f"127.0.0.{i}" for i, name in enumerate(("center", "viewer", "admin", "dex", "model"), 1)}
        public = {name: local_address(host) for name, host in public_hosts.items() if name != "model"}
        cert, key = public_pki.leaf("web-server", ",".join("IP:" + host for host in public_hosts.values()), "serverAuth")
        model = start_fixture((public_hosts["model"], 0), cert, key, state / "model-observations")
        resources.callback(model.server_close)
        resources.callback(model.shutdown)
        public["model"] = f"{public_hosts['model']}:{model.server_port}"
        osenv = {**os.environ, "SSL_CERT_FILE": str(public_pki.cert), "DEX_SESSIONS_ENABLED": "true"}
        ports = {name: local_address(public_hosts["center"]) for name in ("worker", "executor", "redeem")}
        redemption = local_address(public_hosts["admin"])
        stack = Stack(state, "host-network-e2e", 0)
        stack.ca = public_pki.cert
        stack.center = "https://" + public["center"]
        stack.viewer = "https://" + public["viewer"]
        stack.enrollment = "https://" + public["admin"]
        stack.issuer = "https://" + public["dex"] + "/dex"

        ids = ("dispatch", "center", "stream-center", "key-service", "enrollment", "worker", "replacement", "viewer")
        uris = {name: f"spiffe://zeroloop.test/service/{name}" for name in ids}
        creds = {name: services_pki.leaf(name + "-client", "URI:" + uris[name], "clientAuth") for name in ids}
        endpoints = {name: local_address(f"127.0.0.{i}") for i, name in enumerate(
            ("store", "enrollment", "key-service"), 10)}
        roles = {
            "store": {"dispatch": "dispatch", "center": "center", "stream-center": "center", "key-service": "key-service", "enrollment": "enrollment",
                      "worker": "worker", "replacement": "worker"},
            "enrollment": {"center": "center", "stream-center": "center"},
            "key-service": {"enrollment": "authority", "worker": f"worker:{WORKER}",
                            "replacement": f"worker:{REPLACEMENT_WORKER}", "viewer": "viewer"},
        }

        def server_config(name):
            host = endpoints[name].split(":")[0]
            service_cert, service_key = services_pki.leaf(name + "-server", f"IP:{host}", "serverAuth")
            path = cfg / f"{name}-listen.json"
            write_json(path, {"address": endpoints[name], "certificate": service_cert, "key": service_key,
                              "client_ca": str(services_pki.cert),
                              "peers": {uris[peer]: ({"worker": WORKER, "replacement": REPLACEMENT_WORKER}[peer]
                                                    if role == "worker" else peer) for peer, role in roles[name].items()},
                              "roles": {uris[peer]: role for peer, role in roles[name].items() if role}})
            return str(path)

        def dial(peer, destination):
            path = cfg / f"{peer}-to-{destination}.json"
            client_cert, client_key = creds[peer]
            write_json(path, {"origin": "https://" + endpoints[destination], "server_name": endpoints[destination].split(":")[0],
                              "server_ca": str(services_pki.cert), "certificate": client_cert, "key": client_key})
            return str(path)

        def configure(name, data):
            path = cfg / (name + ".json")
            write_json(path, data)
            return str(path)

        def listener(address, upper=False):
            row = {"address": address, "certificate": cert, "key": key}
            return {k.title(): v for k, v in row.items()} if upper else row

        secrets_by_role = {role: secrets.token_urlsafe(24) for role in ("center", "viewer", "enrollment")}
        user = "zeroloop-e2e"
        subject = base64.urlsafe_b64encode(bytes((10, len(user))) + user.encode() + b"\x12\x05local").decode().rstrip("=")
        owner = {"Issuer": stack.issuer, "ID": subject}
        email = "dev@zeroloop.test"
        configure("login", {"email": email, "password": PASSWORD})
        dex_cfg = configure("dex", {"issuer": stack.issuer, "storage": {"type": "memory"},
            "web": {"https": public["dex"], "tlsCert": cert, "tlsKey": key},
            "oauth2": {"skipApprovalScreen": True}, "enablePasswordDB": True,
            "staticPasswords": [{"email": email, "username": user, "userID": user, "hash": PASSWORD_HASH}],
            "staticClients": [{"id": role, "name": role, "secret": secrets_by_role[role], "redirectURIs": [url + "/auth/callback"]}
                              for role, url in (("center", stack.center), ("viewer", stack.viewer), ("enrollment", stack.enrollment))]})
        start("dex", [dex, "serve", dex_cfg], osenv)

        def probe(address):
            try:
                with socket.create_connection(tuple(address.rsplit(":", 1)), timeout=0.3):
                    return True
            except OSError:
                return False

        wait_for(lambda: probe(public["dex"]), "Dex listener")
        store_args = [binary("store"), "-dir", dirs["store"], "-network-config", server_config("store")]
        store = start("store", store_args, osenv)
        wait_for(lambda: probe(endpoints["store"]), "Store private listener")
        binding_key, binding_pub = cfg / "binding-key.pem", cfg / "binding-public.pem"
        openssl("genpkey", "-algorithm", "ed25519", "-out", binding_key)
        openssl("pkey", "-in", binding_key, "-pubout", "-out", binding_pub)
        hpke = dirs["key-service"] / "hpke"
        hpke.mkdir(mode=0o700)
        out_key = cli("executor", "hpke-keygen", hpke / "output.key").stdout.strip()

        enroll_cfg = configure("enrollment", {"Directory": str(dirs["enrollment"]), "Socket": str(dirs["enrollment"] / "api.sock"),
            "NetworkConfig": server_config("enrollment"), "KeyServiceNetworkConfig": dial("enrollment", "key-service"),
            "StoreNetworkConfig": dial("enrollment", "store"),
            "CA": str(enrollment_pki.cert), "CAKey": str(enrollment_pki.key), "TrustDomain": "zeroloop.test", "BindingKey": str(binding_key),
            "AdminOrigin": stack.enrollment, "OIDCIssuer": stack.issuer, "OIDCClientID": "enrollment", "OIDCSecretEnv": "TEST_ENROLL_OIDC",
            "Admins": [owner], "Admin": listener(public["admin"], True), "Redemption": listener(redemption, True)})
        enrollment_args = [binary("enrollment"), "-config", enroll_cfg]
        enrollment_env = {**osenv, "TEST_ENROLL_OIDC": secrets_by_role["enrollment"]}
        enrollment = start("enrollment", enrollment_args, enrollment_env)
        # The chat path requires a dedicated derived Transit key, even for text-only fixtures.
        archive = state / "chat-images"
        archive.mkdir(mode=0o700)
        vault_addr = local_address("127.0.0.1")
        vault_url = "http://" + vault_addr
        token = secrets.token_hex(24)
        vault = subprocess.Popen(["vault", "server", "-dev", "-dev-no-store-token", "-dev-listen-address=" + vault_addr],
                                 env={"HOME": str(state), "PATH": os.environ["PATH"], "VAULT_DEV_ROOT_TOKEN_ID": token},
                                 stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        resources.callback(stop, vault)
        wait_for(lambda: probe(vault_addr), "isolated development Vault")
        def transit(path, data):
            req = urllib.request.Request(vault_url + "/v1/" + path, json.dumps(data).encode(),
                                         {"X-Vault-Token": token, "Content-Type": "application/json"})
            with urllib.request.urlopen(req, timeout=5) as response:
                response.read()
        transit("sys/mounts/transit", {"type": "transit"})
        transit("transit/keys/fixture-chat", {"type": "aes256-gcm96", "derived": True})
        key_cfg = configure("key-service", {"Socket": str(dirs["key-service"] / "api.sock"), "State": str(dirs["key-service"] / "state.json"),
            "NetworkConfig": server_config("key-service"), "StoreNetworkConfig": dial("key-service", "store"),
            "EdgeKeyDir": str(hpke), "VaultAddress": vault_url, "VaultKey": "unused", "ImageKey": "fixture-chat"})
        start("key-service", [binary("key-service"), "-config", key_cfg], {**osenv, "ZEROLOOP_VAULT_TOKEN": token})
        center_cfg = configure("center", {"web": listener(public["center"]), "executor": listener(ports["executor"]),
            "worker": listener(ports["worker"]), "enrollment": listener(ports["redeem"]), "center_id": "center",
            "store_network_config": dial("center", "store"),
            "enrollment_network_config": dial("center", "enrollment"), "state_directory": str(dirs["center"]),
            "web_origin": stack.center, "viewer_origin": stack.viewer, "enrollment_admin_origin": stack.enrollment,
            "enrollment_upstream": redemption, "executor_ca": str(enrollment_pki.cert), "executor_domain": "zeroloop.test",
            "oidc_issuer": stack.issuer, "oidc_client_id": "center", "oidc_client_secret_env": "TEST_CENTER_OIDC", "admins": [owner]})
        center_args = [binary("center"), "-config", center_cfg]
        center_env = {**osenv, "ZEROLOOP_IMAGE_ARCHIVE": str(archive), "TEST_CENTER_OIDC": secrets_by_role["center"]}
        center = start("center", center_args, center_env)
        stream_ports = {name: local_address(public_hosts["center"]) for name in ("web", "worker", "executor", "enrollment")}
        stream_origin = "https://" + stream_ports["web"]
        stream_cfg = json.loads(Path(center_cfg).read_text())
        stream_cfg.update({name: listener(address) for name, address in stream_ports.items()})
        stream_cfg.update(center_id="stream-center", web_origin=stream_origin,
                          state_directory=str(dirs["stream-center"]),
                          store_network_config=dial("stream-center", "store"),
                          enrollment_network_config=dial("stream-center", "enrollment"))
        stream_center = start("stream-center", [binary("center"), "-config", configure("stream-center", stream_cfg)], center_env)
        start("viewer", [binary("viewer"), "-listen", public["viewer"], "-origin", stack.viewer, "-tls-cert", cert,
              "-tls-key", key, "-oidc-issuer", stack.issuer, "-oidc-client-id", "viewer",
              "-key-service-network-config", dial("viewer", "key-service"), "-embed-origin", stack.center,
              "-image-origin", stack.center, "-message-origin", stack.center],
              {**osenv, "ZEROLOOP_IMAGE_ARCHIVE": str(archive), "ZEROLOOP_VIEWER_OIDC_SECRET": secrets_by_role["viewer"]})
        for address in (public["center"], stream_ports["web"], public["viewer"], public["admin"], endpoints["key-service"]):
            wait_for(lambda: probe(address), address)

        browser = stack.browser()
        for origin in (stack.center, stack.viewer, stack.enrollment):
            stack.login(browser, origin, True)

        def request(origin, path, data=None, form=False, method=None):
            body = None
            kind = "application/json"
            if data is not None:
                if form:
                    body = urllib.parse.urlencode(data).encode()
                    kind = "application/x-www-form-urlencoded"
                else:
                    body = json.dumps(data).encode()
            req = urllib.request.Request(origin + path, body, {"Origin": stack.center if path == "/v1/image-keys" else origin, "Content-Type": kind, "Accept": "application/json"}, method=method)
            with browser.open(req, timeout=12) as response:
                return response.read()

        def stream_events(path, cursor=None):
            headers = {"Accept": "text/event-stream"}
            if cursor is not None:
                headers["Last-Event-ID"] = cursor
            stream = browser.open(urllib.request.Request(stream_origin + path, headers=headers), timeout=10)
            assert stream.headers.get_content_type() == "text/event-stream"
            return stream

        def next_event(stream):
            frame = {}
            while True:
                raw = stream.readline()
                if not raw:
                    raise RuntimeError("SSE stream closed before expected event")
                line = raw.decode().rstrip("\r\n")
                if not line and "data" in frame:
                    return frame.get("event"), frame.get("id"), json.loads(frame["data"])
                if ": " in line and not line.startswith(":"):
                    name, value = line.split(": ", 1)
                    frame[name] = value

        def admin(path, **fields):
            return json.loads(request(stack.enrollment, path, fields, form=True))

        def peer_request(peer, destination, path, data=None):
            tls = ssl.create_default_context(cafile=services_pki.cert)
            if peer:
                tls.load_cert_chain(*creds[peer])
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPSHandler(context=tls))
            req = urllib.request.Request("https://" + endpoints[destination] + path,
                                         None if data is None else json.dumps(data).encode())
            return opener.open(req, timeout=5)

        def reject(status, peer, destination, path, data=None):
            try:
                with peer_request(peer, destination, path, data):
                    raise AssertionError(f"{peer} could call {destination}{path}")
            except urllib.error.HTTPError as error:
                assert error.code == status, (error.code, status, path)

        for peer in ("dispatch", "worker", "key-service", "enrollment"):
            reject(404, peer, "store", "/v1/node-bindings", [])
            reject(404, peer, "store", "/v1/event-stats", {})
            reject(404, peer, "store", "/v1/ready", {})
            reject(404, peer, "store", "/v1/events")
            reject(404, peer, "store", "/v1/list-ready-executors", {"center_id": "center"})
        reject(403, "center", "store", "/v1/list-ready-executors", {"center_id": "stream-center"})
        reject(404, "center", "store", "/v1/events", {})
        reject(404, "key-service", "store", "/v1/append-message", {})
        for peer in ("center", "key-service", "worker"):
            for operation in ("enroll-node", "revoke-node", "apply-node-route"):
                reject(404, peer, "store", "/v1/" + operation, {})
        reject(404, "enrollment", "store", "/v1/append-message", {})
        reject(404, "worker", "store", "/v1/node-binding", {})
        reject(404, "center", "store", "/v1/create-invite", {})
        reject(404, "center", "store", "/v1/register-worker", {})
        reject(403, "viewer", "key-service", "/v1/register", {})
        try:
            with peer_request(None, "store", "/v1/node-binding", {}):
                raise AssertionError("Store accepted an unauthenticated TLS peer")
        except (urllib.error.URLError, ssl.SSLError, ConnectionError) as error:
            assert not isinstance(error, urllib.error.HTTPError), error
        print("mTLS identities and service route boundaries verified", flush=True)

        admin("/output-key", public_key=out_key)
        for role, name, node in (("worker", "worker", WORKER), ("worker", "replacement", REPLACEMENT_WORKER),
                                 ("executor", "executor", EXECUTOR)):
            invite = admin("/invite", role=role, node=node, name=node)["Invite"]
            result = cli(role, "redeem", "-enroll-url", "https://" + ports["redeem"], "-ca", public_pki.cert,
                         "-invite-id", invite["ID"], "-out-dir", dirs[name], stdin=invite["Token"], check=False)
            assert result.returncode == 0, result.stderr


        def store_has_nodes():
            try:
                with peer_request("center", "store", "/v1/lookup", {"Key": EXECUTOR}) as res:
                    assert json.load(res)["state"] == "active"
                with peer_request("center", "store", "/v1/worker-sign-key", {"Key": WORKER}) as res:
                    return bool(json.load(res))
            except urllib.error.HTTPError as error:
                if error.code != 404:
                    raise
                return False

        assert store_has_nodes(), "Store must commit node identity before returning the certificate"
        agent_list = f"/v1/workspaces/{WORKSPACE}/agents"
        agent = agent_list + "/" + AGENT
        request(stack.center, "/v1/workspaces", {"id": WORKSPACE})
        request(stack.center, agent_list, {"id": AGENT, "name": "network-fixture"})
        result = json.loads(request(stack.center, "/v1/admin/policy/delegation", {"action": "create", "delegation": {
            "user": owner, "executor_id": EXECUTOR, "operation": "shell"}}))
        request(stack.center, agent + "/executor-access", {"executor_id": EXECUTOR, "operation": "shell",
                "enabled": True, "expected": result["revision"]}, method="PATCH")

        worker_trust = []
        for name, node in (("worker", WORKER), ("replacement", REPLACEMENT_WORKER)):
            pub = cfg / f"{name}-public.pem"
            openssl("pkey", "-in", dirs[name] / "sign-key.pem", "-pubout", "-out", pub)
            worker_trust.append({"worker_id": node, "sign_public_key": str(pub)})
        trust = configure("trust", {"workers": worker_trust})
        model_cfg = cfg / "model.toml"
        model_cfg.write_text('model = "fixture"\nmodel_provider = "fixture"\n[model_providers.fixture]\n'
                             f'base_url = "https://{public["model"]}/v1"\nwire_api = "responses"\n')

        def node_args(name):
            return ["-url", "https://" + ports["worker" if name == "replacement" else name], "-cert", dirs[name] / "certificate.pem",
                    "-key", dirs[name] / "key.pem", "-ca", public_pki.cert]

        old_certificate = age_node_certificate(dirs["executor"], enrollment_pki, "executor", EXECUTOR)
        executor_args = [binary("executor"), *node_args("executor"), "-worker-trust", trust,
              "-renew-url", "https://" + ports["redeem"], "-renew-ca", public_pki.cert, "-node-ca", enrollment_pki.cert,
              "-binding-root", binding_pub, "-hpke-key", dirs["executor"] / "current.key",
              "-outbox", dirs["executor"] / "outbox", "-shell-dir", dirs["executor"]]
        remote_args = executor_args.copy()
        remote_args[remote_args.index("-url") + 1] = "https://" + stream_ports["executor"]
        executor = start("executor", remote_args, osenv)
        wait_for(lambda: (dirs["executor"] / "certificate.pem").read_bytes() != old_certificate,
                 "Executor certificate renewal through Center TCP passthrough")
        print("Executor renewed its certificate through Center TCP passthrough", flush=True)

        worker_env = {**osenv, "ZEROLOOP_IMAGE_MODEL": "fixture", "ZEROLOOP_IMAGE_MODEL_URL": f'https://{public["model"]}/v1'}

        def worker_args(name):
            return [binary("worker"), *node_args(name), "-config", model_cfg, "-sign-key", dirs[name] / "sign-key.pem",
                    "-renew-url", "https://" + ports["redeem"], "-renew-ca", public_pki.cert, "-node-ca", enrollment_pki.cert,
                    "-key-service-network-config", dial(name, "key-service"), "-store-network-config", dial(name, "store"),
                    "-binding-root", binding_pub,
                    "-state-dir", dirs[name] / "state", "-dev"]

        old_worker_certificate = age_node_certificate(dirs["worker"], enrollment_pki, "worker", WORKER)
        worker = start("worker", worker_args("worker"), worker_env)
        wait_for(lambda: (dirs["worker"] / "certificate.pem").read_bytes() != old_worker_certificate,
                 "Worker certificate renewal through Center TCP passthrough")
        print("Worker renewed its certificate through Center TCP passthrough", flush=True)

        def job(active="worker", scenario="normal", stream=None):
            nonlocal center, worker
            marker = secrets.token_hex(5)
            previous = {item["spec"]["id"] for item in json.loads(request(stack.center, "/v1/jobs"))["jobs"]}
            message = json.loads(send_text(stack, request, agent, marker, "ZL_EDGE_RUN_" + marker))
            discovery = {"workspace_id": WORKSPACE, "agent_id": AGENT, "EventID": message["id"], "WorkerID": WORKER}
            inactive = "worker" if active == "replacement" else "replacement"
            def worker_can_discover():
                try:
                    with peer_request(active, "store", "/v1/worker-executors", discovery) as response:
                        return any(row["id"] == EXECUTOR for row in json.load(response))
                except urllib.error.HTTPError as error:
                    if error.code != 403:
                        raise
                    return False
            wait_for(worker_can_discover, "Worker claimed Workspace before discovery", timeout=10)
            reject(403, inactive, "store", "/v1/worker-executors", discovery)

            if scenario == "cancel":
                running = wait_for(lambda: next((item for item in json.loads(request(stack.center, "/v1/jobs"))["jobs"]
                    if item["spec"]["id"] not in previous and item["state"] == "accepted" and
                    (dirs["executor"] / (marker + ".count")).exists()), None), "Executor started before cancellation")
                worker_tls = ssl.create_default_context(cafile=public_pki.cert)
                worker_tls.load_cert_chain(dirs[active] / "certificate.pem", dirs[active] / "key.pem")
                req = urllib.request.Request("https://" + ports["worker"] + "/v1/agent-tools/cancel_job",
                    json.dumps({"workspace_id": WORKSPACE, "agent_id": AGENT, "executor_id": EXECUTOR,
                                "job_id": running["spec"]["id"]}).encode(),
                    {"Content-Type": "application/json", "X-Zeroloop-Source-Event": message["id"]})
                with urllib.request.urlopen(req, context=worker_tls, timeout=5) as res:
                    assert json.load(res)["cancel_requested"]
            elif scenario == "disconnect":
                counter = dirs["executor"] / (marker + ".count")
                wait_for(counter.exists, "Executor started before Center disconnect")
                stop(center)
                wait_for(lambda: list((dirs["executor"] / "outbox").glob("*.json")),
                         "Executor saved final result while Center was offline")
                center = start("center-dispatch-restart", center_args, center_env)
                wait_for(lambda: probe(public["center"]), "restarted Center")
                wait_for(lambda: json.loads(request(stack.center, "/v1/admin/status"))["center"]["worker_relays"] == 1,
                         "Worker reconnected without restart")

            def finished():
                assert executor.poll() is None and worker.poll() is None, "node exited during execution"
                return next((item for item in json.loads(request(stack.center, "/v1/jobs"))["jobs"]
                             if item["spec"]["id"] not in previous and item["state"] == "finished"), None)

            item = wait_for(finished, "finished job", timeout=45)
            if scenario == "cancel":
                assert item["result"]["exit_code"] == 130 and item["result"]["cancelled"], item
                return
            assert item["result"]["exit_code"] == 0, item
            job_id = item["spec"]["id"]
            if stream is not None:
                posted = delivered = progress = finished_tool = False
                deadline = time.monotonic() + 10
                while not (posted and delivered and progress and finished_tool) and time.monotonic() < deadline:
                    kind, _, payload = next_event(stream)
                    if kind == "chat-page":
                        posted |= any(msg["id"] == message["id"] for msg in payload["messages"])
                        delivered |= payload["received_through"] >= message["workspace_seq"]
                    elif kind == "tool-calls":
                        for call in payload:
                            if call.get("job_id") == job_id:
                                progress |= call.get("job_output_bytes", 0) > 0
                                finished_tool |= call.get("job_state") == "finished"
                assert posted and delivered and progress and finished_tool, (posted, delivered, progress, finished_tool)
            viewer_path = f"/jobs/{WORKSPACE}/{AGENT}/{job_id}"
            output = f"snapshot-{marker}\nfinal-{marker}\n".encode()
            assert request(stack.viewer, viewer_path) == output
            assert f"echo snapshot-{marker}".encode() in request(stack.viewer, viewer_path + "/input")
            assert (dirs["executor"] / (marker + ".count")).read_text() == "run\n"
            if scenario == "normal":
                observations = state / "model-observations"
                wait_for(lambda: observations.exists() and f"final-{marker}" in observations.read_text(),
                         "Worker received decrypted result")
            return job_id, viewer_path, output

        with stream_events(agent + "/events") as live:
            kind, cursor, initial = next_event(live)
            assert kind == "chat-page" and initial["messages"] == []
            # Observe both subscriptions directly so periodic reconciliation alone cannot pass.
            with peer_request("center", "store", "/v1/events") as first, \
                    peer_request("stream-center", "store", "/v1/events") as second:
                assert first.readline() == second.readline() == b"\n"
                job_id, viewer_path, output = job(stream=live)
                for events in (first, second):
                    missing = {"inbox.available", "chat.message.created", "chat.receipt.updated", "tool.call.updated",
                               "job.available", "job.state.changed", "job.output.updated"}
                    deadline = time.monotonic() + 12
                    while missing and time.monotonic() < deadline:
                        line = events.readline()
                        assert line, "Store stream closed"
                        if line.strip():
                            event = json.loads(line)
                            assert set(event) <= {"type", "workspace_id", "agent_id", "executor_id", "worker_id", "job_id"}
                            assert event["workspace_id"] == WORKSPACE and event.get("agent_id", AGENT) == AGENT
                            if event["type"].startswith("job."):
                                assert event["job_id"] == job_id and event["executor_id"] == EXECUTOR
                            missing.discard(event["type"])
                    assert not missing, missing
            with peer_request("center", "store", "/v1/job", {"Key": job_id}) as response:
                assert json.load(response)["issued_to"]["center_id"] == "stream-center"
        with stream_events(agent + "/events", cursor) as resumed:
            kind, _, page = next_event(resumed)
            assert kind == "chat-page" and page["messages"] and page["received_through"] > 0
        print("Cross-Center SSE delivered chat, receipt and tool progress and caught up after reconnect", flush=True)
        status = json.loads(request(stack.center, "/v1/admin/status"))
        assert status["center"]["stream_online"] and status["center"]["worker_relays"] == 1
        assert status["store_rpc"]["node-bindings"]["calls"] > 0
        assert status["event_bus"]["published"] > 0 and status["event_bus"]["subscribers"] >= 2
        def job_log(process, message):
            for line in (logs / f"{process}.log").read_text().splitlines():
                if not line.startswith("{"):
                    continue
                record = json.loads(line)
                if record.get("msg") == message and record.get("job_id") == job_id:
                    assert record["service"] == ("executor" if process == "executor" else "center")
                    assert not any(key in record for key in ("input", "output", "command", "token"))
                    return record
            raise AssertionError((process, message, job_id))

        assert job_log("center", "job.submitted")["source_event_id"]
        dispatch = job_log("stream-center", "job.dispatched")["dispatch_id"]
        assert dispatch and job_log("executor", "job.executed")["dispatch_id"] == dispatch
        assert job_log("stream-center", "job.result_saved")["dispatch_id"] == dispatch
        ticket = "network-test"
        release_key = dirs["executor"] / "release.key"

        def approval(action):
            args = ["log-access", action, "-url", "https://" + ports["executor"], "-ca", public_pki.cert,
                    "-cert", dirs["executor"] / "certificate.pem", "-tls-key", dirs["executor"] / "key.pem",
                    "-ticket", ticket, "-key", release_key]
            if action == "submit":
                args += ["-job", job_id, "-purpose", "network e2e"]
            return cli("executor", *args, check=False)

        result = approval("submit")
        assert result.returncode == 0, result.stderr
        assert approval("collect").returncode != 0
        request(stack.viewer, "/approvals", {"ticket": ticket, "decision": "approve"}, form=True)
        result = approval("collect")
        assert result.returncode == 0 and result.stdout.encode() == output, result.stderr
        print("OIDC, chat, execution, Viewer and approval verified over private HTTPS", flush=True)

        stop(executor)
        executor = start("executor-on-primary", executor_args, osenv)
        with peer_request("center", "store", "/v1/events") as events:
            assert events.readline() == b"\n"
            job(scenario="cancel")
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                line = events.readline()
                assert line
                if line.strip() and json.loads(line)["type"] == "job.cancel.requested":
                    break
            else:
                raise AssertionError("missing cancellation event")
        job(scenario="disconnect")
        print("Pushed execution cancellation and result recovery after Center restart verified", flush=True)

        def owner_progress(disconnect=False):
            nonlocal executor
            marker = secrets.token_hex(5)
            previous = {item["spec"]["id"] for item in json.loads(request(stack.center, "/v1/jobs"))["jobs"]}
            send_text(stack, request, agent, marker, "ZL_EDGE_PROGRESS_" + marker)
            def find_call():
                return next((call for call in json.loads(request(stack.center, agent + "/tool-calls"))
                             if call.get("job_id") and call["job_id"] not in previous
                             and call.get("job_state") == "accepted" and call.get("job_output_bytes")), None)

            call = wait_for(find_call, "running tool card with saved output", timeout=12)
            job_id = call["job_id"]
            preview_path = f"/preview/jobs/{WORKSPACE}/{AGENT}/{job_id}"
            details_path = f"{agent}/jobs/{job_id}"
            first_line = f"progress-{marker} step 1".encode()
            details = json.loads(request(stack.center, details_path))
            assert details["state"] == "accepted" and details["snapshot_bytes"] > 0
            assert details["preview_viewer_url"] == stack.viewer + preview_path
            for _ in range(2):
                preview = request(stack.viewer, preview_path)
                assert first_line in preview and b"Latest output snapshot" in preview, preview
            for center_path in (agent + "/messages", agent + "/tool-calls", details_path):
                assert first_line not in request(stack.center, center_path)
            reject(403, "viewer", "key-service", "/v1/read-owner-output", {
                "User": {**owner, "ID": "different-owner"},
                "Job": {"ID": job_id, "Workspace": WORKSPACE, "Agent": AGENT},
            })
            for workspace, agent_id in (("wrong-workspace", AGENT), (WORKSPACE, "wrong-agent")):
                try:
                    request(stack.viewer, f"/preview/jobs/{workspace}/{agent_id}/{job_id}")
                    raise AssertionError("Viewer exposed output for the wrong scope")
                except urllib.error.HTTPError as error:
                    assert error.code == 404, error
            if disconnect:
                stop(executor)
                wait_for(lambda: json.loads(request(stack.center, details_path))["state"] == "result_unknown",
                         "unknown job after Executor disconnect")
                previous_preview = request(stack.viewer, preview_path)
                assert first_line in previous_preview and b"Result unknown" in previous_preview
                executor = start("executor-after-progress-disconnect", executor_args, osenv)
                # A different job proves the Executor reconnected and can receive work.
                job()
                assert json.loads(request(stack.center, details_path))["state"] == "result_unknown"
                assert request(stack.viewer, preview_path) == previous_preview
            else:
                wait_for(lambda: f"progress-{marker} step 2".encode() in request(stack.viewer, preview_path),
                         "new output snapshot after refresh")
                wait_for(lambda: json.loads(request(stack.center, details_path))["state"] == "finished",
                         "two-minute progress job", timeout=125)
                preview = request(stack.viewer, preview_path)
                assert b"Final output" in preview and f"final-{marker}".encode() in preview
            assert (dirs["executor"] / (marker + ".count")).read_text() == "run\n"

        owner_progress()
        owner_progress(disconnect=True)
        print("Viewer progress, refresh, disconnect and single execution verified", flush=True)

        def health(origin, path):
            try:
                with browser.open(origin + path, timeout=3) as response:
                    assert response.read() == b""
                    return response.status
            except urllib.error.HTTPError as error:
                return error.code

        stop(store)
        until = time.monotonic() + 5
        while time.monotonic() < until:
            for origin in (stack.center, stream_origin):
                assert health(origin, "/livez") == 200 and health(origin, "/readyz") == 503
            assert all(p.poll() is None for p in (center, stream_center, worker, executor))
            time.sleep(.25)
        start("store-restart", store_args, osenv)
        wait_for(lambda: probe(endpoints["store"]), "restarted Store")
        for origin in (stack.center, stream_origin):
            wait_for(lambda: health(origin, "/readyz") == 200, "Center readiness restored")
        try:
            request(stack.center, "/v1/session")
            raise AssertionError("ephemeral Store session survived restart")
        except urllib.error.HTTPError as error:
            assert error.code == 401, error
        stack.login(browser, stack.center, True)
        wait_for(lambda: json.loads(request(stack.center, "/v1/admin/status"))["center"]["worker_relays"] == 1,
                 "Worker reconnected after Store outage")
        assert request(stack.viewer, viewer_path) == output
        assert any(item["spec"]["id"] == job_id for item in json.loads(request(stack.center, "/v1/jobs"))["jobs"])
        with stream_events(agent + "/events") as live:
            assert next_event(live)[0] == "chat-page"
            job(stream=live)
        print("Remote Store restarted and durable records remained readable", flush=True)
        stop(enrollment)
        with peer_request("worker", "key-service", "/v1/read",
                          {"Job": {"ID": job_id, "Workspace": WORKSPACE, "Agent": AGENT, "Executor": EXECUTOR}}) as response:
            assert base64.b64decode(json.load(response)["Output"]) == output
        with peer_request("center", "store", "/v1/node-binding", {"Role": "executor", "ID": EXECUTOR}) as response:
            assert json.load(response)["Enabled"]
        assert request(stack.viewer, viewer_path) == output
        print("Running node identities and output authorization remained available with Enrollment stopped", flush=True)
        stop(worker)
        start("enrollment-restart", enrollment_args, enrollment_env)
        wait_for(lambda: probe(public["admin"]), "restarted Enrollment")
        stack.login(browser, stack.enrollment, True)
        worker = start("worker-restart", worker_args("worker"), worker_env)
        wait_for(lambda: json.loads(request(stack.center, f"/v1/workspaces/{WORKSPACE}/context-usage")),
                 "Worker connected before revocation")
        qp = {"Job": {"ID": job_id, "Workspace": WORKSPACE, "Agent": AGENT, "Executor": EXECUTOR}}
        reject(403, "replacement", "key-service", "/v1/read", qp)
        admin("/revoke", role="worker", node=WORKER)
        wait_for(lambda: worker.poll() is not None, "revoked Worker disconnected")
        reject(403, "worker", "key-service", "/v1/read", qp)
        old_state, new_state = dirs["worker"] / "state", dirs["replacement"] / "state"
        shutil.copytree(old_state, new_state)
        cursor = json.loads((new_state / "runtime" / "inbox" / f"{WORKSPACE}.json").read_text())["through_seq"]
        handoff = {"workspace_id": WORKSPACE, "previous_worker": WORKER, "worker": REPLACEMENT_WORKER, "through_seq": cursor}

        def handoff_route():
            try:
                request(stack.center, "/v1/admin/workspace-handoff", handoff)
                return True
            except urllib.error.HTTPError as error:
                if error.code != 409:
                    raise
                return False

        assert handoff_route(), "Worker revocation must be visible as soon as the Store commits it"
        with peer_request("replacement", "key-service", "/v1/read", qp) as response:
            assert base64.b64decode(json.load(response)["Output"]) == output
        worker = start("replacement", worker_args("replacement"), worker_env)
        job("replacement")
        reject(403, "worker", "key-service", "/v1/read", qp)
        persisted = json.loads((dirs["key-service"] / "state.json").read_text())
        assert not persisted.get("Jobs"), "edge jobs were registered outside the Store commit"
        print("Workspace checkpoint and output access moved to the replacement Worker", flush=True)
        with peer_request("center", "store", "/v1/events") as events:
            assert events.readline() == b"\n"
            admin("/revoke", role="executor", node=EXECUTOR)
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                line = events.readline()
                assert line
                if line.strip() and json.loads(line) == {"type": "node.state.changed", "executor_id": EXECUTOR}:
                    break
            else:
                raise AssertionError("missing Executor revocation event")

        def executor_revoked():
            with peer_request("center", "store", "/v1/lookup", {"Key": EXECUTOR}) as response:
                return json.load(response)["state"] == "revoked"

        assert executor_revoked(), "Executor revocation must be visible as soon as the Store commits it"
        assert approval("collect").returncode != 0
        reject(403, "worker", "key-service", "/v1/read",
               {"Job": {"ID": job_id, "Workspace": WORKSPACE, "Agent": AGENT, "Executor": EXECUTOR}})
        assert request(stack.viewer, viewer_path) == output
        print("Enrollment restart, fail-closed access, revocation and owner history verified", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dex", default=shutil.which("dex"), help="path to a Dex v2.46 binary")
    parser.add_argument("--keep-state", type=Path, help="new directory for logs and fixture state")
    args = parser.parse_args()
    if not args.dex:
        parser.error("install Dex v2.46 or supply --dex")
    os.umask(0o077)
    with ExitStack() as resources:
        if args.keep_state:
            state = args.keep_state.resolve()
            state.mkdir(mode=0o700)
        else:
            state = Path(resources.enter_context(tempfile.TemporaryDirectory(prefix="zl-network-")))
        try:
            run(state, args.dex)
        except Exception:
            for log in sorted((state / "logs").glob("*.log")):
                print(f"\n{log.name}:\n" + "\n".join(log.read_text(errors="replace").splitlines()[-12:]), flush=True)
            raise


if __name__ == "__main__":
    main()
