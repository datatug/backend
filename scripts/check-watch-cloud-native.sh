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
assert r['registrationObservedRunners'] == ['alice', 'bob', 'carol'], 'actual OS runner registration was not observed'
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
# ADMISSION_RECONCILIATION_VALIDATOR_BEGIN
def require_admission_proofs(receipt):
    proofs = receipt['admissionReconciliations']
    assert proofs and len({p['correlation'] for p in proofs}) == len(proofs), 'missing/duplicate admission reconciliation'
    assert sum(p['control'] == 'precommit_positive' for p in proofs) == 1, 'missing actual positive admission control'
    original = {p['correlation'] for p in receipt['completionRecoveries']}
    for p in proofs:
        assert p['proofKind'] == 'admission_outcome_reconciliation' and p['failedCommitState'] == 'unknown'
        assert p['finishRunControlCredit'] == 0 and p['correlation'] not in original
        for key in ('correlation', 'requestHash', 'completionHash'):
            assert re.fullmatch('[0-9a-f]{64}', p[key]), key
        assert p['verified'] and p['freshAdmission'] and p['exactReplay'] and p['observationMatches'] and p['runnerAcknowledged']
        assert 2 <= p['attempts'] <= 3 and 0 <= p['recoveryMS'] <= 51000 and 0 <= p['responseEndMS'] <= 51000
        assert p['deadlines'] >= 1 and p['auditCount'] == 1 and p['eventCount'] in (0, 1)
        assert p['eventCount'] == p['expectedEventCount'] and p['outboxCount'] == p['expectedOutboxCount']
        assert p['inboxCount'] == p['expectedInboxCount'] and p['smtpCount'] == p['expectedSMTPCount']
        assert p['producerCount'] == (1 if p['outboxCount'] else 0)
        if p['control'] == 'precommit_positive':
            assert p['eventCount'] == p['outboxCount'] == p['inboxCount'] == p['smtpCount'] == p['producerCount'] == 0
        else:
            assert p['control'] == 'natural'
    negative = receipt['admissionRevocationControl']
    assert negative['proofKind'] == 'precommit_admission_revocation' and negative['verified']
    assert negative['finishRunControlCredit'] == 0 and negative['attempts'] == 2
    assert negative['firstStatus'] == 503 and negative['retryStatus'] == 403
    assert negative['processBound'] and negative['sameProcessRetry'] and negative['revokedBeforeRetry'] and negative['zeroCommit'] and negative['noCompletionEffects']
    for key in ('correlation', 'requestHash', 'completionHash'):
        assert re.fullmatch('[0-9a-f]{64}', negative[key]), key
    assert negative['correlation'] not in original and negative['correlation'] not in {p['correlation'] for p in proofs}
    assert negative['runID'] not in {p['runID'] for p in proofs}
    return {p['correlation']: p for p in proofs}, negative
# ADMISSION_RECONCILIATION_VALIDATOR_END
admission_by_correlation, admission_negative = require_admission_proofs(r)
publication_proofs = r['publicationRecoveries']
by_event = {p['eventID']: p for p in publication_proofs}
assert len(by_event) == len(publication_proofs), 'duplicate publication proof'
for p in publication_proofs:
    assert re.fullmatch('[0-9a-f]{64}', p['eventID']), 'invalid publication correlation'
    assert p['verified'] and p['state'] == 'done' and p['enqueues'] > 0 and p['processed'] > 0, 'publication did not recover through the exact queue event'
    assert p['boundMS'] == 120000 and 0 <= p['recoveryMS'] <= p['boundMS'], 'publication recovery exceeded existing queue lease'
registration_proofs = r['registrationRecoveries']
# REGISTRATION_KIND_VALIDATOR_BEGIN
def require_registration_kinds(registration_proofs):
    registration_sdk = {p['correlation']: p for p in registration_proofs if p['proofKind'] == 'registration_sdk_commit_recovery'}
    registration_outcomes = {p['correlation']: p for p in registration_proofs if p['proofKind'] == 'registration_outcome_reconciliation'}
    assert len(registration_sdk) + len(registration_outcomes) == len(registration_proofs), 'unknown registration proof kind'
    assert sum(p['control'] == 'precommit_quota_positive' for p in registration_outcomes.values()) == 1, 'missing actual registration quota control'
    for p in registration_outcomes.values():
        assert p['failedCommitState'] == 'unknown' and p['registrationSDKControlCredit'] == p['finishRunControlCredit'] == 0
        assert p['freshAdmission'] and p['control'] in ('precommit_quota_positive', 'natural')
    for p in registration_sdk.values():
        assert p['registrationSDKControlCredit'] == 1 and p['finishRunControlCredit'] == 0
        assert not p.get('control') and not p.get('failedCommitState') and not p.get('freshAdmission')
    return registration_sdk, registration_outcomes
