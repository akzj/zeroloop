#!/usr/bin/env python3
"""Build and run a private ZeroLoop development stack with Docker Compose."""

import argparse
import base64
import hashlib
import http.cookiejar
import http.client
import json
import os
import re
import secrets
import ssl
import socket
import shutil
import subprocess
import sys
import tempfile
import time
import tomllib
import urllib.error
import urllib.parse
import urllib.request
import uuid
from html.parser import HTMLParser
from pathlib import Path

from host_executor import HostExecutor

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
WORKSPACE = "dev-workspace"
AGENT = "dev-agent"
WORKER = "dev-worker"
EXECUTOR = "dev-executor"
WORKSPACE_STATE_KEY = "zeroloop-workspace-state"
CHAT_IMAGES_KEY = "zeroloop-chat-images"


def read(path):
    return json.loads(path.read_text())


def write(path, data):
    temporary = path.with_suffix(path.suffix + ".tmp")
    temporary.write_text(data)
    temporary.replace(path)


def write_json(path, data):
    write(path, json.dumps(data, indent=2) + "\n")


def openssl(*args):
    subprocess.run(["openssl", *map(str, args)], check=True, stdout=subprocess.DEVNULL)


class LoginForm(HTMLParser):
    action = None

    def handle_starttag(self, tag, attrs):
        fields = dict(attrs)
        if tag == "form" and fields.get("method", "").lower() == "post":
            self.action = fields.get("action")


