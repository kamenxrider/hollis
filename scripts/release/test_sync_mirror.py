"""Exercise the mirror against temporary repositories with only file transport."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

import sync_mirror as mirror


ROOT = Path(__file__).resolve().parents[2]
MAIN = 'refs/heads/main'


def git(repo, *args):
    env = {
        'PATH': os.environ['PATH'], 'GIT_ALLOW_PROTOCOL': 'file',
        'GIT_CONFIG_NOSYSTEM': '1', 'GIT_CONFIG_GLOBAL': os.devnull,
        'GIT_AUTHOR_NAME': 'Fixture', 'GIT_AUTHOR_EMAIL': 'fixture@example.invalid',
        'GIT_COMMITTER_NAME': 'Fixture', 'GIT_COMMITTER_EMAIL': 'fixture@example.invalid',
    }
    return subprocess.check_output(['git', '-C', repo, *args], env=env, input=b'').decode().strip()


def advance(repo, message):
    tree = git(repo, 'mktree')
    parent = git(repo, 'for-each-ref', '--format=%(objectname)', MAIN)
    parents = ['-p', parent] if parent else []
    commit = git(repo, 'commit-tree', tree, *parents, '-m', message)
    git(repo, 'update-ref', MAIN, commit)
    return commit


class MirrorTests(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.source = Path(root.name) / 'source.git'
        self.target = Path(root.name) / 'target.git'
        for repo in (self.source, self.target):
            repo.mkdir()
            git(repo, 'init', '--bare', '--quiet', '--template=', '--initial-branch=main')
        self.base = advance(self.source, 'base')
        git(self.target, 'fetch', '--quiet', '--no-tags', self.source, f'{MAIN}:{MAIN}')

    def sync(self, apply=True, commit=None):
        return mirror.sync(self.source, self.target, apply=apply,
                           expected_main=commit or git(self.source, 'rev-parse', MAIN))

    def test_scoped_updates_annotated_tags_and_read_only_comparison(self):
        tip = advance(self.source, 'release')
        git(self.source, 'tag', '-a', 'v1.0', '-m', 'annotated release', tip)
        git(self.source, 'tag', 'plugin-v1.0', self.base)
        git(self.source, 'tag', 'unrelated', self.base)
        git(self.source, 'update-ref', 'refs/heads/topic', tip)
        git(self.target, 'tag', 'downstream', self.base)
        with self.assertRaisesRegex(mirror.MirrorError, 'differ'):
            self.sync(apply=False)
        self.assertEqual(git(self.target, 'rev-parse', MAIN), self.base)
        self.assertEqual(git(self.target, 'tag'), 'downstream')
        self.sync()
        self.sync(apply=False)
        self.sync()
        self.assertEqual(git(self.target, 'rev-parse', MAIN), tip)
        self.assertEqual(git(self.target, 'rev-parse', 'v1.0'), git(self.source, 'rev-parse', 'v1.0'))
        self.assertEqual(git(self.target, 'rev-parse', 'v1.0^{}'), tip)
        self.assertEqual(git(self.target, 'rev-parse', 'plugin-v1.0'), self.base)
        self.assertEqual(git(self.target, 'tag').splitlines(), ['downstream', 'plugin-v1.0', 'v1.0'])
        self.assertEqual(git(self.target, 'for-each-ref', '--format=%(refname)', 'refs/heads'), MAIN)

    def test_divergence_does_not_publish_new_tags(self):
        tip = advance(self.target, 'downstream')
        advance(self.source, 'upstream')
        git(self.source, 'tag', 'v2.0', MAIN)
        with self.assertRaisesRegex(mirror.MirrorError, 'fast-forward'):
            self.sync()
        self.assertEqual(git(self.target, 'rev-parse', MAIN), tip)
        self.assertEqual(git(self.target, 'tag'), '')

    def test_missing_main_does_not_bootstrap_an_empty_destination(self):
        empty = self.target.parent / 'empty.git'
        empty.mkdir()
        git(empty, 'init', '--bare', '--quiet', '--template=')
        with self.assertRaisesRegex(mirror.MirrorError, 'Missing main'):
            mirror.sync(self.source, empty, apply=True, expected_main=self.base)
        self.assertEqual(git(empty, 'for-each-ref'), '')

    def test_replaced_tag_object_and_downstream_only_tag_block_every_update(self):
        advance(self.source, 'release')
        git(self.target, 'tag', '-a', 'v1.0', '-m', 'older annotation', self.base)
        with self.assertRaisesRegex(mirror.MirrorError, 'tag'):
            self.sync()
        git(self.source, 'tag', '-a', 'v1.0', '-m', 'new annotation', self.base)
        with self.assertRaisesRegex(mirror.MirrorError, 'tag'):
            self.sync()
        self.assertEqual(git(self.target, 'rev-parse', MAIN), self.base)
        self.assertNotEqual(git(self.target, 'rev-parse', 'v1.0'), git(self.source, 'rev-parse', 'v1.0'))

    def test_stale_helper_and_race_before_push_stop_without_writing(self):
        advance(self.source, 'first change')
        with self.assertRaisesRegex(mirror.MirrorError, 'checkout'):
            self.sync(commit=self.base)
        original = mirror.git

        def race(repo, *args, **kwargs):
            result = original(repo, *args, **kwargs)
            if args[0] == 'fetch':
                advance(self.source, 'concurrent change')
            return result

        with mock.patch.object(mirror, 'git', side_effect=race):
            with self.assertRaisesRegex(mirror.MirrorError, 'changed'):
                self.sync()
        self.assertEqual(git(self.target, 'rev-parse', MAIN), self.base)

    def test_post_push_race_fails_without_retry_or_rollback(self):
        tip = advance(self.source, 'reviewed')
        original = mirror.git
        pushes = []

        def race(repo, *args, **kwargs):
            result = original(repo, *args, **kwargs)
            if args[0] == 'push':
                pushes.append(args)
                advance(self.source, 'later update')
            return result

        with mock.patch.object(mirror, 'git', side_effect=race):
            with self.assertRaisesRegex(mirror.MirrorError, 'changed'):
                self.sync()
        self.assertEqual(len(pushes), 1)
        self.assertIn('--atomic', pushes[0])
        self.assertEqual(git(self.target, 'rev-parse', MAIN), tip)

    def test_target_readback_is_required_even_after_a_successful_push(self):
        advance(self.source, 'release')
        original = mirror.git

        def race(repo, *args, **kwargs):
            result = original(repo, *args, **kwargs)
            if args[0] == 'push':
                git(self.target, 'tag', 'v-unexpected', self.base)
            return result

        with mock.patch.object(mirror, 'git', side_effect=race):
            with self.assertRaisesRegex(mirror.MirrorError, 'verification'):
                self.sync()
        self.assertEqual(git(self.target, 'tag'), 'v-unexpected')

    def test_protected_tag_rejection_is_atomic_and_diagnostic_is_private(self):
        advance(self.source, 'update')
        git(self.source, 'tag', 'v1.0', MAIN)
        hooks = self.target / 'hooks'
        hooks.mkdir()
        reject = hooks / 'update'
        reject.write_text('#!/bin/sh\necho PRIVATE_REMOTE_DIAGNOSTIC >&2\ntest "$1" != refs/tags/v1.0\n')
        reject.chmod(0o700)
        with self.assertRaises(mirror.MirrorError) as failure:
            self.sync()
        self.assertNotIn('PRIVATE_REMOTE_DIAGNOSTIC', str(failure.exception))
        self.assertEqual(git(self.target, 'rev-parse', MAIN), self.base)
        self.assertEqual(git(self.target, 'tag'), '')

    def test_workflow_uses_main_and_tag_notifications_without_tag_content(self):
        workflow = (ROOT / '.github/workflows/mirror.yml').read_text()
        for required in ("branches: [main]", "github.ref == 'refs/heads/main'",
                         "github.event.workflow_run.event == 'push'",
                         "github.event.workflow_run.head_repository.full_name == github.repository",
                         "vars.GITLAB_MIRROR_ENABLED == 'true'", 'environment: gitlab-mirror',
                         'workflow_dispatch:', 'schedule:', 'workflow_run:', 'types: [requested]',
                         'contents: read', 'persist-credentials: false', 'ref: refs/heads/main'):
            self.assertIn(required, workflow)
        for filename, name, pattern in (('release.yml', 'Release', 'v*'),
                                        ('plugin-release.yml', 'Plugin package', 'plugin-v*')):
            upstream = (ROOT / '.github/workflows' / filename).read_text()
            self.assertIn(f'name: {name}\n', upstream)
            self.assertIn(f'tags: ["{pattern}"]', upstream)
            self.assertIn(f'"{name}"', workflow)
        for forbidden in ('contents: write', 'download-artifact', 'pull_request', 'ssh-keyscan'):
            self.assertNotIn(forbidden, workflow)

    def test_disabled_or_wrong_ref_cannot_reach_git(self):
        enabled = {'GITHUB_ACTIONS': 'true', 'GITHUB_REPOSITORY': mirror.REPOSITORY,
                   'GITHUB_REF': MAIN, 'MIRROR_ENABLED': 'true'}
        for key in enabled:
            with self.subTest(key=key), mock.patch.dict(os.environ, {**enabled, key: 'other'}), \
                    mock.patch('sys.argv', ['sync_mirror.py', '--apply']), mock.patch.object(mirror, 'git') as run:
                with self.assertRaises(mirror.MirrorError):
                    mirror.main()
                run.assert_not_called()

    def test_only_destination_git_receives_an_agent_socket(self):
        with mock.patch.dict(os.environ, {'SSH_AUTH_SOCK': 'fixture-agent', 'GIT_TRACE': '1'}), \
                mock.patch.object(subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, b'')) as run:
            mirror.git(self.source, 'ls-remote', mirror.SOURCE)
            env = run.call_args.kwargs['env']
            self.assertNotIn('SSH_AUTH_SOCK', env)
            self.assertNotIn('GIT_TRACE', env)
            self.assertEqual(env['GIT_ALLOW_PROTOCOL'], 'https')
            mirror.git(self.source, 'ls-remote', mirror.TARGET)
            env = run.call_args.kwargs['env']
            self.assertEqual(env['SSH_AUTH_SOCK'], 'fixture-agent')
            self.assertIn('StrictHostKeyChecking=yes', env['GIT_SSH_COMMAND'])
            self.assertEqual(env['GIT_ALLOW_PROTOCOL'], 'ssh')
