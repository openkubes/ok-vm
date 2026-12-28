"""Exercise the actual Git comparison in an isolated repository per case."""

import os
from unittest.mock import patch
from pathlib import Path
import subprocess
import tempfile
import unittest

from docs_only import check_docs, docs_base, git, only_edits


class ScopeTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.chdir, Path.cwd())
        os.chdir(tmp.name)
        git("init", "-q", "-b", "main")
        git("config", "user.name", "CI")
        git("config", "user.email", "ci@example.invalid")
        git("config", "commit.gpgsign", "false")
        git("config", "core.hooksPath", os.devnull)
        Path("docs").mkdir()
        for name in ("README.md", "ROADMAP.md", "docs/architecture.md", "main.go"):
            Path(name).write_text(name + "\n")
        self.base = self.commit()

    def commit(self, name=None, text="edit\n"):
        if name:
            Path(name).write_text(text)
        git("add", "-A")
        git("commit", "-qm", "fixture")
        return git("rev-parse", "HEAD").decode().strip()

    def push(self, **overrides):
        event = dict(ref="refs/heads/main", before=self.base, after=git("rev-parse", "HEAD").decode().strip(),
                     created=False, forced=False, deleted=False)
        return docs_base("push", {**event, **overrides})

    def test_allowed_single_and_multi_commit_pushes(self):
        for name in ("README.md", "ROADMAP.md", "docs/architecture.md"):
            self.commit(name)
            self.assertEqual(self.push(), self.base)
        check_docs(self.base)

    def test_pr_and_merge_push_require_correct_parents(self):
        git("switch", "-qc", "branch")
        source = self.commit("README.md", "[Design](docs/architecture.md#api)\n")
        event = {"pull_request": {"base": {"sha": self.base}, "head": {"sha": source}}}
        self.assertIsNone(docs_base("pull_request", event))
        git("switch", "-q", "main")
        git("merge", "-q", "--no-ff", "-m", "merge", "branch")
        self.assertEqual(docs_base("pull_request", event), self.base)
        self.assertEqual(self.push(), self.base)
        check_docs(self.base)
        event["pull_request"]["head"]["sha"] = self.base
        self.assertIsNone(docs_base("pull_request", event))

    def test_code_before_docs_and_reverted_code(self):
        self.commit("main.go")
        self.commit("README.md")
        self.assertIsNone(self.push())
        self.commit("main.go", "main.go\n")
        self.assertIsNone(self.push())

    def test_mixed_and_unknown_docs(self):
        Path("README.md").write_text("edit")
        self.commit("docs/new.md")
        self.assertIsNone(self.push())

    def test_non_documentation_paths(self):
        for path in (b"go.sum", b"go.mod", b"Makefile", b"Dockerfile", b"scripts/dev-vm.sh",
                     b"charts/ok-vm/README.md", b".github/workflows/ci.yml", b"api/types.go",
                     b"contracts/README.md", b"examples/ubuntu-2404.yaml", b"docs/other.md"):
            self.assertFalse(only_edits(b":100644 100644 aaa bbb M\0" + path + b"\0"))

    def test_rename_over_documentation(self):
        Path("main.go").rename("README.md")
        self.commit()
        self.assertIsNone(self.push())

    def test_mode_change_deletion_and_symlink(self):
        path = Path("README.md")
        path.chmod(0o755)
        self.commit()
        self.assertIsNone(self.push())
        path.unlink()
        self.commit()
        self.assertIsNone(self.push())
        path.symlink_to("ROADMAP.md")
        self.commit()
        self.assertIsNone(self.push())

    def test_empty_invalid_or_unrelated_ranges(self):
        self.assertIsNone(self.push())
        tip = self.commit("README.md")
        for before in ("", "0" * 40, "invalid", "f" * 40):
            self.assertIsNone(self.push(before=before))
        self.assertIsNone(self.push(after=self.base))
        git("switch", "-qc", "other", self.base)
        self.commit("ROADMAP.md")
        self.assertIsNone(self.push(before=tip))
        self.assertFalse(only_edits(b"truncated\0"))

    def test_other_events_and_ambiguous_pushes(self):
        self.commit("README.md")
        for key in ("created", "forced", "deleted"):
            self.assertIsNone(self.push(**{key: True}))
        self.assertIsNone(self.push(ref="refs/tags/v1.0.0"))
        for event in ("workflow_dispatch", "schedule", "pull_request", "push"):
            self.assertIsNone(docs_base(event, {}))

    def test_unavailable_history(self):
        tip = self.commit("README.md")
        event = dict(before=self.base, after=tip, ref="refs/heads/main",
                     created=False, forced=False, deleted=False)
        for error in (OSError(), subprocess.TimeoutExpired("git", 30)):
            with patch("docs_only.git", side_effect=error):
                self.assertIsNone(docs_base("push", event))
        with patch("docs_only.git", return_value=b"true\n"):
            self.assertIsNone(docs_base("push", event))

    def test_bad_documentation_fails_lightweight_checks(self):
        for content in ("", "bad\0text", "[broken](missing.md)\n"):
            self.commit("README.md", content)
            with self.assertRaises(ValueError):
                check_docs(self.base)
        self.commit("README.md", "trailing space \n")
        with self.assertRaises(subprocess.CalledProcessError):
            check_docs(self.base)


if __name__ == "__main__":
    unittest.main()
