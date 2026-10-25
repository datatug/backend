#!/usr/bin/env bash
# Run only with explicitly owned loopback emulators and a disposable demo project.
set -euo pipefail
umask 077
python3 - <<'PY'
import os, re
for name in ('FIRESTORE_EMULATOR_HOST', 'FIREBASE_AUTH_EMULATOR_HOST'):
    match = re.fullmatch(r'127\.0\.0\.1:([0-9]{1,5})', os.environ.get(name, ''))
    if match is None or not 1 <= int(match.group(1)) <= 65535:
        raise SystemExit(f'{name} must select an explicitly owned loopback emulator; no ADC fallback')
if re.fullmatch(r'demo-[a-z0-9-]+', os.environ.get('GCLOUD_PROJECT', '')) is None:
    raise SystemExit('GCLOUD_PROJECT must select a disposable demo-* project')
PY
script_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$script_root"
export GOWORK=off GOOGLE_CLOUD_PROJECT="$GCLOUD_PROJECT"
unset GOOGLE_APPLICATION_CREDENTIALS
proof_dir="$(mktemp -d "${TMPDIR:-/tmp}/datatug-core080-native.XXXXXX")"
trap 'rm -rf -- "$proof_dir"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
proof_log="$proof_dir/tests.json"
test_exit=0
go test -tags=integration -race -count=1 -json \
  -run '^(TestCore080FirestoreDatedNativeHTTPPinAndExecution|TestCore080FirestoreDatedCriterionHTTPClosure)$' \
  ./api4datatug > "$proof_log" 2>&1 || test_exit=$?
chmod 600 "$proof_log"
if [[ "$test_exit" != 0 ]]; then
  echo "Core v0.80.0 native integration failed (Go exit $test_exit); private test output removed on exit" >&2
  exit "$test_exit"
fi
python3 - "$proof_log" <<'PY'
import json, pathlib, sys
required = {
    'TestCore080FirestoreDatedNativeHTTPPinAndExecution',
    'TestCore080FirestoreDatedCriterionHTTPClosure',
}
package = 'github.com/datatug/backend/api4datatug'
runs, passed, package_passes = set(), set(), 0
try:
    with pathlib.Path(sys.argv[1]).open(encoding='utf-8') as stream:
        for line in stream:
            event = json.loads(line)
            action, test = event.get('Action'), event.get('Test')
            if action in ('skip', 'fail'):
                raise ValueError('integration test skipped or failed')
            if event.get('Package') != package:
                raise ValueError('unexpected test package')
            if test in required and action == 'run':
                if test in runs:
                    raise ValueError('duplicate mandatory test run')
                runs.add(test)
            if test in required and action == 'pass':
                if test not in runs or test in passed:
                    raise ValueError('invalid mandatory test pass')
                passed.add(test)
            if test is None and action == 'pass':
                package_passes += 1
    if passed != required or runs != required or package_passes != 1:
        raise ValueError('missing explicit mandatory test or package pass')
except (ValueError, TypeError, AttributeError, OSError):
    raise SystemExit('Core v0.80.0 native integration lacks complete non-skipped PASS evidence')
for name in sorted(passed):
    print(f'PASS {name}')
print('Core v0.80.0 native proof: 2/2 mandatory tests and package passed; no skips')
PY
