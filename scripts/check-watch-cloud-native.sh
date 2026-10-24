#!/usr/bin/env bash
# Requires explicitly owned, already running loopback Auth and Firestore emulators.
# No production endpoint or recipient can be selected by this test.
set -euo pipefail
: "${DATATUG_WATCH_NATIVE_BINARY:?provide the source-built CLI executable}"
: "${DATATUG_WATCH_NATIVE_SOURCE_SHA:?provide its immutable 40-hex source commit}"
: "${FIRESTORE_EMULATOR_HOST:?provide the owned Firestore emulator}"
: "${FIREBASE_AUTH_EMULATOR_HOST:?provide the owned Auth emulator}"
: "${GCLOUD_PROJECT:?provide an isolated demo-* Firebase project}"
case "$GCLOUD_PROJECT" in demo-*) ;; *) echo 'demo-* Firebase project required' >&2; exit 1;; esac
script_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$script_root"
if [[ -z "${DATATUG_WATCH_NATIVE_OUTPUT:-}" ]]; then
  DATATUG_WATCH_NATIVE_OUTPUT="$(mktemp -d "${TMPDIR:-/tmp}/datatug-watch-native.XXXXXX")"
fi
export DATATUG_WATCH_NATIVE_OUTPUT DATATUG_WATCH_NATIVE_EXTENDED=1 GOWORK=off
export DATATUG_WATCH_NATIVE_BACKEND_SHA="${DATATUG_WATCH_NATIVE_BACKEND_SHA:-$(git rev-parse HEAD)}"
unset DATATUG_WATCH_NATIVE_HOLD
mkdir -p "$DATATUG_WATCH_NATIVE_OUTPUT"
# Preserve the real Go test exit code; the log is also the no-skip proof.
test_exit=0
go test -tags integration -race ./api4datatug \
  -run '^TestWatchCloudNativeJourney$' -count=1 -v -timeout=8m \
  > "$DATATUG_WATCH_NATIVE_OUTPUT/test.log" 2>&1 || test_exit=$?
cat "$DATATUG_WATCH_NATIVE_OUTPUT/test.log"
if [[ "$test_exit" != 0 ]]; then exit "$test_exit"; fi
if grep -Eq 'WATCH_NATIVE_TRANSACTION_ERROR[[:space:]]+grpc=DeadlineExceeded([[:space:]]|$)' "$DATATUG_WATCH_NATIVE_OUTPUT/test.log"; then
  echo 'native Watch integration logged an unforced transaction deadline' >&2
  exit 1
fi
if grep -q -- '--- SKIP' "$DATATUG_WATCH_NATIVE_OUTPUT/test.log"; then
  echo 'native Watch integration was skipped' >&2
  exit 1
fi
grep -q -- '--- PASS: TestWatchCloudNativeJourney ' "$DATATUG_WATCH_NATIVE_OUTPUT/test.log"
python3 - "$DATATUG_WATCH_NATIVE_OUTPUT/receipt.json" <<'PY'
import json, sys
with open(sys.argv[1], encoding='utf8') as f:
    r = json.load(f)
assert r['runnerCount'] == 3 and r['owners'] == ['alice', 'bob', 'carol']
assert r['smtpAcceptedTransactions'] == r['smtpLogicalMessages'] == 6
for field in ('personalRunnerOwnership', 'privateInboxReadState',
              'continuousFailureRecovery', 'crashedRunnerLeaseReclaim', 'coordinatorRecreated'):
    assert r[field] is True, field
assert len(r['sourceGitSHA']) == 40 and len(r['binarySHA256']) == 64
with open(sys.argv[1].replace('receipt.json', 'smtp-accepted.json'), encoding='utf8') as f:
    sink = json.load(f)
assert sink['acceptedTransactions'] == len(sink['messages']) == 6
assert all(m['attempts'] == 1 and '/watch/' in m['watchURL'] and m['messageId'].endswith('@datatug-watch>') for m in sink['messages'])
PY
