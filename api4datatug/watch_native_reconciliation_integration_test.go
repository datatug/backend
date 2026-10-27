//go:build integration

package api4datatug

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const nativeReconciliationKind = "admission_outcome_reconciliation"
const nativeRevocationKind = "precommit_admission_revocation"
const (
	nativeAdmissionNatural uint8 = iota
	nativeAdmissionPositive
	nativeAdmissionNegative
)

// This class reconciles the final correlation. Natural failed Commit state is
// UNKNOWN, never rollback/no-effects, and never earns FinishRun control credit.
type watchNativeReconciliationAttempt struct {
	generationStart, generationEnd                        uint64
	freshTx                                               atomic.Int64
	freshCallback                                         atomic.Uint32
	baseline                                              *watchNativeCompletionSnapshot
	keyHash                                               [32]byte
	control                                               uint8
	first                                                 bool
	injected                                              atomic.Bool
	revoked                                               bool
	initial, initialReadSeen, authorizer, runnerAdmission atomic.Bool
	initialTx                                             atomic.Int64
	callbackAuthorizer, callbackRunner                    bool // current callback, guarded by diagnosticMu
	terminalTx                                            int64
	terminal                                              watchNativeAdmissionTxObservation
}
type watchNativeReconciliationControl struct {
	kind          uint8
	token, runner string
	enrollment    facade4datatug.WatchRunnerEnrollment
	correlation   string
}
type watchNativeAdmissionReconciliationProof struct {
	ExpectedEventCount     int    `json:"expectedEventCount"`
	ExpectedOutboxCount    int    `json:"expectedOutboxCount"`
	ExpectedInboxCount     int    `json:"expectedInboxCount"`
	ExpectedSMTPCount      int    `json:"expectedSMTPCount"`
	ProofKind              string `json:"proofKind"`
	FailedCommitState      string `json:"failedCommitState"`
	FinishRunControlCredit int    `json:"finishRunControlCredit"`
	Control                string `json:"control"`
	Correlation            string `json:"correlation"`
	RequestHash            string `json:"requestHash"`
	CompletionHash         string `json:"completionHash"`
	RunID                  string `json:"runID"`
	RunnerID               string `json:"runnerID"`
	Fence                  int64  `json:"fence"`
	Attempts               int    `json:"attempts"`
	Deadlines              int    `json:"deadlines"`
	RecoveryMS             int64  `json:"recoveryMS"`
	ResponseEndMS          int64  `json:"responseEndMS"`
	RunnerAcknowledged     bool   `json:"runnerAcknowledged"`
	ExactReplay            bool   `json:"exactReplay"`
	ObservationMatches     bool   `json:"observationMatches"`
	FreshAdmission         bool   `json:"freshAdmission"`
	AuditCount             int    `json:"auditCount"`
	EventCount             int    `json:"eventCount"`
	OutboxCount            int    `json:"outboxCount"`
	InboxCount             int    `json:"inboxCount"`
	SMTPCount              int    `json:"smtpCount"`
	ProducerCount          int    `json:"producerCount"`
	Verified               bool   `json:"verified"`
}

