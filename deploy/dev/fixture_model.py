"""Deterministic Responses fixture for the isolated development test."""

import hashlib
import itertools
import json
import re
import ssl
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from threading import Thread

COUNTER = itertools.count()
REQUESTS = set()


def tool(response_id, name, args):
    return {"type": "function_call", "call_id": f"fixture-{response_id}-{name}",
            "name": name, "arguments": json.dumps(args)}


class Fixture(BaseHTTPRequestHandler):
    observations = Path("/runtime/fixture-observations")
    def do_POST(self):
        if self.path != "/v1/responses":
            self.send_error(404)
            return
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        inputs = json.dumps(request.get("input", []))
        for item in request.get("input", []):
            if isinstance(item, dict) and item.get("type") == "function_call_output":
                with self.observations.open("a") as output:
                    output.write(json.dumps(item) + "\n")

        number = next(COUNTER)
        output = []
        markers = re.findall(r"ZL_EDGE_(PROGRESS|RUN|READ|FILEGET|FILEEDIT)_([a-zA-Z0-9]+)", inputs)
        for action, value in reversed(markers):
            if (action, value) in REQUESTS:
                continue
            REQUESTS.add((action, value))
            if action in ("FILEGET", "FILEEDIT"):
                args = {"executor_id": "dev-executor", "path": value + ".count", "intent": "verify file tool delivery"}
                if action == "FILEGET":
                    args["ranges"] = [dict(path=args.pop("path"), start_line=1, end_line=1)]
                    output.append(tool(number, "read_file", args))
                else:
                    version = hashlib.sha256(b"run\n").hexdigest()
                    output.append(tool(number, "edit_file", dict(args, version=version, edits=[dict(old_text="r", new_text="ed"), dict(old_text="un", new_text="ited")])))
            elif action in ("RUN", "PROGRESS"):
                if action == "PROGRESS":
                    script = (f"echo run >> {value}.count; "
                              f'for step in {{1..11}}; do echo "progress-{value} step $step"; sleep 10; done; '
                              f"echo final-{value}")
                else:
                    script = f"echo run >> {value}.count; echo snapshot-{value}; sleep 7; echo final-{value}"
                # RUN verifies final decrypted output for a seven-second command.
                # PROGRESS exercises background dispatch with the default wait.
                options = {"yield_ms": 15000} if action == "RUN" else {}
                output.append(tool(number, "exec_command", {"executor_id": "dev-executor", "shell": script, **options,
                                                            "intent": "verify encrypted output delivery"}))
            else:
                output.append(tool(number, "read_job", {"intent": "check job output", "executor_id": "dev-executor", "job_id": value,
                                                       "offset": 0, "size": 4096, "timeout_sec": 0}))
            break
        if not output:
            output.append({"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": ""}]})
        raw = json.dumps({
            "id": f"fixture-{number}", "status": "completed", "output": output,
            "usage": {"input_tokens": 32, "output_tokens": 8, "total_tokens": 40},
        }).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def log_message(self, *_):
        pass


def start_fixture(address=("127.0.0.1", 28900), cert="/stack/web.pem", key="/stack/web-key.pem", observations=None):
    class Handler(Fixture):
        pass

    if observations is not None:
        Handler.observations = observations
    server = HTTPServer(address, Handler)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(cert, key)
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    Thread(target=server.serve_forever, daemon=True).start()
    return server
