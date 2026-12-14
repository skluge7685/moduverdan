"""Pulls updates from the original moduverdan repository into a fork or a copy.

A copy has no shared git history with the original, so the update path does
not rely on one. Instead the application records which original release it is
based on (`.upstream.json`) and updates run as a three-way merge:

    base    = the recorded original release
    ours    = the application's HEAD
    theirs  = the new original release

The merge happens on git objects only (`git merge-tree`); the working tree is
never touched. The result goes to its own branch, `update/upstream-<version>`,
after these checks:

* conflicts in files the application does not own abort the update,
* application-owned files (app.json, .upstream.json, plus `owned` entries in
  .upstream.json) keep the application's version; if the application has none
  yet, the original's version is added once as a starting value,
* new or changed database migrations must pass dev/check_migrations.py,
* an optional --verify command must succeed in a checkout of the result.

Commands: init, check, update [--apply], rollback. Requires git >= 2.40.
"""
import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

RECORD = ".upstream.json"
SCAFFOLD = "scaffold.json"
OWNED_ALWAYS = (RECORD, "app.json")
VERSION = re.compile(r"^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$")
NOTEWORTHY = (
    (re.compile(r"/migrations/[^/]+\.sql$"), "database migrations"),
    (re.compile(r"^docs/module-contract/"), "module contract"),
    (re.compile(r"^(\.env\.example|docker-compose\.yml|scripts/init\.sh)$"), "local setup (re-run scripts/init.sh)"),
    (re.compile(r"(^|/)manifest\.json$"), "module manifest (re-run scripts/init.sh to sign it)"),
    (re.compile(r"^\.github/workflows/"), "CI workflows"),
)


class UpdateError(Exception):
    """A problem the user must fix; the application is left unchanged."""


def git(root, *args, check=True, input_text=None, env=None):
    result = subprocess.run(
        ["git", "-C", str(root), *args],
        capture_output=True, text=True, input=input_text, env=env,
    )
    if check and result.returncode != 0:
        raise UpdateError(f"git {' '.join(args[:3])} failed: {result.stderr.strip() or result.stdout.strip()}")
    return result


def version_key(version):
    match = VERSION.match(version)
    if not match:
        raise UpdateError(f"{version!r} is not a version like 1.2.3 or 1.2.3-rc.1")
    major, minor, patch, pre = match.groups()
    # A release sorts after its own pre-releases; numeric identifiers sort before text.
    identifiers = tuple((0, int(p), "") if p.isdigit() else (1, 0, p) for p in pre.split(".")) if pre else ()
    return (int(major), int(minor), int(patch), 1 if pre is None else 0, identifiers)


def tag_name(version):
    return version if version.startswith("v") else f"v{version}"


def load_record(root):
    path = Path(root) / RECORD
    if not path.is_file():
        raise UpdateError(f"{RECORD} not found; run 'scripts/update.sh init' first")
    try:
        record = json.loads(path.read_text(encoding="utf-8"))
    except json.JSONDecodeError as error:
        raise UpdateError(f"{RECORD} is not valid JSON: {error}") from error
    for field in ("repository", "version", "commit"):
        if not isinstance(record.get(field), str) or not record[field]:
            raise UpdateError(f"{RECORD} lacks '{field}'")
    return record


def fetch_upstream(root, repository):
    result = git(root, "fetch", "--quiet", "--no-tags", repository, "+refs/tags/*:refs/upstream/tags/*", check=False)
    if result.returncode != 0:
        raise UpdateError(f"could not fetch {repository}: {result.stderr.strip()}")


def upstream_versions(root):
    names = git(root, "for-each-ref", "--format=%(refname:strip=3)", "refs/upstream/tags").stdout.split()
    return sorted((n.removeprefix("v") for n in names if VERSION.match(n)), key=version_key)


def resolve_tag(root, version):
    result = git(root, "rev-parse", "--verify", "--quiet", f"refs/upstream/tags/{tag_name(version)}^{{commit}}", check=False)
    if result.returncode != 0:
        raise UpdateError(f"the original repository has no release {tag_name(version)}")
    return result.stdout.strip()