func nativeEnrollmentKey(runner string) *record.Key {
	return models4datatug.NewDetectiveDocumentKey("space", "project", "watchRunnerEnrollments", runner)
}
func nativeReconciliationBaseline(s *watchNativeCompletionSnapshot, a *watchNativeCompletionAttempt) bool {
	if s == nil || !s.complete || !s.gate || s.definition.Mode != "continuous" || !s.definition.Enabled || s.definition.Lifecycle != "enabled" || s.run.State != "running" || s.run.CompletionHash != "" || s.run.ID != a.request.RunID || a.request.ClaimID != a.request.RunID || s.run.RunnerID != a.runner || s.run.Fence != a.request.Fence || s.run.DefinitionVersion != s.definition.Version || s.run.WatchID != s.definition.ID || s.run.Scope != s.definition.Scope || s.observation.WatchID != s.run.WatchID {
		return false
	}
	if a.request.ExecutionStatus != "completed" || (a.request.Outcome != "pass" && a.request.Outcome != "fail") || a.request.SourceFingerprint == "" || (s.observation.SourceFingerprint != "" && a.request.SourceFingerprint != s.observation.SourceFingerprint) || a.request.SourceRevision != s.definition.SourceRevision {
		return false
	}
	return true
}
func nativeTerminalAdmission(a *watchNativeCompletionAttempt) bool {
	s := a.reconciliation.terminal
	if a.status != 503 || a.deadline.Load() != 2 || !s.Frozen || !s.OwnedAtStart || s.Flags != 0 || s.Readonly || s.TxID <= 0 || s.RequestHash != watchNativeAdmissionHash(a.correlation) || s.Callbacks == 0 || s.Callbacks > watchNativeTraceAttemptLimit || s.Callbacks != s.EndedCallbacks || s.Stage != admissionCallbackFailed || s.ReturnCode != codes.DeadlineExceeded {
		return false
	}
	op := s.Terminal
	return op.Present && op.Callback == s.Callbacks && op.Operation == admissionOperationGet && op.Role == admissionRoleEnrollment && op.KeyHash == a.reconciliation.keyHash && op.Code == s.ReturnCode && s.CallbackCodes[s.Callbacks-1] == s.ReturnCode
}
func nativeReconciliationGroup(group []*watchNativeCompletionAttempt) (*watchNativeCompletionAttempt, bool) {
	if len(group) < 2 || len(group) > 3 {
		return nil, false
	}
	first := group[0]
	if first.reconciliation.generationStart == 0 || first.reconciliation.generationStart != first.reconciliation.generationEnd {
		return nil, false
	}
	if !nativeReconciliationBaseline(first.reconciliation.baseline, first) {
		return nil, false
	}
	failed := false
	var accepted *watchNativeCompletionAttempt
	for _, a := range group {
		if a.reconciliation.generationStart != first.reconciliation.generationStart || a.reconciliation.generationEnd != first.reconciliation.generationStart {
			return nil, false
		}
		if a.fault != "" || a.correlation != first.correlation || a.requestHash != first.requestHash || a.runner != first.runner || a.owner != first.owner || !reflect.DeepEqual(a.request, first.request) || a.reconciliation.keyHash != first.reconciliation.keyHash {
			return nil, false
		}
		if a.status != 503 && a.status != 200 {
			return nil, false
		}
		if a.status == 503 && a.deadline.Load() != 2 {
			return nil, false
		}
		if a.deadline.Load() == 2 {
			if !nativeTerminalAdmission(a) || !nativeReconciliationClosed(a, true) {
				return nil, false
			}
			failed = true
		}
		if a.status == 200 && (!nativeReconciliationClosed(a, false) || !a.reconciliation.initial.Load() || !a.reconciliation.authorizer.Load() || !a.reconciliation.runnerAdmission.Load()) {
			return nil, false
		}
		if a.status == 200 && a.forwarded && a.snapshot != nil {
			accepted = a
		}
	}
	if !failed || accepted == nil || !nativeReconciliationClosed(first, true) || !nativeReconciliationClosed(accepted, false) || accepted.responseEnded.Sub(first.started) < 0 || accepted.responseEnded.Sub(first.started) > 51*time.Second || !accepted.reconciliation.initial.Load() || !accepted.reconciliation.authorizer.Load() || !accepted.reconciliation.runnerAdmission.Load() {
		return nil, false
	}
	b := first.reconciliation.baseline
	f := accepted.snapshot
	if !f.complete || !f.gate || f.definition.Mode != "continuous" || !reflect.DeepEqual(b.definition, f.definition) || f.run.ExecutionStatus != "completed" || f.run.Outcome != first.request.Outcome || f.run.FailureCode == "SOURCE_CHANGED" || f.run.RunnerID != first.runner || f.run.ID != b.run.ID || f.run.Fence != b.run.Fence || f.run.Scope != b.run.Scope || !reflect.DeepEqual(f.run, accepted.run) || f.run.CompletionHash != watchNativeCompletionDigest(first.request) || len(f.audits) != 1 || len(f.events) > 1 || (f.run.EventID == "" && (len(f.events) != 0 || len(f.outbox) != 0 || len(f.inbox) != 0 || len(f.producers) != 0)) {
		return nil, false
	}
	if !nativeMatchExpectedOutcome(b, f, first.request) {
		return nil, false
	}
	return accepted, true
}
func (f *watchNativeFixture) prepareReconciliation(a *watchNativeCompletionAttempt, ctx context.Context, token string) {
	s := f.completionState()
	s.mu.Lock()
	group := s.attempts[a.correlation]
	a.reconciliation.keyHash = sha256.Sum256([]byte(nativeEnrollmentKey(a.runner).String()))
	if len(group) > 1 {
		a.reconciliation.baseline = group[0].reconciliation.baseline
		a.reconciliation.control = group[0].reconciliation.control
		s.mu.Unlock()
		return
	}
	control := s.admissionControl
	selected := control != nil && control.runner == a.runner && control.correlation == ""
	phase := uint32(0)
	if db, ok := f.db.(watchNativeObservedDB); ok {
		phase = db.metrics.fixturePhase.Load()
	}
	natural := phase == 3 && a.fault == "" && s.reconciliationSelected < watchNativeTraceAttemptLimit-2
	if !selected && !natural {
		s.mu.Unlock()
		return
	}
	if selected {
		control.correlation = a.correlation
		a.reconciliation.control = control.kind
		a.reconciliation.first = true
	} else {
		s.reconciliationSelected++
	}
	s.mu.Unlock()
	baseline, err := f.completionSnapshot(ctx, a.request.RunID)
	if err != nil || !nativeReconciliationBaseline(baseline, a) {
		return
	}
	if selected {
		value := "false"
		if a.request.Outcome == "pass" {
			value = "true"
		}
		if baseline.observation.Value != value || baseline.observation.LastKnown != value {
			return
		}
	}
	a.reconciliation.baseline = baseline
}
func (trace *watchNativeTxTrace) reconciliationRead(ctx context.Context, key *record.Key, read func() error) error {
	a := trace.admissionRequest
	if a == nil || a.reconciliation.keyHash == ([32]byte{}) || key == nil || sha256.Sum256([]byte(key.String())) != a.reconciliation.keyHash {
		return read()
	}
	var pcs [watchNativeTraceFrameLimit]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	authorize, runner := false, false
	for {
		frame, more := frames.Next()
		authorize = authorize || frame.Function == "github.com/datatug/backend/facade4datatug.(*CloudWatchService).runnerInTx"
		runner = runner || frame.Function == "github.com/datatug/backend/facade4datatug.(*CloudWatchService).admittedRunner"
		if !more {
			break
		}
	}
	if trace.mode == "readwrite" && authorize && a.reconciliation.baseline != nil && a.reconciliation.control != nativeAdmissionNatural && a.reconciliation.first && trace.attempt == 1 && trace.admission.Commits == 0 && a.reconciliation.injected.CompareAndSwap(false, true) {
		return trace.step("get", key.Collection(), func() error {
			return status.Error(codes.DeadlineExceeded, "native controlled admission read unavailable")
		}, key)
	}
	err := read()
	if err != nil {
		return err
	}
	trace.db.metrics.diagnosticMu.Lock()
	defer trace.db.metrics.diagnosticMu.Unlock()
	if trace.mode == "readonly" && authorize {
		trace.reconciliationInitial = true
		a.reconciliation.initialReadSeen.Store(true)
	}
	if trace.mode == "readwrite" {
		a.reconciliation.callbackAuthorizer = a.reconciliation.callbackAuthorizer || authorize
		a.reconciliation.callbackRunner = a.reconciliation.callbackRunner || runner
	}
	return nil
}
func (f *watchNativeFixture) revokeAdmissionControl(ctx context.Context, a *watchNativeCompletionAttempt) {
	if a.reconciliation.control != nativeAdmissionNegative || !a.reconciliation.injected.Load() {
		return
	}
	s := f.completionState()
	s.mu.Lock()
	control := s.admissionControl
	s.mu.Unlock()
	if control == nil || control.kind != nativeAdmissionNegative || control.runner != a.runner || ctx.Err() != nil {
		f.t.Fatal("admission revocation control lost its live request identity")
	}
	result, err := f.cloud.ChangeEnrollment(context.WithValue(ctx, watchNativeCompletionContext{}, (*watchNativeCompletionAttempt)(nil)), a.owner, facade4datatug.WatchCloudScope{SpaceID: "space", ProjectID: "project", Environment: "uat"}, facade4datatug.WatchEnrollmentMutation{ID: control.enrollment.ID, ExpectedRevision: control.enrollment.Revision}, true)
	if err != nil || !result.Enrollment.Revoked || result.Enrollment.ID != a.runner {
		f.t.Fatal("admission control enrollment was not revoked before retry")
	}
	a.reconciliation.revoked = true
}
func (f *watchNativeFixture) verifyAdmissionReconciliations(requireControls bool) []watchNativeAdmissionReconciliationProof {
	s := f.completionState()
	s.mu.Lock()
	groups := make(map[string][]*watchNativeCompletionAttempt, len(s.attempts))
	for key, value := range s.attempts {
		groups[key] = append([]*watchNativeCompletionAttempt(nil), value...)
	}
	s.mu.Unlock()
	var proofs []watchNativeAdmissionReconciliationProof
	positive, negative := false, false
	for key, group := range groups {
		allDone := true
		for _, a := range group {
			allDone = allDone && a.recorded.Load()
		}
		if !allDone {
			continue
		}
		needed := false
		for _, a := range group {
			needed = needed || a.deadline.Load() == 2
		}
		if !needed {
			continue
		}
		first := group[0]
		if first.reconciliation.control == nativeAdmissionNegative {
			if !f.verifyAdmissionNegative(group) {
				continue
			}
			negative = true
			s.mu.Lock()
			s.reconciled[key] = len(group)
			s.mu.Unlock()
			continue
		}
		accepted, ok := nativeReconciliationGroup(group)
		if !ok {
			continue
		}
		ack, ok := f.runnerAcknowledgement(accepted.owner, accepted.request.RunID, accepted.request.Fence, first.started)
		if !ok || !f.reconciliationConfig.stable(first.reconciliation.generationStart, first.started, ack) {
			continue
		}
		p := watchNativeRecoveryProof{Correlation: key, RunID: first.request.RunID, RunnerID: first.runner, Fence: first.request.Fence, RequestHash: first.requestHash, CompletionHash: watchNativeCompletionDigest(first.request), Attempts: len(group)}
		p = f.verifyCanonicalCompletion(group, first, accepted, nil, p)
		if !p.Verified || ack.Sub(first.started) > 51*time.Second || accepted.responseEnded.Sub(first.started) > 51*time.Second {
			f.t.Fatal("admission reconciliation exceeded existing transport/acknowledgement bounds")
		}
		control := "natural"
		if first.reconciliation.control == nativeAdmissionPositive {
			if !first.reconciliation.injected.Load() || first.reconciliation.terminal.Commits != 0 || p.EventCount != 0 || p.OutboxCount != 0 || p.InboxCount != 0 || p.SMTPCount != 0 {
				f.t.Fatal("positive admission control lacked before-Commit or zero-new-event proof")
			}
			positive = true
			control = "precommit_positive"
		}
		proof := watchNativeAdmissionReconciliationProof{ProofKind: nativeReconciliationKind, FailedCommitState: "unknown", Control: control, Correlation: key, RequestHash: p.RequestHash, CompletionHash: p.CompletionHash, RunID: p.RunID, RunnerID: p.RunnerID, Fence: p.Fence, Attempts: p.Attempts, RecoveryMS: p.RecoveryMS, ResponseEndMS: p.ResponseEndMS, RunnerAcknowledged: p.RunnerAcknowledged, ExactReplay: p.ExactReplay, ObservationMatches: p.ObservationMatches, FreshAdmission: true, AuditCount: p.AuditCount, EventCount: p.EventCount, OutboxCount: p.OutboxCount, InboxCount: p.InboxCount, SMTPCount: p.SMTPCount, ProducerCount: len(accepted.snapshot.producers), Verified: true}
		exp, _ := nativeExpectedOutcome(first.reconciliation.baseline, first.request, accepted.snapshot.run.FinishedAt)
		if exp.kind != "" {
			proof.ExpectedEventCount = 1
		}
		proof.ExpectedOutboxCount = len(exp.deliveries)
		proof.ExpectedInboxCount = exp.inbox
		proof.ExpectedSMTPCount = exp.email
		for _, a := range group {
			if a.deadline.Load() == 2 {
				proof.Deadlines++
			}
		}
		proofs = append(proofs, proof)
		s.mu.Lock()
		s.reconciled[key] = len(group)
		s.mu.Unlock()
	}
	if requireControls && (!positive || !negative) {
		f.t.Fatal("both actual admission positive/revocation controls are mandatory")
	}
	return proofs
}
func (f *watchNativeFixture) verifyAdmissionNegative(group []*watchNativeCompletionAttempt) bool {
	if len(group) != 2 {
		return false
	}
	for _, a := range group {
		if !a.recorded.Load() {
			return false
		}
	}
	first, last := group[0], group[1]
	if first.reconciliation.control != nativeAdmissionNegative || !nativeReconciliationBaseline(first.reconciliation.baseline, first) || !first.reconciliation.injected.Load() || !first.reconciliation.revoked || !nativeTerminalAdmission(first) || !nativeReconciliationClosed(first, true) || first.reconciliation.terminal.Commits != 0 || !last.reconciliation.initialReadSeen.Load() || last.reconciliation.initial.Load() || last.status != 403 || first.runner != last.runner || first.owner != last.owner || first.requestHash != last.requestHash || !reflect.DeepEqual(first.request, last.request) || last.snapshot == nil || !last.snapshot.complete || last.responseEnded.Sub(first.started) > 51*time.Second {
		return false
	}
	if first.reconciliation.generationStart == 0 || first.reconciliation.generationStart != first.reconciliation.generationEnd || last.reconciliation.generationStart != first.reconciliation.generationStart || last.reconciliation.generationEnd != first.reconciliation.generationStart || !f.reconciliationConfig.stable(first.reconciliation.generationStart, first.started, last.responseEnded) {
		return false
	}
	before, after := first.reconciliation.baseline, last.snapshot
	if !reflect.DeepEqual(before.run, after.run) || !reflect.DeepEqual(before.observation, after.observation) || !reflect.DeepEqual(before.definition, after.definition) || len(after.audits) != 0 || len(after.events) != 0 || len(after.outbox) != 0 || len(after.inbox) != 0 || len(after.producers) != 0 {
		return false
	}
	if !f.runnerClaimedForReconciliation(first.owner, first.request.RunID, first.request.Fence, first.started) {
		return false
	}
	state := f.completionState()
	state.mu.Lock()
	defer state.mu.Unlock()
	state.negativeProof = map[string]any{"proofKind": nativeRevocationKind, "requestHash": first.requestHash, "completionHash": watchNativeCompletionDigest(first.request), "processBound": true, "sameProcessRetry": true, "deadlines": 1, "correlation": first.correlation, "runID": first.request.RunID, "runnerID": first.runner, "fence": first.request.Fence, "attempts": 2, "firstStatus": 503, "retryStatus": 403, "revokedBeforeRetry": true, "zeroCommit": true, "noCompletionEffects": true, "finishRunControlCredit": 0, "verified": true}
	return true
}
func (f *watchNativeFixture) exerciseAdmissionControls(binary, sourceID string, grant facade4datatug.WatchEnrollmentResult) {
	f.stopRunners()
	s := f.completionState()
	s.mu.Lock()
	s.admissionControl = &watchNativeReconciliationControl{kind: nativeAdmissionPositive, token: grant.Token, runner: grant.Enrollment.ID, enrollment: grant.Enrollment}
	s.mu.Unlock()
	f.startRunner(binary, "bob", grant, sourceID)
	f.wait("actual positive admission reconciliation", func() bool {
		return len(f.verifyAdmissionReconciliations(false)) > 0 && func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.admissionControl.correlation == "" {
				return false
			}
			for _, a := range s.attempts[s.admissionControl.correlation] {
				if a.status == 200 && a.forwarded {
					_, ok := f.runnerAcknowledgement("bob", a.request.RunID, a.request.Fence, s.attempts[a.correlation][0].started)
					return ok
				}
			}
			return false
		}()
	})
	f.stopRunners()
	var negative facade4datatug.WatchEnrollmentResult
	f.request("bob", "POST", "enrollments", map[string]any{"operationId": "native-admission-negative", "sourceIDs": []string{sourceID}}, 200, &negative)
	s.mu.Lock()
	s.admissionControl = &watchNativeReconciliationControl{kind: nativeAdmissionNegative, token: negative.Token, runner: negative.Enrollment.ID, enrollment: negative.Enrollment}
	s.mu.Unlock()
	f.startRunner(binary, "bob", negative, sourceID)
	f.wait("actual revoked admission retry denial", func() bool {
		s.mu.Lock()
		key := s.admissionControl.correlation
		group := append([]*watchNativeCompletionAttempt(nil), s.attempts[key]...)
		s.mu.Unlock()
		return f.verifyAdmissionNegative(group)
	})
	f.stopRunners()
}
func TestWatchNativeReconciliationRejectsUnknownTerminal(t *testing.T) {
	a := &watchNativeCompletionAttempt{status: 503, correlation: fmt.Sprintf("%x", sha256.Sum256([]byte("synthetic")))}
	if nativeTerminalAdmission(a) {
		t.Fatal("missing terminal association acquired reconciliation")
	}
}

