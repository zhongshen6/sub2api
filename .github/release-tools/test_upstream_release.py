"""Exercise release decisions and real Git merges without touching the checkout."""

from contextlib import chdir
from pathlib import Path
import tempfile
import unittest

from upstream_release import VERSION_FILE, git, merge_release, plan


class ReleasePlanTests(unittest.TestCase):
    def test_advances_only_the_official_version(self):
        for tag in ("v0.2.31", "v0.3.0", "v1.0.0"):
            with self.subTest(tag=tag):
                result = plan("0.2.30-custom.12", tag)
                self.assertEqual(result["changed"], "true")
                self.assertEqual(result["version"], tag[1:] + "-custom.12")
                self.assertEqual(result["tag"], tag + "-custom.12")
                self.assertEqual(result["upstream_tag"], tag)

    def test_same_release_is_eligible_only_for_publication_retry(self):
        # An interrupted publish can be retried without another source merge.
        result = plan("0.2.30-custom.2", "v0.2.30")
        self.assertEqual(result["changed"], "false")
        self.assertEqual(result["eligible"], "true")
        self.assertEqual(result["tag"], "v0.2.30-custom.2")

    def test_older_official_release_cannot_downgrade_the_fork(self):
        # A delayed official latest pointer must not roll a custom build back.
        result = plan("0.2.30-custom.2", "v0.2.29")
        self.assertEqual(result["changed"], "false")
        self.assertEqual(result["eligible"], "false")

    def test_version_comparison_is_numeric(self):
        self.assertEqual(plan("0.2.9-custom.2", "v0.2.10")["changed"], "true")

    def test_rejects_unreleased_refs_prereleases_and_invalid_suffixes(self):
        for tag in ("main", "v0.2.31-rc.1", "v0.2.31-custom.3", "v0.2.31\nx=y"):
            with self.subTest(tag=tag), self.assertRaises(ValueError):
                plan("0.2.30-custom.2", tag)
        for current in ("0.2.30", "0.2.30-custom", "0.2.30-custom.2-junk"):
            with self.subTest(current=current), self.assertRaises(ValueError):
                plan(current, "v0.2.31")


class ReleaseMergeTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        location = chdir(temporary.name)
        location.__enter__()
        self.addCleanup(location.__exit__, None, None, None)
        git("init", "-b", "main")
        git("config", "user.name", "Release Test")
        git("config", "user.email", "release@example.invalid")
        git("config", "core.autocrlf", "false")
        git("config", "commit.gpgsign", "false")
        VERSION_FILE.parent.mkdir(parents=True)
        VERSION_FILE.write_text("0.2.30\n", encoding="ascii")
        Path("shared.txt").write_text("base\n", encoding="ascii")
        self.commit("base")

        # Both branches change VERSION, reproducing the normal custom-release
        # conflict while keeping unrelated source changes independently mergeable.
        git("checkout", "-b", "upstream")
        VERSION_FILE.write_text("0.2.31\n", encoding="ascii")
        Path("upstream.txt").write_text("official change\n", encoding="ascii")
        self.commit("official release")
        git("tag", "v0.2.31")
        git("checkout", "-b", "custom", "main")
        VERSION_FILE.write_text("0.2.30-custom.2\n", encoding="ascii")
        Path("custom.txt").write_text("custom behavior\n", encoding="ascii")
        self.commit("custom feature")

    def commit(self, message):
        git("add", ".")
        git("commit", "-m", message)

    def test_resolves_only_version_and_merges_both_sources(self):
        # Verify resulting source and commit ancestry, not just a Git exit code.
        merge_release("v0.2.31", "0.2.31-custom.2")
        self.assertEqual(VERSION_FILE.read_bytes(), b"0.2.31-custom.2\n")
        self.assertEqual(Path("custom.txt").read_text(), "custom behavior\n")
        self.assertEqual(Path("upstream.txt").read_text(), "official change\n")
        self.assertEqual(git("status", "--porcelain").stdout.strip(), "")
        self.assertEqual(len(git("rev-list", "--parents", "-n", "1", "HEAD").stdout.split()), 3)

    def test_source_conflict_aborts_without_losing_custom_work(self):
        # A real source collision must leave the original custom branch intact.
        git("checkout", "upstream")
        Path("shared.txt").write_text("upstream\n", encoding="ascii")
        self.commit("upstream source change")
        git("checkout", "custom")
        Path("shared.txt").write_text("custom\n", encoding="ascii")
        self.commit("custom source change")
        original = git("rev-parse", "HEAD").stdout
        with self.assertRaises(RuntimeError):
            merge_release("upstream", "0.2.31-custom.2")
        self.assertEqual(git("rev-parse", "HEAD").stdout, original)
        self.assertEqual(Path("shared.txt").read_text(), "custom\n")
        self.assertEqual(VERSION_FILE.read_text(), "0.2.30-custom.2\n")
        self.assertEqual(git("status", "--porcelain").stdout.strip(), "")
        self.assertFalse(Path("upstream.txt").exists())

    def test_rejects_dirty_checkout(self):
        Path("custom.txt").write_text("uncommitted\n", encoding="ascii")
        with self.assertRaises(ValueError):
            merge_release("v0.2.31", "0.2.31-custom.2")
        self.assertEqual(Path("custom.txt").read_text(), "uncommitted\n")

    def test_rejects_mismatched_tag_version(self):
        # Never label source from one official tag as a different release.
        with self.assertRaises(ValueError):
            merge_release("v0.2.31", "0.2.32-custom.2")
        self.assertEqual(VERSION_FILE.read_text(), "0.2.30-custom.2\n")
        self.assertEqual(git("status", "--porcelain").stdout.strip(), "")


if __name__ == "__main__":
    unittest.main()
