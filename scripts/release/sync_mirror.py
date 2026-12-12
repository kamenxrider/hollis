#!/usr/bin/env python3
"""Compare or fast-forward the existing Hollis mirror from reviewed main."""
import argparse
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


REPOSITORY = 'kamenxrider/hollis'
SOURCE = f'https://github.com/{REPOSITORY}.git'
TARGET = f'git@gitlab.com:{REPOSITORY}.git'
MAIN = 'refs/heads/main'
TAGS = ('refs/tags/v*', 'refs/tags/plugin-v*')


class MirrorError(RuntimeError):
    pass


def git(repo, *args, failure=None):
    # No inherited credential helpers, rewrite rules, Git tracing or environment
    # secrets. Only the fixed GitLab transport uses the agent and pinned host.
    env = {
        'PATH': os.environ['PATH'], 'GIT_TERMINAL_PROMPT': '0',
        'GIT_CONFIG_GLOBAL': os.devnull, 'GIT_CONFIG_NOSYSTEM': '1',
        'GIT_ALLOW_PROTOCOL': 'file',
    }
    if SOURCE in args:
        env['GIT_ALLOW_PROTOCOL'] = 'https'
    if TARGET in args:
        env['GIT_ALLOW_PROTOCOL'] = 'ssh'
        env['SSH_AUTH_SOCK'] = os.environ.get('SSH_AUTH_SOCK', '')
        env['GIT_SSH_COMMAND'] = (
            'ssh -F /dev/null -o BatchMode=yes -o StrictHostKeyChecking=yes '
            '-o GlobalKnownHostsFile=/dev/null -o UserKnownHostsFile=~/.ssh/known_hosts '
            '-o HostKeyAlgorithms=ssh-ed25519 -o ForwardAgent=no'
        )
    try:
        result = subprocess.run(
            ['git', '-C', repo, *args], env=env, stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120,
        )
    except (OSError, subprocess.TimeoutExpired):
        raise MirrorError(f'git {args[0]} could not finish. Compare both hosts before retrying.') from None
    if result.returncode:
        # A server or hook can send arbitrary output. Never relay it to Actions.
        raise MirrorError(failure or f'git {args[0]} failed. Check access, ref protection and transport.')
    return result.stdout.decode('utf-8', errors='surrogateescape')


def refs(repo, remote):
    result = {}
    # Compare tag objects, including annotations and signatures, not just commits.
    for line in git(repo, 'ls-remote', '--refs', remote, MAIN, *TAGS).splitlines():
        oid, sep, ref = line.partition('\t')
        if not sep or not re.fullmatch('[0-9a-f]{40}', oid) or ref in result:
            raise MirrorError('Invalid or duplicate ref in advertisement.')
        if ref == MAIN or re.fullmatch(r'refs/tags/(?:v|plugin-v)[^/]*', ref):
            result[ref] = oid
    if MAIN not in result:
        raise MirrorError('Missing main. Inspect both repositories before enabling the mirror.')
    return result


def sync(source, target, *, expected_main, apply=False):
    with tempfile.TemporaryDirectory(prefix='hollis-mirror-') as name:
        repo = Path(name)
        git(repo, 'init', '--bare', '--quiet', '--template=')
        upstream = refs(repo, source)
        if upstream[MAIN] != expected_main:
            raise MirrorError('The reviewed checkout and current upstream main differ.')
        downstream = refs(repo, target)
        for ref, oid in downstream.items():
            if ref != MAIN and upstream.get(ref) != oid:
                raise MirrorError('Downstream has a moved or extra release tag. Inspect both hosts.')
        changes = [f'{oid}:{ref}' for ref, oid in upstream.items() if downstream.get(ref) != oid]
        if changes:
            if not apply:
                raise MirrorError('Selected refs differ. Comparison made no changes.')
            git(repo, 'fetch', '--quiet', '--no-tags', '--no-recurse-submodules', source,
                *(f'{ref}:{ref}' for ref in upstream))
            if refs(repo, '.') != upstream:
                raise MirrorError('Upstream changed during fetch. No push attempted.')
            git(repo, 'merge-base', '--is-ancestor', downstream[MAIN], upstream[MAIN],
                failure='Downstream main cannot fast-forward to upstream. Inspect both histories.')
            if refs(repo, target) != downstream or refs(repo, source) != upstream:
                raise MirrorError('Selected refs changed before the push. No push attempted.')
            # One ordinary atomic push of immutable object IDs. Git rejects
            # non-fast-forward branch updates and replacement of existing tags.
            git(repo, 'push', '--atomic', '--quiet', target, *changes,
                failure='Atomic push failed. Compare both hosts before retrying.')
        if refs(repo, target) != upstream or refs(repo, source) != upstream:
            raise MirrorError('Selected refs changed or did not match at verification. Inspect both hosts.')
        return upstream


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--apply', action='store_true', help='allow fast-forward and new release tags')
    args = parser.parse_args()
    if (os.environ.get('GITHUB_ACTIONS') != 'true' or os.environ.get('GITHUB_REPOSITORY') != REPOSITORY
            or os.environ.get('GITHUB_REF') != MAIN or os.environ.get('MIRROR_ENABLED') != 'true'):
        raise MirrorError('The mirror requires its enabled main-branch workflow.')
    expected = git('.', 'rev-parse', 'HEAD').strip()
    verified = sync(SOURCE, TARGET, apply=args.apply, expected_main=expected)
    print(f'Verified main {verified[MAIN]} and {len(verified) - 1} release tags on both hosts.')


if __name__ == '__main__':
    try:
        main()
    except MirrorError as exc:
        print(f'Mirror check failed. {exc}', file=sys.stderr)
        sys.exit(1)
