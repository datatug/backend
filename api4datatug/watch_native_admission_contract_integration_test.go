//go:build integration

package api4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/record"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Passive, test-only observations. No member is a recovery proof. In particular,
// logical SDK Aborted is not a census of hidden GAPIC/wire attempts.
type watchNativeAdmissionFlags uint32

const (
	admissionUnknown watchNativeAdmissionFlags = 1 << iota
	admissionOwnership
	admissionDropped
	admissionOverflow
	admissionLate
	admissionIncomplete
	admissionOrder
	admissionCrossRequest
	admissionReadonlyUnknown
	admissionMissing
	admissionAmbiguousCommit
)
const (
	admissionAwaitBegin uint8 = iota
	admissionBeginActive
	admissionAwaitCallback
	admissionCallbackActive
	admissionAwaitCommit
	admissionCommitActive
	admissionCallbackFailed
)
const (
	admissionOperationUnknown uint8 = iota
	admissionOperationGet
	admissionOperationExists
)
const (
	admissionRoleUnknown uint8 = iota
	admissionRoleEnrollment
)

type watchNativeFailedOperation struct {
	Callback        uint32
	Operation, Role uint8
	KeyHash         [32]byte
	Code            codes.Code
	Present         bool
}
type watchNativeAdmissionTxObservation struct {
	RequestHash                                                [32]byte
	TxID                                                       int64
	Flags                                                      watchNativeAdmissionFlags
	Readonly, ReadonlyAudited, Frozen, OwnedAtStart            bool
	Begins, Callbacks, EndedCallbacks, Commits, AbortedCommits uint32
	CallbackCodes                                              [watchNativeTraceAttemptLimit]codes.Code
	Terminal                                                   watchNativeFailedOperation
	ReturnCode                                                 codes.Code
	Stage                                                      uint8
}
type watchNativeAdmissionRequestSnapshot struct {
	RequestHash             [32]byte
	Transactions            [watchNativeTraceAttemptLimit]watchNativeAdmissionTxObservation
	Started, Finished       uint32
	Flags                   watchNativeAdmissionFlags
	Closed, CoverageAudited bool
}
type watchNativeAdmissionRequestObservation struct {
	mu       sync.Mutex
	snapshot watchNativeAdmissionRequestSnapshot
	metrics  *watchNativeTxMetrics
}

func watchNativeAdmissionHash(value string) (out [32]byte) {
	if watchNativeTraceHash(value) == "none" {
		return
	}
	b, err := hex.DecodeString(value)
	if err == nil {
		copy(out[:], b)
	}
	return
}
func (r *watchNativeAdmissionRequestObservation) start(hash [32]byte, metrics ...*watchNativeTxMetrics) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snapshot.Closed {
		r.snapshot.Flags |= admissionLate
	}
	if len(metrics) == 1 {
		if r.metrics == nil {
			r.metrics = metrics[0]
		} else if r.metrics != metrics[0] {
			r.snapshot.Flags |= admissionCrossRequest
		}
	}
	if r.snapshot.Started == 0 {
		r.snapshot.RequestHash = hash
	}
	if hash == ([32]byte{}) || hash != r.snapshot.RequestHash {
		r.snapshot.Flags |= admissionCrossRequest
	}
	r.snapshot.Started++
	if r.snapshot.Started > uint32(len(r.snapshot.Transactions)) {
		r.snapshot.Flags |= admissionOverflow
	}
}
func (r *watchNativeAdmissionRequestObservation) finish(value watchNativeAdmissionTxObservation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snapshot.Closed {
		r.snapshot.Flags |= admissionLate
	}
	if value.RequestHash != r.snapshot.RequestHash {
		r.snapshot.Flags |= admissionCrossRequest
	}
	if r.snapshot.Finished < uint32(len(r.snapshot.Transactions)) {
		r.snapshot.Transactions[r.snapshot.Finished] = value
	} else {
		r.snapshot.Flags |= admissionOverflow
	}
	r.snapshot.Finished++
}
func (r *watchNativeAdmissionRequestObservation) taint(flag watchNativeAdmissionFlags) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snapshot.Flags |= flag
}
func (r *watchNativeAdmissionRequestObservation) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snapshot.Closed {
		r.snapshot.Flags |= admissionOrder
	}
	r.snapshot.Closed = true
	if r.snapshot.Started == 0 || r.snapshot.Started != r.snapshot.Finished {
		r.snapshot.Flags |= admissionMissing
	}
	// Direct auth/provider reads have not been bound to this observation contract.
	// Only future reviewed activation could establish complete request coverage.
	r.snapshot.CoverageAudited = false
}
func (r *watchNativeAdmissionRequestObservation) view() watchNativeAdmissionRequestSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot
}
func watchNativeAdmissionCode(err error) codes.Code {
	if err == nil {
		return codes.OK
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return codes.DeadlineExceeded
	}
	if errors.Is(err, context.Canceled) {
		return codes.Canceled
	}
	var typed interface{ GRPCStatus() *status.Status }
	if errors.As(err, &typed) {
		if s := typed.GRPCStatus(); s != nil && s.Code() <= codes.Unauthenticated {
			return s.Code()
		}
	}
	return codes.Unknown
}