def resolve_base(root, record):
    """The recorded release, verified against the recorded commit."""
    commit = resolve_tag(root, record["version"])
    if commit != record["commit"]:
        raise UpdateError(
            f"release {tag_name(record['version'])} now points to {commit[:12]} but {RECORD} recorded "
            f"{record['commit'][:12]}; the original moved a tag, refusing to update"
        )
    return commit


def choose_target(root, record, explicit, allow_pre):
    if explicit:
        return explicit.removeprefix("v")
    base = version_key(record["version"])
    candidates = [v for v in upstream_versions(root) if version_key(v) > base]
    if not allow_pre:
        candidates = [v for v in candidates if VERSION.match(v).group(4) is None]
    return candidates[-1] if candidates else None


def owned_paths(record):
    extra = record.get("owned", [])
    if not isinstance(extra, list) or not all(isinstance(p, str) and p and not p.startswith("/") and ".." not in p.split("/") for p in extra):
        raise UpdateError(f"'owned' in {RECORD} must be a list of relative paths")
    return list(OWNED_ALWAYS) + extra


def describe_changes(root, base, target):
    log = git(root, "log", "--no-merges", "--format=  %h %s", f"{base}..{target}").stdout.rstrip()
    stat = git(root, "diff", "--shortstat", base, target).stdout.strip()
    changed = git(root, "diff", "--name-only", base, target).stdout.split()
    notes = sorted({label for path in changed for pattern, label in NOTEWORTHY if pattern.search(path)})
    return log, stat, notes


def merge_trees(root, base, target):
    """Three-way merge on objects only. Returns (tree, conflicted paths)."""
    result = git(root, "merge-tree", "--write-tree", "--name-only", "-z", "--no-messages",
                 f"--merge-base={base}", "HEAD", target, check=False)
    if result.returncode not in (0, 1):
        raise UpdateError(f"git merge-tree failed: {result.stderr.strip()}")
    parts = [p for p in result.stdout.split("\0") if p]
    return parts[0], parts[1:]


def with_owned_files(root, tree, owned, record_text):
    """Returns a tree where application-owned paths keep the application's version."""
    with tempfile.TemporaryDirectory() as scratch:
        env = {**os.environ, "GIT_INDEX_FILE": str(Path(scratch) / "index")}
        git(root, "read-tree", tree, env=env)
        for path in owned:
            ours = [e for e in git(root, "ls-tree", "-r", "-z", "HEAD", "--", path).stdout.split("\0") if e]
            if not ours:
                # Owned means "never overwritten", not "never created": the original's
                # version is kept as a starting value when the application has none yet.
                continue
            for existing in git(root, "ls-files", "-z", "--", path, env=env).stdout.split("\0"):
                if existing:
                    git(root, "update-index", "--force-remove", "--", existing, env=env)
            for entry in ours:
                meta, name = entry.split("\t", 1)
                mode, _, sha = meta.split()
                git(root, "update-index", "--add", "--cacheinfo", f"{mode},{sha},{name}", env=env)
        blob = git(root, "hash-object", "-w", "--stdin", input_text=record_text).stdout.strip()
        git(root, "update-index", "--add", "--cacheinfo", f"100644,{blob},{RECORD}", env=env)
        return git(root, "write-tree", env=env).stdout.strip()


def cmd_init(args):
    root = Path(args.root)
    scaffold = {}
    if (root / SCAFFOLD).is_file():
        scaffold = json.loads((root / SCAFFOLD).read_text(encoding="utf-8"))
    repository = args.repo or scaffold.get("repository")
    version = args.version or scaffold.get("version")
    if not repository or not version:
        raise UpdateError(f"give --repo and --version (no {SCAFFOLD} found to read them from)")
    version_key(version)
    if (root / RECORD).exists() and not args.force:
        raise UpdateError(f"{RECORD} already exists; use --force to replace it")
    fetch_upstream(root, repository)
    commit = resolve_tag(root, version)
    record = {"repository": repository, "version": version.removeprefix("v"), "commit": commit, "owned": []}
    (root / RECORD).write_text(json.dumps(record, indent=2) + "\n", encoding="utf-8")
    print(f"Recorded base {tag_name(version)} ({commit[:12]}) of {repository} in {RECORD}. Commit this file.")
    return 0