func (f *watchNativeFixture) verifyCanonicalProducerEffects(state *watchNativeCompletionSnapshot, p watchNativeRecoveryProof) {
	if state == nil || !state.complete || !state.gate {
		f.t.Fatal("canonical proof has incomplete coordinator/definition state")
	}
	expected := 0
	if p.OutboxCount > 0 {
		expected = 1
	}
	if len(state.producers) != expected {
		f.t.Fatal("canonical producer effect missing or duplicated")
	}
	for _, change := range state.producers {
		workID := watchNativeHash([]string{"outbox", state.run.Namespace, state.run.Project, state.run.Environment, state.run.ID})
		if change.ID != watchNativeHash([]string{state.run.Namespace, state.run.Project, state.run.Environment, "WatchOutboxReady", workID, "1"}) || change.ResourceID != watchNativeHash(workID) || change.Kind != "WatchOutboxReady" || change.Revision != "1" || change.SpaceID != state.run.Namespace || change.ProjectID != state.run.Project || change.Environment != state.run.Environment || change.CreatedAt.IsZero() {
			f.t.Fatal("canonical producer identity/content mismatched")
		}
	}
	expectedUsers := map[string]bool{}
	if state.run.EventID != "" {
		switch state.run.WatchID {
		case "shared-assignment":
			expectedUsers["bob"] = true
			expectedUsers["carol"] = true
		case "alice-assignment":
			expectedUsers["alice"] = true
		case "carol-assignment":
			expectedUsers["carol"] = true
		case "actionable-backlog":
			expectedUsers["bob"] = true
		default:
			f.t.Fatal("unknown native recipient fixture")
		}
	}
	for _, delivery := range state.outbox {
		if !expectedUsers[delivery.UserID] {
			f.t.Fatal("canonical delivery recipient changed")
		}
	}
	for _, item := range state.inbox {
		if !expectedUsers[item.UserID] {
			f.t.Fatal("canonical inbox recipient changed")
		}
	}
	run, d := state.run, state.definition
	if len(state.audits) != 1 || state.audits[0].Scope != run.Scope || state.audits[0].Action != "run.finish" || state.audits[0].At.IsZero() || watchNativeTraceHash(state.audits[0].ID) == "none" {
		f.t.Fatal("canonical audit contents invalid")
	}
	for _, event := range state.events {
		if event.ID != watchNativeHash([]string{run.Namespace, run.Project, run.Environment, run.ID, event.Kind}) || (event.Kind != "trigger" && event.Kind != "recovery") || event.Title != d.Title || event.CheckID != d.CheckID || event.CheckVersion != d.CheckVersion || event.SourceFingerprint != state.observation.SourceFingerprint || event.Owner != d.Owner || event.Visibility != d.Visibility || !reflect.DeepEqual(event.Inputs, d.Inputs) || event.OccurredAt.IsZero() {
			f.t.Fatal("canonical event contents invalid")
		}
	}
	subscriptions := map[string]watch.Subscription{}
	for _, sub := range state.subscriptions {
		if !sub.Unsubscribed {
			subscriptions[sub.UserID] = sub
		}
	}
	link := "/watch?" + url.Values{"project": {run.Project}, "environment": {run.Environment}, "watch": {run.WatchID}, "check": {d.CheckID}}.Encode()
	inapp := map[string]watch.Notification{}
	for _, delivery := range state.outbox {
		sub, ok := subscriptions[delivery.UserID]
		allowed := false
		for _, channel := range sub.Channels {
			allowed = allowed || channel == delivery.Channel
		}
		id := watchNativeHash([]string{run.Namespace, run.Project, run.Environment, run.EventID, delivery.UserID, delivery.Channel, delivery.Event})
		if !ok || !allowed || delivery.ID != id || delivery.Title != d.Title || delivery.Link != link || delivery.CreatedAt.IsZero() || delivery.AccountID != sub.AccountID || (delivery.Channel == "email" && delivery.Email != sub.Email) || (delivery.Event != "failure" && delivery.Event != "change" && delivery.Event != "recovery") {
			f.t.Fatal("canonical recipient/channel contents invalid")
		}
		if delivery.Channel == "in_app" {
			inapp[delivery.ID] = delivery.Notification
		}
	}
	for _, item := range state.inbox {
		expected, ok := inapp[item.ID]
		got := item
		got.ReadAt = time.Time{}
		expected.ReadAt = time.Time{}
		if !ok || !reflect.DeepEqual(got, expected) {
			f.t.Fatal("inbox contents differ from canonical in-app delivery")
		}
	}
}

