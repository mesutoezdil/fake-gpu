#!/usr/bin/env python3
"""Build the documentation site from the repository's own Markdown.

    python scripts/docs/build.py            # writes tmp/docs/site
    python scripts/docs/build.py --serve    # http://127.0.0.1:8001

MkDocs wants all pages below one directory and cannot follow links out of it.
This copies docs/ and demo/ into tmp/docs/pages at their repository paths and
points every link to a file that is not part of the site at GitHub.
"""
import argparse
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path, PurePosixPath

ROOT = Path(__file__).resolve().parents[2]
PAGES = ROOT / 'tmp/docs/pages'
GITHUB = 'https://github.com/mesutoezdil/fake-gpu'
HOME = 'docs/index.md'
QUICK_START = 'docs/getting-started.md'
LINK = re.compile(r'(\]\()([^)\s]+)(\))')
FENCED = re.compile(r'(^ {0,3}(`{3,}|~{3,}).*?^ {0,3}\2[`~]*[ \t]*$)', re.M | re.S)


def tracked(*patterns):
    out = subprocess.run(['git', 'ls-files', '-z', *patterns], cwd=ROOT, check=True,
                         capture_output=True, text=True).stdout
    return [name for name in out.split('\0') if name]


def quick_start():
    """The README's Kubernetes section, as a page of its own."""
    readme = (ROOT / 'README.md').read_text()
    section = re.search(r'^## On Kubernetes\n(.*?)(?=^## |\Z)', readme, re.M | re.S)
    if not section:
        sys.exit('README.md has no "## On Kubernetes" section to build the quick start from')
    return '# Quick start\n' + section[1]


def relink(text, source, page, site):
    """Rewrite the links of source, which is published as page."""
    def resolve(match):
        target, hash_, fragment = match[2].partition('#')
        if not target or re.match(r'[a-z][a-z0-9+.-]*:', target, re.I):
            return match[0]
        path = os.path.normpath(PurePosixPath(source).parent / target)
        if path == 'README.md' and fragment == 'on-kubernetes':
            path, hash_, fragment = QUICK_START, '', ''
        if path in site:
            link = os.path.relpath(site[path], PurePosixPath(page).parent)
        else:
            kind = 'tree' if (ROOT / path).is_dir() else 'blob'
            link = f'{GITHUB}/{kind}/main/{path}'
        return match[1] + link + hash_ + fragment + match[3]

    # split() alternates prose, fenced block, fence marker.
    parts = FENCED.split(text)
    parts[::3] = [LINK.sub(resolve, prose) for prose in parts[::3]]
    del parts[2::3]
    return ''.join(parts)


def stage():
    shutil.rmtree(PAGES, ignore_errors=True)
    # docs/README.md is GitHub's index of the folder; the site has a menu.
    names = [n for n in tracked('docs/**/*.md', 'docs/*.md', 'demo/**/*.md', 'demo/*.md') if n != 'docs/README.md']
    site = {name: 'index.md' if name == HOME else name for name in names}
    site |= {name: name for name in tracked('docs/img')}
    for name, page in site.items():
        target = PAGES / page
        target.parent.mkdir(parents=True, exist_ok=True)
        if not name.endswith('.md'):
            shutil.copyfile(ROOT / name, target)
            continue
        source, text = (('README.md', quick_start()) if name == QUICK_START
                        else (name, (ROOT / name).read_text()))
        target.write_text(relink(text, source, page, site))


def main():
    parser = argparse.ArgumentParser(description='Build the documentation site.')
    parser.add_argument('--serve', action='store_true', help='preview at http://127.0.0.1:8001')
    args = parser.parse_args()
    stage()
    command = ['serve', '--dev-addr', '127.0.0.1:8001'] if args.serve else ['build', '--strict']
    return subprocess.run([sys.executable, '-m', 'mkdocs', *command], cwd=ROOT, check=False).returncode


if __name__ == '__main__':
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        pass