// Narrow audited key/method conjunction: enrollment keys under the actual
// detective-project root, read by current runner admission/authorization. Other
// keys/methods remain unknown; no collection-name or frame label alone suffices.
func watchNativeAdmissionRole(key *record.Key, methods []string) uint8 {
	if key == nil || key.Validate() != nil || key.Collection() != "watchRunnerEnrollments" || key.Parent() == nil || key.Parent().Collection() != "detectiveProjects" {
		return admissionRoleUnknown
	}
	for _, name := range methods {
		if name == "github.com/datatug/backend/facade4datatug.(*CloudWatchService).admittedRunner" || name == "github.com/datatug/backend/facade4datatug.(*CloudWatchService).runnerInTx" {
			return admissionRoleEnrollment
		}
	}
	return admissionRoleUnknown
}
func (trace *watchNativeTxTrace) admissionFailure(operation string, key *record.Key, err error) {
	if err == nil {
		return
	}
	var names [watchNativeTraceFrameLimit]string
	var pcs [watchNativeTraceFrameLimit]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	count := 0
	for count < len(names) {
		frame, more := frames.Next()
		names[count] = frame.Function
		count++
		if !more {
			break
		}
	}
	slot := watchNativeFailedOperation{Callback: uint32(trace.attempt), Code: watchNativeAdmissionCode(err), Present: true}
	switch operation {
	case "get":
		slot.Operation = admissionOperationGet
	case "exists":
		slot.Operation = admissionOperationExists
	}
	if key != nil && key.Validate() == nil {
		slot.KeyHash = sha256.Sum256([]byte(key.String()))
		slot.Role = watchNativeAdmissionRole(key, names[:count])
	}
	m := trace.db.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	if trace.admission.Frozen {
		trace.admissionTaintLocked(admissionLate)
		return
	}
	trace.admission.Terminal = slot
}
func (trace *watchNativeTxTrace) admissionTaintLocked(flag watchNativeAdmissionFlags) {
	if trace.admission.Frozen {
		if request := trace.requestObservation(); request != nil {
			request.taint(flag)
		}
		return
	}
	trace.admission.Flags |= flag
}
func (trace *watchNativeTxTrace) admissionSDKStartLocked(ctx context.Context, operation uint8) {
	s := &trace.admission
	if s.Frozen {
		trace.admissionTaintLocked(admissionLate)
		return
	}
	if trace.admissionRequest != nil {
		a, _ := ctx.Value(watchNativeCompletionContext{}).(*watchNativeCompletionAttempt)
		if a != trace.admissionRequest {
			s.Flags |= admissionCrossRequest
		}
	}
	if trace.registrationAttempt != nil {
		a, _ := ctx.Value(watchNativeRegistrationContext{}).(*watchNativeRegistrationAttempt)
		if a != trace.registrationAttempt {
			s.Flags |= admissionCrossRequest
		}
	}
	switch operation {
	case 1:
		if s.Stage != admissionAwaitBegin {
			s.Flags |= admissionOrder
		}
		s.Begins++
		s.Stage = admissionBeginActive
	case 2:
		if s.Stage != admissionAwaitCommit {
			s.Flags |= admissionOrder
		}
		s.Commits++
		s.Stage = admissionCommitActive
	default:
		s.Flags |= admissionUnknown
	}
}
func (trace *watchNativeTxTrace) admissionSDKEndLocked(operation uint8, code codes.Code, failed bool) {
	s := &trace.admission
	if s.Frozen {
		trace.admissionTaintLocked(admissionLate)
		return
	}
	if operation == 1 {
		if s.Stage != admissionBeginActive {
			s.Flags |= admissionOrder
		}
		if failed || code != codes.OK {
			s.Flags |= admissionUnknown
		}
		s.Stage = admissionAwaitCallback
	} else if operation == 2 {
		if s.Stage != admissionCommitActive {
			s.Flags |= admissionOrder
		}
		if failed && code == codes.Aborted {
			s.AbortedCommits++
		} else {
			s.Flags |= admissionAmbiguousCommit
		}
		s.Stage = admissionAwaitBegin
	} else {
		s.Flags |= admissionUnknown
	}
}
func (trace *watchNativeTxTrace) admissionCallbackStartLocked() {
	s := &trace.admission
	if s.Frozen {
		trace.admissionTaintLocked(admissionLate)
		return
	}
	if s.Stage != admissionAwaitCallback {
		s.Flags |= admissionOrder
	}
	s.Callbacks++
	s.Stage = admissionCallbackActive
	if s.Callbacks > uint32(len(s.CallbackCodes)) {
		s.Flags |= admissionOverflow
	}
}
func (trace *watchNativeTxTrace) admissionCallbackEndLocked(err error) {
	s := &trace.admission
	if s.Frozen {
		trace.admissionTaintLocked(admissionLate)
		return
	}
	if s.Stage != admissionCallbackActive {
		s.Flags |= admissionOrder
	}
	s.EndedCallbacks++
	code := watchNativeAdmissionCode(err)
	if code == codes.Unknown {
		s.Flags |= admissionUnknown
	}
	if s.Callbacks > 0 && s.Callbacks <= uint32(len(s.CallbackCodes)) {
		s.CallbackCodes[s.Callbacks-1] = code
	} else {
		s.Flags |= admissionOverflow
	}
	if code == codes.OK {
		s.Stage = admissionAwaitCommit
	} else {
		s.Stage = admissionCallbackFailed
	}
}
func (trace *watchNativeTxTrace) freezeAdmission(err error) watchNativeAdmissionTxObservation {
	m := trace.db.metrics
	m.diagnosticMu.Lock()
	defer m.diagnosticMu.Unlock()
	s := &trace.admission
	if s.Frozen {
		trace.admissionTaintLocked(admissionLate)
		return *s
	}
	if !m.sdkOwner || !s.OwnedAtStart || m.sdkOwnerEpoch != trace.admissionEpoch {
		s.Flags |= admissionOwnership
	}
	if trace.keyTrace == nil {
		s.Flags |= admissionMissing
	} else {
		for _, r := range trace.keyTrace.sdk.records[:trace.keyTrace.sdk.used] {
			if r.EndNS == 0 {
				s.Flags |= admissionIncomplete
			}
		}
	}
	s.ReturnCode = watchNativeAdmissionCode(err)
	s.Frozen = true
	value := *s
	if a := trace.admissionRequest; a != nil && !value.Readonly {
		a.reconciliation.freshTx.Store(0)
		a.reconciliation.freshCallback.Store(0)
		if err == nil && value.Callbacks > 0 && value.Callbacks <= watchNativeTraceAttemptLimit && value.Callbacks == value.EndedCallbacks && value.CallbackCodes[value.Callbacks-1] == codes.OK {
			a.reconciliation.freshTx.Store(value.TxID)
			a.reconciliation.freshCallback.Store(value.Callbacks)
		} else {
			a.reconciliation.authorizer.Store(false)
			a.reconciliation.runnerAdmission.Store(false)
		}
	}
	if a := trace.admissionRequest; a != nil && value.Readonly && value.ReturnCode == codes.OK && trace.reconciliationInitial {
		a.reconciliation.initial.Store(true)
		a.reconciliation.initialTx.Store(value.TxID)
	}
	if a := trace.admissionRequest; a != nil && value.Terminal.Present && !value.Readonly {
		a.reconciliation.terminal = value
		a.reconciliation.terminalTx = value.TxID
	}
	trace.freezeRegistration(value)
	if request := trace.requestObservation(); request != nil {
		request.finish(value)
	}
	return value
}