func nativeSyntheticReconciliationGroup() []*watchNativeCompletionAttempt {
	scope := watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}
	runID := fmt.Sprintf("%x", sha256.Sum256([]byte("synthetic-run")))
	c := watch.Completion{RunID: runID, ClaimID: runID, Fence: 1, ExecutionStatus: "completed", Outcome: "pass", SourceFingerprint: "fingerprint", SourceRevision: "revision"}
	base := &watchNativeCompletionSnapshot{complete: true, gate: true, run: watch.Run{Scope: scope, ID: runID, WatchID: "shared-assignment", RunnerID: "synthetic-runner", Fence: 1, DefinitionVersion: 1, State: "running"}, definition: watch.Definition{Scope: scope, ID: "shared-assignment", Owner: "bob", Version: 1, Mode: "continuous", Enabled: true, Lifecycle: "enabled", SourceRevision: "revision", Visibility: "shared", Trigger: "becomes_true", InitialObservation: "baseline", NotificationPolicy: watch.NotificationPolicy{Recovery: true}}, observation: watch.Observation{WatchID: "shared-assignment", LastRunID: "older-run", Value: "true", LastKnown: "true", SourceFingerprint: "fingerprint"}}
	first := &watchNativeCompletionAttempt{runner: "synthetic-runner", owner: "bob", request: c, requestHash: watchNativeHash(c), correlation: watchNativeHash([]string{"synthetic-correlation"}), status: 503, started: time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)}
	first.deadline.Store(2)
	first.reconciliation.baseline = base
	first.reconciliation.keyHash = sha256.Sum256([]byte(nativeEnrollmentKey(first.runner).String()))
	first.reconciliation.terminal = watchNativeAdmissionTxObservation{RequestHash: watchNativeAdmissionHash(first.correlation), TxID: 1, Frozen: true, OwnedAtStart: true, Begins: 1, Callbacks: 1, EndedCallbacks: 1, ReturnCode: codes.DeadlineExceeded, Stage: admissionCallbackFailed, Terminal: watchNativeFailedOperation{Present: true, Callback: 1, Operation: admissionOperationGet, Role: admissionRoleEnrollment, KeyHash: first.reconciliation.keyHash, Code: codes.DeadlineExceeded}}
	final := *base
	final.run.FinishedAt = first.started.Add(500 * time.Millisecond)
	final.observation.LastObservedAt = final.run.FinishedAt
	final.observation.Availability = "available"
	final.run.State = "completed"
	final.run.ExecutionStatus = "completed"
	final.run.Outcome = "pass"
	final.run.CompletionHash = watchNativeCompletionDigest(c)
	final.observation.LastRunID = c.RunID
	final.audits = []watch.AuditEvent{{Actor: first.runner, ResourceID: c.RunID, Action: "run.finish"}}
	accepted := &watchNativeCompletionAttempt{runner: first.runner, owner: first.owner, request: c, requestHash: first.requestHash, correlation: first.correlation, status: 200, forwarded: true, run: final.run, snapshot: &final, responseEnded: first.started.Add(time.Second)}
	first.admission.snapshot = watchNativeAdmissionRequestSnapshot{RequestHash: watchNativeAdmissionHash(first.correlation), Started: 2, Finished: 2, Closed: true}
	first.admission.snapshot.Transactions[1] = watchNativeAdmissionTxObservation{TxID: 10, RequestHash: watchNativeAdmissionHash(first.correlation), Readonly: true, Frozen: true, OwnedAtStart: true, Flags: admissionReadonlyUnknown}
	first.reconciliation.initialTx.Store(10)
	first.reconciliation.initial.Store(true)
	first.admission.snapshot.Transactions[0] = first.reconciliation.terminal
	first.reconciliation.terminal.CallbackCodes[0] = codes.DeadlineExceeded
	first.admission.snapshot.Transactions[0].CallbackCodes[0] = codes.DeadlineExceeded
	accepted.admission.snapshot = watchNativeAdmissionRequestSnapshot{RequestHash: watchNativeAdmissionHash(first.correlation), Started: 2, Finished: 2, Closed: true}
	accepted.admission.snapshot.Transactions[0] = watchNativeAdmissionTxObservation{TxID: 2, RequestHash: watchNativeAdmissionHash(first.correlation), Frozen: true, OwnedAtStart: true, Flags: admissionAmbiguousCommit, Begins: 1, Callbacks: 1, EndedCallbacks: 1, Commits: 1, Stage: admissionAwaitBegin}
	accepted.admission.snapshot.Transactions[1] = watchNativeAdmissionTxObservation{TxID: 11, RequestHash: watchNativeAdmissionHash(first.correlation), Readonly: true, Frozen: true, OwnedAtStart: true, Flags: admissionReadonlyUnknown}
	accepted.reconciliation.initialTx.Store(11)
	accepted.reconciliation.keyHash = first.reconciliation.keyHash
	accepted.reconciliation.initial.Store(true)
	accepted.reconciliation.authorizer.Store(true)
	accepted.reconciliation.runnerAdmission.Store(true)
	for _, a := range []*watchNativeCompletionAttempt{first, accepted} {
		a.reconciliation.generationStart = 1
		a.reconciliation.generationEnd = 1
	}
	accepted.reconciliation.freshTx.Store(2)
	accepted.reconciliation.freshCallback.Store(1)
	return []*watchNativeCompletionAttempt{first, accepted}
}
func TestWatchNativeReconciliationContractNegatives(t *testing.T) {
	if _, ok := nativeReconciliationGroup(nativeSyntheticReconciliationGroup()); !ok {
		t.Fatal("synthetic correlation outcome rejected")
	}
	cases := map[string]func([]*watchNativeCompletionAttempt){
		"wrong_body":              func(g []*watchNativeCompletionAttempt) { g[1].requestHash = "wrong" },
		"wrong_fence":             func(g []*watchNativeCompletionAttempt) { g[1].request.Fence++ },
		"wrong_runner":            func(g []*watchNativeCompletionAttempt) { g[1].runner = "other" },
		"wrong_scope":             func(g []*watchNativeCompletionAttempt) { g[1].snapshot.run.Project = "other" },
		"wrong_owner":             func(g []*watchNativeCompletionAttempt) { g[1].snapshot.definition.Owner = "other" },
		"wrong_source":            func(g []*watchNativeCompletionAttempt) { g[1].snapshot.definition.SourceRevision = "other" },
		"unsupported_outcome":     func(g []*watchNativeCompletionAttempt) { g[1].snapshot.run.Outcome = "unknown" },
		"missing_gate":            func(g []*watchNativeCompletionAttempt) { g[0].reconciliation.baseline.gate = false },
		"missing_fresh_admission": func(g []*watchNativeCompletionAttempt) { g[1].reconciliation.initial.Store(false) },
		"missing_request_close":   func(g []*watchNativeCompletionAttempt) { g[0].admission.snapshot.Closed = false },
		"missing_terminal":        func(g []*watchNativeCompletionAttempt) { g[0].reconciliation.terminal.Terminal.Present = false },
		"cross_request_terminal":  func(g []*watchNativeCompletionAttempt) { g[0].reconciliation.terminal.RequestHash = [32]byte{} },
		"late_terminal":           func(g []*watchNativeCompletionAttempt) { g[0].reconciliation.terminal.Flags |= admissionLate },
		"unpropagated_error":      func(g []*watchNativeCompletionAttempt) { g[0].reconciliation.terminal.ReturnCode = codes.OK },
		"duplicate_audit": func(g []*watchNativeCompletionAttempt) {
			g[1].snapshot.audits = append(g[1].snapshot.audits, g[1].snapshot.audits[0])
		},
		"extra_event": func(g []*watchNativeCompletionAttempt) {
			g[1].snapshot.events = append(g[1].snapshot.events, watch.Event{})
		},
		"late_response": func(g []*watchNativeCompletionAttempt) { g[1].responseEnded = g[0].started.Add(52 * time.Second) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			g := nativeSyntheticReconciliationGroup()
			mutate(g)
			if _, ok := nativeReconciliationGroup(g); ok {
				t.Fatal("incomplete or contradictory reconciliation accepted")
			}
		})
	}
}

