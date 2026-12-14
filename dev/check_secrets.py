"""Fails when secrets or per-installation key material would be committed.

Scans every file git tracks or could add (tracked and untracked but not
ignored). Local-only demo credentials in .env.example and the Keycloak realm
import are intentionally committed and do not match these patterns.

Usage: check_secrets.py [--root DIR]
"""
import argparse
import re
import subprocess
import sys
from pathlib import Path

CONTENT_PATTERNS = (
    (re.compile(r"-----BEGIN (?:[A-Z]+ )*PRIVATE KEY-----"), "private key"),
    (re.compile(r"\bgh[pousr]_[A-Za-z0-9]{30,}\b"), "GitHub token"),
    (re.compile(r"\bgithub_pat_[A-Za-z0-9_]{30,}\b"), "GitHub token"),
    (re.compile(r"\bAKIA[0-9A-Z]{16}\b"), "AWS access key"),
    (re.compile(r"\bxox[baprs]-[A-Za-z0-9-]{10,}\b"), "Slack token"),
)

FORBIDDEN_PATHS = (
    (re.compile(r"(^|/)\.installation/"), "per-installation key directory"),
    (re.compile(r"(^|/)\.env$"), "environment file with real values"),
    (re.compile(r"\.(key|pem|p12|pfx|kubeconfig)$"), "key or credential file"),
    (re.compile(r"(^|/)(kubeconfig|id_rsa|id_ed25519)$"), "key or credential file"),
    (re.compile(r"(^|/)trust-anchor\.pub$"), "per-installation trust anchor"),
    (re.compile(r"(^|/)manifest\.sig$"), "per-installation manifest signature"),
)

MAX_BYTES = 1_000_000


def candidate_files(root: Path) -> list[str]:
    result = subprocess.run(
        ["git", "-C", str(root), "ls-files", "--cached", "--others", "--exclude-standard", "-z"],
        capture_output=True,
    )
    if result.returncode != 0:
        raise SystemExit(
            f"{root} is not a git repository. A plain copy needs its own repository first: run 'git init'."
        )
    return [name for name in result.stdout.decode("utf-8").split("\0") if name]


def findings(root: Path) -> list[str]:
    problems = []
    for name in candidate_files(root):
        if not (root / name).is_file():
            continue
        for pattern, label in FORBIDDEN_PATHS:
            if pattern.search(name):
                problems.append(f"{name}: {label} must not be committed")
        path = root / name
        if path.stat().st_size > MAX_BYTES:
            continue
        text = path.read_bytes().decode("utf-8", errors="ignore")
        for pattern, label in CONTENT_PATTERNS:
            if pattern.search(text):
                problems.append(f"{name}: contains a {label}")
    return problems


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[1]))
    args = parser.parse_args()
    problems = findings(Path(args.root))
    for problem in problems:
        print(f"FAIL: {problem}", file=sys.stderr)
    if not problems:
        print("No secrets or per-installation key material found in committable files.")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
