#!/usr/bin/env python3
"""Run the isolated Executor flow against the real Compose services."""

import argparse
import json
import os
import subprocess
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from pathlib import Path

from dev import AGENT, WORKSPACE, Stack


def wait_for(check, description, timeout=35):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        value = check()
        if value:
            return value
        time.sleep(0.2)
    raise RuntimeError(f"timed out waiting for {description}")


def send_text(stack, request, base, message_id, text):
    scope = {"workspace_id": WORKSPACE, "agent_id": AGENT, "id": message_id}
    key = json.loads(request(stack.viewer, "/v1/image-keys", {"scope": scope, "count": 0, "format": 4}))
    # Exercise the same encrypted text path as the browser, keeping grants off argv.
    bundle = subprocess.check_output(["node", "--experimental-strip-types", "--input-type=module", "-e", """
import { sealImages } from './web/src/imageBundle.ts'
import { readFileSync } from 'node:fs'
const args = JSON.parse(readFileSync(0, 'utf8'))
process.stdout.write(JSON.stringify(await sealImages(...args)))
"""], cwd=Path(__file__).resolve().parents[2], input=json.dumps([key, WORKSPACE, AGENT, message_id, text, []]), text=True)
    return request(stack.center, base + "/messages", {"id": message_id, **json.loads(bundle)})