def cmd_check(args):
    root = Path(args.root)
    record = load_record(root)
    fetch_upstream(root, record["repository"])
    base = resolve_base(root, record)
    target = choose_target(root, record, args.to, args.pre)
    print(f"Based on original release {tag_name(record['version'])} ({base[:12]}).")
    if target is None:
        print("Up to date: no newer release" + ("" if args.pre else " (use --pre to include pre-releases)") + ".")
        return 0
    if version_key(target) <= version_key(record["version"]):
        raise UpdateError(f"{tag_name(target)} is not newer than {tag_name(record['version'])}")
    commit = resolve_tag(root, target)
    log, stat, notes = describe_changes(root, base, commit)
    print(f"Newer release available: {tag_name(target)} ({commit[:12]}).\n{stat}\nChanges:\n{log}")
    if notes:
        print("Touches: " + ", ".join(notes))
    return 0


def run_checks(root, base_head, update_commit, verify):
    """Validates the result in a throw-away checkout; raises UpdateError on problems."""
    checker = Path(root) / "dev" / "check_migrations.py"
    scratch = tempfile.mkdtemp(prefix="update-check-")
    checkout = Path(scratch) / "tree"
    git(root, "worktree", "add", "--detach", "--quiet", str(checkout), update_commit)
    try:
        if checker.is_file():
            result = subprocess.run([sys.executable, str(checker), "--root", str(checkout), "--base", base_head],
                                    capture_output=True, text=True)
            if result.returncode != 0:
                raise UpdateError("the update breaks the database migration rules:\n" + result.stderr.strip())
        if verify:
            result = subprocess.run(verify, shell=True, cwd=checkout, capture_output=True, text=True)
            if result.returncode != 0:
                raise UpdateError(f"--verify command failed:\n{(result.stdout + result.stderr).strip()[-2000:]}")
    finally:
        git(root, "worktree", "remove", "--force", str(checkout), check=False)
        shutil.rmtree(scratch, ignore_errors=True)


def cmd_update(args):
    root = Path(args.root)
    record = load_record(root)
    fetch_upstream(root, record["repository"])
    base = resolve_base(root, record)
    target = choose_target(root, record, args.to, args.pre)
    if target is None:
        print("Up to date: no newer release" + ("" if args.pre else " (use --pre to include pre-releases)") + ".")
        return 0
    if version_key(target) <= version_key(record["version"]):
        raise UpdateError(f"{tag_name(target)} is not newer than {tag_name(record['version'])}")
    target_commit = resolve_tag(root, target)
    branch = f"update/upstream-{target}"
    head = git(root, "rev-parse", "HEAD").stdout.strip()
    existing = git(root, "rev-parse", "--verify", "--quiet", f"refs/heads/{branch}^{{commit}}", check=False)
    if existing.returncode == 0:
        # A prepared and reviewed update can be applied without redoing the merge.
        prepared = existing.stdout.strip()
        if args.apply and git(root, "rev-parse", f"{prepared}^").stdout.strip() == head:
            return apply_update(root, branch, prepared, head, target)
        raise UpdateError(f"branch {branch} already exists; apply it with 'update --apply' if your branch has not moved, or delete it")

    log, stat, notes = describe_changes(root, base, target_commit)
    print(f"Updating {tag_name(record['version'])} -> {tag_name(target)}\n{stat}\nChanges:\n{log}")
    if notes:
        print("Touches: " + ", ".join(notes))

    owned = owned_paths(record)
    tree, conflicts = merge_trees(root, base, target_commit)
    conflicts = [c for c in conflicts if not any(c == o or c.startswith(o.rstrip("/") + "/") for o in owned)]
    if conflicts:
        if args.keep_conflicts:
            return keep_conflicts(root, tree, branch, conflicts)
        raise UpdateError(
            "the update conflicts with local changes in:\n  " + "\n  ".join(conflicts)
            + "\nNothing was changed. Re-run with --keep-conflicts to resolve them by hand."
        )

    new_record = {**record, "version": target, "commit": target_commit}
    final_tree = with_owned_files(root, tree, owned, json.dumps(new_record, indent=2) + "\n")
    message = f"Update to original release {tag_name(target)}\n\nBase: {tag_name(record['version'])} ({base[:12]})\nTarget: {tag_name(target)} ({target_commit[:12]})\n"
    commit = git(root, "commit-tree", final_tree, "-p", "HEAD", "-m", message).stdout.strip()
    run_checks(root, head, commit, args.verify)

    git(root, "branch", branch, commit)
    print(f"\nPrepared branch {branch} ({commit[:12]}); your branch is unchanged.")
    if args.apply:
        return apply_update(root, branch, commit, head, target)
    print(f"Review it, then apply with: scripts/update.sh update --apply   (or: git merge --ff-only {branch})")
    return 0