// This only validates a synthetic/future evidence contract. It is deliberately
// disconnected from verifyCompletionRecoveries, artifacts and all native PASS.
// Atomicity and logical-Aborted-no-effects remain independent unresolved gates.
type watchNativeAdmissionIdentity struct {
	Body, Runner, Owner, Scope, Run, Source [32]byte
	Fence                                   int64
}
type watchNativeAdmissionStateSnapshot struct {
	Identity                                                               watchNativeAdmissionIdentity
	Observation                                                            [32]byte
	Running, ExistingObservation, NoCompletionEffects, Complete, Ambiguous bool
}
type watchNativeAdmissionCandidate struct {
	Failed                                                                                       watchNativeAdmissionRequestSnapshot
	Identity, AcceptedIdentity                                                                   watchNativeAdmissionIdentity
	Before, AfterFailure                                                                         watchNativeAdmissionStateSnapshot
	AcceptedHTTPAttempts                                                                         uint8
	RecoveryMS                                                                                   int64
	FreshHTTPAdmission, FreshTransactionAdmission, FreshSourceAdmission, FreshRunnerAdmission    bool
	ActualOSAck, CanonicalRun, ObservationMatches, ExactEffects, SMTPExactlyOnce                 bool
	NegativeDistinct, NegativeFreshAdmission, NegativeRevoked, NegativeDenied, NegativeNoEffects bool
	OldControls                                                                                  [2]bool
	CallbackAtomicityEstablished, AbortedNoEffectsEstablished                                    bool
	Unknown, Contradictory                                                                       bool
	FinishRunRecoveryCredit                                                                      uint8
	FailedHTTPStatus, AcceptedHTTPStatus                                                         uint16
	NegativeIdentity, NegativeRetryIdentity                                                      watchNativeAdmissionIdentity
	NegativeCorrelation                                                                          [32]byte
	NegativeBefore, NegativeAfter                                                                watchNativeAdmissionStateSnapshot
	NegativeFirstStatus, NegativeRetryStatus                                                     uint16
	NegativeAttempts                                                                             uint8
	NegativeRecoveryMS                                                                           int64
}

func validateWatchNativeAdmissionCandidate(c watchNativeAdmissionCandidate) bool {
	if !c.CallbackAtomicityEstablished || !c.AbortedNoEffectsEstablished || c.Unknown || c.Contradictory || c.FinishRunRecoveryCredit != 0 || !c.OldControls[0] || !c.OldControls[1] {
		return false
	}
	id := c.Identity
	if id.Body == ([32]byte{}) || id.Runner == ([32]byte{}) || id.Owner == ([32]byte{}) || id.Scope == ([32]byte{}) || id.Run == ([32]byte{}) || id.Source == ([32]byte{}) || id.Fence <= 0 || c.AcceptedIdentity != id {
		return false
	}
	for _, snap := range []watchNativeAdmissionStateSnapshot{c.Before, c.AfterFailure} {
		if !snap.Complete || snap.Ambiguous || !snap.Running || !snap.ExistingObservation || !snap.NoCompletionEffects || snap.Identity != id || snap.Observation == ([32]byte{}) {
			return false
		}
	}
	if c.Before.Observation != c.AfterFailure.Observation || c.AcceptedHTTPAttempts < 2 || c.AcceptedHTTPAttempts > 3 || c.RecoveryMS < 0 || c.RecoveryMS > 51000 {
		return false
	}
	if !c.FreshHTTPAdmission || !c.FreshTransactionAdmission || !c.FreshSourceAdmission || !c.FreshRunnerAdmission || !c.ActualOSAck || !c.CanonicalRun || !c.ObservationMatches || !c.ExactEffects || !c.SMTPExactlyOnce || !c.NegativeDistinct || !c.NegativeFreshAdmission || !c.NegativeRevoked || !c.NegativeDenied || !c.NegativeNoEffects {
		return false
	}
	if c.FailedHTTPStatus != 503 || c.AcceptedHTTPStatus != 200 || c.NegativeFirstStatus != 503 || c.NegativeRetryStatus != 403 || c.NegativeAttempts < 2 || c.NegativeAttempts > 3 || c.NegativeRecoveryMS < 0 || c.NegativeRecoveryMS > 51000 {
		return false
	}
	if c.NegativeCorrelation == ([32]byte{}) || c.NegativeCorrelation == c.Failed.RequestHash || c.NegativeIdentity == id || c.NegativeIdentity != c.NegativeRetryIdentity || c.NegativeIdentity.Body == ([32]byte{}) || c.NegativeIdentity.Runner == ([32]byte{}) || c.NegativeIdentity.Owner == ([32]byte{}) || c.NegativeIdentity.Scope == ([32]byte{}) || c.NegativeIdentity.Run == ([32]byte{}) || c.NegativeIdentity.Source == ([32]byte{}) || c.NegativeIdentity.Fence <= 0 {
		return false
	}
	for _, snap := range []watchNativeAdmissionStateSnapshot{c.NegativeBefore, c.NegativeAfter} {
		if !snap.Complete || snap.Ambiguous || !snap.Running || !snap.ExistingObservation || !snap.NoCompletionEffects || snap.Identity != c.NegativeIdentity || snap.Observation == ([32]byte{}) {
			return false
		}
	}
	if c.NegativeBefore.Observation != c.NegativeAfter.Observation {
		return false
	}
	r := c.Failed
	if !r.Closed || !r.CoverageAudited || r.Flags != 0 || r.RequestHash == ([32]byte{}) || r.Started == 0 || r.Started != r.Finished || r.Finished > uint32(len(r.Transactions)) {
		return false
	}
	failures := 0
	seen := map[int64]bool{}
	for _, tx := range r.Transactions[:r.Finished] {
		if !tx.Frozen || !tx.OwnedAtStart || tx.Flags != 0 || tx.TxID <= 0 || seen[tx.TxID] || tx.RequestHash != r.RequestHash {
			return false
		}
		seen[tx.TxID] = true
		// Readonly capture has no complete candidate contract yet. An audit flag
		// cannot replace the missing observation/order/outcome evidence.
		if tx.Readonly {
			return false
		}
		if tx.ReadonlyAudited || tx.Stage != admissionCallbackFailed || tx.Callbacks == 0 || tx.Callbacks > uint32(len(tx.CallbackCodes)) || tx.Callbacks != tx.EndedCallbacks || tx.Begins != tx.Callbacks || tx.Commits != tx.Callbacks-1 || tx.AbortedCommits != tx.Commits {
			return false
		}
		for _, code := range tx.CallbackCodes[:tx.Callbacks-1] {
			if code != codes.OK {
				return false
			}
		}
		last := tx.CallbackCodes[tx.Callbacks-1]
		if (last != codes.DeadlineExceeded && last != codes.Unavailable) || tx.ReturnCode != last || !tx.Terminal.Present || tx.Terminal.Callback != tx.Callbacks || tx.Terminal.Code != last || tx.Terminal.KeyHash == ([32]byte{}) || tx.Terminal.Role != admissionRoleEnrollment || (tx.Terminal.Operation != admissionOperationGet && tx.Terminal.Operation != admissionOperationExists) {
			return false
		}
		failures++
	}
	return failures == 1
}
func (trace *watchNativeTxTrace) admissionDiagnostic() string {
	s := trace.admission
	return fmt.Sprintf(" admission_flags=%d admission_frozen=%t admission_owned=%t admission_begin=%d admission_callback=%d admission_ended=%d admission_commits=%d admission_aborted=%d admission_return=%d admission_callback_codes=%v terminal_present=%t terminal_callback=%d terminal_operation=%d terminal_role=%d terminal_key_hash=%x terminal_code=%d", s.Flags, s.Frozen, s.OwnedAtStart, s.Begins, s.Callbacks, s.EndedCallbacks, s.Commits, s.AbortedCommits, s.ReturnCode, s.CallbackCodes[:min(s.Callbacks, uint32(len(s.CallbackCodes)))], s.Terminal.Present, s.Terminal.Callback, s.Terminal.Operation, s.Terminal.Role, s.Terminal.KeyHash, s.Terminal.Code)
}