def verify(stack):
    browser = stack.browser()
    stack.login(browser, stack.center, True)
    stack.login(browser, stack.viewer, False)

    def request(origin, path, value=None, forms=False):
        data = None
        content_type = "application/json"
        if value is not None:
            if forms:
                data = urllib.parse.urlencode(value).encode()
                content_type = "application/x-www-form-urlencoded"
            else:
                data = json.dumps(value).encode()
        req = urllib.request.Request(origin + path, data, {"Origin": stack.center if path == "/v1/image-keys" else origin, "Content-Type": content_type})
        with browser.open(req, timeout=10) as response:
            return response.read()

    def exec_edge(*args, **kwargs):
        return stack.compose("exec", "-T", "executor", *args, text=True, stdout=subprocess.PIPE, **kwargs).stdout

    def fixture(action, job_id):
        return stack.compose("exec", "-T", "app", "/zeroloop-bin/edge-testfixture", action, job_id,
                             text=True, stdout=subprocess.PIPE).stdout

    def send(message_id, text):
        send_text(stack, request, base, message_id, text)

    def job_call(marker):
        send(marker, f"ZL_EDGE_RUN_{marker}")

    def jobs():
        return json.loads(request(stack.center, "/v1/jobs"))["jobs"]

    def new_job(previous):
        return next((job for job in jobs() if job["spec"]["id"] not in previous), None)

    def job(id):
        return json.loads(request(stack.center, f"/v1/jobs/{id}"))

    def cli(action, token, job_id=None):
        args = ["log-access", action, "-url", "https://center:28444", "-ca", "/stack/web-ca.pem",
                "-cert", "/runtime/executor/certificate.pem", "-tls-key", "/runtime/executor/key.pem",
                "-ticket", token, "-key", f"/runtime/executor/{token}.key"]
        if job_id:
            args.extend(["-job", job_id, "-purpose", "e2e encrypted output"])
        return exec_edge("/zeroloop-bin/zeroloop-executor", *args)

    def signal_service(service, sig):
        return stack.compose("exec", "-T", "app", "python", "-c", """
import os, signal
from pathlib import Path
import sys
for cmd in Path('/proc').glob('[0-9]*/cmdline'):
    try:
        executable = cmd.read_bytes().split(b'\x00')[0]
    except FileNotFoundError:
        continue
    if executable == ('/zeroloop-bin/zeroloop-' + sys.argv[1]).encode():
        os.kill(int(cmd.parent.name), getattr(signal, sys.argv[2]))
        print(cmd.parent.name)
        break
else:
    raise SystemExit('service process not found')
""".replace("\x00", "\\x00"), service, sig, text=True, stdout=subprocess.PIPE).stdout.strip()

    def workspace_edk_hash(marker):
        return stack.compose("exec", "-T", "app", "python", "-c", """
import base64
import hashlib
import json
import sys
from pathlib import Path
workspace = sys.argv[1]
root = Path("/runtime/workers/runtime")
directory = root / "workspaces" / hashlib.sha256(workspace.encode()).hexdigest()
manifest = json.loads((directory / "workspace-key.json").read_bytes())
assert manifest["workspace"] == workspace
edk = base64.b64decode(manifest["edk"])
assert edk.startswith(b"vault:v")
records = [path for path in directory.glob("*.json") if path.name != "workspace-key.json"]
assert records
for path in [*records, root / "inbox" / (workspace + ".json")]:
    raw = path.read_bytes()
    assert sys.argv[2].encode() not in raw, path
    assert json.loads(raw)["sealed"], path
print(hashlib.sha256(edk).hexdigest())
""", WORKSPACE, marker, text=True, stdout=subprocess.PIPE).stdout.strip()

    def verify_final(marker, id):
        final = wait_for(lambda: (item := job(id))["state"] == "finished" and item, "finished job")
        assert final["result"]["exit_code"] == 0, final
        assert final["result"]["logs_ref"] == id + "-logs", final
        output = f"snapshot-{marker}\nfinal-{marker}\n".encode()
        path = f"/jobs/{WORKSPACE}/{AGENT}/{id}"
        assert request(stack.viewer, path) == output
        assert f"echo snapshot-{marker}".encode() in request(stack.viewer, path + "/input")
        assert exec_edge("cat", f"/runtime/tasks/{marker}.count") == "run\n"
        return output

    # Verify the edge container can locate Center and has no internal services or keys mounted.
    exec_edge("python", "-c", """
import socket
from pathlib import Path
socket.create_connection(('center', 28444), timeout=3).close()
try:
    socket.getaddrinfo('app', 28450)
except socket.gaierror:
    pass
else:
    raise SystemExit('internal app is reachable from the edge namespace')
for path in ('/runtime/keys/service.sock', '/stack/enroll-key.pem', '/stack/secrets.json'):
    assert not Path(path).exists(), path
""")

    marker = uuid.uuid4().hex[:12]
    previous = {item["spec"]["id"] for item in jobs()}
    base = f"/v1/workspaces/{WORKSPACE}/agents/{AGENT}"
    def control(action):
        return json.loads(request(stack.center, base + "/" + action, None if action == "status" else {}))

    # The first inbox message binds this workspace to its Worker.
    send("warmup", "Wait for the next message.")
    def idle():
        snap = control("status")
        return snap["state"] == "idle" and snap.get("total_tokens") == 40
    wait_for(idle, "idle Agent")
    # The Worker cannot acknowledge until it continues. The Center must
    # immediately close ingress, without declaring a completed archive.
    catalog = f"/v1/workspaces/{WORKSPACE}/agents"
    def lifecycle():
        return next(a for a in json.loads(request(stack.center, catalog + "?lifecycle=all"))
                    if a["agent_id"] == AGENT)["lifecycle"]
    signal_service("worker", "SIGSTOP")
    try:
        assert control("archive")["lifecycle"] == "archiving"
        assert lifecycle() == "archiving"
        assert all(a["agent_id"] != AGENT for a in json.loads(request(stack.center, catalog)))
    finally:
        signal_service("worker", "SIGCONT")
    wait_for(lambda: lifecycle() == "archived", "archive acknowledgement")
    page = json.loads(request(stack.center, "/v1/archived-agents?workspace_id=" + WORKSPACE))
    assert any(a["agent_id"] == AGENT and a["archived_at"] for a in page["items"])
    assert json.loads(request(stack.center, base + "/messages"))
    assert control("unarchive")["lifecycle"] == "restoring"
    wait_for(lambda: lifecycle() == "active", "unarchive acknowledgement")
    assert control("status")["state"] == "stopped"
    print("Durable archive, history and stopped restore passed", flush=True)
    assert control("stop")["state"] == "stopped"
    assert control("stop")["state"] == "stopped"
    job_call(marker)
    wait_for(lambda: control("status")["pending"] == 1, "paused mailbox")
    paused = control("status")
    assert paused["state"] == "stopped" and not new_job(previous)
    signal_service("worker", "SIGTERM")
    def restored():
        current = control("status")
        return (current["state"] == "stopped" and current["pending"] == 1
                and current["instance"] != paused["instance"])
    wait_for(restored, "durable stop after Worker restart")
    assert control("resume")["state"] in ("idle", "thinking", "responding", "executing", "compacting")
    first = wait_for(lambda: new_job(previous), "submitted job")
    first_id = first["spec"]["id"]
    wait_for(lambda: job(first_id).get("output_bytes"), "running output snapshot")
    assert f"snapshot-{marker}" in fixture("snapshot", first_id)
    result = verify_final(marker, first_id)
    observe = lambda: stack.compose("exec", "-T", "app", "sh", "-c", "cat /runtime/fixture-observations 2>/dev/null || true",
                                    text=True, stdout=subprocess.PIPE).stdout
    wait_for(lambda: f"final-{marker}" in observe(), "Worker receipt of decrypted output")
    edk_hash = workspace_edk_hash(marker)

    ticket = "test-" + marker
    cli("submit", ticket, first_id)
    assert ticket.encode() in request(stack.viewer, "/")
    request(stack.viewer, "/approvals", {"ticket": ticket, "decision": "approve"}, forms=True)
    assert cli("collect", ticket).encode() == result

    # Reopen the same Workspace after a Worker restart.
    worker_pid = signal_service("worker", "SIGTERM")
    wait_for(lambda: stack.compose("exec", "-T", "app", "sh", "-c",
                                   'test -d "/proc/$1" || printf stopped', "worker", worker_pid,
                                   text=True, stdout=subprocess.PIPE).stdout, "old Worker exit")
    outage = uuid.uuid4().hex[:12]
    previous.add(first_id)
    job_call(outage)
    second = wait_for(lambda: new_job(previous), "second submitted job")
    second_id = second["spec"]["id"]
    wait_for(lambda: job(second_id).get("output_bytes"), "output before Key Service outage")
    # Suspend only Key Service after the second task has launched and published output.
    signal_service("key-service", "SIGSTOP")
    try:
        wait_for(lambda: job(second_id)["state"] == "finished", "completion while Key Service is stopped")
    finally:
        signal_service("key-service", "SIGCONT")
    verify_final(outage, second_id)
    assert workspace_edk_hash(outage) == edk_hash

    # Recreate a pending acknowledgment using the already persisted immutable envelope.
    # A restart must recover the same Dispatch without rerunning the child.
    exec_edge("sh", "-c", 'cat > "/runtime/outbox/$1.json"', "outbox", second_id,
              input=fixture("recover-record", second_id))
    # Rotate the node's input key, retain the previous private key and restart.
    before_rotation = fixture("binding", "dev-executor")
    exec_edge("sh", "-c", "mv /runtime/executor/current.key /runtime/executor/previous.key")
    stack.compose("restart", "executor")
    wait_for(lambda: exec_edge("sh", "-c", "test ! -f /runtime/executor/current.key || printf ready"), "rotated key")
    wait_for(lambda: exec_edge("sh", "-c", 'test -f "/runtime/outbox/$1.json" || printf recovered',
                               "outbox", second_id), "replayed persisted result")
    assert exec_edge("cat", f"/runtime/tasks/{outage}.count") == "run\n"
    wait_for(lambda: fixture("binding", "dev-executor") != before_rotation, "new signed input key")
    for action, expected in (("FILEGET", b"1\trun\n"), ("FILEEDIT", b"- un\n+ ited\n")):
        previous = {item["spec"]["id"] for item in jobs()}
        send(uuid.uuid4().hex, f"ZL_EDGE_{action}_{outage}")
        file_id = wait_for(lambda: new_job(previous), action)["spec"]["id"]
        result = wait_for(lambda: (j := job(file_id))["state"] == "finished" and j, action + " result")
        path = f"/jobs/{WORKSPACE}/{AGENT}/{file_id}"
        content = request(stack.viewer, path)
        assert result["result"]["exit_code"] == 0 and expected in content, content[:300]
        assert outage not in json.dumps(result)

        def completed_call():
            calls = json.loads(request(stack.center, base + "/tool-calls"))
            return next((item for item in calls if item.get("job_id") == file_id
                         and item["state"] == "completed" and item.get("job_state") == "finished"), None)

        call = wait_for(completed_call, "file tool trace")
        trace, job_trace = call["trace"], call["job_trace"]
        assert trace["model"] > 0 and trace["tool"] > 0 and trace["receipt"] > 0, trace
        assert all(trace[key]["total"] > 0 for key in ("history", "lookup", "submit", "read")), trace
        assert job_trace["finish"] >= job_trace["ack"] > 0, job_trace
        assert all(job_trace["executor"][key] > 0 for key in ("prepare", "execute", "seal")), job_trace
        assert trace["submit"]["store"] > 0 and job_trace["executor"]["upload"]["store"] > 0
        print(action, "trace (ns)", trace, job_trace, flush=True)
    assert exec_edge("cat", f"/runtime/tasks/{outage}.count") == "edited\n"
    print("Encrypted read_file and edit_file passed", flush=True)
    # User controls are independent of model tools. Preserve captured output and
    # distinguish a cancellation request from an acknowledged process exit.
    for combined in (False, True):
        previous = {item["spec"]["id"] for item in jobs()}
        marker = uuid.uuid4().hex[:12]
        send(marker, f"ZL_EDGE_PROGRESS_{marker}")
        active = wait_for(lambda: new_job(previous), "active job")
        ident = active["spec"]["id"]
        wait_for(lambda: job(ident).get("output_bytes"), "cancellable snapshot")
        page = json.loads(request(stack.center, base + "/jobs?after="))
        assert any(j["id"] == ident for j in page["jobs"])
        assert marker not in json.dumps(page)
        path = base + "/jobs/" + ident
        for wrong in (base.replace(WORKSPACE, "other-workspace"), base.replace(AGENT, "other-agent")):
            try:
                request(stack.center, wrong + "/jobs/" + ident + "/cancel", {})
            except urllib.error.HTTPError as exc:
                assert exc.code == 404, exc
            else:
                raise AssertionError("wrong scope could cancel a job")
        if combined:
            response = control("stop-and-cancel")
            assert response["stopped"] and response["confirmed"], response
        else:
            for _ in range(2):
                assert json.loads(request(stack.center, path + "/cancel", {}))["cancel_requested"]
        final = wait_for(lambda: (j := job(ident))["state"] == "finished" and j, "cancel confirmation")
        assert final["result"].get("cancelled") and final["result"]["exit_code"] == 130, final
        assert json.loads(request(stack.center, path))["cancelled"]
        output = request(stack.viewer, f"/jobs/{WORKSPACE}/{AGENT}/{ident}")
        assert f"progress-{marker}".encode() in output and f"final-{marker}".encode() not in output
        assert exec_edge("cat", f"/runtime/tasks/{marker}.count") == "run\n"
        assert f"progress-{marker}".encode() not in request(stack.center, base + "/messages")
    assert control("status")["state"] == "stopped"
    control("resume")
    previous = {item["spec"]["id"] for item in jobs()}
    marker = uuid.uuid4().hex[:12]
    send(marker, f"ZL_EDGE_PROGRESS_{marker}")
    ident = wait_for(lambda: new_job(previous), "third active job")["spec"]["id"]
    wait_for(lambda: job(ident).get("output_bytes"), "snapshot before Worker suspension")
    signal_service("worker", "SIGSTOP")
    try:
        response = control("stop-and-cancel")
        assert not response["stopped"] and response["confirmed"], response
        wait_for(lambda: job(ident)["result"].get("cancelled"), "cancellation without Worker")
    finally:
        signal_service("worker", "SIGCONT")
    print("Individual, combined and Worker-unavailable owner cancellation passed")
    request(stack.center, "/v1/admin/enrollment/revoke", {"role": "executor", "node": "dev-executor"}, forms=True)
    try:
        cli("collect", ticket)
    except subprocess.CalledProcessError:
        pass
    else:
        raise RuntimeError("revoked Executor could still collect a release")

    print("Isolated Executor end-to-end test passed")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--port-base", type=int, default=20543)
    args = parser.parse_args()
    os.umask(0o077)
    project = "zl-e2e-" + uuid.uuid4().hex[:10]
    with tempfile.TemporaryDirectory(prefix="zeroloop-edge-") as path:
        directory = Path(path)
        config = directory / "model.toml"
        config.write_text('model = "fixture"\nmodel_provider = "fixture"\n[model_providers.fixture]\n'
                          'base_url = "https://127.0.0.1:28900/v1"\nwire_api = "responses"\n')
        stack = Stack(directory, project, args.port_base)
        try:
            stack.up(config, chat_images=True)
            verify(stack)
        except Exception:
            for role in ("center", "app", "executor"):
                stack.compose("exec", "-T", role, "sh", "-c", "tail -50 /runtime/logs/* 2>/dev/null || true")
            raise
        finally:
            stack.compose("down", "-v")


if __name__ == "__main__":
    main()