def keep_conflicts(root, tree, branch, conflicts):
    directory = tempfile.mkdtemp(prefix="update-conflicts-", dir=Path(root).parent)
    git(root, "worktree", "add", "--quiet", "-b", branch, directory, "HEAD")
    git(directory, "read-tree", "-u", "--reset", tree)
    git(directory, "add", "-A")
    print(f"\nConflicts in:\n  " + "\n  ".join(conflicts))
    print(f"Resolve the conflict markers in {directory}, commit there, then merge {branch}.")
    print("Your own branch and working tree are unchanged.")
    return 1


def apply_update(root, branch, commit, head, target):
    if git(root, "status", "--porcelain", "--untracked-files=no").stdout.strip():
        raise UpdateError("commit or stash your changes before applying the update")
    tag = f"pre-update/{target}"
    git(root, "tag", "-f", "-a", tag, head, "-m", f"update-commit={commit}")
    git(root, "merge", "--ff-only", "--quiet", commit)
    git(root, "branch", "-D", branch, check=False)
    print(f"Applied. To undo: scripts/update.sh rollback   (restore point: tag {tag}).")
    print("Next: run scripts/init.sh (it re-derives local files and re-signs the module manifest).")
    return 0


def cmd_rollback(args):
    root = Path(args.root)
    tags = git(root, "for-each-ref", "--sort=-creatordate", "--format=%(refname:strip=2)", "refs/tags/pre-update").stdout.split()
    if not tags:
        raise UpdateError("no applied update found (no pre-update/* tag)")
    message = git(root, "tag", "-l", "--format=%(contents)", tags[0]).stdout
    match = re.search(r"update-commit=([0-9a-f]{40})", message)
    if not match:
        raise UpdateError(f"tag {tags[0]} does not record its update commit")
    commit = match.group(1)
    if git(root, "merge-base", "--is-ancestor", commit, "HEAD", check=False).returncode != 0:
        raise UpdateError(f"the update commit {commit[:12]} is not part of the current branch")
    if git(root, "status", "--porcelain", "--untracked-files=no").stdout.strip():
        raise UpdateError("commit or stash your changes before rolling back")
    result = git(root, "revert", "--no-edit", commit, check=False)
    if result.returncode != 0:
        git(root, "revert", "--abort", check=False)
        raise UpdateError("reverting the update conflicts with later changes; nothing was changed. "
                          f"Revert {commit[:12]} manually.\n{result.stderr.strip()}")
    git(root, "tag", "-d", tags[0])
    print(f"Rolled back {tags[0].removeprefix('pre-update/')}. The database is not reverted; "
          "updates only add backward-compatible migrations, so the previous version keeps working.")
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--root", default=str(Path(__file__).resolve().parents[1]))
    commands = parser.add_subparsers(dest="command", required=True)

    init = commands.add_parser("init", help="record the original release this application is based on")
    init.add_argument("--repo")
    init.add_argument("--version")
    init.add_argument("--force", action="store_true")
    for name in ("check", "update"):
        sub = commands.add_parser(name, help="show what is new" if name == "check" else "prepare (and optionally apply) an update")
        sub.add_argument("--to", help="update to this release instead of the latest")
        sub.add_argument("--pre", action="store_true", help="also consider pre-releases")
        if name == "update":
            sub.add_argument("--apply", action="store_true", help="fast-forward the current branch to the update")
            sub.add_argument("--keep-conflicts", action="store_true", help="on conflicts, leave a worktree to resolve them")
            sub.add_argument("--verify", help="shell command that must succeed in a checkout of the result")
    commands.add_parser("rollback", help="revert the last applied update")

    args = parser.parse_args(argv)
    handlers = {"init": cmd_init, "check": cmd_check, "update": cmd_update, "rollback": cmd_rollback}
    try:
        return handlers[args.command](args)
    except UpdateError as error:
        print(f"update: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
