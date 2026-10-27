"""Execute the workflow credential helper with synthetic tokens, never live keys."""
import os
from pathlib import Path
import re
import subprocess
import tempfile
import textwrap
import unittest

WORKFLOW = Path(__file__).resolve().parents[1] / "workflows/backend-ci.yml"
SECURITY_WORKFLOW = Path(__file__).resolve().parents[1] / "workflows/security.yml"


CUSTOM_JOBS = ("paid_shared_project_firestore", "watch_cloud_native_journey", "new_packages_zero_uncovered")


def job_source(job_id):
    return re.split(r"(?m)^  [a-zA-Z0-9_-]+:\n", WORKFLOW.read_text().split(f"  {job_id}:\n", 1)[1], maxsplit=1)[0]


def step_source(job, name):
    return re.split(r"(?m)^      - ", job.split(f"      - name: {name}\n", 1)[1], maxsplit=1)[0]


def helper_source(workflow_path=WORKFLOW, job_id=None):
    workflow = job_source(job_id) if job_id else workflow_path.read_text()
    return textwrap.dedent(workflow.split("<<'CREDENTIAL_HELPER'\n", 1)[1].split("          CREDENTIAL_HELPER", 1)[0])


class CredentialScopeTests(unittest.TestCase):
    def test_native_artifact_upload_is_an_exact_safe_filename_allowlist(self):
        workflow = WORKFLOW.read_text()
        step = workflow.split("      - name: Retain sanitized native Watch acceptance evidence\n", 1)[1].split("      - name:", 1)[0]
        self.assertIn("        if: always()", step)
        paths = step.split("          path: |\n", 1)[1].split("          retention-days:", 1)[0]
        self.assertEqual([line.strip() for line in paths.splitlines()], [
            "${{ runner.temp }}/watch-native-evidence/receipt.json",
            "${{ runner.temp }}/watch-native-evidence/smtp-accepted.json",
            "${{ runner.temp }}/watch-native-evidence/process-events.json",
            "${{ runner.temp }}/watch-native-evidence/sdk-observation-summary.json",
        ])
        self.assertNotIn("continue-on-error", step)

    def invoke(self, path, protocol="https", host="github.com", operation="get", tokens=True,
               workflow_path=WORKFLOW, job_id=None):
        env = os.environ.copy()
        env.pop("PRIVATE_MODULE_READ_TOKEN", None)
        env.pop("DATATUG_MODULE_READ_TOKEN", None)
        if tokens:
            env.update(PRIVATE_MODULE_READ_TOKEN="synthetic-sneat", DATATUG_MODULE_READ_TOKEN="synthetic-datatug")
        return subprocess.run(["bash", "-c", helper_source(workflow_path, job_id), "helper", operation],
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
        for job_id in CUSTOM_JOBS:
            with self.subTest(job=job_id):
                block = step_source(job_source(job_id), "Prove Core and CLI installation and authenticated Git access")
                self.assertNotIn("continue-on-error", block)
                self.assertNotIn("        if:", block)
                script = textwrap.dedent(block.split("        run: |\n", 1)[1])
                self.check_authentication_script(script)

    def check_authentication_script(self, script):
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

    def test_every_custom_job_uses_exact_credential_routes(self):
        routes = (("sneat-co/sneat-core-modules", "synthetic-sneat"),
                  ("sneat-co/paymentus", "synthetic-sneat"),
                  ("sneat-co/sneat-go-host", "synthetic-sneat"),
                  ("sneat-co/contactus", "synthetic-sneat"),
                  ("datatug/datatug-core", "synthetic-datatug"),
                  ("datatug/datatug-cli", "synthetic-datatug"))
        for job_id in CUSTOM_JOBS:
            for path, token in routes:
                for suffix in ("", ".git"):
                    with self.subTest(job=job_id, path=path + suffix):
                        result = self.invoke(path + suffix, job_id=job_id)
                        self.assertEqual((result.returncode, result.stdout),
                                         (0, f"username=x-access-token\npassword={token}\n"))
                        missing = self.invoke(path + suffix, tokens=False, job_id=job_id)
                        self.assertNotEqual(missing.returncode, 0)
                        self.assertEqual(missing.stdout, "")
            for path in ("datatug/backend", "datatug/go-models", "datatug/project-validator",
                         "datatug/datatug-core-extra", "datatug/datatug-cli-extra", "datatug/datatug-cli/",
                         "datatug/datatug-core/", "DataTug/datatug-core", "sneat-co/paymentus/child",
                         "sneat-co/sneat-go-host/child", "sneat-co/contactus-extra", "other/datatug-core",
                         "", "../datatug/datatug-core"):
                with self.subTest(job=job_id, denied=path):
                    result = self.invoke(path, tokens=False, job_id=job_id)
                    self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))
            for kwargs in ({"protocol": "http"}, {"host": "github.com.evil"},
                           {"operation": "store"}, {"operation": "erase"}):
                with self.subTest(job=job_id, denied=kwargs):
                    result = self.invoke("datatug/datatug-core", job_id=job_id, **kwargs)
                    self.assertEqual((result.returncode, result.stdout, result.stderr), (0, "", ""))

    def test_native_journey_is_an_independent_mandatory_job_with_unchanged_setup(self):
        native = job_source("watch_cloud_native_journey")
        paid = job_source("paid_shared_project_firestore")
        setup = native.split("    steps:\n", 1)[0]
        self.assertIn("    name: Native Watch HTTP and SMTP journey\n", setup)
        self.assertIn("    runs-on: ubuntu-latest\n", setup)
        self.assertIn("    timeout-minutes: 15\n", setup)
        self.assertIn("      contents: read\n", setup)
        self.assertNotIn("needs:", setup)
        self.assertNotIn("if:", setup)
        self.assertNotIn("continue-on-error", native)
        self.assertEqual(re.findall(r"(?m)^        if: (.+)$", native), ["always()", "always()"])
        names = ("Install locked Firestore emulator CLI", "Verify exact credential routing and mandatory proof failures",
                 "Mint read-only Sneat Core, Paymentus, Sneat Go Host and Contactus module token",
                 "Mint read-only DataTug Core installation token", "Prove Core and CLI installation and authenticated Git access",
                 "Configure ephemeral exact-repository credential helper", "Download exact reviewed private module dependencies",
                 "Remove module credentials before running repository tests", "Remove ephemeral module credential configuration")
        for name in names:
            with self.subTest(step=name):
                self.assertEqual(step_source(native, name).rstrip(), step_source(paid, name).rstrip())
        for action in ("actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
                       "actions/setup-go@924ae3a1cded613372ab5595356fb5720e22ba16",
                       "actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1",
                       "actions/setup-java@b843ebf9b913146b38da2eaa7aeddf76074ae1ad"):
            self.assertIn(action, native)
        self.assertIn("persist-credentials: false", native)
        self.assertIn("node-version: '24.21.0'", native)
        self.assertIn("java-version: '21'", native)
        build_name = "Build the exact pinned CLI for the native Watch process journey"
        self.assertNotIn(build_name, paid)
        build = step_source(native, build_name)
        for proof in ("go list -m -f '{{.Version}}' github.com/datatug/datatug-cli",
                      'go install "github.com/datatug/datatug-cli@${version}"',
                      '["Origin"]["Hash"]', '[[ "$source_sha" =~ ^[0-9a-f]{40}$ ]]',
                      "DATATUG_WATCH_NATIVE_BINARY=", "DATATUG_WATCH_NATIVE_SOURCE_SHA="):
            self.assertIn(proof, build)
        gate_name = "Require the real three-runner Watch HTTP and SMTP journey"
        gate = step_source(native, gate_name)
        self.assertEqual(WORKFLOW.read_text().count("      - name: " + gate_name + "\n"), 1)
        self.assertNotIn(gate_name, paid)
        for proof in ("GOWORK: 'off'", "GCLOUD_PROJECT: demo-datatug-watch-native-ci",
                      "DATATUG_WATCH_NATIVE_OUTPUT: ${{ runner.temp }}/watch-native-evidence",
                      "DATATUG_WATCH_NATIVE_BACKEND_SHA: ${{ github.sha }}",
                      "firebase emulators:exec --only auth,firestore --project demo-datatug-watch-native-ci",
                      "--config facade4datatug/testdata/firestore-emulator.json",
                      '"bash scripts/check-watch-cloud-native.sh"'):
            self.assertIn(proof, gate)
        removed = native.index("      - name: Remove module credentials before running repository tests\n")
        self.assertLess(native.index("      - name: " + build_name), removed)
        self.assertLess(removed, native.index("      - name: " + gate_name))
        self.assertNotIn("outputs.token", native[removed:])
        self.assertNotIn("PRIVATE_MODULE_READ_TOKEN:", gate)
        self.assertNotIn("DATATUG_MODULE_READ_TOKEN:", gate)
        for job_id in CUSTOM_JOBS:
            job = job_source(job_id)
            self.assertEqual(job.count("permission-contents: read"), 2)
            self.assertEqual(job.count("skip-token-revoke: false"), 2)
            self.assertIn("timeout-minutes: 15", job)
            self.assertNotIn("permission-contents: write", job)
            for name, owner, repositories in (
                ("Mint read-only Sneat Core, Paymentus, Sneat Go Host and Contactus module token", "sneat-co",
                 "sneat-core-modules,paymentus,sneat-go-host,contactus"),
                ("Mint read-only DataTug Core installation token", "datatug", "datatug-core,datatug-cli"),
            ):
                token = step_source(job, name)
                self.assertIn("actions/create-github-app-token@bcd2ba49218906704ab6c1aa796996da409d3eb1", token)
                self.assertIn("          owner: " + owner + "\n", token)
                self.assertIn("          repositories: " + repositories + "\n", token)
                self.assertIn("          permission-contents: read\n", token)
                self.assertIn("          skip-token-revoke: false\n", token)
                self.assertNotIn("        if:", token)
            job_setup = job.split("    steps:\n", 1)[0]
            self.assertNotIn("if:", job_setup)
            self.assertNotIn("continue-on-error", job)

    def test_each_module_download_uses_separate_valid_module_arguments(self):
        for path in (WORKFLOW, SECURITY_WORKFLOW):
            source = path.read_text()
            downloads = [line.strip() for line in source.splitlines() if line.strip().startswith("go mod download ")]
            self.assertTrue(downloads)
            for command in downloads:
                self.assertNotIn(",", command, command)
            self.assertIn("go mod download github.com/datatug/datatug-core github.com/datatug/datatug-cli", source)
        source = WORKFLOW.read_text()
        self.assertEqual(source.count("for repository in datatug-core datatug-cli; do"), len(CUSTOM_JOBS))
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
        for workflow_path, expected_steps in ((WORKFLOW, len(CUSTOM_JOBS)), (SECURITY_WORKFLOW, 1)):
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

    def test_logging_emulator_gate_uses_existing_headroom_job_without_test_credentials(self):
        workflow = WORKFLOW.read_text()
        paid = job_source("paid_shared_project_firestore")
        target = workflow.split("  new_packages_zero_uncovered:\n", 1)[1]
        gate = "      - name: Require zero uncovered statements in Google Cloud Logging storage adapters\n"
        self.assertEqual(workflow.count(gate), 1)
        self.assertNotIn(gate, paid)
        self.assertIn(gate, target)
        block = target.split(gate, 1)[1].split("      - name:", 1)[0]
        self.assertIn("GOWORK: 'off'", block)
        self.assertIn("GCLOUD_PROJECT: demo-personal-cloud-logs", block)
        self.assertIn("go test -tags=integration -race -count=1 ./googlecloudlogs4datatug -coverprofile=$RUNNER_TEMP/googlecloudlogs.cover", block)
        self.assertIn("Google Cloud Logging adapters require zero uncovered statements", block)
        self.assertNotIn("continue-on-error", block)
        for job in (paid, target):
            self.assertIn("timeout-minutes: 15", job)
            self.assertEqual(job.count("permission-contents: read"), 2)
            self.assertEqual(job.count("skip-token-revoke: false"), 2)
            self.assertNotIn("permission-contents: write", job)
            helper = textwrap.dedent(job.split("<<'CREDENTIAL_HELPER'\n", 1)[1].split("          CREDENTIAL_HELPER", 1)[0])
            self.assertEqual(helper, helper_source())
            tests = job.index("      - name: Remove module credentials before running repository tests\n")
            self.assertNotIn("outputs.token", job[tests:])
            fallback = job.split("      - name: Remove ephemeral module credential configuration\n", 1)[1]
            self.assertIn("if: always()", fallback)
            self.assertIn(".gitconfig", fallback)
            self.assertIn(".credential-helper", fallback)
        self.assertLess(target.index("Remove module credentials before running repository tests"), target.index(gate))
        self.assertIn("actions/setup-node@949feb2413d6458794dcd2491c4babbbce0c15c1", target)
        self.assertIn("node-version: '24.21.0'", target)
        self.assertIn("actions/setup-java@b843ebf9b913146b38da2eaa7aeddf76074ae1ad", target)
        self.assertIn("java-version: '21'", target)
        self.assertIn("npm ci --prefix .github/tools/firestore-emulator --ignore-scripts --no-audit --no-fund", target)

    def test_moved_logging_gate_still_rejects_uncovered_blocks_and_emulator_failure(self):
        workflow = WORKFLOW.read_text()
        block = workflow.split("      - name: Require zero uncovered statements in Google Cloud Logging storage adapters\n", 1)[1]
        script = textwrap.dedent(block.split("        run: |\n", 1)[1].split("      - name:", 1)[0])
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "firebase").write_text("#!/bin/bash\n[ \"${FAKE_EMULATOR_FAILURE:-0}\" = 0 ] || exit 23\n[ \"$1 $2 $3 $4 $5 $6\" = 'emulators:exec --only firestore --project demo-personal-cloud-logs --config' ] || exit 24\n[ \"$7\" = facade4datatug/testdata/firestore-emulator.json ] || exit 25\nbash -c \"$8\"\n")
            (root / "go").write_text("#!/bin/bash\nif [ \"$1\" = test ]; then printf 'mode: set\nexample.go:1.1,2.1 1 %s\n' \"$FAKE_COVERAGE_HITS\" > \"$RUNNER_TEMP/googlecloudlogs.cover\"; else printf 'coverage report\n'; fi\n")
            for name in ("firebase", "go"):
                (root / name).chmod(0o700)
            for hits, emulator_failure, succeeds in (("1", "0", True), ("0", "0", False), ("1", "1", False)):
                env = dict(os.environ, PATH=directory + os.pathsep + os.environ["PATH"], RUNNER_TEMP=directory,
                           FAKE_COVERAGE_HITS=hits, FAKE_EMULATOR_FAILURE=emulator_failure)
                result = subprocess.run(["bash", "-c", script], env=env, text=True, capture_output=True, check=False)
                self.assertEqual(result.returncode == 0, succeeds, result.stderr)

    def test_backend_ci_runs_for_locked_emulator_and_security_workflow_changes(self):
        workflow = WORKFLOW.read_text()
        self.assertEqual(workflow.count("- .github/tools/firestore-emulator/**"), 2)
        self.assertEqual(workflow.count("- .github/workflows/security.yml"), 2)

    def test_selected_integration_gate_runs_every_native_guard_declaration(self):
        block = WORKFLOW.read_text().split(
            "      - name: Verify project, session and Work transactions against owned emulators\n", 1)[1]
        block = block.split("      - name:", 1)[0]
        command = re.search(r"\bgo test\b[^\n]* -run '([^']+)' ([^\"\n]+)", block)
        self.assertIsNotNone(command, "mandatory integration gate must expose its actual Go selector")
        selector = re.compile(command.group(1))
        repository = WORKFLOW.parents[2]
        native_guards = set()
        for package in ("./facade4datatug", "./api4datatug"):
            self.assertIn(package, command.group(2).split())
            for source in (repository / package).glob("*_test.go"):
                native_guards.update(re.findall(
                    r"^func\s+(TestWatchNative\w*)\s*\(", source.read_text(), re.MULTILINE))
        self.assertTrue(native_guards, "discover actual Go declarations instead of a copied test-name list")
        omitted = sorted(name for name in native_guards if selector.search(name) is None)
        self.assertEqual(omitted, [], "mandatory integration gate omits native guard roots")
        self.assertIsNone(selector.search("TestWatchCloudNativeJourney"),
                          "the full native journey belongs to its separate mandatory script")


if __name__ == "__main__":
    unittest.main()
