"""Checks that database migrations stay backward compatible.

Two rules protect the expand/contract upgrade path, where the previous
application version must keep working against the new schema:

* A migration that already exists on the base ref is immutable.
* New migrations must not contain destructive or breaking statements unless
  they carry an explicit `-- moduverdan:allow-breaking: <reason>` comment.

Usage: check_migrations.py [--base REF] [--root DIR]
Without --base the statement rules are applied to all migrations.
"""
import argparse
import re
import subprocess
import sys
from pathlib import Path

MIGRATION_GLOBS = (
    "services/*/internal/*/migrations/*.sql",
    "modules/*/backend/migrations/*.sql",
)

ALLOW = re.compile(r"--[ \t]*moduverdan:allow-breaking:[ \t]*\S")

BREAKING = (
    (re.compile(r"\bDROP\s+(TABLE|COLUMN|SCHEMA|INDEX|TYPE|CONSTRAINT)\b", re.I), "drops an object the previous version may use"),
    (re.compile(r"(?:^|;)\s*TRUNCATE\b", re.I), "deletes data"),
    (re.compile(r"(?:^|;)\s*DELETE\s+FROM\b", re.I), "deletes data"),
    (re.compile(r"\bRENAME\b", re.I), "renames an object the previous version may use"),
    (re.compile(r"\bALTER\s+COLUMN\b[^;]*\bTYPE\b", re.I | re.S), "changes a column type"),
    (re.compile(r"\bALTER\s+COLUMN\b[^;]*\bSET\s+NOT\s+NULL\b", re.I | re.S), "adds a NOT NULL constraint to an existing column"),
)
ADD_NOT_NULL_COLUMN = re.compile(r"\bADD\s+COLUMN\b[^;]*;", re.I | re.S)


def strip_comments(sql: str) -> str:
    sql = re.sub(r"/\*.*?\*/", " ", sql, flags=re.S)
    return re.sub(r"--[^\n]*", " ", sql)


def violations(sql: str) -> list[str]:
    if ALLOW.search(sql):
        return []
    code = strip_comments(sql)
    found = {reason for pattern, reason in BREAKING if pattern.search(code)}
    for statement in ADD_NOT_NULL_COLUMN.findall(code):
        if re.search(r"\bNOT\s+NULL\b", statement, re.I) and not re.search(r"\bDEFAULT\b", statement, re.I):
            found.add("adds a NOT NULL column without a DEFAULT")
    return sorted(found)


def migration_files(root: Path) -> list[Path]:
    files: list[Path] = []
    for pattern in MIGRATION_GLOBS:
        files.extend(root.glob(pattern))
    return sorted(files)


def changed_since(root: Path, base: str) -> tuple[set[str], set[str]]:
    """Returns (modified_or_deleted_existing, added) migration paths."""
    output = subprocess.run(
        ["git", "-C", str(root), "diff", "--name-status", "--no-renames", f"{base}...HEAD", "--", "*/migrations/*.sql"],
        check=True,
        capture_output=True,
        text=True,
    ).stdout
    modified, added = set(), set()
    for line in output.splitlines():
        status, _, path = line.partition("\t")
        (added if status == "A" else modified).add(path)
    return modified, added


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--base")
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[1]))
    args = parser.parse_args()
    root = Path(args.root)

    problems = []
    files = migration_files(root)
    if not files:
        problems.append("no migration files found")
    scope = {str(f.relative_to(root)) for f in files}
    if args.base:
        modified, added = changed_since(root, args.base)
        for path in sorted(modified):
            problems.append(f"{path}: released migrations are immutable; add a new migration instead")
        scope &= added
    for path in sorted(scope):
        for reason in violations((root / path).read_text(encoding="utf-8")):
            problems.append(f"{path}: {reason}; use expand/contract or add '-- moduverdan:allow-breaking: <reason>'")

    for problem in problems:
        print(f"FAIL: {problem}", file=sys.stderr)
    if not problems:
        print(f"{len(files)} migration(s) checked; no backward-incompatible changes.")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