func nativeReconciliationClosed(a *watchNativeCompletionAttempt, failed bool) bool {
	r := a.admission.view()
	// Request-level dropped here describes only bounded diagnostic log emission;
	// actual SDK/local observation drops live on each transaction and reject below.
	if !r.Closed || r.Started == 0 || r.Started != r.Finished || r.Finished > uint32(len(r.Transactions)) || r.RequestHash != watchNativeAdmissionHash(a.correlation) || r.Flags & ^admissionDropped != 0 {
		return false
	}
	writeCount := 0
	for _, tx := range r.Transactions[:r.Finished] {
		if !tx.Frozen || !tx.OwnedAtStart || tx.RequestHash != r.RequestHash || tx.TxID <= 0 {
			return false
		}
		if tx.Readonly {
			if tx.TxID != a.reconciliation.initialTx.Load() {
				return false
			}
			if tx.ReturnCode != codes.OK || tx.Flags & ^(admissionReadonlyUnknown|admissionAmbiguousCommit) != 0 || !a.reconciliation.initial.Load() {
				return false
			}
			continue
		}
		writeCount++
		if failed {
			if tx.TxID != a.reconciliation.terminal.TxID || tx.Flags != 0 || tx.Stage != admissionCallbackFailed {
				return false
			}
		} else {
			if tx.ReturnCode != codes.OK || tx.Flags & ^admissionAmbiguousCommit != 0 || tx.Callbacks == 0 || tx.Callbacks != tx.EndedCallbacks || tx.TxID != a.reconciliation.freshTx.Load() || tx.Callbacks != a.reconciliation.freshCallback.Load() {
				return false
			}
		}
	}
	return writeCount == 1
}

func (f *watchNativeFixture) runnerClaimedForReconciliation(owner, run string, fence int64, before time.Time) bool {
	paths, _ := filepath.Glob(filepath.Join(f.dir, owner, "runner-*.log"))
	count := 0
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return false
		}
		info, err := file.Stat()
		if err != nil || info.Size() > 1<<20 {
			_ = file.Close()
			return false
		}
		scan := bufio.NewScanner(io.LimitReader(file, 1<<20))
		for scan.Scan() {
			var entry struct {
				Time    string `json:"time"`
				Message string `json:"msg"`
				Run     string `json:"run"`
				Fence   int64  `json:"fence"`
			}
			if json.Unmarshal(scan.Bytes(), &entry) == nil && entry.Message == "watch_job_claimed" && entry.Run == run && entry.Fence == fence {
				at, e := time.Parse(time.RFC3339Nano, entry.Time)
				if e == nil && !at.After(before) {
					count++
				}
			}
		}
		_ = file.Close()
		if scan.Err() != nil {
			return false
		}
	}
	return count == 1
}

