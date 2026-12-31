#!/usr/bin/env python3
"""Checks on the repository itself that no other linter makes.

- Workflows run third-party actions by commit, and take Go's version from go.mod.
- Every workflow that tests a cluster starts on the same changes, so a file
  that can break one suite cannot be missing from the filter of another.
- Released images and charts are named with the versions in scripts/release.env.
- A script is executable exactly when it has a shebang.
"""
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
RELEASED = ['MOCK_IMAGE', 'DRIVER_IMAGE', 'NODE_IMAGE', 'EXPORTER_IMAGE', 'DRA_IMAGE']


def workflow_problems(files):
    triggers = {}
    for name, text in files.items():
        for action in re.findall(r'^\s*(?:- )?uses:\s*(\S+)', text, re.M):
            if not action.startswith('./') and not re.search(r'@[0-9a-f]{40}$', action):
                yield f'{name}: {action} is not pinned to a commit'
        if re.search(r'^\s*go-version:', text, re.M):
            yield f'{name}: take the Go version from go.mod'
        on_changes = re.search(r'^on:\n  pull_request:\n(?:.*\n)*?(?=\S)', text, re.M)
        if on_changes and ('cluster-suites.yaml' in text or 'dra_discovery/' in text):
            triggers[name] = on_changes[0]
    if len(triggers) < 2:
        yield 'found no cluster workflows to compare'
    reference = next(iter(triggers), None)
    for name, trigger in triggers.items():
        if trigger != triggers[reference]:
            yield f'{name}: triggers differ from {reference}'


def version_problems(files, images, chart):
    tags = {image.rsplit('/', 1)[1].split(':')[0]: image.rsplit(':', 1)[1] for image in images}
    named = re.compile(r'(?<![\w.-])(' + '|'.join(sorted(tags, key=len, reverse=True)) + r'):(v?\d+\.\d[\w.-]*\w)')
    for name, text in files.items():
        for match in named.finditer(text):
            if match[2] != tags[match[1]]:
                yield f'{name}: {match[0]} is not the release in scripts/release.env ({tags[match[1]]})'
        if 'mesutoezdil/fake-gpu' in text:
            for version in re.findall(r'''--version['", ]+(\d+\.\d+\.\d+)''', text):
                if version != chart and not name.startswith('scripts/'):
                    yield f'{name}: chart --version {version} is not {chart}'


def mode_problems(entries):
    for name, mode, start in entries:
        if name.endswith(('.sh', '.py')) and (mode == '100755') != start.startswith(b'#!'):
            yield f'{name}: executable bit and shebang disagree'


def git_files():
    listing = subprocess.run(['git', 'ls-files', '-sz'], cwd=ROOT, check=True, capture_output=True, text=True).stdout
    for entry in filter(None, listing.split('\0')):
        meta, name = entry.split('\t')
        if (path := ROOT / name).is_file() and not path.is_symlink():
            yield name, meta.split()[0], path.read_bytes()


def main():
    tracked = list(git_files())
    texts = {name: data.decode() for name, _, data in tracked if b'\0' not in data}
    refs = subprocess.run(['bash', '-c', 'source scripts/release.env; for v; do echo "${!v}"; done', '-',
                           *RELEASED, 'CHART_VERSION'], cwd=ROOT, check=True, capture_output=True, text=True)
    *images, chart = refs.stdout.split()
    problems = [
        *workflow_problems({n: t for n, t in texts.items() if n.startswith('.github/workflows/')}),
        *version_problems(texts, images, chart),
        *mode_problems(tracked),
    ]
    print('\n'.join(problems) or f'{len(tracked)} files, no problems')
    return bool(problems)


if __name__ == '__main__':
    sys.exit(main())
