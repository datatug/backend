//go:build integration

package api4datatug

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// These controls and privileged reads belong only to the isolated native test.
// Bodies and credentials stay in memory; receipts contain hashes and opaque IDs.
type watchNativeCompletionContext struct{}
type watchNativeCompletionAttempt struct {
	admission                                      watchNativeAdmissionRequestObservation
	reconciliation                                 watchNativeReconciliationAttempt
	recorded                                       atomic.Bool
	correlation, requestHash, runner, owner, fault string
	request                                        watch.Completion
	started                                        time.Time
	abortUsed                                      atomic.Bool
	deadline                                       atomic.Int32 // 1=FinishRun; 2=unclassified
	finishBoundary                                 atomic.Bool
	status                                         int
	run                                            watch.Run
	snapshot                                       *watchNativeCompletionSnapshot
	rollback, ackCommitted                         bool
	responseEnded                                  time.Time
	forwarded                                      bool
}
type watchNativeCompletions struct {
	mu                     sync.Mutex
	runners                map[string]watchNativeRunnerIdentity
	attempts               map[string][]*watchNativeCompletionAttempt
	faulted                map[string]bool
	reconciled             map[string]int
	reconciliationSelected int
	admissionControl       *watchNativeReconciliationControl
	negativeProof          map[string]any
}
type watchNativeCompletionSnapshot struct {
	run            watch.Run
	observation    watch.Observation
	audits         []watch.AuditEvent
	events         []watch.Event
	outbox         []watch.Delivery
	inbox          []watch.Notification
	definition     watch.Definition
	gate, complete bool
	producers      []facade4datatug.WatchChange
	subscriptions  []watch.Subscription
}
type watchNativeRecoveryProof struct {
	Correlation          string `json:"correlation"`
	RunID                string `json:"runID"`
	RunnerID             string `json:"runnerID"`
	Fence                int64  `json:"fence"`
	RequestHash          string `json:"requestHash"`
	CompletionHash       string `json:"completionHash"`
	Fault                string `json:"fault,omitempty"`
	Attempts             int    `json:"attempts"`
	Deadlines            int    `json:"deadlines"`
	RecoveryMS           int64  `json:"recoveryMS"`
	ResponseEndMS        int64  `json:"responseEndMS"`
	RunnerAcknowledged   bool   `json:"runnerAcknowledged"`
	RunnerAckAt          string `json:"runnerAckAt"`
	AuditCount           int    `json:"auditCount"`
	EventCount           int    `json:"eventCount"`
	OutboxCount          int    `json:"outboxCount"`
	InboxCount           int    `json:"inboxCount"`
	SMTPCount            int    `json:"smtpCount"`
	RollbackBeforeCommit bool   `json:"rollbackBeforeCommit"`
	CommitBeforeAckLoss  bool   `json:"commitBeforeAckLoss"`
	ExactReplay          bool   `json:"exactReplay"`
	ObservationMatches   bool   `json:"observationMatches"`
	Verified             bool   `json:"verified"`
}

func watchNativeHash(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Protocol assertion, independently checked against the actual persisted hash.
// No production API is exported solely to let the fixture manufacture a match.
func watchNativeCompletionDigest(c watch.Completion) string {
	parts := []string{c.ClaimID, c.RunID, fmt.Sprint(c.Fence), c.ExecutionStatus, c.Outcome, c.Severity, fmt.Sprint(c.DurationMS), c.CheckRunRef, c.FailureCode, c.SourceFingerprint}
	if c.SourceRevision != "" {
		parts = append(parts, c.SourceRevision)
	}
	return watchNativeHash(parts)
}

func (f *watchNativeFixture) completionState() *watchNativeCompletions {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.completions == nil {
		f.completions = &watchNativeCompletions{runners: map[string]watchNativeRunnerIdentity{}, attempts: map[string][]*watchNativeCompletionAttempt{}, faulted: map[string]bool{}, reconciled: map[string]int{}}
	}
	return f.completions
}
func (s *watchNativeCompletions) register(owner, token, runner string, scope watch.Scope, capabilities []string, enrollment ...facade4datatug.WatchRunnerEnrollment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value := watchNativeRunnerIdentity{Runner: runner, Owner: owner, Scope: scope, Capabilities: append([]string(nil), capabilities...)}
	if len(enrollment) == 1 {
		value.Revision = enrollment[0].Revision
		value.TelegramBotID = enrollment[0].TelegramBotID
		value.SourceHash = watchNativeHash(enrollment[0].SourceIDs)
	}
	s.runners[watchNativeHash(token)] = value
}

func watchNativeFinishStack() bool {
	var pcs [32]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, "(*Store).FinishRun") {
			return true
		}
		if !more {
			return false
		}
	}
}

