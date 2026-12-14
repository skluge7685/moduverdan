import contextlib
import io
import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

import upstream_update as uu

REAL_CHECKER = Path(__file__).with_name("check_migrations.py")
GIT_ENV = {
    "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t.test",
    "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t.test",
}


def sh(cwd, *command):
    return subprocess.run(command, cwd=cwd, check=True, capture_output=True, text=True).stdout.strip()


def write(root, name, content):
    path = Path(root, name)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content)


def commit_all(root, message):
    sh(root, "git", "add", "-A")
    sh(root, "git", "commit", "-qm", message)


def run(root, *args):
    """Runs the tool; returns (exit code, stdout, stderr)."""
    out, err = io.StringIO(), io.StringIO()
    with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
        code = uu.main(["--root", str(root), *args])
    return code, out.getvalue(), err.getvalue()


class UpdateTests(unittest.TestCase):
    def setUp(self):
        for key, value in GIT_ENV.items():
            os.environ[key] = value
        self.tmp = Path(tempfile.mkdtemp(prefix="upstream-update-test-"))
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        self.upstream = self.tmp / "original"
        self.build_upstream()

    # --- fixtures -------------------------------------------------------------------

    def build_upstream(self):
        up = self.upstream
        up.mkdir()
        sh(up, "git", "init", "-q", "-b", "main")
        write(up, "README.md", "title\nbody line\nfooter\n")
        write(up, "app.json", '{"name": "moduverdan"}\n')
        write(up, "src/app.py", "print('v1')\n")
        write(up, "modules/ref/backend/migrations/001_init.sql", "CREATE TABLE ref.a (id INT);\n")
        write(up, "dev/check_migrations.py", REAL_CHECKER.read_text())
        write(up, "scaffold.json", json.dumps({"repository": str(up), "version": "1.0.0"}) + "\n")
        commit_all(up, "release 1.0.0")
        sh(up, "git", "tag", "v1.0.0")

        write(up, "README.md", "title UPDATED\nbody line\nfooter\n")
        write(up, "src/new.py", "print('new in 1.1.0')\n")
        write(up, "app.json", '{"name": "moduverdan", "upstreamChange": true}\n')
        write(up, "modules/ref/backend/migrations/002_add.sql", "ALTER TABLE ref.a ADD COLUMN b TEXT;\n")
        commit_all(up, "release 1.1.0")
        sh(up, "git", "tag", "v1.1.0")

    def extract_v1(self, directory):
        archive = subprocess.run(["git", "-C", str(self.upstream), "archive", "v1.0.0"], check=True, capture_output=True).stdout
        subprocess.run(["tar", "-x", "-C", str(directory)], input=archive, check=True)

    def make_fork(self):
        fork = self.tmp / "fork"
        sh(self.tmp, "git", "clone", "-q", str(self.upstream), str(fork))
        sh(fork, "git", "checkout", "-q", "--detach", "v1.0.0")
        sh(fork, "git", "checkout", "-q", "-B", "app")
        self.localize(fork)
        return fork

    def make_copy(self):
        copy = self.tmp / "copy"
        copy.mkdir()
        self.extract_v1(copy)
        sh(copy, "git", "init", "-q", "-b", "app")
        commit_all(copy, "copied from the original")
        self.localize(copy)
        return copy

    def localize(self, root):
        """Local work that an update must preserve."""
        write(root, "app.json", '{"name": "acme-shop"}\n')
        write(root, "README.md", "title\nbody line\nfooter - my own text\n")
        write(root, "modules/mine/backend/migrations/001_mine.sql", "CREATE TABLE mine.a (id INT);\n")
        commit_all(root, "local changes")
        self.assertEqual(run(root, "init", "--repo", str(self.upstream), "--version", "1.0.0")[0], 0)
        commit_all(root, "record original base")

    def head(self, root):
        return sh(root, "git", "rev-parse", "HEAD")

    def release(self, version, files, message):
        for name, content in files.items():
            write(self.upstream, name, content)
        commit_all(self.upstream, message)
        sh(self.upstream, "git", "tag", f"v{version}")

    def assert_untouched(self, root, head):
        self.assertEqual(self.head(root), head)
        self.assertEqual(sh(root, "git", "status", "--porcelain"), "")
        self.assertEqual(sh(root, "git", "branch", "--list", "update/*"), "")
        self.assertEqual(len(sh(root, "git", "worktree", "list").splitlines()), 1)

    # --- behaviour --------------------------------------------------------------------

    def test_fork_and_copy_receive_updates_and_keep_their_own_work(self):
        for kind, make in (("fork", self.make_fork), ("copy", self.make_copy)):
            with self.subTest(kind=kind):
                root = make()
                before = self.head(root)
                code, out, err = run(root, "update", "--apply")
                self.assertEqual(code, 0, err)
                self.assertIn("v1.0.0 -> v1.1.0", out)

                self.assertEqual(Path(root, "src/new.py").read_text(), "print('new in 1.1.0')\n")
                self.assertTrue(Path(root, "modules/ref/backend/migrations/002_add.sql").exists())
                self.assertEqual(Path(root, "README.md").read_text(), "title UPDATED\nbody line\nfooter - my own text\n")
                self.assertEqual(Path(root, "app.json").read_text(), '{"name": "acme-shop"}\n', "app.json is application-owned")
                self.assertTrue(Path(root, "modules/mine/backend/migrations/001_mine.sql").exists())

                record = uu.load_record(root)
                self.assertEqual(record["version"], "1.1.0")
                self.assertEqual(record["commit"], sh(self.upstream, "git", "rev-parse", "v1.1.0"))
                self.assertEqual(sh(root, "git", "rev-parse", "HEAD~1"), before, "one update commit on top")
                self.assertEqual(sh(root, "git", "status", "--porcelain"), "")
                self.assertEqual(sh(root, "git", "branch", "--list", "update/*"), "")
                self.assertIn("pre-update/1.1.0", sh(root, "git", "tag", "-l"))
                shutil.rmtree(root)

    def test_check_reports_what_is_new_without_changing_anything(self):
        root = self.make_copy()
        before = self.head(root)
        code, out, _ = run(root, "check")
        self.assertEqual(code, 0)
        for expected in ("v1.0.0", "v1.1.0", "release 1.1.0", "database migrations"):
            self.assertIn(expected, out)
        self.assert_untouched(root, before)

    def test_up_to_date_after_applying(self):
        root = self.make_fork()
        self.assertEqual(run(root, "update", "--apply")[0], 0)
        code, out, _ = run(root, "update")
        self.assertEqual(code, 0)
        self.assertIn("Up to date", out)

    def test_update_without_apply_only_creates_a_branch(self):
        root = self.make_copy()
        before = self.head(root)
        code, out, _ = run(root, "update")
        self.assertEqual(code, 0)
        self.assertEqual(self.head(root), before)
        self.assertFalse(Path(root, "src/new.py").exists())
        self.assertIn("update/upstream-1.1.0", sh(root, "git", "branch", "--list", "update/*"))
        self.assertIn("--apply", out)
        self.assertEqual(run(root, "update")[0], 1, "an existing update branch is not silently replaced")

        code, out, err = run(root, "update", "--apply")
        self.assertEqual(code, 0, err)
        self.assertIn("Applied", out)
        self.assertTrue(Path(root, "src/new.py").exists())
        self.assertEqual(uu.load_record(root)["version"], "1.1.0")
        self.assertEqual(sh(root, "git", "branch", "--list", "update/*"), "")

    def test_a_prepared_update_is_not_applied_after_the_branch_moved(self):
        root = self.make_copy()
        self.assertEqual(run(root, "update")[0], 0)
        write(root, "notes.txt", "later work\n")
        commit_all(root, "work after preparing the update")
        code, _, err = run(root, "update", "--apply")
        self.assertEqual(code, 1)
        self.assertIn("already exists", err)
        self.assertFalse(Path(root, "src/new.py").exists())

    def test_conflict_aborts_and_leaves_the_application_unchanged(self):
        for kind, make in (("fork", self.make_fork), ("copy", self.make_copy)):
            with self.subTest(kind=kind):
                root = make()
                write(root, "README.md", "title LOCAL\nbody line\nfooter\n")
                commit_all(root, "conflicting local edit")
                before = self.head(root)
                code, _, err = run(root, "update", "--apply")
                self.assertEqual(code, 1)
                self.assertIn("README.md", err)
                self.assertIn("Nothing was changed", err)
                self.assert_untouched(root, before)
                shutil.rmtree(root)

    def test_keep_conflicts_leaves_a_worktree_to_resolve_by_hand(self):
        root = self.make_copy()
        write(root, "README.md", "title LOCAL\nbody line\nfooter\n")
        commit_all(root, "conflicting local edit")
        before = self.head(root)
        code, out, _ = run(root, "update", "--keep-conflicts")
        self.assertEqual(code, 1)
        self.assertEqual(self.head(root), before, "the application's branch stays unchanged")
        worktrees = [line.split()[0] for line in sh(root, "git", "worktree", "list").splitlines()[1:]]
        self.assertEqual(len(worktrees), 1)
        self.addCleanup(shutil.rmtree, worktrees[0], ignore_errors=True)
        self.assertIn("<<<<<<<", Path(worktrees[0], "README.md").read_text())
        self.assertIn("README.md", out)

    def test_changes_to_owned_files_never_conflict(self):
        root = self.make_fork()
        # Upstream changed app.json in 1.1.0 and the application changed it too.
        code, _, err = run(root, "update", "--apply")
        self.assertEqual(code, 0, err)
        self.assertEqual(Path(root, "app.json").read_text(), '{"name": "acme-shop"}\n')

    def test_extra_owned_paths_from_the_record_keep_the_applications_version(self):
        root = self.make_fork()
        record = uu.load_record(root)
        record["owned"] = ["README.md"]
        write(root, ".upstream.json", json.dumps(record, indent=2) + "\n")
        write(root, "README.md", "title LOCAL\nbody line\nfooter\n")
        commit_all(root, "own the README")
        code, _, err = run(root, "update", "--apply")
        self.assertEqual(code, 0, err)
        self.assertEqual(Path(root, "README.md").read_text(), "title LOCAL\nbody line\nfooter\n")

    def test_owned_files_the_application_lacks_are_seeded_once_then_left_alone(self):
        self.release("1.2.0", {"config/site.json": '{"title": "original"}\n'}, "release 1.2.0 adds a config file")
        self.release("1.3.0", {"config/site.json": '{"title": "original, changed again"}\n'}, "release 1.3.0 changes it")
        root = self.make_copy()
        record = uu.load_record(root)
        record["owned"] = ["config/site.json"]
        write(root, ".upstream.json", json.dumps(record, indent=2) + "\n")
        commit_all(root, "declare the config file as owned")

        self.assertEqual(run(root, "update", "--to", "1.2.0", "--apply")[0], 0)
        self.assertEqual(Path(root, "config/site.json").read_text(), '{"title": "original"}\n', "seeded because it was missing")
        write(root, "config/site.json", '{"title": "mine"}\n')
        commit_all(root, "customise it")
        self.assertEqual(run(root, "update", "--to", "1.3.0", "--apply")[0], 0)
        self.assertEqual(Path(root, "config/site.json").read_text(), '{"title": "mine"}\n', "never overwritten afterwards")

    def test_the_original_introducing_an_owned_file_seeds_it_for_older_copies(self):
        root = self.make_copy()
        sh(root, "git", "rm", "-q", "app.json")
        commit_all(root, "a copy made before app.json existed")
        self.assertEqual(run(root, "update", "--apply")[0], 0)
        self.assertTrue(Path(root, "app.json").exists(), "the original's app.json is added as a starting value")

    def test_breaking_or_rewritten_migrations_are_refused(self):
        for version, files, expected in (
            ("1.2.0", {"modules/ref/backend/migrations/003_drop.sql": "ALTER TABLE ref.a DROP COLUMN b;\n"}, "drops an object"),
            ("1.3.0", {"modules/ref/backend/migrations/001_init.sql": "CREATE TABLE ref.a (id BIGINT);\n"}, "immutable"),
        ):
            with self.subTest(version=version):
                self.release(version, files, f"release {version}")
                root = self.make_copy()
                before = self.head(root)
                code, _, err = run(root, "update", "--to", version, "--apply")
                self.assertEqual(code, 1)
                self.assertIn("migration rules", err)
                self.assertIn(expected, err)
                self.assert_untouched(root, before)
                shutil.rmtree(root)

    def test_verify_command_must_succeed(self):
        root = self.make_fork()
        before = self.head(root)
        code, _, err = run(root, "update", "--verify", "test -f src/new.py && exit 3")
        self.assertEqual(code, 1)
        self.assertIn("--verify command failed", err)
        self.assert_untouched(root, before)
        code, _, _ = run(root, "update", "--verify", "test -f src/new.py")
        self.assertEqual(code, 0, "the checkout of the result contains the update")
        self.assertEqual(self.head(root), before)

    def test_rollback_restores_the_previous_state(self):
        root = self.make_copy()
        self.assertEqual(run(root, "update", "--apply")[0], 0)
        code, out, err = run(root, "rollback")
        self.assertEqual(code, 0, err)
        self.assertIn("Rolled back 1.1.0", out)
        self.assertFalse(Path(root, "src/new.py").exists())
        self.assertEqual(Path(root, "README.md").read_text(), "title\nbody line\nfooter - my own text\n")
        self.assertEqual(uu.load_record(root)["version"], "1.0.0")
        self.assertEqual(sh(root, "git", "status", "--porcelain"), "")
        self.assertEqual(run(root, "rollback")[0], 1, "there is nothing left to roll back")
        self.assertEqual(run(root, "update", "--apply")[0], 0, "the update can be applied again")

    def test_rollback_refuses_conflicting_later_changes(self):
        root = self.make_fork()
        self.assertEqual(run(root, "rollback")[0], 1)
        self.assertEqual(run(root, "update", "--apply")[0], 0)
        write(root, "src/new.py", "print('edited after the update')\n")
        commit_all(root, "later change")
        before = self.head(root)
        code, _, err = run(root, "rollback")
        self.assertEqual(code, 1)
        self.assertIn("conflicts with later changes", err)
        self.assert_untouched(root, before)

    def test_apply_and_rollback_require_a_clean_tree(self):
        root = self.make_fork()
        write(root, "README.md", "uncommitted\n")
        code, _, err = run(root, "update", "--apply")
        self.assertEqual(code, 1)
        self.assertIn("commit or stash", err)
        sh(root, "git", "checkout", "--", "README.md")
        sh(root, "git", "branch", "-D", "update/upstream-1.1.0")
        self.assertEqual(run(root, "update", "--apply")[0], 0)
        write(root, "README.md", "uncommitted\n")
        self.assertIn("commit or stash", run(root, "rollback")[2])

    def test_prereleases_are_only_offered_on_request(self):
        self.release("1.2.0-rc.1", {"src/rc.py": "rc\n"}, "release candidate")
        root = self.make_copy()
        self.assertNotIn("1.2.0-rc.1", run(root, "check")[1])
        self.assertIn("v1.2.0-rc.1", run(root, "check", "--pre")[1])
        self.assertEqual(run(root, "update", "--to", "v1.2.0-rc.1", "--apply")[0], 0)
        self.assertTrue(Path(root, "src/rc.py").exists())

    def test_a_moved_release_tag_is_refused(self):
        root = self.make_copy()
        sh(self.upstream, "git", "tag", "-f", "v1.0.0", "v1.1.0")
        code, _, err = run(root, "update")
        self.assertEqual(code, 1)
        self.assertIn("moved a tag", err)

    def test_unknown_or_older_targets_are_refused(self):
        root = self.make_fork()
        self.assertIn("no release v9.9.9", run(root, "update", "--to", "9.9.9")[2])
        self.assertIn("not newer", run(root, "check", "--to", "1.0.0")[2])
        self.assertIn("not a version", run(root, "update", "--to", "latest")[2])

    def test_init_requires_information_and_does_not_overwrite_silently(self):
        root = self.tmp / "bare"
        root.mkdir()
        sh(root, "git", "init", "-q", "-b", "main")
        code, _, err = run(root, "init")
        self.assertEqual(code, 1)
        self.assertIn("--repo and --version", err)
        repo = str(self.upstream)
        self.assertEqual(run(root, "init", "--repo", repo, "--version", "1.0.0")[0], 0)
        self.assertEqual(run(root, "init", "--repo", repo, "--version", "1.0.0")[0], 1)
        self.assertEqual(run(root, "init", "--repo", repo, "--version", "1.0.0", "--force")[0], 0)
        self.assertEqual(run(root, "init", "--repo", repo, "--version", "7.0.0", "--force")[0], 1)
        self.assertEqual(run(root, "init", "--repo", str(self.tmp / "missing"), "--version", "1.0.0", "--force")[0], 1)

    def test_init_reads_the_scaffold_file_of_a_copy(self):
        root = self.tmp / "fresh-copy"
        root.mkdir()
        self.extract_v1(root)
        sh(root, "git", "init", "-q", "-b", "main")
        self.assertEqual(run(root, "init")[0], 0)
        record = uu.load_record(root)
        self.assertEqual((record["version"], record["commit"]), ("1.0.0", sh(self.upstream, "git", "rev-parse", "v1.0.0")))

    def test_invalid_records_are_reported(self):
        root = self.make_fork()
        write(root, ".upstream.json", "{")
        self.assertIn("not valid JSON", run(root, "check")[2])
        write(root, ".upstream.json", '{"repository": "x"}')
        self.assertIn("lacks 'version'", run(root, "check")[2])
        record = {"repository": str(self.upstream), "version": "1.0.0",
                  "commit": sh(self.upstream, "git", "rev-parse", "v1.0.0"), "owned": ["../etc"]}
        write(root, ".upstream.json", json.dumps(record))
        code, _, err = run(root, "update")
        self.assertEqual(code, 1)
        self.assertIn("relative paths", err)

        no_record = self.tmp / "no-record"
        no_record.mkdir()
        sh(no_record, "git", "init", "-q", "-b", "main")
        code, _, err = run(no_record, "check")
        self.assertEqual(code, 1)
        self.assertIn("update.sh init", err)


class VersionOrdering(unittest.TestCase):
    def test_semantic_version_ordering(self):
        ordered = ["0.1.0-rc.1", "0.1.0-rc.2", "0.1.0-rc.10", "0.1.0", "0.2.0", "1.0.0-alpha", "1.0.0", "1.10.0"]
        keys = [uu.version_key(v) for v in ordered]
        self.assertEqual(keys, sorted(keys))
        self.assertEqual(uu.version_key("v1.2.3"), uu.version_key("1.2.3"))
        for bad in ("1.2", "latest", "1.2.3.4", ""):
            with self.assertRaises(uu.UpdateError):
                uu.version_key(bad)


if __name__ == "__main__":
    unittest.main()