# REGISTRATION_KIND_VALIDATOR_END
registration_sdk, registration_outcomes = require_registration_kinds(registration_proofs)
by_registration = {p['correlation']: p for p in registration_proofs}
assert len(by_registration) == len(registration_proofs), 'duplicate registration proof'
for p in registration_proofs:
    assert re.fullmatch('[0-9a-f]{64}', p['correlation']), 'invalid registration correlation'
    assert re.fullmatch('[0-9a-f]{64}', p['requestHash']), 'invalid registration request hash'
    assert re.fullmatch('[0-9a-f]{16,64}', p['runnerID']), 'invalid registration runner identity'
    assert p['owner'] in ('alice', 'bob', 'carol'), 'foreign registration issuer'
    assert p['deadlines'] >= 1, 'registration proof lacks a verified deadline'
    assert 2 <= p['attempts'] <= 10, 'registration recovery exceeded the existing client cadence'
    assert p['registerAccepted'] and p['processBound'] and p['claimBeforeCompletion'] and p['runnerRowMatched'], 'unverified registration recovery'
    assert re.fullmatch('[0-9a-f]{64}', p['runID']) and p['fence'] >= 1, 'invalid recovered run identity'
    assert p['boundMS'] == 50000, 'registration proof did not use the existing fixture wait'
    assert 0 <= p['registerEndMS'] <= p['boundMS'] and 0 <= p['recoveryMS'] <= p['boundMS'], 'registration recovery exceeded the existing fixture wait'
    assert p['verified'] is True, 'registration recovery was not verified'
deadlines, publications, registrations = collections.Counter(), collections.Counter(), collections.Counter()
unmatched_deadlines = collections.Counter()
admission_deadlines = collections.Counter()
registration_outcome_deadlines = collections.Counter()
def deadline_diagnostic(line):
    # Only already-redacted method/stage tokens from the log are bucketed.
    method = 'unclassified'
    for marker, name in (('(*Store).FinishRun', 'FinishRun'),
                         ('(*Store).RegisterRunner', 'RegisterRunner'),
                         ('(*CloudWatchService).PublishChanges', 'PublishChanges')):
        if marker in line:
            method = name
            break
    if 'finishRun=true' in line:
        stage = 'finishRun'
    elif 'registerRun=true' in line:
        stage = 'registerRun'
    elif 'bestEffortPublisher=true' in line:
        stage = 'publishChanges'
    else:
        stage = 'caller'
    return method + '/' + stage
for line in pathlib.Path(sys.argv[1]).with_name('test.log').read_text().splitlines():
    if 'WATCH_NATIVE_TRANSACTION_ERROR ' not in line or not ('grpc=DeadlineExceeded' in line or 'class=deadline' in line):
        continue
    matched = False
    admission_match = re.search(r'completion=([0-9a-f]{64})\b', line)
    if 'finishRun=true' in line and '(*Store).FinishRun' in line:
        match = re.search(r'completion=([0-9a-f]{64})\b', line)
        if match and match.group(1) in by_correlation:
            deadlines[match.group(1)] += 1
            matched = True
    elif 'finishRun=false' in line and admission_match and (admission_match.group(1) in admission_by_correlation or admission_match.group(1) == admission_negative['correlation']):
        match = re.search(r'completion=([0-9a-f]{64})\b', line)
        if match and (match.group(1) in admission_by_correlation or match.group(1) == admission_negative['correlation']):
            admission_deadlines[match.group(1)] += 1
            matched = True
    elif 'registerRun=false' in line and '(*Store).RegisterRunner' in line:
        match = re.search(r'registrationOutcome=([0-9a-f]{64})\b', line)
        if match and 'registration=none' in line and 'completion=none' in line and 'publication=none' in line and match.group(1) in registration_outcomes:
            registration_outcome_deadlines[match.group(1)] += 1
            matched = True
    elif 'registerRun=true' in line and '(*Store).RegisterRunner' in line:
        match = re.search(r'registration=([0-9a-f]{64})\b', line)
        if match and 'completion=none' in line and 'publication=none' in line and match.group(1) in registration_sdk:
            registrations[match.group(1)] += 1
            matched = True
    elif 'bestEffortPublisher=true' in line and '(*CloudWatchService).PublishChanges' in line and 'httpCloudWatch' in line:
        match = re.search(r'publication=([0-9a-f]{64})\b', line)
        if match and match.group(1) in by_event:
            publications[match.group(1)] += 1
            matched = True
    # A raw SDK deadline with no exact proof is a diagnostic, never a generic
    # failure and never credited to an unrelated proof. The raw log stays intact.
    if not matched:
        unmatched_deadlines[deadline_diagnostic(line)] += 1
detail = ' '.join(f'{key}={count}' for key, count in sorted(unmatched_deadlines.items())) or 'none'
print(f'DIAGNOSTIC unmatched_raw_deadlines={sum(unmatched_deadlines.values())} {detail}', file=sys.stderr)
assert all(p['deadlines'] == deadlines[p['correlation']] for p in proofs), 'deadline/proof correlation mismatch'
assert all(p['deadlines'] == admission_deadlines[p['correlation']] for p in admission_by_correlation.values()), 'admission deadline/proof correlation mismatch'
assert admission_negative['deadlines'] == admission_deadlines[admission_negative['correlation']], 'negative admission deadline/proof mismatch'
assert all(p['deadlines'] == publications[p['eventID']] for p in publication_proofs), 'publisher deadline/event proof mismatch'
assert all(p['deadlines'] == registrations[p['correlation']] for p in registration_sdk.values()), 'register deadline/proof correlation mismatch'
assert all(p['deadlines'] == registration_outcome_deadlines[p['correlation']] for p in registration_outcomes.values()), 'register outcome deadline/proof correlation mismatch'
with open(sys.argv[1].replace('receipt.json', 'smtp-accepted.json'), encoding='utf8') as f:
    sink = json.load(f)
assert sink['acceptedTransactions'] == len(sink['messages']) == 6
assert all(m['attempts'] == 1 and '/watch/' in m['watchURL'] and m['messageId'].endswith('@datatug-watch>') for m in sink['messages'])
PY