func watchNativeCompletionError(ctx context.Context, err error, functions []string) (string, bool) {
	a, _ := ctx.Value(watchNativeCompletionContext{}).(*watchNativeCompletionAttempt)
	finish := false
	for _, name := range functions {
		finish = finish || strings.HasSuffix(name, "(*Store).FinishRun")
	}
	if a == nil {
		return "none", false
	}
	// A FinishRun frame must not excuse an authorization/source read deadline
	// inside its callback. Only the completed worker's SDK boundary or the
	// explicitly controlled before-commit fault can acquire this proof.
	finish = finish && a.finishBoundary.Load()
	if status.Code(err) == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		kind := int32(2)
		if finish {
			kind = 1
		}
		a.deadline.Store(kind)
	}
	return a.correlation, finish
}

// beginCompletionAttempt records control selection only. Actual injection and
// causal durability flags still come exclusively from the real SDK/HTTP path.
func (s *watchNativeCompletions) beginCompletionAttempt(a *watchNativeCompletionAttempt) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, exercised := "", false
	for _, previous := range s.attempts[a.correlation] {
		if previous.owner != a.owner || previous.runner != a.runner || previous.requestHash != a.requestHash || !reflect.DeepEqual(previous.request, a.request) {
			continue
		}
		if previous.fault != "" {
			pending = previous.fault
		}
		exercised = exercised || previous.abortUsed.Load() || previous.ackCommitted
	}
	// A natural503 before injection must not consume the selected control.
	// Carry only its exact request; successful exercise is still observed by
	// the SDK abort or a real200 plus matching durable state and withheldack.
	if pending != "" && !exercised {
		a.fault = pending
	}
	s.attempts[a.correlation] = append(s.attempts[a.correlation], a)
	return a.fault == "" && a.request.ExecutionStatus == "completed" && a.request.Outcome == "pass" && (a.owner == "alice" || a.owner == "carol") && !s.faulted[a.owner]
}

