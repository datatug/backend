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
if grep -q -- '--- SKIP' "$DATATUG_WATCH_NATIVE_OUTPUT/test.log"; then
  echo 'native Watch integration was skipped' >&2
  exit 1
fi
grep -q -- '--- PASS: TestWatchCloudNativeJourney ' "$DATATUG_WATCH_NATIVE_OUTPUT/test.log"
python3 - "$DATATUG_WATCH_NATIVE_OUTPUT/receipt.json" <<'PY'
import collections, json, pathlib, re, sys
with open(sys.argv[1], encoding='utf8') as f:
    r = json.load(f)
assert r['runnerCount'] == 3 and r['owners'] == ['alice', 'bob', 'carol']
assert r['smtpAcceptedTransactions'] == r['smtpLogicalMessages'] == 6
for field in ('personalRunnerOwnership', 'privateInboxReadState',
              'continuousFailureRecovery', 'crashedRunnerLeaseReclaim', 'coordinatorRecreated'):
    assert r[field] is True, field
assert len(r['sourceGitSHA']) == 40 and len(r['binarySHA256']) == 64
proofs = r['completionRecoveries']
assert len({p['correlation'] for p in proofs}) == len(proofs), 'duplicate recovery correlation'
by_correlation = {p['correlation']: p for p in proofs}
faults = {p.get('fault'): p for p in proofs if p.get('fault')}
assert set(faults) == {'abort_before_commit', 'commit_ack_lost'}, 'missing controlled completion fault'
for p in proofs:
    for field in ('correlation', 'requestHash', 'completionHash'):
        assert re.fullmatch('[0-9a-f]{64}', p[field]), field
    assert p['verified'] and p['exactReplay'] and p['observationMatches'] and p['runnerAcknowledged'], 'unverified completion recovery or runner acknowledgement'
    assert 2 <= p['attempts'] <= 3 and 0 <= p['recoveryMS'] <= 51000, 'recovery exceeded existing client budget'
    assert p['runnerAckAt'] and 0 <= p['responseEndMS'] <= 51000, 'response/acknowledgement end exceeded existing client budget'
    assert p['auditCount'] == 1 and p['eventCount'] in (0, 1), 'duplicate durable completion effect'
    assert p['outboxCount'] == p['inboxCount'] * 2 and p['smtpCount'] == p['inboxCount'], 'delivery identity mismatch'
    if p.get('fault'):
        assert p['eventCount'] == p['inboxCount'] == p['smtpCount'] == 1, 'controlled fault lacked per-run event/delivery proof'
assert faults['abort_before_commit']['rollbackBeforeCommit'], 'before-commit abort had durable effects'
assert faults['commit_ack_lost']['commitBeforeAckLoss'], 'ack loss did not follow actual commit'
publication_proofs = r['publicationRecoveries']
by_event = {p['eventID']: p for p in publication_proofs}
assert len(by_event) == len(publication_proofs), 'duplicate publication proof'
for p in publication_proofs:
    assert re.fullmatch('[0-9a-f]{64}', p['eventID']), 'invalid publication correlation'
    assert p['verified'] and p['state'] == 'done' and p['enqueues'] > 0 and p['processed'] > 0, 'publication did not recover through the exact queue event'
    assert p['boundMS'] == 120000 and 0 <= p['recoveryMS'] <= p['boundMS'], 'publication recovery exceeded existing queue lease'
deadlines, publications = collections.Counter(), collections.Counter()
for line in pathlib.Path(sys.argv[1]).with_name('test.log').read_text().splitlines():
    if 'WATCH_NATIVE_TRANSACTION_ERROR ' not in line or not ('grpc=DeadlineExceeded' in line or 'class=deadline' in line):
        continue
    if 'finishRun=true' in line and '(*Store).FinishRun' in line:
        match = re.search(r'completion=([0-9a-f]{64})\b', line)
        assert match and match.group(1) in by_correlation, 'deadline lacks exact causal completion recovery proof'
        deadlines[match.group(1)] += 1
    else:
        match = re.search(r'publication=([0-9a-f]{64})\b', line)
        assert match and 'bestEffortPublisher=true' in line and '(*CloudWatchService).PublishChanges' in line and 'httpCloudWatch' in line, 'unclassified deadline'
        assert match.group(1) in by_event, 'publisher deadline lacks exact event recovery proof'
        publications[match.group(1)] += 1
assert all(p['deadlines'] == deadlines[p['correlation']] for p in proofs), 'deadline/proof correlation mismatch'
assert all(p['deadlines'] == publications[p['eventID']] for p in publication_proofs), 'publisher deadline/event proof mismatch'
with open(sys.argv[1].replace('receipt.json', 'smtp-accepted.json'), encoding='utf8') as f:
    sink = json.load(f)
assert sink['acceptedTransactions'] == len(sink['messages']) == 6
assert all(m['attempts'] == 1 and '/watch/' in m['watchURL'] and m['messageId'].endswith('@datatug-watch>') for m in sink['messages'])
PY