func admissionSyntheticCandidate() watchNativeAdmissionCandidate {
	h := sha256.Sum256([]byte("synthetic-only"))
	identity := watchNativeAdmissionIdentity{Body: h, Runner: h, Owner: h, Scope: h, Run: h, Source: h, Fence: 1}
	tx := watchNativeAdmissionTxObservation{RequestHash: h, TxID: 1, Frozen: true, OwnedAtStart: true, Begins: 1, Callbacks: 1, EndedCallbacks: 1, ReturnCode: codes.DeadlineExceeded, Stage: admissionCallbackFailed, Terminal: watchNativeFailedOperation{Callback: 1, Operation: admissionOperationGet, Role: admissionRoleEnrollment, KeyHash: h, Code: codes.DeadlineExceeded, Present: true}}
	tx.CallbackCodes[0] = codes.DeadlineExceeded
	req := watchNativeAdmissionRequestSnapshot{RequestHash: h, Started: 1, Finished: 1, Closed: true, CoverageAudited: true}
	req.Transactions[0] = tx
	snap := watchNativeAdmissionStateSnapshot{Identity: identity, Observation: h, Running: true, ExistingObservation: true, NoCompletionEffects: true, Complete: true}
	candidate := watchNativeAdmissionCandidate{Failed: req, Identity: identity, AcceptedIdentity: identity, Before: snap, AfterFailure: snap, AcceptedHTTPAttempts: 2, RecoveryMS: 1000, FreshHTTPAdmission: true, FreshTransactionAdmission: true, FreshSourceAdmission: true, FreshRunnerAdmission: true, ActualOSAck: true, CanonicalRun: true, ObservationMatches: true, ExactEffects: true, SMTPExactlyOnce: true, NegativeDistinct: true, NegativeFreshAdmission: true, NegativeRevoked: true, NegativeDenied: true, NegativeNoEffects: true, OldControls: [2]bool{true, true}, CallbackAtomicityEstablished: true, AbortedNoEffectsEstablished: true}
	negative := identity
	negative.Run = sha256.Sum256([]byte("synthetic-negative-run"))
	negative.Body = sha256.Sum256([]byte("synthetic-negative-body"))
	candidate.FailedHTTPStatus = 503
	candidate.AcceptedHTTPStatus = 200
	candidate.NegativeFirstStatus = 503
	candidate.NegativeRetryStatus = 403
	candidate.NegativeAttempts = 2
	candidate.NegativeRecoveryMS = 1000
	candidate.NegativeCorrelation = sha256.Sum256([]byte("synthetic-negative-correlation"))
	candidate.NegativeIdentity = negative
	candidate.NegativeRetryIdentity = negative
	candidate.NegativeBefore = snap
	candidate.NegativeBefore.Identity = negative
	candidate.NegativeAfter = candidate.NegativeBefore
	return candidate
}
func TestWatchNativeAdmissionTerminalFailureSurvivesSaturation(t *testing.T) {
	trace, _, _ := nativeTraceFixture(t)
	for i := 0; i < watchNativeKeyLimit+watchNativeTraceStageLimit+3; i++ {
		trace.footprint(record.NewKeyWithID("private-table", i), 1)
		_ = trace.step("get", "private-table", func() error { return nil })
	}
	key := record.NewKeyWithID("secret-terminal-key", 42)
	want := status.Error(codes.DeadlineExceeded, "never retained")
	if got := trace.step("get", key.Collection(), func() error { return want }, key); got != want {
		t.Fatal("error identity changed")
	}
	if !trace.admission.Terminal.Present || trace.admission.Terminal.KeyHash != sha256.Sum256([]byte(key.String())) || trace.admission.Terminal.Code != codes.DeadlineExceeded {
		t.Fatal("terminal failed operation lost under rolling saturation")
	}
}
func TestWatchNativeAdmissionDisconnectedContractRejectsMissingEvidence(t *testing.T) {
	valid := admissionSyntheticCandidate()
	if !validateWatchNativeAdmissionCandidate(valid) {
		t.Fatal("complete synthetic contract rejected; synthetic evidence is not native proof")
	}
	mutations := map[string]func(*watchNativeAdmissionCandidate){
		"atomicity_unknown":     func(c *watchNativeAdmissionCandidate) { c.CallbackAtomicityEstablished = false },
		"hidden_commit_unknown": func(c *watchNativeAdmissionCandidate) { c.AbortedNoEffectsEstablished = false },
		"coverage_unknown":      func(c *watchNativeAdmissionCandidate) { c.Failed.CoverageAudited = false },
		"cross_request":         func(c *watchNativeAdmissionCandidate) { c.Failed.Transactions[0].RequestHash = [32]byte{} },
		"changed_fence":         func(c *watchNativeAdmissionCandidate) { c.AcceptedIdentity.Fence++ },
		"missing_prestate":      func(c *watchNativeAdmissionCandidate) { c.Before.Complete = false },
		"observation_changed":   func(c *watchNativeAdmissionCandidate) { c.AfterFailure.Observation = [32]byte{} },
		"unknown_prestate":      func(c *watchNativeAdmissionCandidate) { c.Before.Running = false },
		"effects":               func(c *watchNativeAdmissionCandidate) { c.AfterFailure.NoCompletionEffects = false },
		"stale_source":          func(c *watchNativeAdmissionCandidate) { c.FreshSourceAdmission = false },
		"missing_ack":           func(c *watchNativeAdmissionCandidate) { c.ActualOSAck = false },
		"missing_negative":      func(c *watchNativeAdmissionCandidate) { c.NegativeDistinct = false },
		"missing_control":       func(c *watchNativeAdmissionCandidate) { c.OldControls[0] = false },
		"finish_credit":         func(c *watchNativeAdmissionCandidate) { c.FinishRunRecoveryCredit = 1 },
		"contradiction":         func(c *watchNativeAdmissionCandidate) { c.Contradictory = true },
		"missing_callback":      func(c *watchNativeAdmissionCandidate) { c.Failed.Transactions[0].EndedCallbacks = 0 },
		"missing_begin":         func(c *watchNativeAdmissionCandidate) { c.Failed.Transactions[0].Begins = 0 },
		"unknown_role":          func(c *watchNativeAdmissionCandidate) { c.Failed.Transactions[0].Terminal.Role = admissionRoleUnknown },
		"mismatched_code":       func(c *watchNativeAdmissionCandidate) { c.Failed.Transactions[0].Terminal.Code = codes.Unknown },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			c := valid
			mutate(&c)
			if validateWatchNativeAdmissionCandidate(c) {
				t.Fatal("incomplete/contradictory contract accepted")
			}
		})
	}
	for _, flag := range []watchNativeAdmissionFlags{admissionUnknown, admissionOwnership, admissionDropped, admissionOverflow, admissionLate, admissionIncomplete, admissionOrder, admissionCrossRequest, admissionReadonlyUnknown, admissionMissing, admissionAmbiguousCommit} {
		c := valid
		c.Failed.Transactions[0].Flags |= flag
		if validateWatchNativeAdmissionCandidate(c) {
			t.Fatal("tainted evidence accepted")
		}
	}
}

