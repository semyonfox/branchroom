#!/usr/bin/env python3
import argparse
from io import StringIO
import json
from pathlib import Path
import re
import subprocess
import sys
import tokenize

BASELINE = Path("tools/comment-baseline.json")
C_STYLE = {".go", ".js", ".mjs", ".cjs", ".ts", ".mts", ".cts", ".css"}
HASH_STYLE = {".sh", ".bash", ".yaml", ".yml", ".toml"}
MARKUP = {".tmpl", ".html", ".vue", ".svg"}
QUOTED = r"""(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*')"""
BLOCK = r"/\*[\s\S]*?\*/"
LINE = r"//[^\n]*"
HTML = r"<!--[\s\S]*?-->"
TEMPLATE = r"{{-?\s*/\*[\s\S]*?\*/\s*-?}}"
DIRECTIVE = re.compile(
    r"^(?:Copyright\b|SPDX-License-Identifier:|@license\b|!|"
    r"go:|\+build\b|swagger:|in:\s*body\b|nolint\b|lint:|"
    r"eslint(?:-|\b)|(?:stylelint|prettier|shellcheck|yamllint|actionlint|revive)(?:[-:]|\b)|"
    r"@ts-(?:expect-error|ignore|check|nocheck)\b|pragma\b)"
)
GENERATED = re.compile(
    r"(?m)^[ \t]*(?://|#|/\*|<!--)[ \t]*(?:Code generated .*DO NOT EDIT\.?|@generated\b|DO NOT EDIT\b)"
)


def git(*args):
    return subprocess.check_output(["git", *args], text=True)


def branchroom_sources():
    merge = git("log", "-1", "--format=%H", "--grep=^Merge upstream main", "HEAD").strip()
    if not merge:
        raise ValueError("the upstream Gitea merge is missing, fetch the full history")

    upstream = set(git("ls-tree", "-r", "--name-only", "-z", f"{merge}^2").split("\0"))
    files = []
    for name in sorted(set(git("ls-files", "-z").split("\0")) - upstream):
        path = Path(name)
        if set(path.parts) & {"modelmigration", "fixtures", "testdata", "_mock_data", "vendor", "third_party", "node_modules"}:
            continue
        if name.endswith((".pb.go", "_gen.go", ".gen.go", ".generated.go", ".min.js", ".min.css")):
            continue
        if not path.is_file() or path.is_symlink():
            continue
        hook = name.startswith(".githooks/") and path.stat().st_mode & 0o111
        if path.suffix in C_STYLE | HASH_STYLE | MARKUP | {".py"} or hook:
            files.append(path)
    if not files:
        return files

    attributes = git("check-attr", "-z", "linguist-generated", "linguist-vendored", "--", *map(str, files)).split("\0")
    excluded = {name for name, _, value in zip(attributes[::3], attributes[1::3], attributes[2::3]) if value in {"set", "true"}}
    return [path for path in files if str(path) not in excluded]


def tokens(path, source):
    suffix = path.suffix
    if suffix == ".py":
        lines = [0, *(match.end() for match in re.finditer("\n", source))]
        for token in tokenize.generate_tokens(StringIO(source).readline):
            if token.type == tokenize.COMMENT:
                yield lines[token.start[0] - 1] + token.start[1], token.string
        return

    if suffix in MARKUP:
        if suffix == ".vue":
            for section in re.finditer(r"<(script|style)\b[^>]*>([\s\S]*?)</\1\s*>", source):
                language = ".js" if section[1] == "script" else ".css"
                for start, comment in tokens(path.with_suffix(language), section[2]):
                    yield section.start(2) + start, comment
        pattern = rf"(?P<comment>{TEMPLATE}|{HTML})"
    elif suffix in C_STYLE:
        comment = BLOCK if suffix == ".css" else rf"{BLOCK}|{LINE}"
        raw = r"\x60[^\x60]*\x60" if suffix == ".go" else r"\x60(?:\\[\s\S]|[^\x60\\])*\x60"
        pattern = rf"{QUOTED}|{raw}|(?P<comment>{comment})"
    else:
        pattern = rf"{QUOTED}|\\[^\n]|(?P<comment>(?<!\S)#[^\n]*)"
    for match in re.finditer(pattern, source):
        if match["comment"]:
            yield match.start(), match["comment"]


def comment_blocks(path, source):
    block = None
    for start, comment in sorted(tokens(path, source)):
        line_start = source.rfind("\n", 0, start) + 1
        indent = source[line_start:start]
        if block:
            previous_start, previous, previous_indent = block
            gap = source[previous_start + len(previous):start]
            if (
                path.suffix == ".go"
                and indent == previous_indent
                and not indent.strip()
                and gap == "\n" + indent
                and comment.startswith("//")
                and previous.startswith("//")
            ):
                block = previous_start, source[previous_start:start + len(comment)], indent
                continue
            yield previous_start, previous
        block = start, comment, indent
    if block:
        yield block[0], block[1]


def comment_text(comment):
    return re.sub(r"^(?:{{-?\s*/\*|<!--|//|/\*|#)\s*|(?:\*/\s*-?}}|-->|\*/)\s*$", "", comment).strip()


def exempt(comment):
    text = comment_text(comment)
    return DIRECTIVE.match(text) or re.fullmatch(r"ADR-\d{4}", text)


def count_lines(comment):
    if re.search(r"(?m)^\s*//\s*swagger:", comment):
        return 0
    lines = comment.splitlines()
    if comment.startswith("//"):
        return sum(not exempt(line.lstrip()) for line in lines)
    return 0 if exempt(comment) else len(lines)


def inventory():
    counts = {}
    for path in branchroom_sources():
        source = path.read_text(encoding="utf-8")
        if GENERATED.search(source[:4096]):
            continue
        count = sum(count_lines(comment) for _, comment in comment_blocks(path, source))
        if count:
            counts[str(path)] = count
    return counts


def main():
    parser = argparse.ArgumentParser(description="Check Branchroom's per-file comment counts")
    parser.add_argument("--write-baseline", action="store_true", help="record counts for review in the PR")
    args = parser.parse_args()
    actual = inventory()
    if args.write_baseline:
        BASELINE.write_text(json.dumps(actual, indent=2, sort_keys=True) + "\n", encoding="utf-8")
        return 0

    expected = json.loads(BASELINE.read_text(encoding="utf-8"))
    mismatches = sorted(path for path in actual.keys() | expected.keys() if actual.get(path) != expected.get(path))
    for path in mismatches:
        print(f"{path}: {actual.get(path, 0)} comment lines, baseline {expected.get(path, 0)}", file=sys.stderr)
    if mismatches:
        print("Review the comments, then run python3 tools/lint-comments.py --write-baseline and include the baseline diff.", file=sys.stderr)
    return bool(mismatches)


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(f"lint-comments: {error}")
