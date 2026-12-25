#!/usr/bin/env python3
"""Tests for the risk-word check of scripts/nav-dispatch-legs.py."""
import contextlib
import importlib.util
import io
import os
import subprocess
import tempfile
import unittest
from unittest import mock

SCRIPT_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "nav-dispatch-legs.py")
HEADING = "### What ends it"


def _load_module():
    spec = importlib.util.spec_from_file_location("nav_dispatch_legs", SCRIPT_PATH)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


ndl = _load_module()


def _body(scope, context="Some state.", ends=None):
    section = "" if ends is None else f"{HEADING}\n{ends}\n\n"
    return f"## Context\n{context}\n\n## Scope\n{scope}\n\n{section}## Acceptance\n- [ ] it works\n"


class RiskWordsTest(unittest.TestCase):
    def test_words(self):
        cases = [
            ("in order with repeats", "Take the lock, drain, drop the lock.", ["lock", "drain", "lock"]),
            ("any case", "Timeout, then SIGTERM.", ["Timeout", "SIGTERM"]),
            ("parts of words", "unlock, blocked and skills", []),
            ("two-word term", "a time limit, also over a line: time\nlimit", ["time limit", "time limit"]),
            ("every word",
             "lock locks mutex timeout deadline SIGTERM SIGKILL kill kills killed cancel cancels "
             "cancelled canceled drain drains drained hang hangs",
             "lock locks mutex timeout deadline SIGTERM SIGKILL kill kills killed cancel cancels "
             "cancelled canceled drain drains drained hang hangs".split()),
        ]
        for name, scope, want in cases:
            with self.subTest(name):
                self.assertEqual(ndl.risk_words(_body(scope)), want)

    def test_only_the_scope_counts(self):
        self.assertEqual(ndl.risk_words(_body("Add a flag.", context="A lock and a timeout.")), [])

    def test_scope_ends_at_the_end_of_the_body(self):
        self.assertEqual(ndl.risk_words("## Scope\n### Part\nkill it"), ["kill"])

    def test_whole_body_without_a_scope(self):
        self.assertEqual(ndl.risk_words("## Context\nA lock.\n\n## Design\nA deadline.\n"), ["lock", "deadline"])

    def test_ends_section_is_not_counted(self):
        self.assertEqual(ndl.risk_words(_body("One lock.", ends="- the lock: a timeout, then SIGKILL")), ["lock"])
        self.assertEqual(ndl.risk_words(f"## Scope\n{HEADING}\n- a lock\n\n### Next\nkill it\n"), ["kill"])


class PreflightTest(unittest.TestCase):
    """Runs main with --dry-run on a task doc in a temporary repo with a ref origin/main."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = tmp.name
        # A git hook exports these; they would point git, also inside main, at the outer repo.
        env = {k: v for k, v in os.environ.items() if k not in ("GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE")}
        patcher = mock.patch.dict(os.environ, env, clear=True)
        patcher.start()
        self.addCleanup(patcher.stop)
        self._git("init", "-q")
        self._git("-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false",
                  "commit", "-q", "--no-verify", "--allow-empty", "-m", "init")
        self._git("update-ref", "refs/remotes/origin/main", "HEAD")

    def _git(self, *args):
        subprocess.run(["git", "-C", self.root, *args], check=True, capture_output=True)

    def _dry_run(self, body):
        doc = os.path.join(self.root, "TASK-1.md")
        with open(doc, "w", encoding="utf-8") as f:
            f.write(f"# Task\n\n## Legs\n\n### LEG A1 — repo: o/r — title: feat(x): y\n\n{body}")
        argv = [SCRIPT_PATH, doc, "--checkout", f"o/r={self.root}", "--dry-run"]
        out, err = io.StringIO(), io.StringIO()
        with mock.patch("sys.argv", argv), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = ndl.main()
        return code, err.getvalue()

    def assert_problem(self, body, *parts):
        code, err = self._dry_run(body)
        self.assertEqual(code, 2, err)
        lines = [line for line in err.splitlines() if HEADING in line]
        self.assertEqual(len(lines), 1, err)
        for part in ("A1:", *parts):
            self.assertIn(part, lines[0])

    def assert_clean(self, body):
        self.assertEqual(self._dry_run(body), (0, ""))

    def test_two_words_without_the_section(self):
        self.assert_problem(_body("Take the lock, then SIGTERM."), "2 risk words", "(lock, SIGTERM)")

    def test_at_most_five_different_words(self):
        self.assert_problem(_body("Lock lock mutex timeout deadline kill drain."),
                            "7 risk words", "(lock, mutex, timeout, deadline, kill)")

    def test_section_with_a_bullet(self):
        self.assert_clean(_body("Take the lock with a timeout.", ends="- the lock: ends at the timeout"))

    def test_section_without_a_bullet(self):
        self.assert_problem(_body("Take the lock with a timeout.", ends="The timeout ends it."))

    def test_bullet_under_the_next_heading(self):
        self.assert_problem(_body("Take the lock with a timeout.", ends="\n### Notes\n- a bullet"))

    def test_one_word(self):
        self.assert_clean(_body("Take the lock."))

    def test_words_in_the_context_only(self):
        self.assert_clean(_body("Add a flag.", context="A lock and a timeout."))

    def test_section_stays_in_the_filed_body(self):
        body = _body("Take the lock.", ends="- the lock: ends at the timeout")
        legs = ndl.parse_legs(f"### LEG A1 — repo: o/r — title: t\n{body}")
        self.assertIn(f"{HEADING}\n- the lock: ends at the timeout\n", legs[0]["body"])


if __name__ == "__main__":
    unittest.main()
