"""Execute the workflow credential helper with synthetic tokens, never live keys."""
import fnmatch
import os
from pathlib import Path
import re
import subprocess
import tempfile
import textwrap
import unittest

WORKFLOW = Path(__file__).resolve().parents[1] / "workflows/backend-ci.yml"
SECURITY_WORKFLOW = Path(__file__).resolve().parents[1] / "workflows/security.yml"


def helper_source(workflow_path=WORKFLOW):
    workflow = workflow_path.read_text()
    return textwrap.dedent(workflow.split("<<'CREDENTIAL_HELPER'\n", 1)[1].split("          CREDENTIAL_HELPER", 1)[0])


def workflow_events(workflow):
    """Return top-level `on:` events without YAML 1.1 turning `on` into true."""
    lines = workflow.splitlines()
    on_index = lines.index("on:")
    events = {}
    current = None
    for line in lines[on_index + 1:]:
        if line and not line[0].isspace():
            break
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if line.startswith("  ") and not line.startswith("   "):
            current = line.strip().removesuffix(":")
            events[current] = []
        elif current is not None:
            events[current].append(line)
    return events


def path_filters(block):
    filters = {"paths": [], "paths-ignore": []}
    key = None
    for line in block:
        match = re.match(r"^\s+(paths|paths-ignore):\s*(.*)$", line)
        if match:
            key = match.group(1)
            value = match.group(2).strip().strip("'\"")
            if value:
                filters[key].append(value)
            continue
        item = re.match(r"^\s+-\s+(.*)$", line)
        if item and key:
            filters[key].append(item.group(1).strip().strip("'\""))
            continue
        if line.strip():
            key = None
    return filters


def matches_path(pattern, path):
    if pattern.endswith("/**"):
        return path == pattern[:-3] or path.startswith(pattern[:-3] + "/")
    if pattern.startswith("**/"):
        pattern = pattern[3:]
        return fnmatch.fnmatchcase(path, pattern) or fnmatch.fnmatchcase(path, "*/" + pattern)
    return fnmatch.fnmatchcase(path, pattern)


def admits_path(block, changed_path):
    filters = path_filters(block)
    included = not filters["paths"] or any(matches_path(pattern, changed_path) for pattern in filters["paths"])
    ignored = any(matches_path(pattern, changed_path) for pattern in filters["paths-ignore"])
    return included and not ignored


