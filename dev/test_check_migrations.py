import subprocess
import tempfile
import unittest
from pathlib import Path

import check_migrations as cm

SCRIPT = Path(__file__).with_name("check_migrations.py")


class StatementRules(unittest.TestCase):
    def test_additive_changes_are_allowed(self):
        sql = """
        CREATE TABLE IF NOT EXISTS reference.notes (id BIGINT PRIMARY KEY);
        ALTER TABLE reference.notes ADD COLUMN IF NOT EXISTS title TEXT;
        ALTER TABLE reference.notes ADD COLUMN pinned BOOLEAN NOT NULL DEFAULT false;
        CREATE INDEX IF NOT EXISTS notes_title ON reference.notes (title);
        """
        self.assertEqual(cm.violations(sql), [])

    def test_trigger_definitions_mentioning_delete_or_truncate_are_allowed(self):
        sql = """
        CREATE TRIGGER no_change BEFORE UPDATE OR DELETE ON t FOR EACH ROW EXECUTE FUNCTION f();
        CREATE TRIGGER no_truncate BEFORE TRUNCATE ON t FOR EACH STATEMENT EXECUTE FUNCTION f();
        """
        self.assertEqual(cm.violations(sql), [])

    def test_breaking_changes_are_reported(self):
        for sql in (
            "DROP TABLE reference.messages;",
            "ALTER TABLE t DROP COLUMN body;",
            "ALTER TABLE t RENAME COLUMN a TO b;",
            "ALTER TABLE t ALTER COLUMN a TYPE bigint;",
            "ALTER TABLE t ALTER COLUMN a SET NOT NULL;",
            "ALTER TABLE t ADD COLUMN a TEXT NOT NULL;",
            "TRUNCATE t;",
            "DELETE FROM t;",
            "SELECT 1; TRUNCATE t;",
        ):
            with self.subTest(sql=sql):
                self.assertTrue(cm.violations(sql))

    def test_comments_do_not_trigger_rules(self):
        self.assertEqual(cm.violations("-- DROP TABLE t;\n/* TRUNCATE t */ SELECT 1;"), [])

    def test_explicit_allowance_requires_a_reason(self):
        self.assertEqual(cm.violations("-- moduverdan:allow-breaking: contract step after v2\nDROP TABLE t;"), [])
        self.assertTrue(cm.violations("-- moduverdan:allow-breaking:\nDROP TABLE t;"))


class GitRules(unittest.TestCase):
    def git(self, root, *args):
        subprocess.run(["git", "-C", root, *args], check=True, capture_output=True)

    def run_check(self, root):
        return subprocess.run(
            ["python3", str(SCRIPT), "--root", root, "--base", "base"], capture_output=True, text=True
        )

    def test_released_migrations_are_immutable_and_new_ones_are_checked(self):
        with tempfile.TemporaryDirectory() as root:
            directory = Path(root, "modules/demo/backend/migrations")
            directory.mkdir(parents=True)
            (directory / "001_init.sql").write_text("CREATE TABLE demo.a (id INT);\n")
            self.git(root, "init", "-q", "-b", "main")
            self.git(root, "-c", "user.name=t", "-c", "user.email=t@t", "add", "-A")
            self.git(root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "base")
            self.git(root, "branch", "base")

            (directory / "002_add.sql").write_text("ALTER TABLE demo.a ADD COLUMN b TEXT;\n")
            self.git(root, "add", "-A")
            self.git(root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "additive")
            self.assertEqual(self.run_check(root).returncode, 0)

            (directory / "003_drop.sql").write_text("ALTER TABLE demo.a DROP COLUMN b;\n")
            (directory / "001_init.sql").write_text("CREATE TABLE demo.a (id BIGINT);\n")
            self.git(root, "add", "-A")
            self.git(root, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "bad")
            result = self.run_check(root)
            self.assertEqual(result.returncode, 1)
            self.assertIn("001_init.sql: released migrations are immutable", result.stderr)
            self.assertIn("003_drop.sql: drops an object", result.stderr)


if __name__ == "__main__":
    unittest.main()
