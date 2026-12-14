import subprocess
import tempfile
import unittest
from pathlib import Path

import check_secrets as cs

PRIVATE_KEY = "-----BEGIN " + "OPENSSH PRIVATE KEY-----\nabc\n"
GITHUB_TOKEN = "gh" + "o_" + "A" * 36


class SecretScan(unittest.TestCase):
    def repo(self, files: dict[str, str], ignore: str = ""):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = Path(directory.name)
        subprocess.run(["git", "-C", str(root), "init", "-q"], check=True)
        if ignore:
            (root / ".gitignore").write_text(ignore)
        for name, content in files.items():
            path = root / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(content)
        return root

    def test_clean_repository_passes(self):
        root = self.repo({"README.md": "hello", ".env.example": "PASSWORD=local-only\n"})
        self.assertEqual(cs.findings(root), [])

    def test_private_keys_and_tokens_are_found(self):
        root = self.repo({"notes.txt": PRIVATE_KEY, "ci.txt": f"token {GITHUB_TOKEN}"})
        found = " ".join(cs.findings(root))
        self.assertIn("notes.txt: contains a private key", found)
        self.assertIn("ci.txt: contains a GitHub token", found)

    def test_installation_files_must_not_be_committable(self):
        root = self.repo({".installation/module-signing.key": "x", ".env": "A=1", "m/manifest.sig": "x", "m/trust-anchor.pub": "x"})
        self.assertEqual(len(cs.findings(root)), 5)

    def test_ignored_installation_files_are_fine(self):
        root = self.repo({".installation/module-signing.key": "x", "m/manifest.sig": "x"}, ignore=".installation/\nmanifest.sig\n")
        self.assertEqual(cs.findings(root), [])


class WithoutGit(unittest.TestCase):
    def test_a_copy_without_a_repository_gets_a_clear_message(self):
        with tempfile.TemporaryDirectory() as directory:
            with self.assertRaises(SystemExit) as raised:
                cs.candidate_files(Path(directory))
            self.assertIn("git init", str(raised.exception))


if __name__ == "__main__":
    unittest.main()
