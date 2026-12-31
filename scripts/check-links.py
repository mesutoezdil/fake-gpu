#!/usr/bin/env python3
"""Report broken relative links and heading anchors in tracked Markdown files.

Anchors follow GitHub's rules:

>>> anchor('4. (Optional) Use `amd-smi` & friends', {})
'4-optional-use-amd-smi--friends'
>>> seen = {}; anchor('Verify', seen), anchor('Verify', seen)
('verify', 'verify-1')
>>> anchor('See the [guide](dra.md)', {})
'see-the-guide'
"""
import re
import subprocess
import sys
from pathlib import Path
from urllib.parse import unquote

ROOT = Path(__file__).resolve().parent.parent
FENCE = re.compile(r'^ {0,3}(`{3,}|~{3,})')
HEADING = re.compile(r'^ {0,3}#{1,6}\s+(.*?)(?:\s+#+)?\s*$')
LINK = re.compile(r'\]\(\s*<?([^)\s>]+)>?(?:\s+"[^"]*")?\s*\)'      # [text](target "title")
                  r'|^\s*\[[^\]]+\]:\s*(\S+)'                       # [label]: target
                  r'|<(?:a|img)\b[^>]*?\b(?:href|src)="([^"]+)"')   # HTML
NAMED = re.compile(r'<[a-z]+\b[^>]*?\b(?:id|name)="([^"]+)"')


def anchor(heading, seen):
    text = re.sub(r'!?\[([^\]]*)\]\([^)]*\)', r'\1', heading)
    text = re.sub(r'<[^>]+>', '', text).strip().lower()
    slug = re.sub(r'[^\w\- ]', '', text).replace(' ', '-')
    count = seen[slug] = seen.get(slug, -1) + 1
    return f'{slug}-{count}' if count else slug


def prose(path):
    """Yield (line number, line) for the lines outside fenced code blocks."""
    closing = None
    for number, line in enumerate(path.read_text().splitlines(), 1):
        fence = FENCE.match(line)
        if closing:
            if fence and fence[1].startswith(closing) and not line.strip(' `~'):
                closing = None
        elif fence:
            closing = fence[1]
        else:
            yield number, line


def anchors(path):
    seen, found = {}, set()
    for _, line in prose(path):
        if heading := HEADING.match(line):
            found.add(anchor(heading[1], seen))
        found.update(NAMED.findall(line))
    return found


def problems(path):
    for number, line in prose(path):
        # A link inside an inline code span is not a link.
        for match in LINK.finditer(re.sub(r'(`+)(?!`).*?(?<!`)\1(?!`)', '', line)):
            link = next(filter(None, match.groups()))
            if re.match(r'[a-z][a-z0-9+.-]*:|//', link, re.I):
                continue
            name, _, fragment = unquote(link).partition('#')
            target = path
            if name:
                target = ROOT / name[1:] if name.startswith('/') else path.parent / name
            where = f'{path.relative_to(ROOT)}:{number}: {link}'
            if not target.exists():
                yield f'{where}: no such file'
            elif fragment and target.suffix == '.md' and fragment not in anchors(target):
                yield f'{where}: no such heading'


def main():
    tracked = subprocess.run(['git', 'ls-files', '-z', '*.md'], cwd=ROOT, check=True,
                             capture_output=True, text=True).stdout.split('\0')
    pages = [ROOT / name for name in tracked if name]
    broken = [problem for page in pages for problem in problems(page)]
    print('\n'.join(broken) or f'{len(pages)} Markdown files, no broken links')
    return bool(broken)


if __name__ == '__main__':
    sys.exit(main())