class Stack:
    def __init__(self, state, project, base):
        self.state = state
        self.config = state / "config"
        self.project = project
        self.base = base
        self.center = f"https://127.0.0.1:{base}"
        self.issuer = f"https://127.0.0.1:{base + 4}/dex"
        self.viewer = f"https://localhost:{base + 5}"
        self.enrollment = f"https://enrollment.localhost:{base + 6}"
        self.center_files = state / "center"
        self.edge_files = state / "edge"
        self.ca = self.config / "web-ca.pem"
        self.host = None
        self.compose_env = dict(
            os.environ,
            ZEROLOOP_DEV_STATE=str(state),
            ZEROLOOP_DEV_PORT_BASE=str(base),
            ZEROLOOP_DEV_EXECUTOR_PORT=str(base + 1),
            ZEROLOOP_DEV_REDEEM_PORT=str(base + 2),
            ZEROLOOP_DEV_DEX_PORT=str(base + 4),
            ZEROLOOP_DEV_VIEWER_PORT=str(base + 5),
            ZEROLOOP_DEV_ENROLLMENT_ADMIN_PORT=str(base + 6),
            ZEROLOOP_DEV_UID=str(os.getuid()),
            ZEROLOOP_DEV_GID=str(os.getgid()),
        )

    def compose(self, *args, **kwargs):
        files = ["-f", str(HERE / "compose.yaml")]
        if self.host:
            files.extend(["-f", str(HERE / "compose.host.yaml")])
        return subprocess.run(
            ["docker", "compose", *files, "-p", self.project, *args],
            env=self.compose_env, check=True, **kwargs,
        )

    def prepare(self, model_path, worker_dev=False, migrate_worker_state=False, chat_images=False, catalog_path=None):
        self.state.mkdir(parents=True, exist_ok=True, mode=0o700)
        if self.state.stat().st_mode & 0o077:
            raise RuntimeError(f"Development state must be private: chmod 700 {self.state}")
        self.config.mkdir(exist_ok=True, mode=0o700)
        self.center_files.mkdir(exist_ok=True, mode=0o700)
        self.edge_files.mkdir(exist_ok=True, mode=0o700)
        catalog_file = self.config / "llm-catalog.json"
        if catalog_path:
            catalog = read(catalog_path)
            if not isinstance(catalog, dict) or not catalog.get("models"):
                raise RuntimeError("Expected an LLM catalog with approved models")
            key = self.center_files / "llm.key"
            if not key.exists():
                if catalog_file.exists():
                    raise RuntimeError("Restore the original Center LLM key before starting")
                with key.open("xb") as out:
                    os.fchmod(out.fileno(), 0o600)
                    out.write(os.urandom(32))
            for folder in (self.config, self.center_files):
                write_json(folder / "llm-catalog.json", catalog)
        elif catalog_file.exists():
            raise RuntimeError("Pass --llm-catalog to keep this stack in personal profile mode")
        key_env = None
        provider = {}
        if model_path:
            model = tomllib.loads(model_path.read_text())
            provider_name = model.get("model_provider")
            provider = model.get("model_providers", {}).get(provider_name, {})
            profile = model.get("model_profile", "codex")
            wire = {"codex": "responses", "deepseek": "messages"}.get(profile)
            if not wire or not model.get("model") or not provider.get("base_url") or provider.get("wire_api") != wire:
                raise RuntimeError("The model config must select a compatible model_profile and wire_api with a base_url")
            key_env = provider.get("env_key")
            if key_env and not os.environ.get(key_env):
                raise RuntimeError(f"Set the model credential environment variable {key_env}")

        deployment_path = self.config / "deployment.json"
        deployment = {}
        if deployment_path.exists():
            deployment = read(deployment_path)
            if deployment.get("version") != 2:
                raise RuntimeError("This stack predates edge encryption. Use a new project and state directory.")
            if deployment["browser_ports"][0] != self.base or deployment["project"] != self.project:
                raise RuntimeError("Use the original project and ports with this state directory")
            credentials = read(self.config / "secrets.json")
            old_key = deployment["model_key_env"]
            if old_key and old_key != key_env:
                credentials.pop(old_key, None)
        else:
            credentials = self.initialize_config()
        approved_image_model = deployment.get("image_model")
        if not model_path:
            approved_image_model = {"catalog": True}
        elif chat_images:
            approved_image_model = {"name": model["model"], "url": provider["base_url"]}
        if approved_image_model and model_path:
            if approved_image_model != {"name": model["model"], "url": provider["base_url"]}:
                raise RuntimeError("The image model changed. Verify its vision support before running up --chat-images.")
            self.compose_env["ZEROLOOP_DEV_IMAGE_ARCHIVE"] = "/runtime/chat-images"
        # Browsers may omit Ed25519 from their TLS signature schemes.
        # Upgrade existing development leaves without rotating the trusted CA.
        for name, names in (("center", "DNS:center,IP:127.0.0.1"),
                            ("enrollment-admin", "DNS:enrollment.localhost")):
            cert = self.config / f"{name}.pem"
            if cert.exists():
                public = subprocess.check_output(["openssl", "x509", "-in", cert, "-noout", "-text"])
                if b"Public Key Algorithm: ED25519" not in public:
                    continue
            self.issue_leaf(name, self.ca, self.state / "pki/web-ca-key.pem", names,
                            ["-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256"])
        redemption = self.config / "redemption.pem"
        san = subprocess.check_output(["openssl", "x509", "-in", redemption, "-noout", "-ext", "subjectAltName"])
        if b"IP Address:127.0.0.1" not in san or b"Public Key Algorithm: ED25519" in subprocess.check_output(
                ["openssl", "x509", "-in", redemption, "-noout", "-text"]):
            self.issue_leaf("redemption", self.config / "redemption-ca.pem", self.state / "pki/redemption-ca-key.pem",
                            "DNS:center,IP:127.0.0.1", ["-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256"])
        if key_env:
            credentials[key_env] = os.environ[key_env]

        if catalog_path:
            self.compose_env["ZEROLOOP_DEV_IMAGE_ARCHIVE"] = "/runtime/chat-images"
        if model_path:
            # Keep only the fields consumed by Worker, even when reading a full Codex config.
            fields = ("model", "model_profile", "model_reasoning_effort", "model_context_window", "model_auto_compact_token_limit", "model_compact_timeout_seconds", "intent_enabled", "prompt_cache_breakpoints")
            lines = [f"{name} = {json.dumps(model[name])}" for name in fields if name in model]
            if "model_context_window" not in model and "model_auto_compact_token_limit" not in model:
                lines.append("model_auto_compact_token_limit = 200000")
            lines += ['model_provider = "dev"', "", "[model_providers.dev]"]
            lines += [f"{name} = {json.dumps(provider[name])}" for name in ("base_url", "wire_api", "env_key", "stream_idle_timeout_ms") if name in provider]
            write(self.config / "model.toml", "\n".join(lines) + "\n")
        write_json(self.config / "secrets.json", credentials)
        key_service = read(self.config / "key-service.json")
        key_service["WorkspaceStateKey"] = WORKSPACE_STATE_KEY
        if approved_image_model:
            key_service["ImageKey"] = CHAT_IMAGES_KEY
        write_json(self.config / "key-service.json", key_service)
        write_json(deployment_path, {
            "version": 2,
            "host_executor_dir": str(self.host.workdir) if self.host else None,
            "project": self.project,
            "browser_ports": [self.base, self.base + 4, self.base + 5],
            "viewer_listen": f"127.0.0.1:{self.base + 5}",
            "model_key_env": key_env,
            "worker_dev": worker_dev,
            "migrate_worker_state": migrate_worker_state,
            "image_model": approved_image_model,
            "legacy_model": bool(model_path),
            "fixture_model": not catalog_path and provider.get("base_url") == "https://127.0.0.1:28900/v1",
        })
        for name in ("center.json", "center.pem", "center-key.pem", "web-ca.pem", "enroll-ca.pem"):
            shutil.copyfile(self.config / name, self.center_files / name)
        write_json(self.center_files / "secrets.json", {"CENTER_OIDC_SECRET": credentials["CENTER_OIDC_SECRET"]})
        for name in ("web-ca.pem", "redemption-ca.pem", "enroll-ca.pem", "binding-public.pem"):
            shutil.copyfile(self.config / name, self.edge_files / name)

    def issue_leaf(self, name, ca, ca_key, names, key_options):
        with tempfile.TemporaryDirectory(dir=self.state / "pki") as tmp:
            root = Path(tmp)
            key, csr, cert, extensions = (root / part for part in ("leaf.key", "leaf.csr", "leaf.pem", "leaf.ext"))
            openssl("genpkey", *key_options, "-out", key)
            openssl("req", "-new", "-key", key, "-out", csr, "-subj", f"/CN={name}")
            extensions.write_text("authorityKeyIdentifier=keyid:always\nsubjectKeyIdentifier=hash\nbasicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\n"
                                  f"extendedKeyUsage=serverAuth\nsubjectAltName={names}\n")
            openssl("x509", "-req", "-in", csr, "-CA", ca, "-CAkey", ca_key, "-set_serial",
                    str(secrets.randbits(128)), "-out", cert, "-days", 180, "-extfile", extensions)
            openssl("verify", "-purpose", "sslserver", "-CAfile", ca, cert)
            key.replace(self.config / f"{name}-key.pem")
            cert.replace(self.config / f"{name}.pem")

    def initialize_config(self):
        cfg = self.config
        issuer_secret = "CENTER_OIDC_SECRET"
        viewer_secret = "ZEROLOOP_VIEWER_OIDC_SECRET"
        roles = ("worker", "authority", "viewer")
        credentials = {name: secrets.token_urlsafe(32) for name in (
            issuer_secret, viewer_secret, "ENROLLMENT_OIDC_SECRET", *(f"KEY_SERVICE_{role.upper()}" for role in roles)
        )}

        private_ca_dir = self.state / "pki"
        private_ca_dir.mkdir(exist_ok=True, mode=0o700)
        web_ca_key = private_ca_dir / "web-ca-key.pem"
        openssl("genpkey", "-algorithm", "RSA", "-out", web_ca_key)
        openssl("req", "-x509", "-new", "-key", web_ca_key, "-out", self.ca,
                "-days", 365, "-subj", "/CN=ZeroLoop Local Development CA",
                "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "subjectKeyIdentifier=hash",
                "-addext", "keyUsage=critical,keyCertSign,cRLSign")
        openssl("genpkey", "-algorithm", "RSA", "-out", cfg / "web-key.pem")
        csr = private_ca_dir / "web.csr"
        openssl("req", "-new", "-key", cfg / "web-key.pem", "-out", csr, "-subj", "/CN=localhost")
        extensions = private_ca_dir / "web.ext"
        extensions.write_text(
            "authorityKeyIdentifier=keyid:always\nsubjectKeyIdentifier=hash\nbasicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\n"
            "extendedKeyUsage=serverAuth\nsubjectAltName=DNS:localhost,IP:127.0.0.1\n"
        )
        openssl("x509", "-req", "-in", csr, "-CA", self.ca, "-CAkey", web_ca_key,
                "-set_serial", str(secrets.randbits(128)), "-out", cfg / "web.pem",
                "-days", 180, "-extfile", extensions)
        redemption_key = private_ca_dir / "redemption-ca-key.pem"
        openssl("genpkey", "-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256", "-out", redemption_key)
        openssl("req", "-x509", "-new", "-key", redemption_key, "-out", cfg / "redemption-ca.pem", "-days", 365,
                "-subj", "/CN=ZeroLoop Development Enrollment Server CA", "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "subjectKeyIdentifier=hash",
                "-addext", "keyUsage=critical,keyCertSign,cRLSign")
        self.issue_leaf("redemption", cfg / "redemption-ca.pem", redemption_key, "DNS:center,IP:127.0.0.1",
                        ["-algorithm", "EC", "-pkeyopt", "ec_paramgen_curve:P-256"])
        openssl("genpkey", "-algorithm", "ED25519", "-out", cfg / "binding-key.pem")
        openssl("pkey", "-in", cfg / "binding-key.pem", "-pubout", "-out", cfg / "binding-public.pem")
        key_dir = cfg / "hpke"
        key_dir.mkdir(mode=0o700)
        write(key_dir / "output.key", "")
        (key_dir / "output.key").write_bytes(secrets.token_bytes(32))
        openssl("genpkey", "-algorithm", "ED25519", "-out", cfg / "enroll-key.pem")
        openssl("req", "-x509", "-new", "-key", cfg / "enroll-key.pem", "-out", cfg / "enroll-ca.pem",
                "-days", 365, "-subj", "/CN=ZeroLoop Local Enrollment CA",
                "-addext", "basicConstraints=critical,CA:TRUE", "-addext", "subjectKeyIdentifier=hash",
                "-addext", "keyUsage=critical,keyCertSign,cRLSign")

        email, password = "dev@zeroloop.local", secrets.token_urlsafe(24)
        htpasswd = subprocess.check_output(
            ["htpasswd", "-nBi", "-C", "12", email], input=password + "\n", text=True
        )
        user_id = str(uuid.uuid4())
        # Dex v2.46.1 uses a base64url protobuf pair of user ID and connector ID.
        local_id = user_id.encode()
        subject = base64.urlsafe_b64encode(bytes([10, len(local_id)]) + local_id + b"\x12\x05local").decode().rstrip("=")
        owner = {"Issuer": self.issuer, "ID": subject}
        write_json(cfg / "login.json", {"email": email, "password": password})
        write_json(cfg / "dex.json", {
            "issuer": self.issuer, "storage": {"type": "memory"},
            "web": {"https": f"127.0.0.1:{self.base + 4}", "tlsCert": "/stack/web.pem", "tlsKey": "/stack/web-key.pem"},
            "oauth2": {"skipApprovalScreen": True}, "sessions": {"ssoSharedWithDefault": "none"},
            "enablePasswordDB": True,
            "staticPasswords": [{"email": email, "username": "dev", "userID": user_id, "hash": htpasswd.strip().split(":", 1)[1]}],
            "staticClients": [
                {"id": f"zeroloop-{role}-dev", "name": f"ZeroLoop {role.title()}", "secret": credentials[secret],
                 "redirectURIs": [origin + "/auth/callback"], **({"ssoSharedWith": [f"zeroloop-{other}-dev"]} if other else {})}
                for role, origin, secret, other in (
                    ("center", self.center, issuer_secret, "viewer"),
                    ("viewer", self.viewer, viewer_secret, "center"),
                    ("enrollment", self.enrollment, "ENROLLMENT_OIDC_SECRET", ""),
                )
            ],
        })
        listeners = {
            role: {"address": f"127.0.0.1:{self.base + offset}", "certificate": "/stack/center.pem", "key": "/stack/center-key.pem"}
            for offset, role in enumerate(("web", "executor", "enrollment", "worker"))
        }
        write_json(cfg / "center.json", {
            **listeners, "center_id": "local-center", "store_socket": "/runtime/store/store.sock",
            "web_origin": self.center, "viewer_origin": self.viewer,
            "executor_domain": "zeroloop.local", "executor_ca": "/stack/enroll-ca.pem",
            "enrollment_socket": "/runtime/enrollment-gateway/service.sock",
            "enrollment_upstream": "app:28450", "enrollment_admin_origin": self.enrollment,
            "oidc_issuer": self.issuer, "oidc_client_id": "zeroloop-center-dev",
            "oidc_client_secret_env": issuer_secret, "admins": [owner],
        })
        write_json(cfg / "enrollment.json", {
            "Directory": "/runtime/enrollment", "Socket": "/runtime/enrollment-gateway/service.sock",
            "KeyServiceSocket": "/runtime/keys/service.sock", "StoreSocket": "/runtime/enrollment-store/store.sock",
            "CA": "/stack/enroll-ca.pem", "CAKey": "/stack/enroll-key.pem", "TrustDomain": "zeroloop.local",
            "BindingKey": "/stack/binding-key.pem", "AdminOrigin": self.enrollment, "OIDCIssuer": self.issuer,
            "OIDCClientID": "zeroloop-enrollment-dev", "OIDCSecretEnv": "ENROLLMENT_OIDC_SECRET",
            "ApprovalTokenEnv": "KEY_SERVICE_AUTHORITY", "Admins": [owner],
            "Admin": {"Address": f"127.0.0.1:{self.base + 6}", "Certificate": "/stack/enrollment-admin.pem",
                      "Key": "/stack/enrollment-admin-key.pem"},
            "Redemption": {"Address": "0.0.0.0:28450", "Certificate": "/stack/redemption.pem",
                           "Key": "/stack/redemption-key.pem"},
        })
        write_json(cfg / "key-service.json", {
            "Socket": "/runtime/keys/service.sock", "State": "/runtime/keys/state.json",
            "StoreSocket": "/runtime/store/store.sock", "VaultAddress": "http://127.0.0.1:18200",
            "VaultKey": "zeroloop-final-output", "EdgeKeyDir": "/stack/hpke",
            "Callers": [
                {"Role": role, "TokenEnv": f"KEY_SERVICE_{role.upper()}", **({"Node": node} if node else {})}
                for role, node in (("worker", WORKER), ("authority", ""), ("viewer", ""))
            ],
        })
        return credentials

    def build(self):
        machine = subprocess.check_output(["docker", "info", "--format", "{{.Architecture}}"], text=True).strip()
        arch = {"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}.get(machine)
        if not arch:
            raise RuntimeError(f"Unsupported Docker architecture: {machine}")
        output = self.state / "bin"
        output.mkdir(exist_ok=True)
        target_env = dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH=arch)
        subprocess.run(["go", "build", "-o", str(output) + "/", "./cmd/..."], cwd=ROOT,
                       env=target_env, check=True)
        if read(self.config / "deployment.json")["fixture_model"]:
            subprocess.run(["go", "build", "-o", str(output / "edge-testfixture"), "./deploy/dev/testfixture"],
                           cwd=ROOT, env=target_env, check=True)

    def configure_join(self):
        # The loopback endpoint serves the host binary, not the Docker image.
        os_name = {"Darwin": "darwin", "Linux": "linux"}[os.uname().sysname]
        arch = {"aarch64": "arm64", "arm64": "arm64", "amd64": "amd64", "x86_64": "amd64"}[os.uname().machine]
        platform = f"{os_name}-{arch}"
        binary = self.state / "bin" / f"zeroloop-executor-{platform}"
        subprocess.run(["go", "build", "-o", binary, "./cmd/zeroloop-executor"], cwd=ROOT,
                       env=dict(os.environ, CGO_ENABLED="0", GOOS=os_name, GOARCH=arch), check=True)
        socket_path = "/runtime/enrollment-admin/api.sock"
        center = read(self.config / "center.json")
        center["enrollment_admin_socket"] = socket_path
        write_json(self.center_files / "center.json", center)
        enrollment = read(self.config / "enrollment.json")
        enrollment["CenterAdminSocket"] = socket_path
        origin = f"https://127.0.0.1:{self.base + 2}"
        enrollment["Join"] = {
            "Origin": origin, "Center": f"https://127.0.0.1:{self.base + 1}",
            "CenterCA": "/stack/web-ca.pem", "RenewalCA": "/stack/redemption-ca.pem",
            "ReleaseBase": origin + "/releases", "ReleaseDirectory": "/zeroloop-bin",
            "SHA256": {platform: hashlib.sha256(binary.read_bytes()).hexdigest()},
            "Workers": {WORKER: "/stack/worker/sign-public.pem"}, "WaitForWorkerKeys": True,
        }
        write_json(self.config / "enrollment.json", enrollment)

    def local_request(self, url, method, body=None, token=None):
        # The enrollment and Vault listeners are reachable from the app container.
        request = {"url": url, "method": method, "body": body, "token": token}
        response = self.compose(
            "exec", "-T", "app", "python", "/runner/local_request.py",
            input=json.dumps(request), text=True, stdout=subprocess.PIPE,
        )
        return json.loads(response.stdout) if response.stdout else None

    def vault(self, path, method="GET", body=None, token=None):
        return self.local_request(f"http://127.0.0.1:18200/v1/{path}", method, body, token)

    def unseal(self):
        for attempt in range(30):
            try:
                status = self.vault("sys/seal-status")
                break
            except subprocess.CalledProcessError:
                if attempt == 29:
                    raise
                time.sleep(1)
        recovery_file = self.state / "vault-recovery.json"
        if not status["initialized"]:
            recovery = self.vault("sys/init", "PUT", {"secret_shares": 1, "secret_threshold": 1})
            write_json(recovery_file, recovery)
        else:
            recovery = read(recovery_file)
        if status["sealed"]:
            status = self.vault("sys/unseal", "PUT", {"key": recovery["keys_base64"][0]})
            if status["sealed"]:
                raise RuntimeError("Vault is sealed")

        token_file = self.config / "vault-service-token"
        root_token = recovery["root_token"]
        if "transit/" not in self.vault("sys/mounts", token=root_token):
            self.vault("sys/mounts/transit", "POST", {"type": "transit"}, root_token)
        keys = ("zeroloop-final-output", WORKSPACE_STATE_KEY)
        if read(self.config / "deployment.json").get("image_model"):
            keys += (CHAT_IMAGES_KEY,)
        for key in keys:
            self.vault(f"transit/keys/{key}", "POST",
                       {"type": "aes256-gcm96", "derived": True, "exportable": False}, root_token)
        policy = "\n".join(f'path "transit/{op}/{key}" {{ capabilities = ["update"] }}'
                           for key in keys for op in ("encrypt", "decrypt"))
        self.vault("sys/policies/acl/zeroloop-dev-transit", "PUT", {"policy": policy}, root_token)
        if token_file.exists():
            return
        token = self.vault("auth/token/create", "POST", {
            "policies": ["zeroloop-dev-transit"], "no_default_policy": True, "ttl": "720h",
        }, root_token)
        write(token_file, token["auth"]["client_token"] + "\n")

    def browser(self):
        class LocalHTTPS(urllib.request.HTTPSHandler):
            def https_open(self, req):
                def connect(host, **kwargs):
                    conn = http.client.HTTPSConnection(host, **kwargs)
                    if conn.host == "enrollment.localhost":
                        conn._create_connection = lambda address, *args: socket.create_connection(("127.0.0.1", address[1]), *args)
                    return conn
                return self.do_open(connect, req, context=self._context)

        return urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            LocalHTTPS(context=ssl.create_default_context(cafile=self.ca)),
            urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()),
        )

    def login(self, browser, origin, allow_form):
        with browser.open(origin + "/auth/login", timeout=10) as response:
            page = response.geturl()
            if not page.startswith(self.issuer + "/"):
                return
            if not allow_form:
                raise RuntimeError("Viewer did not reuse the Dex session")
            form = LoginForm()
            form.feed(response.read().decode())
        if not form.action:
            raise RuntimeError("Missing Dex password form")
        credentials = read(self.config / "login.json")
        data = urllib.parse.urlencode({
            "login": credentials["email"], "password": credentials["password"], "remember_me": "on",
        }).encode()
        with browser.open(urllib.parse.urljoin(page, form.action), data, timeout=10) as response:
            if not response.geturl().startswith(origin + "/"):
                raise RuntimeError("Dex did not complete login")

    def provision(self):
        browser = self.browser()

        def call(path, value=None, origin=None, method=None):
            origin = origin or self.center
            data = json.dumps(value).encode() if value is not None else None
            req = urllib.request.Request(origin + path, data, {"Origin": origin, "Content-Type": "application/json"}, method=method)
            with browser.open(req, timeout=10) as response:
                return json.load(response)

        for attempt in range(30):
            try:
                self.login(browser, self.center, True)
                self.login(browser, self.viewer, False)
                break
            except (urllib.error.URLError, ConnectionError):
                if attempt == 29:
                    raise
                time.sleep(1)
        # Session responses may include profile fields such as verified email.
        owner = read(self.config / "center.json")["admins"][0]
        def matches_owner(session):
            return all(session.get(key) == owner[key] for key in ("Issuer", "ID"))

        if not matches_owner(call("/v1/session")) or not matches_owner(call("/v1/session", origin=self.viewer)):
            raise RuntimeError("Unexpected Center or Viewer login identity")

        def enrollment_form(path, values):
            req = urllib.request.Request(self.center + "/v1/admin/enrollment" + path, urllib.parse.urlencode(values).encode(),
                                         {"Origin": self.center, "Accept": "application/json"})
            with browser.open(req, timeout=10) as response:
                return json.load(response)

        output_key = self.compose("exec", "-T", "app", "/zeroloop-bin/zeroloop-executor", "hpke-keygen",
                                  "/stack/hpke/output.key", text=True, stdout=subprocess.PIPE).stdout.strip()
        enrollment_form("/output-key", {"public_key": output_key})

        worker = self.config / "worker"
        worker.mkdir(exist_ok=True, mode=0o700)
        if not (worker / "certificate.pem").exists():
            invite = enrollment_form("/invite", {"role": "worker", "node": WORKER})["Invite"]
            self.compose("exec", "-T", "app", "sh", "-c",
                         'mkdir -p /runtime/workers/bootstrap; exec /zeroloop-bin/zeroloop-worker redeem "$@"',
                         "redeem", "-enroll-url", "https://center:28445", "-ca", "/stack/redemption-ca.pem",
                         "-invite-id", invite["ID"], "-out-dir", "/runtime/workers/bootstrap",
                         input=invite["Token"], text=True)
            for name in ("key.pem", "sign-key.pem", "certificate.pem"):
                data = self.compose("exec", "-T", "app", "cat", f"/runtime/workers/bootstrap/{name}",
                                    stdout=subprocess.PIPE).stdout
                (worker / name).write_bytes(data)
        openssl("pkey", "-in", worker / "sign-key.pem", "-pubout", "-out", self.edge_files / "sign-public.pem")
        shutil.copyfile(self.edge_files / "sign-public.pem", worker / "sign-public.pem")
        write_json(self.edge_files / "trust.json", {
            "workers": [{"worker_id": WORKER, "sign_public_key": "sign-public.pem"}],
        })

        def executor_invite():
            return enrollment_form("/invite", {"role": "executor", "node": EXECUTOR, "name": "local-dev-executor"})["Invite"]

        if self.host:
            self.host.start(executor_invite)
            def host_online():
                after = ""
                while True:
                    page = call("/v1/admin/executors?" + urllib.parse.urlencode({"after": after}))
                    for node in page["items"]:
                        if node["id"] == EXECUTOR:
                            return node["online"]
                    after = page.get("next")
                    if not after:
                        return False

            for _ in range(60):
                if host_online():
                    break
                time.sleep(.5)
            else:
                raise RuntimeError(f"Host Executor failed to connect. Check {self.host.root / 'executor.log'}")
        else:
            existing = self.compose("exec", "-T", "executor", "sh", "-c",
                                    'test ! -f /runtime/executor/certificate.pem || printf ready',
                                    text=True, stdout=subprocess.PIPE).stdout
            if not existing:
                invite = executor_invite()
                self.compose("exec", "-T", "executor", "/zeroloop-bin/zeroloop-executor", "redeem",
                             "-enroll-url", "https://center:28445", "-ca", "/stack/redemption-ca.pem",
                             "-invite-id", invite["ID"], "-out-dir", "/runtime/executor",
                             input=invite["Token"], text=True)

        workspace_api = f"/v1/workspaces/{WORKSPACE}/agents"
        if not any(item["id"] == WORKSPACE for item in call("/v1/workspaces")):
            call("/v1/workspaces", {"id": WORKSPACE})
        if (self.config / "llm-catalog.json").exists():
            print("Create a personal LLM profile and an agent in Workspaces.")
            return
        new_agent = not any(item["agent_id"] == AGENT for item in call(workspace_api))
        if new_agent:
            call(workspace_api, {"id": AGENT, "name": "development-agent"})
        # Never bootstrap Shell access for real model deployments or restore revoked grants.
        if read(self.config / "deployment.json")["fixture_model"] and call("/v1/admin/policy")["revision"] == 0:
            grant = {"action": "create", "delegation": {
                "user": {k: owner[k] for k in ("Issuer", "ID")}, "executor_id": EXECUTOR, "operation": "shell"}}
            for attempt in range(12):
                try:
                    result = call("/v1/admin/policy/delegation", grant)
                    break
                except urllib.error.HTTPError as exc:
                    if exc.code != 403 or attempt == 11:
                        raise
                    time.sleep(1)
            call(f"{workspace_api}/{AGENT}/executor-access", {"executor_id": EXECUTOR, "operation": "shell",
                 "enabled": True, "expected": result["revision"]}, method="PATCH")
        print("Center and Viewer OIDC verified. Development workspace and node credentials are ready.")

    def up(self, model_path, worker_dev=False, migrate_worker_state=False, chat_images=False, catalog_path=None):
        self.prepare(model_path, worker_dev, migrate_worker_state, chat_images, catalog_path)
        self.build()
        self.configure_join()
        if self.host:
            self.host.prepare(ROOT)
        services = ["app", "center", "dex", "vault"] if self.host else []
        self.compose("up", "-d", "--build", "--force-recreate", *services)
        self.unseal()
        self.provision()
        self.compose("ps")
        print(f"Center  {self.center}/app/workspaces")
        print(f"Viewer  {self.viewer}/")
        print(f"Enrollment  {self.center}/app/admin/enrollment")
        print(f"Local installer CA  {self.config / 'redemption-ca.pem'}")
        print(f"Login   {self.config / 'login.json'}")
        print(f"CA      {self.ca}")


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("up", "down", "status", "unseal"))
    parser.add_argument("--state-dir", type=Path, default=Path.home() / ".local/state/zeroloop-compose")
    parser.add_argument("--project", default="zeroloop-dev")
    parser.add_argument("--port-base", type=int, default=19443)
    parser.add_argument("--model-config", type=Path, help="Legacy Agent configuration")
    parser.add_argument("--llm-catalog", type=Path, help="Enable personal profiles for approved models")
    parser.add_argument("--host-executor", type=Path, metavar="DIR",
                        help="run Executor as your macOS user in DIR (remembered for this project)")
    parser.add_argument("--chat-images", action="store_true",
                        help="enable encrypted chat and approve the configured model for images")
    worker_mode = parser.add_mutually_exclusive_group()
    worker_mode.add_argument("--worker-dev", action="store_true", help="run Worker -dev with plaintext state")
    worker_mode.add_argument("--migrate-worker-state", action="store_true", help="convert existing Worker state to ciphertext")
    args = parser.parse_args()
    if not 19000 <= args.port_base <= 26990 or not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", args.project):
        parser.error("Use a port base from 19000 to 26990 and a valid Compose project name")
    stack = Stack(args.state_dir.expanduser().resolve(), args.project, args.port_base)
    try:
        state_file = stack.config / "deployment.json"
        saved_dir = read(state_file).get("host_executor_dir") if state_file.exists() else None
        if args.host_executor and args.command != "up":
            parser.error("--host-executor is only available with up")
        if args.chat_images and args.command != "up":
            parser.error("--chat-images is only available with up")
        if args.host_executor or saved_dir:
            stack.host = HostExecutor(stack, args.host_executor or saved_dir)
        if args.command == "up":
            legacy = args.model_config or (None if args.llm_catalog else Path.home() / ".codex/config.toml")
            stack.up(legacy.expanduser() if legacy else None, args.worker_dev, args.migrate_worker_state,
                     args.chat_images or bool(args.llm_catalog), args.llm_catalog.expanduser() if args.llm_catalog else None)
        else:
            deployment = read(stack.config / "deployment.json")
            if deployment["project"] != args.project or deployment["browser_ports"][0] != args.port_base:
                raise RuntimeError("Use the original project and ports with this state directory")
            if args.command == "unseal":
                stack.unseal()
            else:
                if stack.host:
                    if args.command == "down":
                        stack.host.stop()
                    else:
                        print(f"Native Executor loaded={stack.host.loaded()} directory={stack.host.workdir}")
                stack.compose("ps" if args.command == "status" else "down")
    except (KeyError, OSError, ValueError, RuntimeError, subprocess.CalledProcessError) as exc:
        sys.exit(f"ZeroLoop development stack: {exc}")


if __name__ == "__main__":
    main()
