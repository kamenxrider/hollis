#!/usr/bin/env python3
"""Verify a freshly built Apple Silicon runtime offline, without generation."""
import argparse
import io
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import tempfile
import zipfile

import manifest

ROOT = Path(__file__).resolve().parents[2]
PACKAGE = 'github.com/kamenxrider/hollis/internal/runner'
PARITY = 'TestSchemaSwiftParity'
REQUIRED = (PARITY, 'TestBuiltHelperExtractsThroughTheRunner')
COUNT = re.compile(r'\b([1-9][0-9]*) cases agree between internal/runner and native/SchemaSubset\.swift$')
CANARY = 'SYNTHETIC_REJECTED_ANSWER'


def check_go_report(raw):
    """A zero exit status alone also permits a skipped or unmatched test."""
    counts = []
    actions = {name: [] for name in (*REQUIRED, None)}
    for line in raw.splitlines():
        event = json.loads(line)
        name = event.get('Test')
        if event.get('Package') != PACKAGE or name not in actions:
            continue
        action = event['Action']
        if action in ('run', 'skip', 'pass', 'fail'):
            actions[name].append(action)
        if name == PARITY and action == 'output':
            match = COUNT.search(event['Output'].strip())
            if match:
                counts.append(int(match[1]))
    for name in REQUIRED:
        if actions[name] != ['run', 'pass']:
            raise ValueError(f'{name} must run and pass exactly once, observed {actions[name]}')
    if actions[None] != ['pass'] or len(counts) != 1:
        raise ValueError('Require a passing runner package and one nonempty Swift comparison count')
    return counts[0]


def check_runner(helper, state):
    env = {**os.environ, 'HOLLIS_SCHEMA_PARITY': '1', 'HOLLIS_TEST_NATIVE_HELPER': str(helper),
           'HOLLIS_STATE_DIR': str(state), 'HOLLIS_NATIVE_LIVE': '0', 'GOPROXY': 'off'}
    tests = '^(' + '|'.join(REQUIRED) + ')$'
    result = subprocess.run(['go', 'test', '-json', '-count=1', '-run', tests, './internal/runner'],
                            cwd=ROOT, env=env, capture_output=True, text=True, timeout=900)
    if result.returncode:
        raise ValueError(f'Native runner tests failed (go test exit {result.returncode}): {tests}')
    return check_go_report(result.stdout)


def unpack_pair(dist, version, folder):
    if not manifest.VERSION_RE.fullmatch(version):
        raise ValueError('Invalid runtime version')
    raw = manifest.regular_bytes(dist / f'hollis-{version}-darwin-arm64.zip')
    names = ('hollis-darwin-arm64', 'hollis-native-darwin-arm64', 'hollis-bridges.zip')
    manifest.inspect_bundle(raw, version, {n: manifest.regular_bytes(dist / n) for n in names})
    folder.mkdir(mode=0o700)
    with zipfile.ZipFile(io.BytesIO(raw)) as archive:
        for name in ('hollis', 'hollis-native'):
            if not (archive.getinfo(name).external_attr >> 16) & 0o111:
                raise ValueError(f'Runtime bundle member is not executable: {name}')
            path = folder / name
            path.write_bytes(archive.read(name))
            path.chmod(0o700)
    return folder / 'hollis', folder / 'hollis-native'


def run_cli(cli, *args):
    # No inherited Hollis settings, installed helper, personal state or config.
    env = {'HOME': str(cli.parent), 'HOLLIS_STATE_DIR': str(cli.parent / 'state'),
           'PATH': '/usr/bin:/bin', 'TMPDIR': str(cli.parent)}
    return subprocess.run([str(cli), *args], cwd=cli.parent, env=env, stdin=subprocess.DEVNULL,
                          capture_output=True, text=True, timeout=20)


def discover(cli):
    result = run_cli(cli, 'models', '--model', 'local', '--json')
    if result.returncode or result.stderr:
        raise ValueError('Native-only discovery failed')
    rows = json.loads(result.stdout)
    if not isinstance(rows, list) or len(rows) != 1 or rows[0].get('model') != 'local':
        raise ValueError('Expected exactly one local status row')
    return rows[0]


