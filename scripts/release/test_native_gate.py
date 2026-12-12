"""Regression cases for required, model-free native release evidence."""
import json
from pathlib import Path
import subprocess
import tempfile
import unittest

import manifest
import test_manifest
import verify_native as gate


def report(count=128):
    events = []
    for name in gate.REQUIRED:
        events.append({'Action': 'run', 'Test': name})
        if name == gate.PARITY:
            events.append({'Action': 'output', 'Test': name, 'Output':
                           f'    schema_swift_parity_test.go:230: {count} cases agree between '
                           'internal/runner and native/SchemaSubset.swift\n'})
        events.append({'Action': 'pass', 'Test': name})
    events.append({'Action': 'pass'})
    return [{**event, 'Package': gate.PACKAGE} for event in events]


def encoded(events):
    return '\n'.join(json.dumps(event) for event in events)


class NativeGateTests(unittest.TestCase):
    def test_native_jobs_require_gate_after_packaging_and_before_publication(self):
        for workflow in ('ci', 'release'):
            source = (gate.ROOT / f'.github/workflows/{workflow}.yml').read_text()
            if workflow == 'ci':
                source = source.split('  native-package:', 1)[1]
            check = 'python3 scripts/release/verify_native.py dist --version'
            self.assertEqual(source.count(check), 1)
            self.assertLess(source.index('python3 scripts/plugin/package_runtime.py'), source.index(check))
            if workflow == 'release':
                self.assertLess(source.index(check), source.index('actions/attest-build-provenance'))
                self.assertLess(source.index(check), source.index('gh release create'))

    def test_nonempty_parity_and_packaged_extraction_are_both_required(self):
        self.assertEqual(gate.check_go_report(encoded(report())), 128)
        for name in gate.REQUIRED:
            for action in ('skip', 'fail', 'missing'):
                with self.subTest(name=name, action=action):
                    events = report()
                    for event in events:
                        if event.get('Test') == name and event['Action'] == 'pass':
                            event['Action'] = action
                    with self.assertRaises(ValueError):
                        gate.check_go_report(encoded(events))
        for events in ([], report(0), report()[:-1], report() + report(),
                       [e for e in report() if e['Action'] != 'output'],
                       [{**e, 'Package': 'fixture/other'} for e in report()]):
            with self.assertRaises(ValueError):
                gate.check_go_report(encoded(events))

    def test_mismatched_runtime_bytes_fail_before_execution(self):
        with tempfile.TemporaryDirectory() as folder:
            dist = test_manifest.make_release_dir(Path(folder))
            (dist / 'hollis-native-darwin-arm64').write_bytes(b'different helper')
            with self.assertRaisesRegex(ValueError, 'differs from final release asset'):
                gate.unpack_pair(dist, test_manifest.VERSION, dist / 'pair')

    def test_refusal_rejects_success_wrong_kind_or_content(self):
        body = {'error': {'code': 'native_protocol', 'exit_code': 5, 'message': 'mismatch'}}
        result = subprocess.CompletedProcess([], 5, json.dumps(body), '')
        gate.check_refusal(result, 'native_protocol')
        for exit_code, output, error in (
                (0, body, ''), (5, {'error': {'code': 'native_failed', 'exit_code': 5}}, ''),
                (5, {**body, 'response': 'unexpected'}, ''), (5, body, gate.CANARY),
                (5, {'error': {**body['error'], 'message': gate.CANARY}}, '')):
            with self.assertRaises(ValueError):
                gate.check_refusal(subprocess.CompletedProcess([], exit_code, json.dumps(output), error),
                                   'native_protocol')

    def test_unknown_window_cannot_be_invented_or_inferred_from_failure(self):
        row = {'model': 'local', 'available': True, 'inference_verified': False,
               'helper_version': manifest.HELPER_VERSION, 'helper_protocol': manifest.HELPER_PROTOCOL}
        gate.check_identity(row, unknown_window=True)
        for extra in ({'context_size': 0}, {'context_size': 4096}, {'available': False},
                      {'inference_verified': True}, {'helper_version': '0.0.0'}, {'helper_protocol': 1}):
            with self.assertRaises(ValueError):
                gate.check_identity({**row, **extra}, unknown_window=True)