class CredentialScopeTests(unittest.TestCase):
    def invoke(self, path, protocol="https", host="github.com", operation="get", tokens=True,
               workflow_path=WORKFLOW):
        env = os.environ.copy()
        env.pop("PRIVATE_MODULE_READ_TOKEN", None)
        env.pop("DATATUG_MODULE_READ_TOKEN", None)
        if tokens:
            env.update(PRIVATE_MODULE_READ_TOKEN="synthetic-sneat", DATATUG_MODULE_READ_TOKEN="synthetic-datatug")
        return subprocess.run(["bash", "-c", helper_source(workflow_path), "helper", operation],
                              input=f"protocol={protocol}\nhost={host}\npath={path}\n\n",
                              text=True, capture_output=True, env=env, check=False)

    def test_exact_repositories_select_only_their_installation_token(self):
        for path, token in [("sneat-co/sneat-core-modules", "synthetic-sneat"),
                            ("sneat-co/paymentus", "synthetic-sneat"),
                            ("sneat-co/sneat-go-host", "synthetic-sneat"),
                            ("sneat-co/contactus", "synthetic-sneat"),
                            ("datatug/datatug-core", "synthetic-datatug"), ("datatug/datatug-cli", "synthetic-datatug")]:
            for suffix in ("", ".git"):
                with self.subTest(path=path + suffix):
                    result = self.invoke(path + suffix)
                    self.assertEqual(result.returncode, 0)
                    self.assertEqual(result.stdout, f"username=x-access-token\npassword={token}\n")

    def test_foreign_and_prefix_aliases_never_receive_credentials(self):
        for path in ("datatug/backend", "datatug/go-models", "datatug/project-validator",
                     "datatug/datatug-core-extra", "datatug/datatug-cli-extra", "datatug/datatug-cli/", "datatug/datatug-core/", "DataTug/datatug-core",
                     "sneat-co/paymentus/child", "sneat-co/sneat-go-host/child", "sneat-co/contactus-extra", "other/datatug-core", "", "../datatug/datatug-core"):
            with self.subTest(path=path):
                result = self.invoke(path, tokens=False)
                self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))

    def test_protocol_host_and_non_get_operations_fail_closed(self):
        for kwargs in ({"protocol": "http"}, {"host": "github.com.evil"}, {"operation": "store"}, {"operation": "erase"}):
            with self.subTest(kwargs=kwargs):
                result = self.invoke("datatug/datatug-core", **kwargs)
                self.assertEqual((result.returncode, result.stdout), (0, ""))

    def test_missing_selected_token_fails_instead_of_using_other_installation(self):
        for path in ("datatug/datatug-core", "datatug/datatug-cli", "sneat-co/paymentus"):
            result = self.invoke(path, tokens=False)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(result.stdout, "")

    def test_authentication_proof_is_mandatory_and_propagates_failures(self):
        workflow = WORKFLOW.read_text()
        block = workflow.split("      - name: Prove Core and CLI installation and authenticated Git access\n", 1)[1]
        script = textwrap.dedent(block.split("        run: |\n", 1)[1].split("      - name:", 1)[0])
        self.assertNotIn("continue-on-error", block.split("      - name:", 1)[0])
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            # Synthetic CLI doubles validate proof ordering, exit propagation,
            # and header isolation. Real GitHub access is proved only by CI.
            (root / "gh").write_text('#!/bin/bash\ncase "$FAKE_INSTALLATION" in\n  yes) printf \'datatug/datatug-core\\ndatatug/datatug-cli\\n\' ;;\n  extra) printf \'datatug/datatug-core\\ndatatug/datatug-cli\\ndatatug/backend\\n\' ;;\n  duplicate) printf \'datatug/datatug-core\\ndatatug/datatug-core\\n\' ;;\n  *) exit 1 ;;\nesac\n')
            (root / "git").write_text('''#!/bin/bash
if [ "$FAKE_GIT" = core-only ]; then
  for arg in "$@"; do [[ "$arg" != *datatug-cli.git ]] || exit 42; done
else
  [ "$FAKE_GIT" = yes ] || exit 42
fi
[ "$1" = -C ] && [ "$2" = "$RUNNER_TEMP" ] || exit 43
[ "$GIT_CONFIG_GLOBAL" = /dev/null ] && [ "$GIT_CONFIG_NOSYSTEM" = 1 ] || exit 44
[ "$GIT_CONFIG_COUNT" = 2 ] && [ "$GIT_CONFIG_KEY_0" = http.https://github.com/.extraheader ] || exit 45
[ "$GIT_CONFIG_VALUE_0" = "AUTHORIZATION: basic eC1hY2Nlc3MtdG9rZW46c3ludGhldGlj" ] || exit 46
[ "$GIT_CONFIG_KEY_1" = credential.helper ] && [ -z "$GIT_CONFIG_VALUE_1" ] || exit 47
''')
            for name in ("gh", "git"):
                (root / name).chmod(0o700)
            for installation, git, succeeds in (("yes", "yes", True), ("no", "yes", False), ("extra", "yes", False), ("duplicate", "yes", False), ("yes", "no", False), ("yes", "core-only", False)):
                env = dict(os.environ, PATH=directory + os.pathsep + os.environ["PATH"], GH_TOKEN="synthetic",
                           RUNNER_TEMP=directory, FAKE_INSTALLATION=installation, FAKE_GIT=git)
                result = subprocess.run(["bash", "-c", script], env=env, text=True, capture_output=True, check=False)
                self.assertEqual(result.returncode == 0, succeeds, result.stderr)
                expected_mask = "::add-mask::eC1hY2Nlc3MtdG9rZW46c3ludGhldGlj\n" if installation == "yes" else ""
                self.assertEqual(result.stdout, expected_mask)

    def test_each_module_download_uses_separate_valid_module_arguments(self):
        for path in (WORKFLOW, SECURITY_WORKFLOW):
            source = path.read_text()
            downloads = [line.strip() for line in source.splitlines() if line.strip().startswith("go mod download ")]
            self.assertTrue(downloads)
            for command in downloads:
                self.assertNotIn(",", command, command)
            self.assertIn("go mod download github.com/datatug/datatug-core github.com/datatug/datatug-cli", source)
        source = WORKFLOW.read_text()
        self.assertEqual(source.count("for repository in datatug-core datatug-cli; do"), 3)
        self.assertNotIn("ls-remote --exit-code https://github.com/datatug/datatug-core.git", source)

    def test_security_workflow_credential_helper_is_exact_repository_scoped(self):
        for path, token in [("sneat-co/sneat-core-modules", "synthetic-sneat"),
                            ("sneat-co/paymentus", "synthetic-sneat"),
                            ("sneat-co/sneat-go-host", "synthetic-sneat"),
                            ("sneat-co/contactus", "synthetic-sneat"),
                            ("datatug/datatug-core", "synthetic-datatug"), ("datatug/datatug-cli", "synthetic-datatug")]:
            for suffix in ("", ".git"):
                with self.subTest(path=path + suffix):
                    result = self.invoke(path + suffix, workflow_path=SECURITY_WORKFLOW)
                    self.assertEqual(result.returncode, 0)
                    self.assertEqual(result.stdout, f"username=x-access-token\npassword={token}\n")
        for path in ("datatug/backend", "datatug/datatug-core-extra", "sneat-co/paymentus/child"):
            with self.subTest(path=path):
                result = self.invoke(path, tokens=False, workflow_path=SECURITY_WORKFLOW)
                self.assertEqual((result.returncode, result.stdout), (0, ""))

    def test_security_workflow_skips_go_secrets_for_fork_prs(self):
        workflow = SECURITY_WORKFLOW.read_text()
        self.assertIn("github.event_name != 'pull_request' || github.event.pull_request.head.repo.full_name == github.repository", workflow)
        self.assertIn("workflow-and-secret-security:", workflow)
        self.assertIn("  pull_request:\n", workflow)
        self.assertNotIn("pull_request_target:", workflow)
        untrusted_scan_job = workflow.split("  workflow-and-secret-security:\n", 1)[1]
        self.assertNotIn("secrets.", untrusted_scan_job)
        self.assertNotIn("permission-contents: write", untrusted_scan_job)

    def test_security_scanners_keep_exact_private_module_context_until_cleanup(self):
        workflow = SECURITY_WORKFLOW.read_text()
        job = workflow.split("  go-security:\n", 1)[1].split("  workflow-and-secret-security:\n", 1)[0]
        setup = job.split("    steps:\n", 1)[0]
        expected = ("github.com/sneat-co/sneat-core-modules,github.com/sneat-co/paymentus,"
                    "github.com/sneat-co/sneat-go-host,github.com/sneat-co/contactus,"
                    "github.com/datatug/datatug-core,github.com/datatug/datatug-cli")
        self.assertIn("GOPRIVATE: " + expected, setup)
        names = ("Scan reachable Go vulnerabilities", "Save structured Go vulnerability report",
                 "Scan Go source security patterns")
        for name in names:
            with self.subTest(scanner=name):
                step = job.split("      - name: " + name + "\n", 1)[1].split("      - name:", 1)[0]
                self.assertIn("PRIVATE_MODULE_READ_TOKEN: ${{ steps.private-module-token.outputs.token }}", step)
                self.assertIn("DATATUG_MODULE_READ_TOKEN: ${{ steps.datatug-module-token.outputs.token }}", step)
                self.assertNotIn("continue-on-error", step)
        # A failed download still runs the structured report; its lazy Go loads
        # need the same auth context, and cleanup must not remove its helper.
        structured = job.split("      - name: Save structured Go vulnerability report\n", 1)[1]
        self.assertIn("        if: always()", structured.split("      - name:", 1)[0])
        self.assertNotIn("Remove module credentials before running scanners", job)
        cleanup = job.index("      - name: Remove ephemeral module credential configuration")
        self.assertGreater(cleanup, max(job.index("      - name: " + name) for name in names))
        self.assertIn("        if: always()", job[cleanup:])

    def test_custom_jobs_scope_git_maintenance_to_temporary_credential_config(self):
        for workflow_path, expected_steps in ((WORKFLOW, 3), (SECURITY_WORKFLOW, 1)):
            blocks = workflow_path.read_text().split("      - name: Configure ephemeral exact-repository credential helper\n")[1:]
            self.assertEqual(len(blocks), expected_steps)
            for index, block in enumerate(blocks):
                with self.subTest(workflow=workflow_path.name, helper=index):
                    step = re.split(r"(?m)^      - ", block, maxsplit=1)[0]
                    script = textwrap.dedent(step.split("        run: |\n", 1)[1])
                    with tempfile.TemporaryDirectory() as directory:
                        root = Path(directory)
                        exported = root / "job-env"
                        environment = dict(os.environ, RUNNER_TEMP=directory, GITHUB_RUN_ID="maintenance-test",
                                           GITHUB_JOB=f"job{index}", GITHUB_ENV=str(exported), GIT_CONFIG_NOSYSTEM="1",
                                           GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_PARAMETERS="", GIT_TERMINAL_PROMPT="0",
                                           GIT_ASKPASS="false", SSH_ASKPASS="false", GIT_CONFIG_COUNT="2",
                                           GIT_CONFIG_KEY_0="credential.username", GIT_CONFIG_VALUE_0="inherited-user",
                                           GIT_CONFIG_KEY_1="http.https://github.com/.extraheader", GIT_CONFIG_VALUE_1="inherited-header",
                                           PRIVATE_MODULE_READ_TOKEN="synthetic-sneat", DATATUG_MODULE_READ_TOKEN="synthetic-datatug")
                        result = subprocess.run(["bash", "-c", script], cwd=directory, env=environment,
                                                text=True, capture_output=True)
                        self.assertEqual(result.returncode, 0, result.stderr)
                        environment.update(dict(line.split("=", 1) for line in exported.read_text().splitlines()))
                        config = Path(environment["GIT_CONFIG_GLOBAL"])
                        self.assertEqual(config.parent, root)
                        self.assertEqual(environment["GIT_CONFIG_COUNT"], "2")
                        for key, expected in (("maintenance.auto", "false"), ("gc.auto", "0"),
                                              ("credential.username", "inherited-user"),
                                              ("http.https://github.com/.extraheader", "inherited-header")):
                            query = subprocess.run(["git", "config", "--get", key], cwd=directory, env=environment,
                                                   text=True, capture_output=True)
                            self.assertEqual((query.returncode, query.stdout.strip()), (0, expected), query.stderr)
                        filled = subprocess.run(["git", "credential", "fill"], cwd=directory, env=environment,
                                                input="protocol=https\nhost=github.com\npath=sneat-co/sneat-go-host.git\n\n",
                                                text=True, capture_output=True)
                        self.assertEqual(filled.returncode, 0, filled.stderr)
                        self.assertIn("password=synthetic-sneat\n", filled.stdout)
                        self.assertNotIn("synthetic", config.read_text())

    def test_gosec_sha1_exception_is_limited_to_git_oid_helper(self):
        workflow = SECURITY_WORKFLOW.read_text()
        self.assertIn('os.environ["GITHUB_WORKSPACE"]', workflow)
        self.assertIn('"^${gosec_exception_path}$:G505"', workflow)
        workspace = str(Path(__file__).resolve().parents[2])
        exception = re.escape(str(Path(workspace) / "githubstore4datatug/project_create_repository.go"))
        self.assertRegex(str(Path(workspace) / "githubstore4datatug/project_create_repository.go"), f"^{exception}$")
        self.assertNotRegex(
            str(Path(workspace) / "nested/githubstore4datatug/project_create_repository.go"),
            f"^{exception}$",
        )
        source = (Path(__file__).resolve().parents[2] / "githubstore4datatug/project_create_repository.go").read_text()
        blocklisted_imports = {
            '"crypto/md5"', '"crypto/des"', '"crypto/rc4"', '"crypto/sha1"',
            '"golang.org/x/crypto/md4"', '"golang.org/x/crypto/ripemd160"',
        }
        imported_blocklisted = blocklisted_imports.intersection(line.strip() for line in source.splitlines())
        self.assertEqual(imported_blocklisted, {'"crypto/sha1"'})

    def test_gosec_summary_surfaces_analysis_errors_even_without_findings(self):
        workflow = SECURITY_WORKFLOW.read_text()
        step = workflow.split("      - name: Summarize Go scanner findings\n", 1)[1]
        script = textwrap.dedent(step.split("          python3 - <<'PY'\n", 1)[1].split("          PY\n", 1)[0])
        with tempfile.TemporaryDirectory() as temp_dir:
            report_dir = Path(temp_dir) / "reports"
            report_dir.mkdir()
            (report_dir / "gosec.json").write_text('{"Issues": [], "Golang errors": {"pkg": ["decoder failure"]}}')
            summary_path = Path(temp_dir) / "summary.md"
            env = os.environ.copy()
            env.update(SECURITY_REPORT_DIR=str(report_dir), GITHUB_STEP_SUMMARY=str(summary_path))
            result = subprocess.run(["python3", "-c", script], text=True, capture_output=True, env=env)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("0 findings, 1 analysis errors", summary_path.read_text())

    def test_backend_ci_always_registers_required_checks_without_path_filters(self):
        workflow = WORKFLOW.read_text()
        # The literal top-level `on:` key is checked as text because YAML 1.1
        # parses a bare `on` key as boolean true.
        self.assertIn("\non:\n", "\n" + workflow)
        events = workflow_events(workflow)
        self.assertEqual(set(events), {"workflow_dispatch", "push", "pull_request"})
        self.assertEqual(events["workflow_dispatch"], [])
        self.assertEqual([line.strip() for line in events["push"]], ["branches: [main]"])
        for trigger in ("push", "pull_request"):
            filters = path_filters(events[trigger])
            self.assertEqual(filters, {"paths": [], "paths-ignore": []}, trigger)
            for changed in (
                "spec/features/training-copy-github/README.md",
                ".gitleaksignore",
                "githubstore4datatug/project_create_repository.go",
                ".github/tools/firestore-emulator/package.json",
                ".github/workflows/security.yml",
            ):
                with self.subTest(trigger=trigger, changed=changed):
                    self.assertTrue(admits_path(events[trigger], changed))

        # Required reusable checks, proof settings and custom jobs stay pinned.
        self.assertIn("  backend:\n", workflow)
        self.assertIn(
            "    uses: strongo/cicd/.github/workflows/workflow.yml@28352de52e25d014654c4f88e2d0c5076421ea8c",
            workflow,
        )
        for input_line in (
            "      code_coverage: true\n",
            "      coverpkg: ./...\n",
            "      min_test_coverage_percent: 100\n",
            "      GOPRIVATE: github.com/sneat-co/sneat-core-modules,github.com/sneat-co/paymentus,"
            "github.com/sneat-co/sneat-go-host,github.com/sneat-co/contactus,"
            "github.com/datatug/datatug-core,github.com/datatug/datatug-cli\n",
            "      goprivate_github_app_client_id: Iv23li26w131Kv6u3IdM\n",
            "      goprivate_github_app_owner: sneat-co\n",
            "      goprivate_github_app_repositories: sneat-core-modules,paymentus,sneat-go-host,contactus\n",
            "      goprivate_github_app_secondary_owner: datatug\n",
            "      goprivate_github_app_secondary_repositories: datatug-core,datatug-cli\n",
        ):
            with self.subTest(input=input_line):
                self.assertIn(input_line, workflow)
        for job, name in (
            ("quicksearch_typesense_golden", "Quick Search golden matching (real Typesense 30.2)"),
            ("google_cloud_logging_firestore", "Logging adapter coverage and exact native CLI build"),
            ("paid_shared_project_firestore", "Paid project and private session Firestore roundtrips"),
            ("new_packages_zero_uncovered", "New backend packages have no uncovered statement"),
        ):
            with self.subTest(job=job):
                self.assertIn(f"  {job}:\n    name: {name}\n", workflow)

    def test_logging_and_cli_producer_keep_their_own_clock_and_required_gate(self):
        workflow = WORKFLOW.read_text()
        producer = workflow.split("  google_cloud_logging_firestore:\n", 1)[1].split("  paid_shared_project_firestore:\n", 1)[0]
        paid = workflow.split("  paid_shared_project_firestore:\n", 1)[1].split("  new_packages_zero_uncovered:\n", 1)[0]
        for job in (producer, paid):
            self.assertIn("    timeout-minutes: 15\n", job)
            self.assertIn("      contents: read\n", job)
            self.assertNotIn("continue-on-error", job)
            cleanup = job.index("      - name: Remove module credentials before running repository tests\n")
            self.assertGreater(cleanup, job.index("      - name: Download exact reviewed private module dependencies\n"))
            self.assertIn("        if: always()", job[job.index("      - name: Remove ephemeral module credential configuration\n"):])
        self.assertIn("    needs: google_cloud_logging_firestore\n    if: ${{ always() }}\n", paid)
        guard = paid.split("      - name: Require logging coverage and exact CLI producer success\n", 1)[1].split("      - uses:", 1)[0]
        self.assertIn("PRODUCER_RESULT: ${{ needs.google_cloud_logging_firestore.result }}", guard)
        guard_script = guard.split("        run: ", 1)[1].strip()
        for result in ("success", "failure", "cancelled", "skipped", ""):
            process = subprocess.run(["bash", "-c", guard_script],
                                     env=dict(os.environ, PRODUCER_RESULT=result), check=False)
            self.assertEqual(process.returncode == 0, result == "success")
        self.assertNotIn("go install", paid)
        self.assertNotIn("./googlecloudlogs4datatug", paid)
        self.assertIn('go install "github.com/datatug/datatug-cli@${version}"', producer)
        logging = producer[producer.index("      - name: Require zero uncovered statements in Google Cloud Logging storage adapters\n"):]
        self.assertGreater(producer.index(logging), producer.index("      - name: Remove module credentials before running repository tests\n"))
        self.assertIn('"go test -tags=integration -race -count=1 ./googlecloudlogs4datatug -coverprofile=$RUNNER_TEMP/googlecloudlogs.cover"', logging)
        check = "awk -f .github/check-go-coverage.awk"
        self.assertIn(f'{check} "$RUNNER_TEMP/googlecloudlogs.cover"', logging)
        self.assertIn(f'{check} profile.cov', workflow.split("  quicksearch_typesense_golden:", 1)[0])
        self.assertIn(f'{check} cover.out', workflow.split("  new_packages_zero_uncovered:", 1)[1])
        self.assertIn('"bash scripts/check-watch-cloud-native.sh"', paid)
        self.assertIn('TestHostedProjectLifecycleFirestoreRoundtrip', paid)

    def test_exact_coverage_combines_only_identical_source_ranges(self):
        guard = WORKFLOW.parents[1] / "check-go-coverage.awk"
        with tempfile.TemporaryDirectory() as directory:
            profile = Path(directory) / "googlecloudlogs.cover"
            header = "mode: atomic\n"
            covered = header + "file.go:1.1,1.8 1 1\n"
            for content, passes in (
                (None, False), ("", False), (header, False),
                ("mode: bad\nfile.go:1.1,1.8 1 1\n", False),
                (covered + "malformed 1 1\n", False),
                (covered + "file.go:2.1,2.9 1 bad\n", False),
                (covered, True), (header + "file.go:1.1,1.8 1 0\n", False),
                (covered + "file.go:1.1,1.8 1 0\n", True),
                (covered + "file.go:1.1,1.8 0 0\n", False),
                (header + "file.go:1.1,1.8 0 0\n", True),
                (covered + "file.go:2.1,9.3 50000 1\nfile.go:1.9,1.12 1 0\n", False),
            ):
                with self.subTest(profile=content):
                    if content is not None:
                        profile.write_text(content)
                    process = subprocess.run(["awk", "-f", guard, profile], capture_output=True, text=True)
                    self.assertEqual(process.returncode == 0, passes, process.stdout + process.stderr)

    def test_native_cli_transfer_is_same_run_and_producer_digests_are_mandatory(self):
        workflow = WORKFLOW.read_text()
        producer = workflow.split("  google_cloud_logging_firestore:\n", 1)[1].split("  paid_shared_project_firestore:\n", 1)[0]
        paid = workflow.split("  paid_shared_project_firestore:\n", 1)[1].split("  new_packages_zero_uncovered:\n", 1)[0]
        selector = "name: watch-native-cli-${{ github.sha }}-${{ github.run_attempt }}"
        self.assertEqual(producer.count(selector), 1)
        self.assertEqual(paid.count(selector), 1)
        self.assertIn("if-no-files-found: error", producer)
        self.assertIn("receipt_sha256: ${{ steps.cli-artifact.outputs.receipt_sha256 }}", producer)
        self.assertIn("binary_sha256: ${{ steps.cli-artifact.outputs.binary_sha256 }}", producer)
        download = paid.split("      - name: Download the exact same-run CLI artifact\n", 1)[1].split("      - name:", 1)[0]
        self.assertIn("actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333", download)
        for foreign_selector in ("run-id:", "github-token:", "repository:", "pattern:"):
            self.assertNotIn(foreign_selector, download)
        for key in ("BINARY", "RECEIPT"):
            self.assertIn(f"EXPECTED_{key}_SHA256: ${{{{ needs.google_cloud_logging_firestore.outputs.{key.lower()}_sha256 }}}}", paid)
        verify = paid.index("python3 scripts/watch-native-cli-artifact.py verify")
        self.assertLess(verify, paid.index("      - name: Require the real three-runner Watch HTTP and SMTP journey\n"))


if __name__ == "__main__":
    unittest.main()