func (f *watchNativeFixture) observeCompletion(w http.ResponseWriter, r *http.Request, handler http.Handler) bool {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/runner/complete") {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		f.t.Error("completion fixture could not read bounded request")
		http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var c watch.Completion
	if json.Unmarshal(raw, &c) != nil {
		handler.ServeHTTP(w, r)
		return true
	}
	s := f.completionState()
	s.mu.Lock()
	issuer := s.runners[watchNativeHash(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))]
	s.mu.Unlock()
	if issuer.Runner == "" {
		// Unknown credentials retain the real transport's denial and cannot
		// acquire a recovery exemption through request-controlled identity.
		handler.ServeHTTP(w, r)
		return true
	}
	a := &watchNativeCompletionAttempt{runner: issuer.Runner, owner: issuer.Owner, request: c, started: time.Now()}
	a.reconciliation.generationStart = f.reconciliationConfig.current()
	// Hash the exact bytes independently of the coordinator's semantic digest.
	a.requestHash = watchNativeHash(raw)
	a.correlation = watchNativeHash([]string{a.runner, c.RunID, fmt.Sprint(c.Fence), a.requestHash})
	choose := s.beginCompletionAttempt(a)
	if choose {
		run, e := f.completionRun(r.Context(), c.RunID)
		if e != nil {
			f.t.Error("completion fixture could not select controlled fault")
		} else if run.WatchID == a.owner+"-assignment" && run.State == "running" && run.RunnerID == a.runner && run.Fence == c.Fence {
			s.mu.Lock()
			if !s.faulted[a.owner] {
				s.faulted[a.owner] = true
				a.fault = "commit_ack_lost"
				if a.owner == "carol" {
					a.fault = "abort_before_commit"
				}
			}
			s.mu.Unlock()
		}
	}
	f.prepareReconciliation(a, r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	r = r.WithContext(context.WithValue(r.Context(), watchNativeCompletionContext{}, a))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, r)
	a.admission.close() // Scoped observations; generic CoverageAudited remains false.
	f.revokeAdmissionControl(r.Context(), a)
	if response.Code >= 400 {
		a.admission.emit(f.t)
	}
	var accepted struct {
		Run watch.Run `json:"run"`
	}
	if response.Code == 200 && json.Unmarshal(response.Body.Bytes(), &accepted) != nil {
		f.t.Error("completion fixture could not decode accepted run")
	}
	s.mu.Lock()
	needed := a.fault != ""
	for _, previous := range s.attempts[a.correlation] {
		needed = needed || previous.fault != "" || previous.deadline.Load() != 0
	}
	s.mu.Unlock()
	var snapshot *watchNativeCompletionSnapshot
	if (needed && (response.Code == 200 || a.abortUsed.Load())) || (a.reconciliation.baseline != nil && (response.Code == 200 || (a.reconciliation.control == nativeAdmissionNegative && response.Code == 403))) {
		snapshot, err = f.completionSnapshot(r.Context(), c.RunID)
		if err != nil {
			f.t.Error("completion fixture could not verify durable state")
		}
	}
	rollback, committed := false, false
	if a.abortUsed.Load() && snapshot != nil {
		rollback = snapshot.run.State == "running" && snapshot.run.CompletionHash == "" && snapshot.run.Fence == c.Fence && len(snapshot.audits) == 0 && len(snapshot.events) == 0 && len(snapshot.outbox) == 0 && len(snapshot.inbox) == 0
		if !rollback {
			f.t.Error("before-commit abort left a durable completion effect")
		}
	}
	code := response.Code
	if a.fault == "commit_ack_lost" && response.Code == 200 {
		committed = snapshot != nil && snapshot.run.CompletionHash == watchNativeCompletionDigest(c) && len(snapshot.audits) == 1 && len(snapshot.events) == 1 && len(snapshot.outbox) == 2 && len(snapshot.inbox) == 1
		if !committed {
			f.t.Error("ack-loss control lacked an actual committed completion")
		}
		code = 503
	}
	forwarded := false
	if code != response.Code {
		http.Error(w, "native fixture withheld committed acknowledgement", code)
	} else {
		for k, values := range response.Header() {
			for _, value := range values {
				w.Header().Add(k, value)
			}
		}
		w.WriteHeader(code)
		_, writeErr := w.Write(response.Body.Bytes())
		forwarded = code == 200 && writeErr == nil && r.Context().Err() == nil
	}
	s.mu.Lock()
	a.status, a.run, a.snapshot, a.rollback, a.ackCommitted = code, accepted.Run, snapshot, rollback, committed
	a.responseEnded, a.forwarded = time.Now(), forwarded
	a.reconciliation.generationEnd = f.reconciliationConfig.current()
	a.recorded.Store(true)
	attempts := len(s.attempts[a.correlation])
	s.mu.Unlock()
	if needed {
		f.t.Logf("WATCH_NATIVE_COMPLETION correlation=%s runner=%s run=%s fence=%d digest=%s attempt=%d status=%d fault=%s", a.correlation, a.runner, c.RunID, c.Fence, watchNativeCompletionDigest(c), attempts, code, a.fault)
	}
	return true
}

// Logs are created uniquely for every OS process and retained across restarts.
// Only the client's completed message for this exact issuer/run/fence qualifies.
func (f *watchNativeFixture) runnerAcknowledgement(owner, run string, fence int64, after time.Time) (time.Time, bool) {
	paths, _ := filepath.Glob(filepath.Join(f.dir, owner, "runner-*.log"))
	var acknowledged time.Time
	count := 0
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return time.Time{}, false
		}
		scanner := bufio.NewScanner(io.LimitReader(file, 1<<20))
		for scanner.Scan() {
			var entry struct {
				Time    string `json:"time"`
				Message string `json:"msg"`
				Run     string `json:"run"`
				Fence   int64  `json:"fence"`
			}
			if json.Unmarshal(scanner.Bytes(), &entry) != nil || entry.Message != "watch_job_completed" || entry.Run != run || entry.Fence != fence {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, entry.Time)
			if err == nil && !at.Before(after) {
				acknowledged = at
				count++
			}
		}
		_ = file.Close()
		if scanner.Err() != nil {
			return time.Time{}, false
		}
	}
	return acknowledged, count == 1
}

