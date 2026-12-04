#!/usr/bin/env python3
"""Table-driven tests for scripts/release-tag-guard.sh (GH-6908)."""
import os
import subprocess
import tempfile
import unittest

SCRIPT_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), "release-tag-guard.sh")


def run_guard(tag, tags=None, list_file=None):
    """Run the guard with RELEASE_TAG_LIST_FILE.

    tags: names written to a temporary list file. list_file: a path used as
    is (for an absent file). Returns (exit code, stdout, stderr).
    """
    with tempfile.TemporaryDirectory() as tmp:
        if list_file is None:
            list_file = os.path.join(tmp, "tags.txt")
            with open(list_file, "w", encoding="utf-8") as f:
                f.write("".join(name + "\n" for name in tags or []))
        env = dict(os.environ, RELEASE_TAG_LIST_FILE=list_file)
        proc = subprocess.run(
            ["bash", SCRIPT_PATH, tag],
            env=env,
            capture_output=True,
            text=True,
            check=False,
        )
    return proc.returncode, proc.stdout, proc.stderr


class ReleaseTagGuardTest(unittest.TestCase):
    def test_cases(self):
        absent = os.path.join(tempfile.gettempdir(), "release-tag-guard-absent", "tags.txt")
        cases = [
            # (name, tag, tags, list_file, want_code, want_stdout_parts)
            ("highest of the list", "v2.332.0",
             ["v2.331.3", "v2.332.0", "v2.330.0"], None, 0, ["newest: v2.332.0"]),
            ("higher than each and not in the list", "v2.333.0",
             ["v2.331.3", "v2.332.0"], None, 0, ["newest: v2.333.0"]),
            ("older tag", "v2.331.4",
             ["v2.331.3", "v2.332.0", "v2.331.4"], None, 3,
             ["older: v2.331.4 is older than v2.332.0"]),
            ("numbers compared as numbers", "v2.99.0",
             ["v2.99.0", "v2.100.0"], None, 3, ["older: v2.99.0 is older than v2.100.0"]),
            ("names that are not plain version tags do not count", "v2.332.0",
             ["v2.332.0", "v2.400.0-rc1", "v3.0.0.1", "2.500.0", "nightly", "v9.0"],
             None, 0, ["newest: v2.332.0"]),
            ("argument not a plain version tag", "v2.332.0-rc1",
             ["v2.400.0"], None, 0, ["not a plain version tag"]),
            ("argument not a plain version tag, absent list file", "nightly",
             None, absent, 0, ["not a plain version tag"]),
            ("empty list", "v2.332.0", [], None, 0, ["newest: v2.332.0"]),
        ]
        for name, tag, tags, list_file, want_code, want_parts in cases:
            with self.subTest(name):
                code, out, err = run_guard(tag, tags=tags, list_file=list_file)
                self.assertEqual(code, want_code, f"stdout={out!r} stderr={err!r}")
                for part in want_parts:
                    self.assertIn(part, out)

    def test_absent_list_file_fails(self):
        absent = os.path.join(tempfile.gettempdir(), "release-tag-guard-absent", "tags.txt")
        code, out, err = run_guard("v2.332.0", list_file=absent)
        self.assertEqual(code, 1)
        self.assertNotIn("newest", out)
        self.assertIn("error", err)


if __name__ == "__main__":
    unittest.main()