func admissionObservedFixture(t *testing.T) (*watchNativeSDKProvider, *watchNativeTxTrace, context.Context, *watchNativeCompletionAttempt) {
	t.Helper()
	a := &watchNativeCompletionAttempt{correlation: fmt.Sprintf("%x", sha256.Sum256([]byte("synthetic-observation")))}
	m := &watchNativeTxMetrics{sdkOwner: true}
	m.fixturePhase.Store(1)
	ctx := context.WithValue(context.Background(), watchNativeCompletionContext{}, a)
	trace := newWatchNativeTxTrace(ctx, watchNativeObservedDB{t: t, metrics: m}, "readwrite")
	return &watchNativeSDKProvider{metrics: m, clock: time.Now}, trace, trace.sdkContext(ctx), a
}
func admissionObservedBegin(p *watchNativeSDKProvider, trace *watchNativeTxTrace, ctx context.Context) {
	_, span := p.Tracer("cloud.google.com/go").Start(ctx, "cloud.google.com/go/firestore.Client.BeginTransaction")
	span.End()
	trace.beginAttempt()
}
func TestWatchNativeAdmissionOrderedObservationAndActualReturn(t *testing.T) {
	for prior := 0; prior < 4; prior++ {
		t.Run(fmt.Sprint(prior), func(t *testing.T) {
			p, trace, ctx, a := admissionObservedFixture(t)
			for range prior {
				admissionObservedBegin(p, trace, ctx)
				trace.endAttempt(nil)
				_, commit := p.Tracer("cloud.google.com/go").Start(ctx, "cloud.google.com/go/firestore.Client.Commit")
				commit.RecordError(status.Error(codes.Aborted, "not retained"))
				commit.End()
			}
			admissionObservedBegin(p, trace, ctx)
			key := record.NewKeyWithID("private-failing-key", 1)
			err := status.Error(codes.DeadlineExceeded, "not retained")
			_ = trace.step("get", key.Collection(), func() error { return err }, key)
			trace.endAttempt(err)
			if trace.admission.Frozen {
				t.Fatal("observation frozen before actual return")
			}
			got := trace.freezeAdmission(err)
			a.admission.close()
			request := a.admission.view()
			if got.Flags != 0 || !got.Frozen || got.Begins != uint32(prior+1) || got.Callbacks != uint32(prior+1) || got.Commits != uint32(prior) || got.AbortedCommits != uint32(prior) || got.Stage != admissionCallbackFailed || got.Terminal.Callback != uint32(prior+1) || got.ReturnCode != codes.DeadlineExceeded {
				t.Fatal("callback/SDK order or failed operation association lost")
			}
			if request.Finished != 1 || !request.Closed || request.CoverageAudited || request.Transactions[0] != got {
				t.Fatal("request coverage invented or actual-return snapshot lost")
			}
			trace.freezeAdmission(nil)
			if trace.admission != got || a.admission.view().Flags&admissionLate == 0 {
				t.Fatal("immutable return snapshot changed or late freeze unreported")
			}
		})
	}
}
func TestWatchNativeAdmissionTaintNeverBorrowsFavorableEvidence(t *testing.T) {
	cases := map[string]struct {
		mutate func(*watchNativeSDKProvider, *watchNativeTxTrace, context.Context, *watchNativeCompletionAttempt)
		flag   watchNativeAdmissionFlags
	}{
		"missing_ownership": {func(p *watchNativeSDKProvider, tx *watchNativeTxTrace, ctx context.Context, a *watchNativeCompletionAttempt) {
			p.metrics.diagnosticMu.Lock()
			p.metrics.sdkOwner = false
			p.metrics.diagnosticMu.Unlock()
			admissionObservedBegin(p, tx, ctx)
		}, admissionOwnership},
		"missing_capture": {func(p *watchNativeSDKProvider, tx *watchNativeTxTrace, ctx context.Context, a *watchNativeCompletionAttempt) {
			tx.keyTrace = nil
		}, admissionMissing},
		"callback_order": {func(p *watchNativeSDKProvider, tx *watchNativeTxTrace, ctx context.Context, a *watchNativeCompletionAttempt) {
			tx.beginAttempt()
		}, admissionOrder},
		"cross_request": {func(p *watchNativeSDKProvider, tx *watchNativeTxTrace, ctx context.Context, a *watchNativeCompletionAttempt) {
			other := context.WithValue(ctx, watchNativeCompletionContext{}, &watchNativeCompletionAttempt{})
			_, span := p.Tracer("cloud.google.com/go").Start(other, "cloud.google.com/go/firestore.Client.BeginTransaction")
			span.End()
		}, admissionCrossRequest},
		"sdk_overflow": {func(p *watchNativeSDKProvider, tx *watchNativeTxTrace, ctx context.Context, a *watchNativeCompletionAttempt) {
			for range watchNativeSDKLimit + 1 {
				_, span := p.Tracer("cloud.google.com/go").Start(ctx, "cloud.google.com/go/firestore.Client.BeginTransaction")
				span.End()
			}
		}, admissionOverflow},
		"incomplete_span": {func(p *watchNativeSDKProvider, tx *watchNativeTxTrace, ctx context.Context, a *watchNativeCompletionAttempt) {
			_, _ = p.Tracer("cloud.google.com/go").Start(ctx, "cloud.google.com/go/firestore.Client.BeginTransaction")
		}, admissionIncomplete},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p, tx, ctx, a := admissionObservedFixture(t)
			tc.mutate(p, tx, ctx, a)
			got := tx.freezeAdmission(context.DeadlineExceeded)
			if got.Flags&tc.flag == 0 {
				t.Fatal("explicit unavailable/tainted observation missing")
			}
		})
	}
	p, tx, ctx, a := admissionObservedFixture(t)
	_, span := p.Tracer("cloud.google.com/go").Start(ctx, "cloud.google.com/go/firestore.Client.BeginTransaction")
	got := tx.freezeAdmission(context.DeadlineExceeded)
	a.admission.close()
	span.End()
	if tx.admission != got || a.admission.view().Flags&admissionLate == 0 {
		t.Fatal("late span rewrote frozen transaction or escaped request taint")
	}
	r := &watchNativeAdmissionRequestObservation{}
	hash := sha256.Sum256([]byte("bounded"))
	for range watchNativeTraceAttemptLimit + 1 {
		r.start(hash)
		r.finish(watchNativeAdmissionTxObservation{RequestHash: hash})
	}
	r.close()
	if r.view().Flags&admissionOverflow == 0 {
		t.Fatal("request transaction inventory overflow hidden")
	}
	r = &watchNativeAdmissionRequestObservation{}
	r.start(hash)
	r.close()
	if r.view().Flags&admissionMissing == 0 {
		t.Fatal("unfinished transaction treated as observed zero")
	}
}
func TestWatchNativeAdmissionTrustedRoleNeedsActualKeyAndMethod(t *testing.T) {
	root := record.NewKeyWithID("detectiveProjects", "opaque-project")
	key := record.NewKeyWithParentAndID(root, "watchRunnerEnrollments", "opaque-enrollment")
	names := []string{"github.com/datatug/backend/facade4datatug.(*CloudWatchService).admittedRunner"}
	if watchNativeAdmissionRole(key, names) != admissionRoleEnrollment {
		t.Fatal("audited key/method conjunction unavailable")
	}
	for _, other := range []*record.Key{nil, record.NewKeyWithID("watchRunnerEnrollments", "wrong-root"), record.NewKeyWithParentAndID(root, "private-other", 1)} {
		if watchNativeAdmissionRole(other, names) != admissionRoleUnknown {
			t.Fatal("method label invented key role")
		}
	}
	if watchNativeAdmissionRole(key, []string{"foreign"}) != admissionRoleUnknown {
		t.Fatal("key name invented method authority")
	}
}
func TestWatchNativeAdmissionContractAllPriorCommitAndIdentityCases(t *testing.T) {
	for count := uint32(1); count <= watchNativeTraceAttemptLimit; count++ {
		c := admissionSyntheticCandidate()
		tx := &c.Failed.Transactions[0]
		tx.Callbacks = count
		tx.EndedCallbacks = count
		tx.Begins = count
		tx.Commits = count - 1
		tx.AbortedCommits = count - 1
		tx.CallbackCodes = [watchNativeTraceAttemptLimit]codes.Code{}
		tx.CallbackCodes[count-1] = codes.DeadlineExceeded
		tx.Terminal.Callback = count
		if !validateWatchNativeAdmissionCandidate(c) {
			t.Fatal("complete bounded callback shape rejected")
		}
		if count > 1 {
			for _, code := range []codes.Code{codes.Unknown, codes.Aborted, codes.Unavailable, codes.DeadlineExceeded} {
				bad := c
				bad.Failed.Transactions[0].CallbackCodes[0] = code
				if validateWatchNativeAdmissionCandidate(bad) {
					t.Fatal("failed prior callback accepted")
				}
			}
			bad := c
			bad.Failed.Transactions[0].AbortedCommits--
			if validateWatchNativeAdmissionCandidate(bad) {
				t.Fatal("successful/unknown/ambiguous prior Commit accepted")
			}
		}
	}
	for index := 0; index < 7; index++ {
		c := admissionSyntheticCandidate()
		switch index {
		case 0:
			c.AcceptedIdentity.Body = [32]byte{}
		case 1:
			c.AcceptedIdentity.Runner = [32]byte{}
		case 2:
			c.AcceptedIdentity.Owner = [32]byte{}
		case 3:
			c.AcceptedIdentity.Scope = [32]byte{}
		case 4:
			c.AcceptedIdentity.Run = [32]byte{}
		case 5:
			c.AcceptedIdentity.Source = [32]byte{}
		case 6:
			c.AcceptedIdentity.Fence++
		}
		if validateWatchNativeAdmissionCandidate(c) {
			t.Fatal("cross-identity recovery accepted")
		}
	}
	c := admissionSyntheticCandidate()
	c.Failed.Started = 2
	c.Failed.Finished = 2
	c.Failed.Transactions[1] = watchNativeAdmissionTxObservation{TxID: 2, RequestHash: c.Failed.RequestHash, Readonly: true, Frozen: true, OwnedAtStart: true}
	if validateWatchNativeAdmissionCandidate(c) {
		t.Fatal("unaudited readonly transaction cherry-picked away")
	}
	c.Failed.Transactions[1].ReadonlyAudited = true
	if validateWatchNativeAdmissionCandidate(c) {
		t.Fatal("audit flag bypassed missing readonly candidate contract")
	}
	c.Failed.Transactions[1].Readonly = false
	if validateWatchNativeAdmissionCandidate(c) {
		t.Fatal("unmatched write-capable transaction accepted")
	}
}