func nativeCompletedSourceFixture(t *testing.T) (*facade4datatug.CloudWatchService, facade4datatug.WatchCloudScope, facade4datatug.WatchEnrollmentResult, *watch.Store, watch.RunnerIdentity, watch.Completion) {
	t.Helper()
	ctx := context.Background()
	service, scope := cloudWatchHTTPFixture(t)
	sources, err := service.Sources(ctx, "alice", scope)
	if err != nil || len(sources) == 0 {
		t.Fatal("source fixture inventory unavailable")
	}
	ids := make([]string, len(sources))
	for i, source := range sources {
		ids[i] = source.ID
	}
	grant, err := service.EnrollRunner(ctx, "alice", scope, facade4datatug.WatchEnrollmentRequest{OperationID: "reconciliation-source-enroll", SourceIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := service.ForUser(ctx, "alice", scope)
	if err != nil {
		t.Fatal(err)
	}
	user := handler.(*watchdaemon.Server).Store.(*watch.Store)
	actor := watch.Actor{ID: "alice", Scope: scope.Scope(), AccountID: "personal-account", Email: "alice@example.test", SharedEditor: true}
	definition := watch.Definition{Scope: scope.Scope(), ID: "reconciliation-source", Title: "Source branch", Visibility: "personal", CheckID: "http-check", CheckVersion: "1", Schedule: watch.Schedule{IntervalSeconds: 5}, Trigger: "becomes_true", InitialObservation: "baseline", Mode: "continuous"}
	if _, err = user.PutDefinition(ctx, actor, definition, "reconciliation-source-create", 0); err != nil {
		t.Fatal(err)
	}
	server, identity, err := service.ForRunner(ctx, grant.Token, scope)
	if err != nil {
		t.Fatal(err)
	}
	store := server.Store.(*watch.Store)
	if err = store.RegisterRunner(ctx, identity); err != nil {
		t.Fatal(err)
	}
	if err = store.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimDue(ctx, identity)
	if err != nil || claim == nil {
		t.Fatal("actual source fixture claim missing")
	}
	request := watch.Completion{RunID: claim.RunID, ClaimID: claim.ClaimID, Fence: claim.Fence, ExecutionStatus: "completed", Outcome: "pass", SourceFingerprint: "source-contract", SourceRevision: claim.Definition.SourceRevision}
	return service, scope, grant, store, identity, request
}
func TestWatchNativeReconciliationCompletedReplayReauthorizesAfterRevocation(t *testing.T) {
	service, scope, grant, store, identity, request := nativeCompletedSourceFixture(t)
	ctx := context.Background()
	first, err := store.FinishRun(ctx, identity, request)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := store.FinishRun(ctx, identity, request)
	if err != nil || !reflect.DeepEqual(first, replay) {
		t.Fatal("completed branch changed canonical result")
	}
	if _, err = service.ChangeEnrollment(ctx, "alice", scope, facade4datatug.WatchEnrollmentMutation{ID: grant.Enrollment.ID, ExpectedRevision: grant.Enrollment.Revision}, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err = service.ForRunner(ctx, grant.Token, scope); !errors.Is(err, watch.ErrForbidden) {
		t.Fatal("fresh HTTP admission accepted revoked completed replay")
	}
	if _, err = store.FinishRun(ctx, identity, request); !errors.Is(err, watch.ErrForbidden) {
		t.Fatal("captured completed replay skipped current callback authorization")
	}
}
func TestWatchNativeReconciliationCompetingCanonicalCalls(t *testing.T) {
	_, _, _, store, identity, request := nativeCompletedSourceFixture(t)
	var wg sync.WaitGroup
	var results [2]watch.Run
	var failures [2]error
	for index := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], failures[i] = store.FinishRun(context.Background(), identity, request)
		}(index)
	}
	wg.Wait()
	if failures[0] != nil || failures[1] != nil || !reflect.DeepEqual(results[0], results[1]) || results[0].CompletionHash != watchNativeCompletionDigest(request) {
		t.Fatal("same canonical transaction calls failed to converge")
	}
	changed := request
	changed.DurationMS++
	if _, err := store.FinishRun(context.Background(), identity, changed); !errors.Is(err, watch.ErrConflict) {
		t.Fatal("same run accepted a changed canonical completion")
	}
}
func TestWatchNativeReconciliationProofScriptOffline(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "scripts", "check-watch-cloud-native.sh"))
	if err != nil {
		t.Fatal(err)
	}
	code := strings.Split(strings.Split(string(data), "# ADMISSION_RECONCILIATION_VALIDATOR_BEGIN\n")[1], "# ADMISSION_RECONCILIATION_VALIDATOR_END")[0]
	h := strings.Repeat("a", 64)
	p := map[string]any{"proofKind": nativeReconciliationKind, "failedCommitState": "unknown", "finishRunControlCredit": 0, "control": "precommit_positive", "correlation": h, "requestHash": h, "completionHash": h, "runID": "positive-run", "verified": true, "freshAdmission": true, "exactReplay": true, "observationMatches": true, "runnerAcknowledged": true, "attempts": 2, "recoveryMS": 1, "responseEndMS": 1, "deadlines": 1, "auditCount": 1, "eventCount": 0, "expectedEventCount": 0, "expectedOutboxCount": 0, "expectedInboxCount": 0, "expectedSMTPCount": 0, "outboxCount": 0, "inboxCount": 0, "smtpCount": 0, "producerCount": 0}
	n := map[string]any{"proofKind": nativeRevocationKind, "verified": true, "finishRunControlCredit": 0, "attempts": 2, "firstStatus": 503, "retryStatus": 403, "processBound": true, "sameProcessRetry": true, "revokedBeforeRetry": true, "zeroCommit": true, "noCompletionEffects": true, "correlation": strings.Repeat("b", 64), "requestHash": h, "completionHash": h, "runID": "negative-run"}
	cases := map[string]func(){"valid": func() {}, "commit_attribution": func() { p["failedCommitState"] = "aborted" }, "finish_credit": func() { p["finishRunControlCredit"] = 1 }, "no_positive": func() { p["control"] = "natural" }, "missing_ack": func() { p["runnerAcknowledged"] = false }, "negative_success": func() { n["retryStatus"] = 200 }, "borrowed_correlation": func() { n["correlation"] = h }, "extra_effect": func() { p["eventCount"] = 1 }}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			oldp, _ := json.Marshal(p)
			oldn, _ := json.Marshal(n)
			defer func() { _ = json.Unmarshal(oldp, &p); _ = json.Unmarshal(oldn, &n) }()
			mutate()
			body, _ := json.Marshal(map[string]any{"admissionReconciliations": []any{p}, "admissionRevocationControl": n, "completionRecoveries": []any{}})
			command := exec.Command("python3", "-c", "import json,re,sys\n"+code+"\nrequire_admission_proofs(json.load(sys.stdin))")
			command.Stdin = strings.NewReader(string(body))
			err := command.Run()
			if (err == nil) != (name == "valid") {
				t.Fatal("offline proof script accepted missing/contradictory evidence or rejected valid synthetic contract")
			}
		})
	}
}

func TestWatchNativeReconciliationSelectedCaptureAfterBudget(t *testing.T) {
	a := nativeSyntheticReconciliationGroup()[0]
	m := &watchNativeTxMetrics{sdkOwner: true, diagnosticBytes: watchNativeDiagnosticByteLimit, diagnosticEvents: watchNativeDiagnosticEventLimit}
	m.fixturePhase.Store(4)
	ctx := context.WithValue(context.Background(), watchNativeCompletionContext{}, a)
	tx := newWatchNativeTxTrace(ctx, watchNativeObservedDB{t: t, metrics: m}, "readwrite")
	if tx.keyTrace == nil {
		t.Fatal("selected mandatory proof lost capture to historical output saturation")
	}
	if m.diagnosticBytes != watchNativeDiagnosticByteLimit || m.diagnosticEvents != watchNativeDiagnosticEventLimit || m.keyTraces > watchNativeKeyTraceLimit {
		t.Fatal("selected capture raised an existing cap")
	}
}
func TestWatchNativeReconciliationTrueSlotExhaustionRejects(t *testing.T) {
	a := nativeSyntheticReconciliationGroup()[0]
	m := &watchNativeTxMetrics{sdkOwner: true, keyTraces: watchNativeKeyTraceLimit}
	m.fixturePhase.Store(4)
	ctx := context.WithValue(context.Background(), watchNativeCompletionContext{}, a)
	tx := newWatchNativeTxTrace(ctx, watchNativeObservedDB{t: t, metrics: m}, "readwrite")
	value := tx.freezeAdmission(context.DeadlineExceeded)
	if tx.keyTrace != nil || value.Flags&admissionMissing == 0 || m.keyTraces != watchNativeKeyTraceLimit {
		t.Fatal("real slot exhaustion acquired proof capture")
	}
}
func TestWatchNativeReconciliationMissingTransitionRejected(t *testing.T) {
	g := nativeSyntheticReconciliationGroup()
	g[0].reconciliation.baseline.observation.LastKnown = "false"
	g[0].reconciliation.baseline.observation.Value = "false"
	if _, ok := nativeReconciliationGroup(g); ok {
		t.Fatal("missing false-to-true canonical recovery event accepted")
	}
}
func TestWatchNativeReconciliationFinalCallbackFreshness(t *testing.T) {
	for _, missing := range []string{"authorizer", "runner"} {
		t.Run(missing, func(t *testing.T) {
			p, tx, ctx, a := admissionObservedFixture(t)
			admissionObservedBegin(p, tx, ctx)
			a.reconciliation.callbackAuthorizer = true
			a.reconciliation.callbackRunner = true
			tx.endAttempt(nil)
			_, span := p.Tracer("cloud.google.com/go").Start(ctx, "cloud.google.com/go/firestore.Client.Commit")
			span.RecordError(status.Error(codes.Aborted, "fixed"))
			span.End()
			admissionObservedBegin(p, tx, ctx)
			a.reconciliation.callbackAuthorizer = missing != "authorizer"
			a.reconciliation.callbackRunner = missing != "runner"
			tx.endAttempt(nil)
			if (missing == "authorizer" && a.reconciliation.authorizer.Load()) || (missing == "runner" && a.reconciliation.runnerAdmission.Load()) {
				t.Fatal("earlier callback donated accepted freshness")
			}
		})
	}
}
func TestWatchNativeReconciliationGenerationChangesReject(t *testing.T) {
	for _, inside := range []bool{false, true} {
		t.Run(fmt.Sprint(inside), func(t *testing.T) {
			g := nativeSyntheticReconciliationGroup()
			for _, a := range g {
				a.reconciliation.generationStart = 1
				a.reconciliation.generationEnd = 1
			}
			if inside {
				g[0].reconciliation.generationEnd = 2
			} else {
				g[1].reconciliation.generationStart = 2
				g[1].reconciliation.generationEnd = 2
			}
			if _, ok := nativeReconciliationGroup(g); ok {
				t.Fatal("coordinator/config change acquired correlation proof")
			}
		})
	}
}

