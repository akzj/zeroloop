#!/usr/bin/env python3
"""Build and run a private ZeroLoop development stack with Docker Compose."""

import argparse
import base64
import http.cookiejar
import json
import os
import re
import secrets
import ssl
import subprocess
import sys
import time
import tomllib
import urllib.error
import urllib.parse
import urllib.request
import uuid
from html.parser import HTMLParser
from pathlib import Path

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
WORKSPACE = "dev-workspace"
AGENT = "dev-agent"
WORKER = "dev-worker"
EXECUTOR = "dev-executor"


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
        self.ca = self.config / "web-ca.pem"
        self.compose_env = dict(
            os.environ,
            ZEROLOOP_DEV_STATE=str(state),
            ZEROLOOP_DEV_PORT_BASE=str(base),
            ZEROLOOP_DEV_DEX_PORT=str(base + 4),
            ZEROLOOP_DEV_VIEWER_PORT=str(base + 5),
            ZEROLOOP_DEV_UID=str(os.getuid()),
            ZEROLOOP_DEV_GID=str(os.getgid()),
        )

    def compose(self, *args, **kwargs):
        return subprocess.run(
            ["docker", "compose", "-f", str(HERE / "compose.yaml"), "-p", self.project, *args],
            env=self.compose_env, check=True, **kwargs,
        )

    def prepare(self, model_path):
        self.state.mkdir(parents=True, exist_ok=True, mode=0o700)
        if self.state.stat().st_mode & 0o077:
            raise RuntimeError(f"Development state must be private: chmod 700 {self.state}")
        self.config.mkdir(exist_ok=True, mode=0o700)
        model = tomllib.loads(model_path.read_text())
        provider_name = model.get("model_provider")
        provider = model.get("model_providers", {}).get(provider_name, {})
        if not model.get("model") or not provider.get("base_url") or provider.get("wire_api") != "responses":
            raise RuntimeError("The model config must select a custom Responses provider with a base_url")
        key_env = provider.get("env_key")
        if key_env and not os.environ.get(key_env):
            raise RuntimeError(f"Set the model credential environment variable {key_env}")

        deployment_path = self.config / "deployment.json"
        if deployment_path.exists():
            deployment = read(deployment_path)
            if deployment["browser_ports"][0] != self.base or deployment["project"] != self.project:
                raise RuntimeError("Use the original project and ports with this state directory")
            credentials = read(self.config / "secrets.json")
            old_key = deployment["model_key_env"]
            if old_key and old_key != key_env:
                credentials.pop(old_key, None)
        else:
            credentials = self.initialize_config()
        if key_env:
            credentials[key_env] = os.environ[key_env]

        # Keep only the fields consumed by Worker, even when reading a full Codex config.
        fields = ("model", "model_reasoning_effort", "model_context_window", "model_auto_compact_token_limit")
        lines = [f"{name} = {json.dumps(model[name])}" for name in fields if name in model]
        lines += ['model_provider = "dev"', "", "[model_providers.dev]"]
        lines += [f"{name} = {json.dumps(provider[name])}" for name in ("base_url", "wire_api", "env_key") if name in provider]
        write(self.config / "model.toml", "\n".join(lines) + "\n")
        write_json(self.config / "secrets.json", credentials)
        write_json(deployment_path, {
            "project": self.project,
            "browser_ports": [self.base, self.base + 4, self.base + 5],
            "viewer_listen": f"127.0.0.1:{self.base + 5}",
            "model_key_env": key_env,
        })

    def initialize_config(self):
        cfg = self.config
        issuer_secret = "CENTER_OIDC_SECRET"
        viewer_secret = "ZEROLOOP_VIEWER_OIDC_SECRET"
        roles = ("worker", "executor", "viewer")
        credentials = {name: secrets.token_urlsafe(32) for name in (
            issuer_secret, viewer_secret, *(f"KEY_SERVICE_{role.upper()}" for role in roles)
        )}

        private_ca_dir = self.state / "pki"
        private_ca_dir.mkdir(exist_ok=True, mode=0o700)
        web_ca_key = private_ca_dir / "web-ca-key.pem"
        openssl("genpkey", "-algorithm", "RSA", "-out", web_ca_key)
        openssl("req", "-x509", "-new", "-key", web_ca_key, "-out", self.ca,
                "-days", 365, "-subj", "/CN=ZeroLoop Local Development CA",
                "-addext", "keyUsage=critical,keyCertSign,cRLSign")
        openssl("genpkey", "-algorithm", "RSA", "-out", cfg / "web-key.pem")
        csr = private_ca_dir / "web.csr"
        openssl("req", "-new", "-key", cfg / "web-key.pem", "-out", csr, "-subj", "/CN=localhost")
        extensions = private_ca_dir / "web.ext"
        extensions.write_text(
            "basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature,keyEncipherment\n"
            "extendedKeyUsage=serverAuth\nsubjectAltName=DNS:localhost,IP:127.0.0.1\n"
        )
        openssl("x509", "-req", "-in", csr, "-CA", self.ca, "-CAkey", web_ca_key,
                "-set_serial", str(secrets.randbits(128)), "-out", cfg / "web.pem",
                "-days", 180, "-extfile", extensions)
        openssl("genpkey", "-algorithm", "ED25519", "-out", cfg / "enroll-key.pem")
        openssl("req", "-x509", "-new", "-key", cfg / "enroll-key.pem", "-out", cfg / "enroll-ca.pem",
                "-days", 365, "-subj", "/CN=ZeroLoop Local Enrollment CA",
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
                 "redirectURIs": [origin + "/auth/callback"], "ssoSharedWith": [f"zeroloop-{other}-dev"]}
                for role, origin, secret, other in (
                    ("center", self.center, issuer_secret, "viewer"),
                    ("viewer", self.viewer, viewer_secret, "center"),
                )
            ],
        })
        listeners = {
            role: {"address": f"127.0.0.1:{self.base + offset}", "certificate": "/stack/web.pem", "key": "/stack/web-key.pem"}
            for offset, role in enumerate(("web", "executor", "enrollment", "worker"))
        }
        write_json(cfg / "center.json", {
            **listeners, "center_id": "local-center", "store_socket": "/runtime/store/store.sock",
            "notify_socket": "/runtime/notify/notify.sock", "web_origin": self.center, "viewer_origin": self.viewer,
            "executor_domain": "zeroloop.local", "executor_ca": "/stack/enroll-ca.pem",
            "enrollment_ca": "/stack/enroll-ca.pem", "enrollment_ca_key": "/stack/enroll-key.pem",
            "oidc_issuer": self.issuer, "oidc_client_id": "zeroloop-center-dev",
            "oidc_client_secret_env": issuer_secret, "admins": [owner],
        })
        write_json(cfg / "key-service.json", {
            "Socket": "/runtime/keys/service.sock", "State": "/runtime/keys/state.json",
            "StoreSocket": "/runtime/store/store.sock", "VaultAddress": "http://127.0.0.1:18200",
            "VaultKey": "zeroloop-final-output", "Workspaces": {WORKSPACE: {"Owner": owner, "Worker": WORKER}},
            "Callers": [
                {"Role": role, "TokenEnv": f"KEY_SERVICE_{role.upper()}", **({"Node": node} if node else {})}
                for role, node in (("worker", WORKER), ("executor", EXECUTOR), ("viewer", ""))
            ],
        })
        write_json(cfg / "tasks.json", {
            "tasks": {"hello": {"argv": ["/bin/echo", "ZeroLoop development environment"],
                                "dir": "/runtime/tasks", "timeout_seconds": 10}},
        })
        return credentials

    def build(self):
        machine = subprocess.check_output(["docker", "info", "--format", "{{.Architecture}}"], text=True).strip()
        arch = {"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}.get(machine)
        if not arch:
            raise RuntimeError(f"Unsupported Docker architecture: {machine}")
        output = self.state / "bin"
        output.mkdir(exist_ok=True)
        subprocess.run(["go", "build", "-o", str(output) + "/", "./cmd/..."], cwd=ROOT,
                       env=dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH=arch), check=True)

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
        if token_file.exists():
            return
        root_token = recovery["root_token"]
        if "transit/" not in self.vault("sys/mounts", token=root_token):
            self.vault("sys/mounts/transit", "POST", {"type": "transit"}, root_token)
        key = "zeroloop-final-output"
        self.vault(f"transit/keys/{key}", "POST",
                   {"type": "aes256-gcm96", "derived": True, "exportable": False}, root_token)
        policy = "\n".join(f'path "transit/{op}/{key}" {{ capabilities = ["update"] }}'
                           for op in ("encrypt", "decrypt"))
        self.vault("sys/policies/acl/zeroloop-dev-transit", "PUT", {"policy": policy}, root_token)
        token = self.vault("auth/token/create", "POST", {
            "policies": ["zeroloop-dev-transit"], "no_default_policy": True, "ttl": "720h",
        }, root_token)
        write(token_file, token["auth"]["client_token"] + "\n")

    def browser(self):
        return urllib.request.build_opener(
            urllib.request.ProxyHandler({}),
            urllib.request.HTTPSHandler(context=ssl.create_default_context(cafile=self.ca)),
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

        def call(path, value=None, origin=None):
            origin = origin or self.center
            data = json.dumps(value).encode() if value is not None else None
            req = urllib.request.Request(origin + path, data, {"Origin": origin, "Content-Type": "application/json"})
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
        owner = call("/v1/session")
        if owner != read(self.config / "center.json")["admins"][0] or call("/v1/session", origin=self.viewer) != owner:
            raise RuntimeError("Unexpected Center or Viewer login identity")

        worker = self.config / "worker"
        worker.mkdir(exist_ok=True)
        if not (worker / "certificate.pem").exists():
            creds = call("/v1/admin/workers", {"id": WORKER})
            write(worker / "key.pem", creds["key_pem"])
            write(worker / "sign-key.pem", creds["sign_key_pem"])
            write(worker / "certificate.pem", creds["certificate_pem"])
        if not (worker / "trust.json").exists():
            openssl("pkey", "-in", worker / "sign-key.pem", "-pubout", "-out", worker / "sign-public.pem")
            write_json(worker / "trust.json", {
                "workers": [{"worker_id": WORKER, "sign_public_key": "sign-public.pem"}],
            })

        executor = self.config / "executor"
        executor.mkdir(exist_ok=True)
        if not (executor / "certificate.pem").exists():
            key = executor / "key.pem"
            if not key.exists():
                openssl("genpkey", "-algorithm", "ED25519", "-out", key)
            invite_path = executor / "invite.json"
            if invite_path.exists() and time.time() - invite_path.stat().st_mtime < 300:
                invite = read(invite_path)
            else:
                invite = call("/v1/admin/executor/invites", {
                    "executor_id": EXECUTOR, "name": "local-dev-executor", "expires_in_seconds": 300,
                })
                write_json(invite_path, invite)
            csr = subprocess.check_output(["openssl", "req", "-new", "-key", str(key), "-subj", f"/CN={EXECUTOR}", "-outform", "DER"])
            response = self.local_request(
                f"https://127.0.0.1:{self.base + 2}/v1/executor/enrollment/redeem", "POST",
                {"invitation_id": invite["ID"], "token": invite["Token"], "csr_der": base64.b64encode(csr).decode()},
            )
            write(executor / "certificate.pem", ssl.DER_cert_to_PEM_cert(base64.b64decode(response["certificate_der"])))
            invite_path.unlink()

        workspace_api = f"/v1/workspaces/{WORKSPACE}/agents"
        if not any(item["id"] == WORKSPACE for item in call("/v1/workspaces")):
            call("/v1/workspaces", {"id": WORKSPACE})
        if not any(item["agent_id"] == AGENT for item in call(workspace_api)):
            call(workspace_api, {"id": AGENT, "name": "development-agent"})
        try:
            call("/v1/admin/policy", {"previous": 0, "grants": [{
                "request": {"User": owner, "WorkspaceID": WORKSPACE, "AgentID": AGENT,
                            "ExecutorID": EXECUTOR, "Operation": "task"},
                "user_allows": True, "agent_allows": True, "executor_allows": True,
            }]})
        except urllib.error.HTTPError as exc:
            if exc.code != 409:
                raise
        print("Center and Viewer OIDC verified. Development workspace and node credentials are ready.")

    def up(self, model_path):
        self.prepare(model_path)
        self.build()
        self.compose("up", "-d", "--force-recreate")
        self.unseal()
        self.provision()
        self.compose("ps")
        print(f"Center  {self.center}/app/workspaces")
        print(f"Viewer  {self.viewer}/")
        print(f"Login   {self.config / 'login.json'}")
        print(f"CA      {self.ca}")


def main():
    os.umask(0o077)
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("up", "down", "status", "unseal"))
    parser.add_argument("--state-dir", type=Path, default=Path.home() / ".local/state/zeroloop-compose")
    parser.add_argument("--project", default="zeroloop-dev")
    parser.add_argument("--port-base", type=int, default=19443)
    parser.add_argument("--model-config", type=Path, default=Path.home() / ".codex/config.toml")
    args = parser.parse_args()
    if not 19000 <= args.port_base <= 26990 or not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", args.project):
        parser.error("Use a port base from 19000 to 26990 and a valid Compose project name")
    stack = Stack(args.state_dir.expanduser().resolve(), args.project, args.port_base)
    try:
        if args.command == "up":
            stack.up(args.model_config.expanduser())
        else:
            deployment = read(stack.config / "deployment.json")
            if deployment["project"] != args.project or deployment["browser_ports"][0] != args.port_base:
                raise RuntimeError("Use the original project and ports with this state directory")
            if args.command == "unseal":
                stack.unseal()
            else:
                stack.compose("ps" if args.command == "status" else "down")
    except (KeyError, OSError, ValueError, RuntimeError, subprocess.CalledProcessError) as exc:
        sys.exit(f"ZeroLoop development stack: {exc}")


if __name__ == "__main__":
    main()
