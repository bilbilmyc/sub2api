import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import sync


class SyncTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        os.chdir(tmp.name)
        subprocess.run(["git", "init", "-q", "-b", "custom"], check=True)
        git = sync.git
        git("config", "user.name", "Test")
        git("config", "user.email", "test@example.org")
        git("init", "--bare", "-q", "origin.git")
        git("remote", "add", "origin", "./origin.git")
        git("config", "url.file://" + tmp.name + "/origin.git.insteadOf",
            "https://github.com/Wei-Shaw/sub2api.git")
        self.version = Path("backend/cmd/server/VERSION")
        self.version.parent.mkdir(parents=True)
        self.version.write_text("0.2.33")
        self.workflow = Path(".github/workflows/ci.yml")
        self.workflow.parent.mkdir(parents=True)
        self.workflow.write_text("base")
        Path("file").write_text("base")
        git("add", "file", str(self.version), str(self.workflow))
        git("commit", "-m", "base")
        git("switch", "-qc", "release")
        self.version.write_text("0.2.34")
        self.workflow.write_text("upstream")
        Path("file").write_text("official")
        git("commit", "-am", "release")
        git("tag", "v0.2.34")
        git("push", "-q", "origin", "refs/tags/v0.2.34")
        git("switch", "-q", "custom")
        self.workflow.write_text("ours")
        git("commit", "-am", "custom")
        self.prs = []
        original = sync.run

        def fake(*args, **kwargs):
            if args[:2] == ("gh", "api"):
                return '{"draft":false,"prerelease":false,"published_at":"today","tag_name":"v0.2.34"}'
            if args[:3] == ("gh", "pr", "list"):
                return '[{"url":"pr"}]' if self.prs else '[]'
            if args[:3] == ("gh", "pr", "create"):
                self.prs.append(args)
                return "pr"
            if args[0] == "gh":
                raise AssertionError("Unexpected remote action")
            return original(*args, **kwargs)

        env = patch.dict(os.environ, GITHUB_REPOSITORY=sync.REPO, CHECK_ONLY="false",
                         GITHUB_OUTPUT="output", GITHUB_STEP_SUMMARY="summary",
                         GITHUB_SERVER_URL="https://github.com", GITHUB_RUN_ID="1")
        env.start()
        self.addCleanup(env.stop)
        mock = patch.object(sync, "run", side_effect=fake)
        mock.start()
        self.addCleanup(mock.stop)

    def test_stable_only(self):
        for field, value in (("draft", True), ("prerelease", True),
                             ("published_at", None), ("tag_name", "v0.2.34-rc.1"),
                             ("tag_name", "main")):
            release = dict(tag_name="v0.2.34", draft=False, prerelease=False, published_at="today")
            release[field] = value
            self.assertIsNone(sync.release_tag(release))

    def test_sync_without_modifying_custom(self):
        prev = sync.git("rev-parse", "HEAD")
        with patch.dict(os.environ, CHECK_ONLY="true"):
            sync.main()
        self.assertFalse(self.prs)
        sync.main()
        sync.main()
        self.assertEqual(len(self.prs), 1)
        self.assertNotIn("--draft", self.prs[0])
        head = Path("output").read_text().strip().split("=")[1]
        self.assertEqual(sync.git("rev-parse", "HEAD"), prev)
        self.assertTrue(sync.ancestor(prev, head))
        self.assertTrue(sync.ancestor("v0.2.34", head))
        self.assertEqual(sync.git("show", head + ":file"), "official")
        self.assertEqual(sync.git("show", head + ":" + str(self.workflow)), "ours")
        self.assertEqual(sync.git("ls-remote", "--tags", "origin", "ct-image-*"), "")
        sync.git("merge", "--ff-only", head)
        self.prs.clear()
        sync.main()
        self.assertFalse(self.prs)

    def test_conflict_draft_only(self):
        Path("file").write_text("custom")
        sync.git("commit", "-am", "overlap")
        with self.assertRaisesRegex(RuntimeError, "conflicts"):
            sync.main()
        self.assertIn("--draft", self.prs[0])
        self.assertFalse(Path("output").exists())
        self.assertEqual(Path("file").read_text(), "custom")