// Fixed metadata history binds the known configuration factory. Later global
// recreation cannot retroactively invalidate an already acknowledged chain.
type watchNativeConfiguration struct {
	mu         sync.Mutex
	generation uint64
	changes    [watchNativeTraceAttemptLimit]struct {
		generation uint64
		at         time.Time
	}
	used     int
	overflow bool
}

func (c *watchNativeConfiguration) bump(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.generation++
	if c.used == len(c.changes) {
		c.overflow = true
		return
	}
	c.changes[c.used].generation = c.generation
	c.changes[c.used].at = at
	c.used++
}
func (c *watchNativeConfiguration) current() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.overflow {
		return 0
	}
	return c.generation
}
func (c *watchNativeConfiguration) stable(generation uint64, start, end time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if generation == 0 || c.overflow || end.Before(start) {
		return false
	}
	known := false
	for _, change := range c.changes[:c.used] {
		if change.generation == generation && !change.at.After(start) {
			known = true
		}
		if change.at.After(start) && !change.at.After(end) && change.generation != generation {
			return false
		}
	}
	return known
}
func TestWatchNativeReconciliationHistoricalGeneration(t *testing.T) {
	var c watchNativeConfiguration
	at := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	c.bump(at)
	start, ack := at.Add(time.Second), at.Add(2*time.Second)
	c.bump(at.Add(3 * time.Second))
	if !c.stable(1, start, ack) || c.stable(1, start, at.Add(4*time.Second)) {
		t.Fatal("historical versus overlapping configuration generation confused")
	}
}

type nativeExpectedDelivery struct{ ID, User, Channel, Message, Email, Account, Link string }
type nativeExpectedEffects struct {
	value, previous, kind, eventID, lastEventID, message string
	lastNotified                                         time.Time
	deliveries                                           map[string]nativeExpectedDelivery
	inbox, email                                         int
}

// Independently evaluate recordEvent and notify from retained pre-handler state.
func nativeExpectedOutcome(base *watchNativeCompletionSnapshot, c watch.Completion, at time.Time) (nativeExpectedEffects, bool) {
	e := nativeExpectedEffects{deliveries: map[string]nativeExpectedDelivery{}}
	if base == nil || at.IsZero() || c.ExecutionStatus != "completed" || (c.Outcome != "pass" && c.Outcome != "fail") {
		return e, false
	}
	d, o := base.definition, base.observation
	if d.Mode != "continuous" || (d.Visibility != "personal" && d.Visibility != "shared") || (d.Trigger != "becomes_true" && d.Trigger != "becomes_false" && d.Trigger != "changes") || (d.InitialObservation != "baseline" && d.InitialObservation != "notify") || d.NotificationPolicy.CooldownSeconds < 0 || d.NotificationPolicy.CooldownSeconds > 86400 || len(base.subscriptions) > 100 {
		return e, false
	}
	e.value = "false"
	if c.Outcome == "pass" {
		e.value = "true"
	}
	e.previous = o.LastKnown
	if e.previous == "" {
		e.previous = "never"
	}
	if e.previous != "true" && e.previous != "false" && e.previous != "never" {
		return e, false
	}
	target := d.Trigger == "changes" || d.Trigger == "becomes_true" && e.value == "true" || d.Trigger == "becomes_false" && e.value == "false"
	switch {
	case e.previous == "never":
		if d.InitialObservation == "notify" && target {
			e.kind = "trigger"
		}
	case e.previous == e.value:
	case e.previous == "false" && e.value == "true":
		e.kind = "recovery"
	case target:
		e.kind = "trigger"
	}
	e.lastEventID = o.LastEventID
	if e.kind != "" {
		e.eventID = watchNativeHash([]string{d.Namespace, d.Project, d.Environment, c.RunID, e.kind})
		e.lastEventID = e.eventID
	}
	if e.previous == "never" {
		if d.InitialObservation == "notify" && target {
			e.message = "change"
			if e.value == "false" {
				e.message = "failure"
			}
		}
	} else if e.previous != e.value {
		if target {
			e.message = "change"
		}
		if e.value == "false" && target {
			e.message = "failure"
		}
		if e.value == "true" && e.previous == "false" && d.NotificationPolicy.Recovery {
			e.message = "recovery"
		}
	}
	e.lastNotified = o.LastNotifiedAt
	cooldown := !o.LastNotifiedAt.IsZero() && at.Before(o.LastNotifiedAt.Add(time.Duration(d.NotificationPolicy.CooldownSeconds)*time.Second))
	seen := map[string]bool{}
	for _, sub := range base.subscriptions {
		if sub.WatchID != d.ID || seen[sub.UserID] {
			return e, false
		}
		seen[sub.UserID] = true
		if sub.Unsubscribed || d.Visibility == "personal" && sub.UserID != d.Owner {
			continue
		}
		if sub.UserID != "alice" && sub.UserID != "bob" && sub.UserID != "carol" {
			return e, false
		}
		if sub.AccountID == "" {
			return e, false
		}
		channels := map[string]bool{}
		notify := len(sub.NotifyOn) == 0
		for _, on := range sub.NotifyOn {
			if on != "change" && on != "failure" && on != "recovery" {
				return e, false
			}
			notify = notify || on == e.message || on == "change"
		}
		for _, channel := range sub.Channels {
			if (channel != "email" && channel != "in_app") || channels[channel] {
				return e, false
			}
			channels[channel] = true
			if e.message == "" || cooldown || !notify || channel == "email" && sub.Email != sub.UserID+"@watch.example.test" {
				continue
			}
			if e.eventID == "" {
				return e, false
			}
			id := watchNativeHash([]string{d.Namespace, d.Project, d.Environment, e.eventID, sub.UserID, channel, e.message})
			e.deliveries[id] = nativeExpectedDelivery{ID: id, User: sub.UserID, Channel: channel, Message: e.message, Email: sub.Email, Account: sub.AccountID, Link: "/watch?" + url.Values{"project": {d.Project}, "environment": {d.Environment}, "watch": {d.ID}, "check": {d.CheckID}}.Encode()}
			if channel == "in_app" {
				e.inbox++
			} else {
				e.email++
			}
		}
	}
	if len(e.deliveries) > 0 {
		e.lastNotified = at
	}
	return e, true
}
func nativeMatchExpectedOutcome(base, final *watchNativeCompletionSnapshot, c watch.Completion) bool {
	if final == nil {
		return false
	}
	e, ok := nativeExpectedOutcome(base, c, final.run.FinishedAt)
	if !ok {
		return false
	}
	r, d, o := final.run, base.definition, final.observation
	if !reflect.DeepEqual(base.subscriptions, final.subscriptions) || r.EventID != e.eventID || o.Value != e.value || o.LastKnown != e.value || o.Availability != "available" || o.LastRunID != c.RunID || o.SourceFingerprint != c.SourceFingerprint || o.LastEventID != e.lastEventID || !o.LastNotifiedAt.Equal(e.lastNotified) || !o.LastObservedAt.Equal(r.FinishedAt) {
		return false
	}
	expectedEvents := 0
	if e.kind != "" {
		expectedEvents = 1
	}
	if len(final.events) != expectedEvents || len(final.outbox) != len(e.deliveries) || len(final.inbox) != e.inbox {
		return false
	}
	expectedProducers := 0
	if len(e.deliveries) > 0 {
		expectedProducers = 1
	}
	if len(final.producers) != expectedProducers {
		return false
	}
	for _, event := range final.events {
		if event.ID != e.eventID || event.Kind != e.kind || event.Previous != e.previous || event.Scope != d.Scope || event.WatchID != d.ID || event.RunID != c.RunID || event.DefinitionVersion != d.Version || event.Outcome != c.Outcome || event.Title != d.Title || event.Owner != d.Owner || event.Visibility != d.Visibility || event.CheckID != d.CheckID || event.CheckVersion != d.CheckVersion || event.CheckRunRef != c.CheckRunRef || event.SourceFingerprint != c.SourceFingerprint || !reflect.DeepEqual(event.Inputs, d.Inputs) || event.OccurredAt.IsZero() {
			return false
		}
	}
	seen := map[string]bool{}
	inapp := map[string]watch.Notification{}
	for _, delivery := range final.outbox {
		expected, exists := e.deliveries[delivery.ID]
		if !exists || seen[delivery.ID] {
			return false
		}
		seen[delivery.ID] = true
		if delivery.EventID != e.eventID || delivery.Scope != d.Scope || delivery.WatchID != d.ID || delivery.RunID != c.RunID || delivery.UserID != expected.User || delivery.Channel != expected.Channel || delivery.Event != expected.Message || delivery.Title != d.Title || delivery.Link != expected.Link || delivery.Email != expected.Email || delivery.AccountID != expected.Account || delivery.CreatedAt.IsZero() {
			return false
		}
		if delivery.Channel == "in_app" {
			inapp[delivery.ID] = delivery.Notification
		}
	}
	seen = map[string]bool{}
	for _, item := range final.inbox {
		expected, exists := inapp[item.ID]
		if !exists || seen[item.ID] {
			return false
		}
		seen[item.ID] = true
		item.ReadAt = time.Time{}
		expected.ReadAt = time.Time{}
		if !reflect.DeepEqual(item, expected) {
			return false
		}
	}
	return true
}

