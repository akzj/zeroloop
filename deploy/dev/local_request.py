"""Send a bootstrap request to a loopback service from the app container."""

import json
import ssl
import sys
import urllib.error
import urllib.request

args = json.load(sys.stdin)
headers = {"Content-Type": "application/json"}
if args["token"]:
    headers["X-Vault-Token"] = args["token"]
body = json.dumps(args["body"]).encode() if args["body"] is not None else None
req = urllib.request.Request(args["url"], body, headers, method=args["method"])
try:
    with urllib.request.urlopen(req, context=ssl.create_default_context(cafile="/stack/web-ca.pem"), timeout=10) as response:
        sys.stdout.buffer.write(response.read())
except urllib.error.URLError as exc:
    sys.exit(f"Local bootstrap request failed: {exc}")
