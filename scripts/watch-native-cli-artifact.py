#!/usr/bin/env python3
"""Bind the same-run native CLI artifact to normal Go module provenance."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess

MODULE = "github.com/datatug/datatug-cli"
BINARY = "datatug-cli"
RECEIPT = "receipt.json"


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def regular(path):
    require(stat.S_ISREG(path.lstat().st_mode), f"not a regular artifact file: {path.name}")


def expected_receipt(directory, module_path):
    module = json.loads(module_path.read_text())
    info = json.loads(Path(module["Info"]).read_text())
    version, source, checksum = module["Version"], info["Origin"], module["Sum"]
    require(module["Path"] == MODULE and info["Version"] == version, "wrong pinned CLI module")
    require(source["VCS"] == "git" and source["URL"] == "https://" + MODULE, "wrong CLI origin")
    require(re.fullmatch(r"[0-9a-f]{40}", source["Hash"]), "invalid CLI source hash")
    require(source["Ref"] == "refs/tags/" + version, "CLI origin is not the pinned release tag")
    require(re.fullmatch(r"h1:[A-Za-z0-9+/]{43}=", checksum), "invalid CLI module sum")
    require(os.environ["GITHUB_REPOSITORY"] == "datatug/backend", "wrong workflow repository")
    require(re.fullmatch(r"[0-9a-f]{40}", os.environ["GITHUB_SHA"]), "invalid backend commit")
    for key in ("GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT"):
        require(re.fullmatch(r"[1-9][0-9]*", os.environ[key]), "invalid workflow run identity")
    binary = directory / BINARY
    regular(binary)
    build = subprocess.run(["go", "version", "-m", str(binary)], check=True,
                           text=True, capture_output=True).stdout
    rows = [line.split() for line in build.splitlines()[1:]]
    require(["path", MODULE] in rows, "wrong CLI executable path")
    require(["mod", MODULE, version, checksum] in rows, "CLI executable differs from pinned module")
    require(not any("=>" in row for row in rows), "CLI executable contains module replacements")
    return {
        "contract": "watch-native-cli-artifact/1",
        "repository": os.environ["GITHUB_REPOSITORY"],
        "backendSHA": os.environ["GITHUB_SHA"],
        "runID": os.environ["GITHUB_RUN_ID"],
        "runAttempt": os.environ["GITHUB_RUN_ATTEMPT"],
        "cliVersion": version,
        "cliSourceSHA": source["Hash"],
        "cliModuleSum": checksum,
        "binarySHA256": digest(binary),
    }


def transfer(mode, directory, module_path):
    expected = expected_receipt(directory, module_path)
    receipt = directory / RECEIPT
    if mode == "create":
        require({p.name for p in directory.iterdir()} == {BINARY}, "unexpected producer artifact files")
        with receipt.open("x") as output:
            json.dump(expected, output, sort_keys=True)
            output.write("\n")
    else:
        require({p.name for p in directory.iterdir()} == {BINARY, RECEIPT}, "missing or extra artifact files")
        regular(receipt)
        for key, actual in (("EXPECTED_BINARY_SHA256", digest(directory / BINARY)),
                            ("EXPECTED_RECEIPT_SHA256", digest(receipt))):
            require(re.fullmatch(r"[0-9a-f]{64}", os.environ.get(key, "")), "missing producer digest")
            require(os.environ[key] == actual, "artifact differs from producer digest")
        require(json.loads(receipt.read_text()) == expected, "artifact provenance differs from current run/module")
        (directory / BINARY).chmod(0o700)
        with Path(os.environ["GITHUB_ENV"]).open("a") as output:
            output.write(f"DATATUG_WATCH_NATIVE_BINARY={directory / BINARY}\n")
            output.write(f"DATATUG_WATCH_NATIVE_SOURCE_SHA={expected['cliSourceSHA']}\n")
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
        output.write(f"binary_sha256={expected['binarySHA256']}\n")
        output.write(f"receipt_sha256={digest(receipt)}\n")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("create", "verify"))
    parser.add_argument("directory", type=Path)
    parser.add_argument("module", type=Path)
    args = parser.parse_args()
    transfer(args.mode, args.directory.resolve(), args.module)