func nativePayload[T any](snapshots []*firestore.DocumentSnapshot) ([]T, error) {
	values := make([]T, 0, len(snapshots))
	for _, snapshot := range snapshots {
		raw, ok := snapshot.Data()["payload"].(string)
		var value T
		if !ok || json.Unmarshal([]byte(raw), &value) != nil {
			return nil, errors.New("invalid native proof record")
		}
		values = append(values, value)
	}
	return values, nil
}

func (f *watchNativeFixture) completionRun(ctx context.Context, id string) (watch.Run, error) {
	rows, err := f.client.CollectionGroup("dt_watch_runs").Where("resource", "==", id).Limit(2).Documents(ctx).GetAll()
	if err != nil {
		return watch.Run{}, errors.New("native run proof read failed")
	}
	values, err := nativePayload[watch.Run](rows)
	if err != nil || len(values) != 1 || values[0].ID != id {
		return watch.Run{}, errors.New("native run proof is not unique")
	}
	return values[0], nil
}

func (f *watchNativeFixture) completionSnapshot(ctx context.Context, id string) (*watchNativeCompletionSnapshot, error) {
	state := &watchNativeCompletionSnapshot{}
	err := f.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		rows, e := tx.Documents(f.client.CollectionGroup("dt_watch_runs").Where("resource", "==", id).Limit(2)).GetAll()
		if e != nil {
			return e
		}
		runs, e := nativePayload[watch.Run](rows)
		if e != nil || len(runs) != 1 {
			return errors.New("non-unique completion run")
		}
		state.run = runs[0]
		if rows[0].Ref.Parent.Parent == nil {
			return errors.New("missing coordinator ancestor")
		}
		gate, e := tx.Get(rows[0].Ref.Parent.Parent)
		if e != nil || !gate.Exists() {
			return errors.New("coordinator gate unavailable")
		}
		revision, ok := gate.Data()["revision"].(int64)
		state.gate = ok && revision >= 0
		get := func(table, watchID string) ([]*firestore.DocumentSnapshot, error) {
			rows, err := tx.Documents(f.client.CollectionGroup(table).Where("watch", "==", watchID).Limit(101)).GetAll()
			if err != nil || len(rows) >= 101 {
				return nil, errors.New("native proof query incomplete")
			}
			return rows, nil
		}
		rows, e = get("dt_watch_definitions", state.run.WatchID)
		if e != nil {
			return e
		}
		definitions, e := nativePayload[watch.Definition](rows)
		if e != nil || len(definitions) != 1 {
			return errors.New("native definition proof not unique")
		}
		state.definition = definitions[0]
		rows, e = get("dt_watch_subscriptions", state.run.WatchID)
		if e != nil {
			return e
		}
		state.subscriptions, e = nativePayload[watch.Subscription](rows)
		if e != nil {
			return e
		}
		rows, e = get("dt_watch_observations", state.run.WatchID)
		if e != nil {
			return e
		}
		observations, e := nativePayload[watch.Observation](rows)
		if e != nil || len(observations) != 1 {
			return errors.New("non-unique observation")
		}
		state.observation = observations[0]
		rows, e = get("dt_watch_audit", id)
		if e != nil {
			return e
		}
		audits, e := nativePayload[watch.AuditEvent](rows)
		if e != nil {
			return e
		}
		for _, v := range audits {
			if v.Action == "run.finish" && v.ResourceID == id {
				state.audits = append(state.audits, v)
			}
		}
		rows, e = get("dt_watch_events", state.run.WatchID)
		if e != nil {
			return e
		}
		events, e := nativePayload[watch.Event](rows)
		if e != nil {
			return e
		}
		for _, v := range events {
			if v.RunID == id {
				state.events = append(state.events, v)
			}
		}
		rows, e = get("dt_watch_outbox", state.run.WatchID)
		if e != nil {
			return e
		}
		deliveries, e := nativePayload[watch.Delivery](rows)
		if e != nil {
			return e
		}
		for _, v := range deliveries {
			if v.RunID == id {
				state.outbox = append(state.outbox, v)
			}
		}
		rows, e = get("dt_watch_inbox", state.run.WatchID)
		if e != nil {
			return e
		}
		notifications, e := nativePayload[watch.Notification](rows)
		if e != nil {
			return e
		}
		for _, v := range notifications {
			if v.RunID == id {
				state.inbox = append(state.inbox, v)
			}
		}

		workID := watchNativeHash([]string{"outbox", state.run.Namespace, state.run.Project, state.run.Environment, state.run.ID})
		rows, e = tx.Documents(f.client.CollectionGroup("watchChanges").Where("resourceId", "==", watchNativeHash(workID)).Limit(2)).GetAll()
		if e != nil || len(rows) > 1 {
			return errors.New("producer proof is unavailable or duplicated")
		}
		for _, row := range rows {
			var change facade4datatug.WatchChange
			if row.DataTo(&change) != nil {
				return errors.New("producer proof invalid")
			}
			state.producers = append(state.producers, change)
		}
		state.complete = true
		return nil
	}, firestore.ReadOnly, firestore.MaxAttempts(1))
	if err != nil {
		return nil, errors.New("native durable completion snapshot failed")
	}
	return state, nil
}

