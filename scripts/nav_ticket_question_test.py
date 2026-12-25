#!/usr/bin/env python3
"""Tests for scripts/nav-ticket-question.py. A shell script takes the place of the program claude."""
import importlib.util
import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

SCRIPTS = Path(__file__).resolve().parent
SCRIPT_PATH = SCRIPTS / "nav-ticket-question.py"
REPORT_PATH = SCRIPTS.parent / ".agent/system/bench/ticket_question_experiment_2026-12.md"

# Records what the call sees in $FAKE_DIR/<first word of the title>, then runs the act of that leg.
FAKE_CLAUDE = r"""#!/bin/sh
cat > "$FAKE_DIR/stdin.$$"
leg=$(head -n 1 "$FAKE_DIR/stdin.$$" | cut -d' ' -f1)
d="$FAKE_DIR/$leg"
mkdir "$d"
mv "$FAKE_DIR/stdin.$$" "$d/stdin"
for a in "$@"; do printf '%s\0' "$a"; done > "$d/args"
env > "$d/env"
pwd > "$d/cwd"
ls -A > "$d/files"
cat src.txt > "$d/src"
. "$FAKE_DIR/$leg.act"
"""
SLEEP_WITH_CHILD = 'sleep 60 &\necho "$!" > "$d/child.tmp"\necho "$$" > "$d/pid"\nmv "$d/child.tmp" "$d/child"\nwait\n'
FAULT = "FAULT: the rule\nPLACE: src.txt:1\nCASE: a state -> a wrong result\n"


def _load_module():
    spec = importlib.util.spec_from_file_location("nav_ticket_question", SCRIPT_PATH)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


ntq = _load_module()


def _alive(pid):
    r = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True)
    return r.stdout.strip() != "" and not r.stdout.strip().startswith("Z")


def _wait_for(condition, seconds=10.0):
    end = time.monotonic() + seconds
    while time.monotonic() < end:
        if condition():
            return True
        time.sleep(0.05)
    return condition()


class TicketQuestionTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.fake, self.tmpdir, self.repo = (self.root / n for n in ("fake", "tmp", "repo"))
        for folder in (self.fake, self.tmpdir, self.repo, self.root / "bin"):
            folder.mkdir()
        program = self.root / "bin" / "claude"
        program.write_text(FAKE_CLAUDE)
        program.chmod(0o755)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith(("GIT_", "CLAUDE"))}
        self.env.update(PATH=f"{self.root / 'bin'}{os.pathsep}{os.environ['PATH']}",
                        TMPDIR=str(self.tmpdir), FAKE_DIR=str(self.fake))
        self.addCleanup(self._kill_left_over, self.fake)
        self._make_repo()

    def _git(self, *args):
        subprocess.run(["git", "-C", str(self.repo), "-c", "user.name=t", "-c", "user.email=t@example.com",
                        "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", *args],
                       check=True, capture_output=True, env=self.env)

    def _make_repo(self):
        self._git("init", "-q")
        (self.repo / ".claude").mkdir()
        (self.repo / "sub").mkdir()
        for name in ("CLAUDE.md", ".mcp.json", ".claude/settings.json", "src.txt", "sub/deep.txt"):
            (self.repo / name).write_text("on main\n")
        self._git("add", "-A", "-f")
        self._git("commit", "-q", "-m", "main")
        self._git("update-ref", "refs/remotes/origin/main", "HEAD")
        (self.repo / "only-in-tree.txt").write_text("x\n")
        (self.repo / "src.txt").write_text("changed in the tree\n")

    def _kill_left_over(self, fake):
        for name in ("pid", "child"):
            for path in fake.glob(f"*/{name}"):
                try:
                    os.kill(int(path.read_text()), signal.SIGKILL)
                except ProcessLookupError:
                    pass

    def _command(self, acts, *options, checkout=None):
        """acts: leg id -> shell text that the fake program runs for the leg."""
        doc = ["# TASK-1", "", "## Legs", ""]
        for leg_id, act in acts.items():
            (self.fake / f"{leg_id}.act").write_text(act)
            doc += [f"### LEG {leg_id} — repo: o/r — title: {leg_id} title", "", "## Scope",
                    f"rule of {leg_id}", ""]
        self.doc = self.root / "TASK-1.md"
        self.doc.write_text("\n".join(doc), encoding="utf-8")
        return [sys.executable, str(SCRIPT_PATH), str(self.doc),
                "--checkout", f"o/r={checkout or self.repo}", *options]

    def _run(self, acts, *options, env=None, checkout=None):
        return subprocess.run(self._command(acts, *options, checkout=checkout), capture_output=True,
                              text=True, encoding="utf-8", env={**self.env, **(env or {})}, timeout=60)

    def _seen(self, leg_id, name):
        return (self.fake / leg_id / name).read_text(encoding="utf-8")

    def _assert_no_temporary_folder(self):
        self.assertEqual(os.listdir(self.tmpdir), [])

    def test_blocks_in_document_order_and_a_fault_is_exit_zero(self):
        # A1 answers only after A2 has answered.
        wait_for_a2 = f'while [ ! -e "$FAKE_DIR/A2/done" ]; do sleep 0.05; done\nprintf "{FAULT}"\n'
        r = self._run({"A1": wait_for_a2, "A2": 'echo NONE\n: > "$d/done"\n'}, "--timeout", "30")
        self.assertEqual(r.stdout, f"=== A1 — A1 title\n{FAULT}\n=== A2 — A2 title\nNONE\n\n")
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self._seen("A1", "stdin"), "A1 title\n\n## Scope\nrule of A1\n")
        self._assert_no_temporary_folder()

    def test_only_asks_the_named_legs(self):
        r = self._run({"A1": "echo NONE", "A2": "echo NONE", "A3": "echo NONE"}, "--only", "A3,A1")
        self.assertEqual(r.stdout, "=== A1 — A1 title\nNONE\n\n=== A3 — A3 title\nNONE\n\n")
        self.assertFalse((self.fake / "A2").exists())

    def test_call_reads_the_export_of_origin_main(self):
        for name, checkout in (("root", self.repo), ("subfolder of the repository", self.repo / "sub")):
            leg_id = "A1" if name == "root" else "A2"
            with self.subTest(name):
                r = self._run({leg_id: "echo NONE"}, checkout=checkout)
                self.assertEqual(r.returncode, 0, r.stderr)
                self.assertEqual(self._seen(leg_id, "files").split(), ["src.txt", "sub"])
                self.assertEqual(self._seen(leg_id, "src"), "on main\n")

    def test_legs_of_one_repository_share_an_export(self):
        self._run({"A1": "echo NONE", "A2": "echo NONE"})
        self.assertEqual(self._seen("A1", "cwd"), self._seen("A2", "cwd"))

    def test_arguments(self):
        for leg_id, options, model in (("A1", (), "claude-opus-5-6"), ("A2", ("--model", "other"), "other")):
            with self.subTest(model):
                self._run({leg_id: "echo NONE"}, *options)
                self.assertEqual(self._seen(leg_id, "args").split("\0")[:-1], [
                    "-p", "--model", model, "--system-prompt", ntq.QUESTION,
                    "--tools", "Read,Grep,Glob", "--allowedTools", "Read,Grep,Glob",
                    "--setting-sources", "", "--strict-mcp-config", "--disable-slash-commands",
                    "--no-session-persistence", "--output-format", "text"])

    def test_environment(self):
        kept = {"CLAUDE_CODE_USE_BEDROCK": "1", "CLAUDE_CONFIG_DIR": "/config", "CLAUDE_CODE_SKIP_VERTEX_AUTH": "1",
                "CLAUDE_CODE_OAUTH_TOKEN": "test-oauth-token"}
        removed = {"GIT_DIR": "/nowhere", "CLAUDECODE": "1", "CLAUDE_CODE_ENTRYPOINT": "cli"}
        r = self._run({"A1": "echo NONE"}, env={**kept, **removed})
        self.assertEqual(r.returncode, 0, r.stderr)
        seen = dict(line.split("=", 1) for line in self._seen("A1", "env").splitlines() if "=" in line)
        self.assertEqual({k: v for k, v in seen.items() if k.startswith(("GIT_", "CLAUDE"))}, kept)

    def test_limit_kills_the_program_and_its_child(self):
        r = self._run({"A1": "echo partial\n" + SLEEP_WITH_CHILD, "A2": "echo NONE"}, "--timeout", "1")
        self.assertEqual(r.returncode, 1, r.stderr)
        self.assertIn("=== A1 — A1 title\nCALL FAILED: reached the limit of 1 seconds (exit code -9)", r.stdout)
        self.assertIn("standard output, last 300 characters: partial", r.stdout)
        self.assertIn("=== A2 — A2 title\nNONE\n", r.stdout)
        for name in ("pid", "child"):
            pid = int(self._seen("A1", name))
            self.assertTrue(_wait_for(lambda: not _alive(pid), 5), f"{name} is still alive")
        self._assert_no_temporary_folder()

    def test_a_child_that_holds_the_output_does_not_hold_the_call(self):
        r = self._run({"A1": 'sleep 60 &\necho "$!" > "$d/child"\necho NONE\n'}, "--timeout", "30")
        self.assertEqual((r.returncode, r.stdout), (0, "=== A1 — A1 title\nNONE\n\n"))
        self.assertTrue(_wait_for(lambda: not _alive(int(self._seen("A1", "child"))), 5))

    def test_failed_calls(self):
        cases = [
            ("A1", "echo 'Not logged in'; exit 3", "CALL FAILED: the program failed (exit code 3)", "Not logged in"),
            ("A2", "echo 'bad thing' >&2; exit 4", "CALL FAILED: the program failed (exit code 4)", "bad thing"),
            ("A3", "echo; echo 'a hint' >&2", "CALL FAILED: empty answer (exit code 0)", "a hint"),
        ]
        for leg_id, act, reason, detail in cases:
            with self.subTest(reason):
                r = self._run({leg_id: act, "B1": 'echo NONE; rm -r "$d"'})
                self.assertEqual(r.returncode, 1)
                self.assertIn(f"=== {leg_id} — {leg_id} title\n{reason}\n", r.stdout)
                self.assertIn(detail, r.stdout)
                self.assertIn("=== B1 — B1 title\nNONE\n", r.stdout)
                self._assert_no_temporary_folder()

    def test_failure_block_holds_the_last_300_characters(self):
        r = self._run({"A1": "printf 'START%0400dEND' 0; exit 1"})
        self.assertIn("standard output, last 300 characters: " + "0" * 297 + "END\n", r.stdout)

    def test_program_is_not_installed(self):
        tools = self.root / "tools"
        tools.mkdir()
        for name in ("git", "tar"):
            path = subprocess.run(["which", name], capture_output=True, text=True, check=True).stdout.strip()
            (tools / name).symlink_to(path)
        r = self._run({"A1": "echo NONE"}, env={"PATH": str(tools)})
        self.assertEqual(r.returncode, 1, r.stderr)
        self.assertIn("CALL FAILED: claude did not start", r.stdout)

    def test_stop_signals(self):
        ids = ["A1", "A2", "A3", "A4", "A5", "A6"]
        for number, signum in enumerate((signal.SIGTERM, signal.SIGINT, signal.SIGHUP)):
            with self.subTest(signum.name):
                self.fake = self.root / f"fake{number}"
                self.fake.mkdir()
                self.addCleanup(self._kill_left_over, self.fake)
                script = subprocess.Popen(self._command(dict.fromkeys(ids, SLEEP_WITH_CHILD)),
                                          env={**self.env, "FAKE_DIR": str(self.fake)},
                                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                self.addCleanup(script.wait)
                self.addCleanup(script.kill)
                self.assertTrue(_wait_for(lambda: len(list(self.fake.glob("*/child"))) == 4))
                script.send_signal(signum)
                self.assertEqual(script.wait(timeout=10), 128 + signum)
                self.assertEqual(sorted(p.name for p in self.fake.iterdir() if p.is_dir()), ids[:4])
                for path in [*self.fake.glob("*/pid"), *self.fake.glob("*/child")]:
                    self.assertTrue(_wait_for(lambda: not _alive(int(path.read_text())), 5), f"{path} is still alive")
                self._assert_no_temporary_folder()

    def test_wrong_arguments(self):
        acts = {"A1": "echo NONE"}
        good = self._command(acts)
        cases = [
            ("no checkout for the leg", good[:3]),
            ("checkout with no path", [*good, "--checkout", "o/r"]),
            ("unknown leg", [*good, "--only", "A1,B7"]),
            ("limit of zero", [*good, "--timeout", "0"]),
            ("no such document", [*good[:2], str(self.root / "no.md"), *good[3:]]),
            ("checkout is not a repository", self._command(acts, checkout=self.tmpdir)),
        ]
        for name, cmd in cases:
            with self.subTest(name):
                r = subprocess.run(cmd, capture_output=True, text=True, env=self.env, timeout=60)
                self.assertEqual(r.returncode, 2, r.stderr)
                self.assertFalse((self.fake / "A1").exists())
                self._assert_no_temporary_folder()

    def test_document_is_not_changed(self):
        cmd = self._command({"A1": "echo NONE"})
        before = self.doc.read_bytes()
        subprocess.run(cmd, env=self.env, capture_output=True, check=True, timeout=60)
        self.assertEqual(self.doc.read_bytes(), before)

    def test_question_is_the_text_of_the_report(self):
        section = REPORT_PATH.read_text(encoding="utf-8").split("\n## The question\n", 1)[1]
        self.assertEqual(ntq.QUESTION, section.split("```\n", 1)[1].split("\n```", 1)[0])


if __name__ == "__main__":
    unittest.main()
