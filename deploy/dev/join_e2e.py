"""Verify the real one-command installer against an isolated local stack."""
import argparse
import json
import os
import subprocess
import tempfile
import urllib.parse
import urllib.request
import uuid
from pathlib import Path

from dev import Stack
from e2e import wait_for


def verify(stack):
    browser = stack.browser()
    stack.login(browser, stack.center, True)

    def call(path, **values):
        body = urllib.parse.urlencode(values).encode() if values else None
        req = urllib.request.Request(stack.center + '/v1/admin/' + path, body, {'Origin': stack.center})
        with browser.open(req, timeout=10) as response:
            return json.load(response)

    result = call('enrollment/join/create', name='test-install')
    row = next(r for r in result['Joins'] if r['ID'] == result['Created'])
    command = row['Command']
    url = f"https://127.0.0.1:{stack.base + 2}/zeroloop/v1/{row['ID']}/install.sh"
    assert command == f'curl -fsSL {url} | sh'
    print('Center session and command generation OK', flush=True)
    home = stack.state / 'clean-home'
    home.mkdir()
    env = dict(HOME=str(home), PATH=os.environ['PATH'], CURL_CA_BUNDLE=str(stack.config / 'redemption-ca.pem'))
    script = subprocess.check_output(['curl', '-fsSL', url], env=env, timeout=15)
    assert script.startswith(b'#!/bin/sh')
    log = stack.state / 'installer.log'
    with log.open('wb') as out:
        proc = subprocess.Popen(['sh'], stdin=subprocess.PIPE, stdout=out, stderr=out, env=env, cwd=home)
        try:
            proc.stdin.write(script)
            proc.stdin.close()

            def pending():
                if proc.poll() is not None:
                    raise RuntimeError('Installer stopped: ' + log.read_text()[-500:])
                return next((r for r in call('enrollment')['Joins'] if r['ID'] == row['ID'] and r['Fingerprints']), None)

            candidate = wait_for(pending, 'pending enrollment')
            fp, = candidate['Fingerprints']
            assert fp in log.read_text()
            print('Verified download, install and matching fingerprint', flush=True)
            call('enrollment/join/approve', id=row['ID'], fp=fp)
            wait_for(lambda: any(n['id'] == row['Node'] and n['online'] for n in call('executors')['items']), 'online executor')
            assert (home / '.zeroloop-executor/certificate.pem').is_file()
            print('Center-only login, installation, approval and online status passed', flush=True)
        finally:
            proc.terminate()
            proc.wait(timeout=10)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--port-base', type=int, default=23543)
    args = parser.parse_args()
    os.umask(0o077)
    with tempfile.TemporaryDirectory(prefix='zl-join-') as path:
        directory = Path(path)
        config = directory / 'model.toml'
        config.write_text('model = "fixture"\nmodel_provider = "fixture"\n[model_providers.fixture]\n'
                          'base_url = "https://127.0.0.1:28900/v1"\nwire_api = "responses"\n')
        stack = Stack(directory, 'zl-join-' + uuid.uuid4().hex[:10], args.port_base)
        try:
            stack.up(config)
            verify(stack)
        finally:
            stack.compose('down', '-v')