func (f *watchNativeFixture) verifyCompletionRecoveries() []watchNativeRecoveryProof {
	f.t.Helper()
	s := f.completionState()
	f.wait("exact completion replay acknowledgement", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.faulted) != 2 {
			return false
		}
		for correlation, group := range s.attempts {
			if s.reconciled[correlation] > 0 && s.reconciled[correlation] == len(group) {
				continue
			}
			needed, accepted := false, false
			for _, a := range group {
				needed = needed || a.fault != "" || a.deadline.Load() != 0
				if a.status == 200 && a.snapshot != nil && a.forwarded {
					_, ok := f.runnerAcknowledgement(a.owner, a.request.RunID, a.request.Fence, group[0].started)
					accepted = accepted || ok
				}
			}
			if needed && !accepted {
				return false
			}
		}
		return true
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	proofs := []watchNativeRecoveryProof{}
	for correlation, group := range s.attempts {
		if s.reconciled[correlation] > 0 && s.reconciled[correlation] == len(group) {
			continue
		}
		needed := false
		for _, a := range group {
			needed = needed || a.fault != "" || a.deadline.Load() != 0
		}
		if !needed {
			continue
		}
		first := group[0]
		p := watchNativeRecoveryProof{Correlation: correlation, RunID: first.request.RunID, RunnerID: first.runner, Fence: first.request.Fence, RequestHash: first.requestHash, CompletionHash: watchNativeCompletionDigest(first.request), Attempts: len(group)}
		var accepted *watchNativeCompletionAttempt
		var committed *watchNativeCompletionSnapshot
		for _, a := range group {
			if a.deadline.Load() == 2 {
				f.t.Fatal("non-FinishRun deadline cannot acquire completion recovery proof")
			}
			if a.deadline.Load() == 1 {
				p.Deadlines++
			}
			if a.fault != "" {
				p.Fault = a.fault
			}
			p.RollbackBeforeCommit = p.RollbackBeforeCommit || a.rollback
			p.CommitBeforeAckLoss = p.CommitBeforeAckLoss || a.ackCommitted
			if a.ackCommitted {
				committed = a.snapshot
			}
			if a.status == 200 && a.snapshot != nil && a.forwarded {
				accepted = a
			}
			if a.runner != first.runner || a.requestHash != first.requestHash || !reflect.DeepEqual(a.request, first.request) {
				f.t.Fatal("completion replay changed canonical semantics")
			}
		}
		p = f.verifyCanonicalCompletion(group, first, accepted, committed, p)
		proofs = append(proofs, p)
	}
	return proofs
}