// A single closed request summary competes in the pre-existing error-event
// budget. Its absence/drop is unavailable evidence; no separate log quota exists.
func (r *watchNativeAdmissionRequestObservation) emit(t interface{ Logf(string, ...any) }) {
	r.mu.Lock()
	value := r.snapshot
	m := r.metrics
	r.mu.Unlock()
	if m == nil {
		r.taint(admissionMissing)
		return
	}
	line := fmt.Sprintf("WATCH_NATIVE_ADMISSION_REQUEST correlation=%x started=%d finished=%d flags=%d closed=%t coverageAudited=%t", value.RequestHash, value.Started, value.Finished, value.Flags, value.Closed, value.CoverageAudited)
	if m.takeDiagnostic(2, line) {
		t.Logf("%s", line)
	} else {
		r.taint(admissionDropped)
	}
}

type admissionLogCapture struct{ lines []string }

func (r *admissionLogCapture) Logf(format string, args ...any) {
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}
func TestWatchNativeAdmissionOwnershipEpochAndSharedBudget(t *testing.T) {
	p, tx, ctx, a := admissionObservedFixture(t)
	admissionObservedBegin(p, tx, ctx)
	p.metrics.diagnosticMu.Lock()
	p.metrics.sdkOwner = false
	p.metrics.sdkOwnerEpoch++
	p.metrics.sdkOwner = true
	p.metrics.diagnosticMu.Unlock()
	tx.endAttempt(context.DeadlineExceeded)
	if tx.freezeAdmission(context.DeadlineExceeded).Flags&admissionOwnership == 0 {
		t.Fatal("ownership interruption disappeared after reinstallation")
	}
	a.admission.close()
	m := p.metrics
	m.diagnosticBytes = watchNativeDiagnosticByteLimit
	m.diagnosticEvents = watchNativeDiagnosticEventLimit
	log := &admissionLogCapture{}
	a.admission.emit(log)
	if len(log.lines) != 0 || a.admission.view().Flags&admissionDropped == 0 || m.diagnosticBytes != watchNativeDiagnosticByteLimit || m.diagnosticEvents != watchNativeDiagnosticEventLimit {
		t.Fatal("observation bypassed existing byte/event quota")
	}
}
func TestWatchNativeAdmissionNegativeArmAndMandatoryChain(t *testing.T) {
	mutations := map[string]func(*watchNativeAdmissionCandidate){
		"same_negative_correlation": func(c *watchNativeAdmissionCandidate) { c.NegativeCorrelation = c.Failed.RequestHash },
		"same_negative_identity": func(c *watchNativeAdmissionCandidate) {
			c.NegativeIdentity = c.Identity
			c.NegativeRetryIdentity = c.Identity
		},
		"negative_changed_fence":       func(c *watchNativeAdmissionCandidate) { c.NegativeRetryIdentity.Fence++ },
		"negative_missing_prestate":    func(c *watchNativeAdmissionCandidate) { c.NegativeBefore.Complete = false },
		"negative_effect":              func(c *watchNativeAdmissionCandidate) { c.NegativeAfter.NoCompletionEffects = false },
		"negative_unknown_observation": func(c *watchNativeAdmissionCandidate) { c.NegativeAfter.Observation = [32]byte{} },
		"negative_first_status":        func(c *watchNativeAdmissionCandidate) { c.NegativeFirstStatus = 200 },
		"negative_denial_missing":      func(c *watchNativeAdmissionCandidate) { c.NegativeRetryStatus = 200 },
		"missing_failed_response":      func(c *watchNativeAdmissionCandidate) { c.FailedHTTPStatus = 200 },
		"missing_accepted_response":    func(c *watchNativeAdmissionCandidate) { c.AcceptedHTTPStatus = 503 },
		"retry_over_budget":            func(c *watchNativeAdmissionCandidate) { c.AcceptedHTTPAttempts = 4 },
		"ack_over_budget":              func(c *watchNativeAdmissionCandidate) { c.RecoveryMS = 51001 },
		"negative_over_budget":         func(c *watchNativeAdmissionCandidate) { c.NegativeRecoveryMS = 51001 },
		"no_current_authorizer":        func(c *watchNativeAdmissionCandidate) { c.FreshTransactionAdmission = false },
		"no_fresh_http":                func(c *watchNativeAdmissionCandidate) { c.FreshHTTPAdmission = false },
		"no_current_runner":            func(c *watchNativeAdmissionCandidate) { c.FreshRunnerAdmission = false },
		"no_os_ack":                    func(c *watchNativeAdmissionCandidate) { c.ActualOSAck = false },
		"duplicate_effects":            func(c *watchNativeAdmissionCandidate) { c.ExactEffects = false },
		"duplicate_smtp":               func(c *watchNativeAdmissionCandidate) { c.SMTPExactlyOnce = false },
		"negative_no_revoke":           func(c *watchNativeAdmissionCandidate) { c.NegativeRevoked = false },
		"negative_stale_admission":     func(c *watchNativeAdmissionCandidate) { c.NegativeFreshAdmission = false },
		"missing_second_old_control":   func(c *watchNativeAdmissionCandidate) { c.OldControls[1] = false },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			c := admissionSyntheticCandidate()
			mutate(&c)
			if validateWatchNativeAdmissionCandidate(c) {
				t.Fatal("unbound positive/negative recovery chain accepted")
			}
		})
	}
}

