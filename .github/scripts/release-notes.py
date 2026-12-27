#!/usr/bin/env python3
"""Print a release's notes from CHANGELOG.md.

usage: release-notes.py TAG

TAG vX.Y.Z prints the section "## [X.Y.Z]". TAG cli-vX.Y.Z prints the part
"### CLI X.Y.Z" of the newest section that has one. It exits with 3 when the
changelog has no such section, so a tag cannot publish empty notes.
"""
import re
import sys
from pathlib import Path


def between(text, start, stop):
    """The text after the line that starts with start, up to a stop line."""
    m = re.search(rf"^{re.escape(start)}(?=\s|$).*$\n", text, re.M)
    if not m:
        return None
    rest = text[m.end():]
    end = re.search(stop, rest, re.M)
    return rest[: end.start()] if end else rest


def unwrap(text):
    """Join wrapped lines: a release page shows each newline as a line break."""
    out, code = [], False
    for line in text.strip("\n").split("\n"):
        fence = line.lstrip().startswith("```")
        starts = re.match(r"\s*([-*+] |\d+\. |#|\||>)", line)
        if out and out[-1].strip() and line.strip() and not (code or fence or starts or out[-1].lstrip().startswith(("```", "#"))):
            out[-1] += " " + line.strip()
        else:
            out.append(line.rstrip())
        if fence:
            code = not code
    return "\n".join(out)


def notes(changelog, tag):
    cli = tag.startswith("cli-v")
    version = tag.removeprefix("cli-v" if cli else "v")
    if cli:
        body = between(changelog, f"### CLI {version}", r"^##+ |^\[")
    else:
        body = between(changelog, f"## [{version}]", r"^## |^\[")
    if body is None or not body.strip():
        return None
    out = unwrap(body)
    if not cli:
        out += f"\n\n```bash\ndocker pull ghcr.io/mr-karan/logchef:{tag}\n```"
        link = re.search(rf"^\[{re.escape(version)}\]: (\S+)$", changelog, re.M)
        if link:
            out += f"\n\n**Full changelog:** {link[1]}"
    return out + "\n"


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    text = notes(Path("CHANGELOG.md").read_text(encoding="utf-8"), sys.argv[1])
    if text is None:
        print(f"CHANGELOG.md has no section for {sys.argv[1]}", file=sys.stderr)
        sys.exit(3)
    sys.stdout.write(text)


if __name__ == "__main__":
    main()