func (f *watchNativeFixture) verifyCanonicalCompletion(group []*watchNativeCompletionAttempt, first, accepted *watchNativeCompletionAttempt, committed *watchNativeCompletionSnapshot, p watchNativeRecoveryProof) watchNativeRecoveryProof {
	if accepted == nil || len(group) < 2 || len(group) > 3 {
		f.t.Fatal("completion recovery exceeded existing exact retry budget")
	}
	ack, acknowledged := f.runnerAcknowledgement(accepted.owner, accepted.request.RunID, accepted.request.Fence, first.started)
	p.RunnerAcknowledged = acknowledged
	p.RunnerAckAt = ack.UTC().Format(time.RFC3339Nano)
	p.RecoveryMS = ack.Sub(first.started).Milliseconds()
	p.ResponseEndMS = accepted.responseEnded.Sub(first.started).Milliseconds()
	if !p.RunnerAcknowledged || p.RecoveryMS < 0 || p.ResponseEndMS < 0 || p.ResponseEndMS > (3*15*time.Second+6*time.Second).Milliseconds() {
		f.t.Fatal("completion response was not acknowledged by its actual OS runner within the existing bound")
	}
	if p.RecoveryMS > (3*15*time.Second + 6*time.Second).Milliseconds() {
		f.t.Fatal("completion recovery exceeded existing transport/retry bound")
	}
	state, run := accepted.snapshot, accepted.run
	c := first.request
	p.ExactReplay = run.ID == c.RunID && c.ClaimID == c.RunID && run.RunnerID == first.runner && run.Fence == c.Fence && run.CompletionHash == p.CompletionHash && reflect.DeepEqual(run, state.run) && run.State == "completed" && run.ExecutionStatus == c.ExecutionStatus && run.Outcome == c.Outcome && run.DurationMS == c.DurationMS && run.CheckRunRef == c.CheckRunRef && run.FailureCode == c.FailureCode && run.Severity == c.Severity
	if committed != nil && (!reflect.DeepEqual(committed.run, run) || !reflect.DeepEqual(committed.audits, state.audits) || !reflect.DeepEqual(committed.events, state.events)) {
		f.t.Fatal("acknowledgement replay created another durable completion")
	}
	value := "false"
	if run.Outcome == "pass" {
		value = "true"
	}
	p.ObservationMatches = state.observation.WatchID == run.WatchID && state.observation.LastRunID == run.ID && state.observation.Value == value && state.observation.SourceFingerprint == c.SourceFingerprint
	p.AuditCount, p.EventCount, p.OutboxCount, p.InboxCount = len(state.audits), len(state.events), len(state.outbox), len(state.inbox)
	if !p.ExactReplay || !p.ObservationMatches || p.AuditCount != 1 {
		f.t.Fatal("completion recovery did not match durable run, digest, audit and observation")
	}
	if state.audits[0].Actor != first.runner || state.audits[0].ResourceID != run.ID {
		f.t.Fatal("completion audit does not match its accepted runner and run")
	}
	expectedEvents, expectedRecipients := 0, 0
	if run.EventID != "" {
		expectedEvents, expectedRecipients = 1, 1
		if run.WatchID == "shared-assignment" {
			expectedRecipients = 2
		}
	}
	expectedOutbox, expectedInbox, expectedSMTP := expectedRecipients*2, expectedRecipients, expectedRecipients
	if first.reconciliation.baseline != nil && p.Fault == "" {
		exp, ok := nativeExpectedOutcome(first.reconciliation.baseline, c, run.FinishedAt)
		if !ok || !nativeMatchExpectedOutcome(first.reconciliation.baseline, state, c) {
			f.t.Fatal("independently expected canonical effects mismatch")
		}
		expectedEvents = 0
		if exp.kind != "" {
			expectedEvents = 1
		}
		expectedOutbox = len(exp.deliveries)
		expectedInbox = exp.inbox
		expectedSMTP = exp.email
	}
	if p.Fault != "" && expectedEvents != 1 {
		f.t.Fatal("controlled completion fault did not exercise an event-producing completion")
	}
	if p.EventCount != expectedEvents || p.OutboxCount != expectedOutbox || p.InboxCount != expectedInbox {
		f.t.Fatal("completion recovery duplicated or lost durable event/delivery effects")
	}
	for _, event := range state.events {
		if event.ID != run.EventID || event.RunID != run.ID || event.WatchID != run.WatchID || event.Scope != run.Scope || event.DefinitionVersion != run.DefinitionVersion || event.Outcome != run.Outcome || event.CheckRunRef != run.CheckRunRef {
			f.t.Fatal("canonical event does not match accepted completion")
		}
	}
	seen := map[string]bool{}
	f.smtp.mu.Lock()
	for _, delivery := range state.outbox {
		identity := delivery.UserID + ":" + delivery.Channel
		if seen[identity] || delivery.EventID != run.EventID || delivery.RunID != run.ID || delivery.Scope != run.Scope || delivery.WatchID != run.WatchID || delivery.Channel != "email" && delivery.Channel != "in_app" {
			f.t.Error("completion recovery duplicated or mismatched channel effect")
		}
		seen[identity] = true
		if delivery.Channel == "email" {
			count := f.smtp.attempts["<"+delivery.ID+"@datatug-watch>"]
			if count != 1 {
				f.t.Error("completion email was not submitted exactly once")
			}
			p.SMTPCount += count
		}
	}
	f.smtp.mu.Unlock()
	inboxUsers := map[string]bool{}
	for _, notification := range state.inbox {
		if inboxUsers[notification.UserID] || !seen[notification.UserID+":in_app"] || notification.EventID != run.EventID || notification.RunID != run.ID || notification.Scope != run.Scope || notification.WatchID != run.WatchID {
			f.t.Fatal("completion inbox did not match its exact canonical event and in-app delivery")
		}
		inboxUsers[notification.UserID] = true
	}
	if p.SMTPCount != expectedSMTP {
		f.t.Fatal("completion recovery SMTP effects do not match its exact deliveries")
	}
	if p.Fault == "abort_before_commit" && !p.RollbackBeforeCommit || p.Fault == "commit_ack_lost" && !p.CommitBeforeAckLoss {
		f.t.Fatal("controlled completion fault lacked its causal durability proof")
	}
	p.Verified = true
	f.verifyCanonicalProducerEffects(accepted.snapshot, p)
	return p
}