func TestWatchNativeAdmissionConflictingErrorAndLateEvidenceTaint(t *testing.T) {
	p, tx, ctx, a := admissionObservedFixture(t)
	admissionObservedBegin(p, tx, ctx)
	tx.endAttempt(nil)
	_, span := p.Tracer("cloud.google.com/go").Start(ctx, "cloud.google.com/go/firestore.Client.Commit")
	span.RecordError(errors.New("untyped must remain unknown"))
	span.RecordError(status.Error(codes.Aborted, "cannot overwrite unknown"))
	span.End()
	if tx.admission.Flags&admissionUnknown == 0 {
		t.Fatal("later favorable code erased unknown/contradictory evidence")
	}
	got := tx.freezeAdmission(context.DeadlineExceeded)
	a.admission.close()
	span.RecordError(context.DeadlineExceeded)
	if tx.admission != got || a.admission.view().Flags&admissionLate == 0 {
		t.Fatal("late RecordError escaped immutable/request taint")
	}
}

func TestWatchNativeAdmissionReadonlyCandidatesFailClosed(t *testing.T) {
	for _, contradictory := range []bool{false, true} {
		t.Run(fmt.Sprint(contradictory), func(t *testing.T) {
			c := admissionSyntheticCandidate()
			c.Failed.Started = 2
			c.Failed.Finished = 2
			c.Failed.Transactions[1] = watchNativeAdmissionTxObservation{TxID: 2, RequestHash: c.Failed.RequestHash, Readonly: true, ReadonlyAudited: true, Frozen: true, OwnedAtStart: true}
			if contradictory {
				c.Failed.Transactions[1].AbortedCommits = 3
				c.Failed.Transactions[1].Callbacks = 2
				c.Failed.Transactions[1].CallbackCodes[0] = codes.DeadlineExceeded
			}
			if validateWatchNativeAdmissionCandidate(c) {
				t.Fatal("readonly zero/contradictory capture acquired candidate acceptance")
			}
		})
	}
}

