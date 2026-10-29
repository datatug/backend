"""Hermetic artifact-binding tests; these do not claim a real CLI/emulator run."""
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[2] / "scripts/watch-native-cli-artifact.py"
MODULE = "github.com/datatug/datatug-cli"
SUM = "h1:" + "a" * 43 + "="


class NativeCLIArtifactTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name).resolve()
        self.artifact = self.root / "artifact"
        self.artifact.mkdir()
        (self.artifact / "datatug-cli").write_bytes(b"synthetic executable bytes")
        self.info = self.root / "module.info"
        self.info.write_text(json.dumps({"Version": "v0.128.0", "Origin": {
            "VCS": "git", "URL": "https://" + MODULE,
            "Hash": "1" * 40, "Ref": "refs/tags/v0.128.0"}}))
        self.module = self.root / "module.json"
        self.module.write_text(json.dumps({"Path": MODULE, "Version": "v0.128.0",
                                           "Sum": SUM, "Info": str(self.info)}))
        # The double supplies Go's parsed build-info output; the script never
        # executes an artifact. Native CI must still build the real pinned CLI.
        self.buildinfo = self.root / "buildinfo"
        self.buildinfo.write_text(f"executable: go1.27.3\n\tpath\t{MODULE}\n\tmod\t{MODULE}\tv0.128.0\t{SUM}\n")
        fake_go = self.root / "go"
        fake_go.write_text('#!/bin/sh\n[ "$1" = version ] && [ "$2" = -m ] || exit 42\ncat "$TEST_BUILDINFO"\n')
        fake_go.chmod(0o700)
        self.output = self.root / "output"
        self.exported = self.root / "environment"
        self.env = dict(os.environ, PATH=str(self.root) + os.pathsep + os.environ["PATH"],
                        TEST_BUILDINFO=str(self.buildinfo), GITHUB_REPOSITORY="datatug/backend",
                        GITHUB_SHA="2" * 40, GITHUB_RUN_ID="123", GITHUB_RUN_ATTEMPT="1",
                        GITHUB_OUTPUT=str(self.output), GITHUB_ENV=str(self.exported))

    def invoke(self, mode):
        return subprocess.run(["python3", str(SCRIPT), mode, str(self.artifact), str(self.module)],
                              env=self.env, capture_output=True, text=True, check=False)

    def create(self):
        result = self.invoke("create")
        self.assertEqual(result.returncode, 0, result.stderr)
        values = dict(line.split("=", 1) for line in self.output.read_text().splitlines())
        self.env.update(EXPECTED_BINARY_SHA256=values["binary_sha256"],
                        EXPECTED_RECEIPT_SHA256=values["receipt_sha256"])
        self.output.unlink()

    def test_same_run_artifact_exports_only_after_full_verification(self):
        self.create()
        self.assertFalse(self.exported.exists())
        result = self.invoke("verify")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(stat.S_IMODE((self.artifact / "datatug-cli").stat().st_mode), 0o700)
        self.assertEqual(self.exported.read_text(),
                         f"DATATUG_WATCH_NATIVE_BINARY={self.artifact / 'datatug-cli'}\n"
                         f"DATATUG_WATCH_NATIVE_SOURCE_SHA={'1' * 40}\n")

    def test_missing_extra_aliased_or_tampered_files_never_export_a_binary(self):
        for kind in ("missing binary", "missing receipt", "extra", "binary alias", "receipt alias",
                     "changed binary", "missing digest", "wrong digest", "malformed receipt"):
            with self.subTest(kind=kind):
                # Each subprocess receives an independent complete artifact.
                self.setUp()
                self.create()
                binary, receipt = self.artifact / "datatug-cli", self.artifact / "receipt.json"
                if kind == "missing binary":
                    binary.unlink()
                elif kind == "missing receipt":
                    receipt.unlink()
                elif kind == "extra":
                    (self.artifact / "extra").write_text("unexpected")
                elif kind in ("binary alias", "receipt alias"):
                    path = binary if kind == "binary alias" else receipt
                    original = self.root / "original"
                    path.rename(original)
                    path.symlink_to(original)
                elif kind == "changed binary":
                    binary.write_bytes(b"different executable bytes")
                elif kind == "missing digest":
                    self.env.pop("EXPECTED_BINARY_SHA256")
                elif kind == "wrong digest":
                    self.env["EXPECTED_RECEIPT_SHA256"] = "0" * 64
                else:
                    receipt.write_text("{")
                    self.env["EXPECTED_RECEIPT_SHA256"] = hashlib.sha256(receipt.read_bytes()).hexdigest()
                self.assertNotEqual(self.invoke("verify").returncode, 0)
                self.assertFalse(self.exported.exists())
                self.assertFalse(self.output.exists())

    def test_current_run_origin_module_and_receipt_must_all_agree(self):
        for kind in ("run", "attempt", "backend", "repository", "origin", "tag", "module", "build", "replacement", "receipt"):
            with self.subTest(kind=kind):
                self.setUp()
                self.create()
                if kind in ("run", "attempt", "backend", "repository"):
                    key, value = {"run": ("GITHUB_RUN_ID", "124"), "attempt": ("GITHUB_RUN_ATTEMPT", "2"),
                                  "backend": ("GITHUB_SHA", "3" * 40),
                                  "repository": ("GITHUB_REPOSITORY", "other/backend")}[kind]
                    self.env[key] = value
                elif kind in ("origin", "tag"):
                    info = json.loads(self.info.read_text())
                    info["Origin"]["Hash" if kind == "origin" else "Ref"] = "4" * 40
                    self.info.write_text(json.dumps(info))
                elif kind == "module":
                    module = json.loads(self.module.read_text())
                    module["Path"] = "other/module"
                    self.module.write_text(json.dumps(module))
                elif kind in ("build", "replacement"):
                    self.buildinfo.write_text("wrong module\n" if kind == "build" else self.buildinfo.read_text() + "\t=>\tlocal/replacement\n")
                else:
                    receipt = self.artifact / "receipt.json"
                    content = json.loads(receipt.read_text())
                    content["unexpected"] = True
                    receipt.write_text(json.dumps(content))
                    self.env["EXPECTED_RECEIPT_SHA256"] = hashlib.sha256(receipt.read_bytes()).hexdigest()
                self.assertNotEqual(self.invoke("verify").returncode, 0)
                self.assertFalse(self.exported.exists())
                self.assertFalse(self.output.exists())


if __name__ == "__main__":
    unittest.main()