func TestWatchNativeCompletionCorrelationKeepsBytesAndSemanticsIndependent(t *testing.T) {
	c := watch.Completion{ClaimID: "run", RunID: "run", Fence: 2, ExecutionStatus: "completed", Outcome: "pass", SourceFingerprint: "fingerprint", SourceRevision: "revision", CheckRunRef: "opaque-ref", DurationMS: 12}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	var indented bytes.Buffer
	if err = json.Indent(&indented, raw, "", "  "); err != nil {
		t.Fatal(err)
	}
	var same watch.Completion
	if err = json.Unmarshal(indented.Bytes(), &same); err != nil {
		t.Fatal(err)
	}
	if watchNativeHash(raw) == watchNativeHash(indented.Bytes()) || watchNativeCompletionDigest(c) != watchNativeCompletionDigest(same) {
		t.Fatal("request byte identity was conflated with canonical completion semantics")
	}
	changed := c
	changed.DurationMS++
	if watchNativeCompletionDigest(c) == watchNativeCompletionDigest(changed) {
		t.Fatal("canonical digest ignored completion metadata")
	}
	for _, finish := range []bool{false, true} {
		a := &watchNativeCompletionAttempt{correlation: strings.Repeat("a", 64)}
		ctx := context.WithValue(context.Background(), watchNativeCompletionContext{}, a)
		functions := []string{"github.com/datatug/backend/facade4datatug.(*CloudWatchService).ForRunner"}
		if finish {
			a.finishBoundary.Store(true)
			functions = []string{"github.com/datatug/datatug-cli/pkg/watch.(*Store).FinishRun"}
		}
		correlation, classified := watchNativeCompletionError(ctx, status.Error(codes.DeadlineExceeded, "test"), functions)
		if correlation != a.correlation || classified != finish || (a.deadline.Load() == 1) != finish {
			t.Fatal("non-completion deadline acquired replay classification")
		}
	}
	a := &watchNativeCompletionAttempt{correlation: strings.Repeat("b", 64)}
	ctx := context.WithValue(context.Background(), watchNativeCompletionContext{}, a)
	if _, finish := watchNativeCompletionError(ctx, context.DeadlineExceeded, []string{"github.com/datatug/datatug-cli/pkg/watch.(*Store).FinishRun"}); finish || a.deadline.Load() != 2 {
		t.Fatal("authorization callback deadline acquired completion-boundary proof")
	}
	if correlation, finish := watchNativeCompletionError(context.Background(), context.DeadlineExceeded, []string{"github.com/datatug/datatug-cli/pkg/watch.(*Store).FinishRun"}); correlation != "none" || finish {
		t.Fatal("uncorrelated deadline acquired recovery classification")
	}
}