func TestWatchNativeReconciliationPolicyExpectations(t *testing.T) {
	at := time.Date(2026, 10, 27, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name, previous, outcome, trigger, initial string
		recovery                                  bool
		cooldown                                  bool
		notify                                    []string
		unsubscribed                              bool
		kind, message                             string
		deliveries                                int
	}{
		{name: "unchanged", previous: "true", outcome: "pass", trigger: "becomes_true", initial: "baseline"},
		{name: "recovery_event_without_notice", previous: "false", outcome: "pass", trigger: "becomes_false", initial: "baseline", kind: "recovery"},
		{name: "recovery_notice", previous: "false", outcome: "pass", trigger: "becomes_false", initial: "baseline", recovery: true, kind: "recovery", message: "recovery", deliveries: 2},
		{name: "failure", previous: "true", outcome: "fail", trigger: "becomes_false", initial: "baseline", kind: "trigger", message: "failure", deliveries: 2},
		{name: "initial_baseline", previous: "", outcome: "pass", trigger: "becomes_true", initial: "baseline"},
		{name: "initial_notify", previous: "", outcome: "pass", trigger: "becomes_true", initial: "notify", kind: "trigger", message: "change", deliveries: 2},
		{name: "cooldown_keeps_event", previous: "false", outcome: "pass", trigger: "becomes_true", initial: "baseline", recovery: true, cooldown: true, kind: "recovery", message: "recovery"},
		{name: "subscription_filter", previous: "true", outcome: "fail", trigger: "changes", initial: "baseline", notify: []string{"recovery"}, kind: "trigger", message: "failure"},
		{name: "unsubscribed", previous: "true", outcome: "fail", trigger: "changes", initial: "baseline", unsubscribed: true, kind: "trigger", message: "failure"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := nativeSyntheticReconciliationGroup()
			b := g[0].reconciliation.baseline
			c := g[0].request
			b.observation.LastKnown = tc.previous
			c.Outcome = tc.outcome
			b.definition.Trigger = tc.trigger
			b.definition.InitialObservation = tc.initial
			b.definition.NotificationPolicy.Recovery = tc.recovery
			b.subscriptions = []watch.Subscription{{WatchID: b.definition.ID, UserID: "bob", AccountID: "account", Email: "bob@watch.example.test", Channels: []string{"email", "in_app"}, NotifyOn: tc.notify, Unsubscribed: tc.unsubscribed}}
			if tc.cooldown {
				b.definition.NotificationPolicy.CooldownSeconds = 60
				b.observation.LastNotifiedAt = at.Add(-time.Second)
			}
			e, ok := nativeExpectedOutcome(b, c, at)
			if !ok || e.kind != tc.kind || e.message != tc.message || len(e.deliveries) != tc.deliveries {
				t.Fatal("baseline policy expectation mismatch")
			}
			if tc.kind != "" && e.eventID != watchNativeHash([]string{"space", "project", "uat", c.RunID, tc.kind}) {
				t.Fatal("expected canonical event identity mismatch")
			}
			if tc.deliveries == 0 && !e.lastNotified.Equal(b.observation.LastNotifiedAt) || tc.deliveries > 0 && !e.lastNotified.Equal(at) {
				t.Fatal("notification timestamp expectation mismatch")
			}
		})
	}
}

func TestWatchNativeReconciliationTransitionContents(t *testing.T) {
	makeCase := func() (*watchNativeCompletionSnapshot, *watchNativeCompletionSnapshot, watch.Completion) {
		g := nativeSyntheticReconciliationGroup()
		b, f, c := g[0].reconciliation.baseline, g[1].snapshot, g[0].request
		b.observation.Value = "false"
		b.observation.LastKnown = "false"
		b.observation.LastEventID = "prior-event"
		// Recovery occurrence is mandatory even when its notification policy is disabled.
		b.definition.Trigger = "becomes_false"
		b.definition.NotificationPolicy.Recovery = false
		f.definition = b.definition
		id := watchNativeHash([]string{"space", "project", "uat", c.RunID, "recovery"})
		f.run.EventID = id
		f.observation.LastEventID = id
		f.events = []watch.Event{{Scope: b.definition.Scope, ID: id, WatchID: b.definition.ID, RunID: c.RunID, DefinitionVersion: b.definition.Version, Title: b.definition.Title, Kind: "recovery", Previous: "false", Outcome: "pass", OccurredAt: f.run.FinishedAt, CheckID: b.definition.CheckID, CheckVersion: b.definition.CheckVersion, SourceFingerprint: c.SourceFingerprint, CheckRunRef: c.CheckRunRef, Inputs: b.definition.Inputs, Owner: b.definition.Owner, Visibility: b.definition.Visibility}}
		return b, f, c
	}
	b, f, c := makeCase()
	if !nativeMatchExpectedOutcome(b, f, c) {
		t.Fatal("literal recovery occurrence rejected")
	}
	for _, name := range []string{"missing_event", "wrong_previous", "wrong_last_event", "wrong_known", "wrong_availability", "extra_delivery"} {
		t.Run(name, func(t *testing.T) {
			b, f, c := makeCase()
			switch name {
			case "missing_event":
				f.events = nil
				f.run.EventID = ""
				f.observation.LastEventID = "prior-event"
			case "wrong_previous":
				f.events[0].Previous = "true"
			case "wrong_last_event":
				f.observation.LastEventID = "prior-event"
			case "wrong_known":
				f.observation.LastKnown = "false"
			case "wrong_availability":
				f.observation.Availability = "error"
			case "extra_delivery":
				f.outbox = []watch.Delivery{{}}
			}
			if nativeMatchExpectedOutcome(b, f, c) {
				t.Fatal("contradictory canonical effects accepted")
			}
		})
	}
}

func TestWatchNativeReconciliationFreshReturnSeal(t *testing.T) {
	p, tx, ctx, a := admissionObservedFixture(t)
	admissionObservedBegin(p, tx, ctx)
	a.reconciliation.callbackAuthorizer = true
	a.reconciliation.callbackRunner = true
	tx.endAttempt(nil)
	tx.freezeAdmission(context.DeadlineExceeded)
	if a.reconciliation.freshTx.Load() != 0 || a.reconciliation.freshCallback.Load() != 0 || a.reconciliation.authorizer.Load() || a.reconciliation.runnerAdmission.Load() {
		t.Fatal("failed SDK return sealed accepted freshness")
	}
	g := nativeSyntheticReconciliationGroup()
	g[1].reconciliation.freshCallback.Store(2)
	if _, ok := nativeReconciliationGroup(g); ok {
		t.Fatal("different callback ordinal acquired accepted freshness")
	}
	g = nativeSyntheticReconciliationGroup()
	g[1].reconciliation.freshTx.Store(3)
	if _, ok := nativeReconciliationGroup(g); ok {
		t.Fatal("different transaction acquired accepted freshness")
	}
}