type admissionClassificationClockError struct {
	now  *time.Time
	cost time.Duration
}

func (e *admissionClassificationClockError) Error() string {
	return "fixed synthetic classification error"
}
func (e *admissionClassificationClockError) Is(target error) bool {
	if target == context.DeadlineExceeded {
		*e.now = e.now.Add(e.cost)
		return true
	}
	return false
}
func TestWatchNativeAdmissionClassificationExcludedFromOperationTiming(t *testing.T) {
	tx, m, now := nativeTraceFixture(t)
	started := *now
	err := &admissionClassificationClockError{now: now, cost: 100 * time.Millisecond}
	got := tx.step("get", "other", func() error { *now = now.Add(5 * time.Millisecond); return err }, record.NewKeyWithID("synthetic-key", 1))
	if got != err || now.Sub(started) < 105*time.Millisecond {
		t.Fatal("classification clock seam did not execute")
	}
	if m.maxStageMS.Load() != 5 {
		t.Fatal("observer classification cost entered operation duration")
	}
}
func TestWatchNativeAdmissionClassificationExcludedFromCallbackTiming(t *testing.T) {
	tx, _, now := nativeTraceFixture(t)
	tx.beginAttempt()
	started := *now
	*now = now.Add(7 * time.Millisecond)
	tx.endAttempt(&admissionClassificationClockError{now: now, cost: 100 * time.Millisecond})
	if now.Sub(started) < 107*time.Millisecond {
		t.Fatal("classification clock seam did not execute")
	}
	if tx.timings[0].CallbackMS != 7 || tx.callbackEnd.Sub(started) != 7*time.Millisecond {
		t.Fatal("observer classification cost entered callback duration")
	}
}