def check_identity(row, unknown_window=False):
    if (row.get('helper_version') != manifest.HELPER_VERSION
            or row.get('helper_protocol') != manifest.HELPER_PROTOCOL
            or row.get('inference_verified') is not False
            or type(row.get('available')) is not bool):
        raise ValueError('Packaged native helper identity or status mismatch')
    if unknown_window and (not row['available'] or 'context_size' in row):
        raise ValueError('Unknown context size must stay absent on an available route')


def check_refusal(result, code):
    if result.returncode != 5 or result.stderr or CANARY in result.stdout:
        raise ValueError(f'Expected a content-free refusal for {code}')
    body = json.loads(result.stdout)
    if (set(body) != {'error'} or body['error'].get('code') != code
            or body['error'].get('exit_code') != 5):
        raise ValueError(f'Expected a single {code} error')


def fixture_helper(folder, protocol, version, case):
    # Only scripted siblings ever receive the synthetic completion request.
    identity = {'model': 'local', 'protocol': protocol, 'version': version}
    status = json.dumps({**identity, 'event': 'status', 'available': case != 'unavailable'})
    complete = json.dumps({**identity, 'event': 'complete', 'text': CANARY,
                           'usage': {'input_tokens': 2, 'output_tokens': 3, 'reasoning_tokens': 0}})
    helper = folder / 'hollis-native'
    helper.write_text(f'''#!/bin/sh
if [ "$1" = "--protocol-version" ]; then echo {protocol}; exit 0; fi
if [ "$1" = "--version" ]; then echo 'hollis-native {version}'; exit 0; fi
touch "${{0%/*}}/received"
cat >/dev/null
echo '{status}'
''' + (f"echo '{complete}'\n" if case != 'window' else ''))
    helper.chmod(0o700)


def check_siblings(cli, root):
    protocol, version = manifest.HELPER_PROTOCOL, manifest.HELPER_VERSION
    for case, era, release in (('control', protocol, version), ('missing', None, None),
                               ('unavailable', protocol, version), ('protocol', protocol - 1, version),
                               ('release', protocol, '0.0.0'), ('window', protocol, version)):
        folder = root / case
        folder.mkdir(mode=0o700)
        copy = folder / 'hollis'
        shutil.copyfile(cli, copy)
        copy.chmod(0o700)
        if era is not None:
            fixture_helper(folder, era, release, case)
        if case == 'window':
            check_identity(discover(copy), unknown_window=True)
            continue
        result = run_cli(copy, 'respond', '--model', 'local', '--json', 'fixture question')
        if case == 'control':
            # The same events with matching identity must succeed. Otherwise
            # another decoding error could masquerade as a version refusal.
            if (result.returncode or json.loads(result.stdout).get('response') != CANARY
                    or not (folder / 'received').is_file()):
                raise ValueError('The matched scripted helper did not return the control answer')
            continue
        code = 'local_unavailable' if case in ('missing', 'unavailable') else 'native_protocol'
        check_refusal(result, code)
        if case == 'protocol' and (folder / 'received').exists():
            raise ValueError('A helper with the wrong protocol received a request')


def verify(dist, version):
    if platform.system() != 'Darwin' or platform.machine() != 'arm64':
        raise ValueError('The native gate requires an Apple Silicon Mac')
    if version != manifest.HELPER_VERSION:
        raise ValueError('Release and native version pins disagree')
    with tempfile.TemporaryDirectory(prefix='hollis-runtime-check-') as tmp:
        root = Path(tmp).resolve()
        cli, helper = unpack_pair(dist, version, root / 'matched')
        result = run_cli(cli, '--version')
        if result.returncode or result.stdout.strip() != f'hollis {version}':
            raise ValueError('Packaged CLI version mismatch')
        check_identity(discover(cli))
        check_siblings(cli, root)
        print('Packaged native status, missing helper, protocol and release refusals, unknown window passed.')
        count = check_runner(helper, root / 'runner-state')
        print(f'{count} Swift and Go schema cases agreed. Packaged helper PDF extraction passed.')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('dist', type=Path)
    parser.add_argument('--version', required=True)
    args = parser.parse_args()
    verify(args.dist, args.version)