func TestWatchNativeRunnerAcknowledgementUsesExactProcessRunFenceAndEnd(t *testing.T) {
	f := &watchNativeFixture{dir: t.TempDir()}
	dir := filepath.Join(f.dir, "alice")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC()
	at := start.Add(3 * time.Second)
	line := func(fence int64) []byte {
		data, _ := json.Marshal(map[string]any{"time": at.Format(time.RFC3339Nano), "msg": "watch_job_completed", "run": "opaque-run", "fence": fence})
		return append(data, '\n')
	}
	path := filepath.Join(dir, "runner-first.log")
	if err := os.WriteFile(path, line(1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.runnerAcknowledgement("alice", "opaque-run", 2, start); ok {
		t.Fatal("wrong fence acknowledged completion")
	}
	if err := os.WriteFile(filepath.Join(dir, "runner-restart.log"), line(2), 0600); err != nil {
		t.Fatal(err)
	}
	got, ok := f.runnerAcknowledgement("alice", "opaque-run", 2, start)
	if !ok || !got.Equal(at) {
		t.Fatal("actual acknowledgement end was not selected")
	}
	if _, ok = f.runnerAcknowledgement("bob", "opaque-run", 2, start); ok {
		t.Fatal("another issuer's process log acknowledged completion")
	}
	if _, ok = f.runnerAcknowledgement("alice", "opaque-run", 2, at.Add(time.Second)); ok {
		t.Fatal("stale acknowledgement satisfied a later request")
	}
}

func TestWatchNativeCompletionControlWaitsForActualExercise(t *testing.T) {
	for _, fault := range []string{"commit_ack_lost", "abort_before_commit"} {
		t.Run(fault, func(t *testing.T) {
			state := &watchNativeCompletions{attempts: map[string][]*watchNativeCompletionAttempt{}, faulted: map[string]bool{}}
			makeAttempt := func(runner, owner, body string, fence int64) *watchNativeCompletionAttempt {
				a := &watchNativeCompletionAttempt{runner: runner, owner: owner, requestHash: watchNativeHash(body), request: watch.Completion{RunID: "run", Fence: fence, ExecutionStatus: "completed", Outcome: "pass"}}
				a.correlation = watchNativeHash([]string{a.runner, a.request.RunID, fmt.Sprint(a.request.Fence), a.requestHash})
				return a
			}
			first := makeAttempt("runner", "alice", "exact request bytes", 1)
			if !state.beginCompletionAttempt(first) {
				t.Fatal("initial event-producing completion was not eligible")
			}
			// Selection happened, but the actual handler returned a natural503
			// before either controlled fault was exercised. No proof is invented.
			first.fault, first.status = fault, http.StatusServiceUnavailable
			state.faulted[first.owner] = true
			foreignRun := makeAttempt("runner", "alice", "exact request bytes", 1)
			foreignRun.request.RunID = "foreign-run"
			foreignRun.correlation = watchNativeHash([]string{foreignRun.runner, foreignRun.request.RunID, fmt.Sprint(foreignRun.request.Fence), foreignRun.requestHash})
			for _, foreign := range []*watchNativeCompletionAttempt{
				foreignRun,
				makeAttempt("runner", "alice", "changed request bytes", 1),
				makeAttempt("runner", "alice", "exact request bytes", 2),
				makeAttempt("foreign-runner", "alice", "exact request bytes", 1),
				makeAttempt("runner", "bob", "exact request bytes", 1),
			} {
				isolated := &watchNativeCompletions{attempts: map[string][]*watchNativeCompletionAttempt{first.correlation: {first}}, faulted: map[string]bool{first.owner: true}}
				isolated.beginCompletionAttempt(foreign)
				if foreign.fault != "" {
					t.Fatal("pending control crossed request, fence or identity boundary")
				}
			}
			second := makeAttempt("runner", "alice", "exact request bytes", 1)
			if state.beginCompletionAttempt(second) || second.fault != fault {
				t.Fatal("natural503 consumed the pending exact completion control")
			}
			if first.ackCommitted || first.abortUsed.Load() || second.ackCommitted || second.abortUsed.Load() {
				t.Fatal("control selection manufactured causal exercise evidence")
			}
			// Model the flags recorded only by the actual native observation:
			// real200+durable snapshot+withheldack, or actual before-commitabort.
			second.status = http.StatusServiceUnavailable
			if fault == "commit_ack_lost" {
				second.ackCommitted = true
			} else {
				second.abortUsed.Store(true)
			}
			third := makeAttempt("runner", "alice", "exact request bytes", 1)
			if state.beginCompletionAttempt(third) || third.fault != "" {
				t.Fatal("exercised control was injected into the legitimate third retry")
			}
			third.status = http.StatusOK
			if len(state.attempts[first.correlation]) != 3 {
				t.Fatal("selection changed the existing three-attempt budget")
			}
		})
	}
}
