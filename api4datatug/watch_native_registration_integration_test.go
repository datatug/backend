//go:build integration

package api4datatug

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/watch"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Registration is a heartbeat/upsert, not an exactly-once audit. A RegisterRunner
// deadline may therefore claim recovery proof only when the request is bound to a
// trusted fixture enrollment and the same registration retry was accepted by the
// same actual OS process, which then claimed and completed real work.
const watchNativeRegistrationBound = 50 * time.Second

type watchNativeRunnerIdentity struct {
	Runner, Owner string
	Scope         watch.Scope
	Capabilities  []string
}

type watchNativeRegistrationContext struct{}

type watchNativeRegistrationAttempt struct {
	runner, owner, requestHash, correlation string
	scope                                   watch.Scope
	capabilities                            []string
	started                                 time.Time
	deadline                                atomic.Int32 // 1=RegisterRunner SDK commit/retry; 2=unclassified
	deadlineEvents                          atomic.Int32
	commitBoundary                          atomic.Bool
	status                                  int
	accepted, forwarded                     bool
	responseEnded                           time.Time
}

type watchNativeRegistrations struct {
	mu       sync.Mutex
	attempts []*watchNativeRegistrationAttempt
}

type watchNativeRegistrationEvent struct {
	Correlation, Runner, Owner, RequestHash string
	Started, ResponseEnded                  time.Time
	Status                                  int
	Accepted, Forwarded                     bool
	Deadlines                               int
}

type watchNativeProcessEntry struct {
	At            time.Time
	Message, Code string
	Run           string
	Fence         int64
}

type watchNativeProcessLog struct {
	Path    string
	Entries []watchNativeProcessEntry
}

type watchNativeRegistrationEvidence struct {
	Failed               watchNativeRegistrationEvent
	Attempts             []watchNativeRegistrationEvent
	Processes            []watchNativeProcessLog
	Run                  watch.Run
	Runner               watch.Runner
	ExpectedScope        watch.Scope
	ExpectedCapabilities []string
	Bound                time.Duration
}

type watchNativeRegistrationProof struct {
	Correlation           string `json:"correlation"`
	RunnerID              string `json:"runnerID"`
	Owner                 string `json:"owner"`
	RequestHash           string `json:"requestHash"`
	Deadlines             int    `json:"deadlines"`
	Attempts              int    `json:"attempts"`
	RegisterAccepted      bool   `json:"registerAccepted"`
	ProcessBound          bool   `json:"processBound"`
	RunID                 string `json:"runID"`
	Fence                 int64  `json:"fence"`
	ClaimBeforeCompletion bool   `json:"claimBeforeCompletion"`
	RunnerRowMatched      bool   `json:"runnerRowMatched"`
	RegisterEndMS         int64  `json:"registerEndMS"`
	RecoveryMS            int64  `json:"recoveryMS"`
	BoundMS               int64  `json:"boundMS"`
	Verified              bool   `json:"verified"`
}

func (f *watchNativeFixture) registrationState() *watchNativeRegistrations {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.registrations == nil {
		f.registrations = &watchNativeRegistrations{}
	}
	return f.registrations
}

// The exact bounded body is hashed, then restored untouched. Neither the body nor
// the bearer token is retained or logged. Direct fixture calls are not OS runners
// and never enter the process-correlated proof.
func (f *watchNativeFixture) observeRegistration(w http.ResponseWriter, r *http.Request, handler http.Handler) bool {
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/runner/register") || r.Header.Get("Watch-Native-Fixture-Direct") != "" {
		return false
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		f.t.Error("registration fixture could not read bounded request")
		http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	s := f.completionState()
	s.mu.Lock()
	issuer := s.runners[watchNativeHash(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))]
	s.mu.Unlock()
	if issuer.Runner == "" {
		// Unknown credentials retain the real transport's denial and can never
		// acquire a recovery proof through request-controlled identity.
		handler.ServeHTTP(w, r)
		return true
	}
	a := &watchNativeRegistrationAttempt{
		runner: issuer.Runner, owner: issuer.Owner, scope: issuer.Scope,
		capabilities: append([]string(nil), issuer.Capabilities...),
		requestHash:  watchNativeHash(raw), started: time.Now(),
	}
	a.correlation = watchNativeHash([]string{a.runner, a.owner, a.requestHash, fmt.Sprint(a.started.UnixNano())})
	r = r.WithContext(context.WithValue(r.Context(), watchNativeRegistrationContext{}, a))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, r)
	accepted := false
	if response.Code == http.StatusOK {
		var result struct {
			OK bool `json:"ok"`
		}
		accepted = json.Unmarshal(response.Body.Bytes(), &result) == nil && result.OK
	}
	for key, values := range response.Header() {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	w.WriteHeader(response.Code)
	_, writeErr := w.Write(response.Body.Bytes())
	forwarded := response.Code == http.StatusOK && writeErr == nil && r.Context().Err() == nil
	state := f.registrationState()
	state.mu.Lock()
	a.status, a.accepted, a.responseEnded, a.forwarded = response.Code, accepted, time.Now(), forwarded
	state.attempts = append(state.attempts, a)
	state.mu.Unlock()
	return true
}

// Only the actual RegisterRunner SDK commit/retry stage may correlate a deadline.
// Authorization, source-read and other callback deadlines remain unclassified.
func watchNativeRegistrationError(ctx context.Context, err error, functions []string) (string, bool) {
	a, _ := ctx.Value(watchNativeRegistrationContext{}).(*watchNativeRegistrationAttempt)
	if a == nil {
		return "none", false
	}
	register := false
	for _, name := range functions {
		register = register || strings.HasSuffix(name, "(*Store).RegisterRunner")
	}
	register = register && a.commitBoundary.Load()
	if status.Code(err) == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
		kind := int32(2)
		if register {
			kind = 1
			a.deadlineEvents.Add(1)
		}
		a.deadline.Store(kind)
	}
	if !register {
		return "none", false
	}
	return a.correlation, true
}

func watchNativeRegistrationSuccess(failed watchNativeRegistrationEvent, attempts []watchNativeRegistrationEvent) (watchNativeRegistrationEvent, bool) {
	var success watchNativeRegistrationEvent
	found := false
	for _, a := range attempts {
		if a.Runner != failed.Runner || a.Owner != failed.Owner || a.RequestHash != failed.RequestHash {
			continue
		}
		if !a.Accepted || !a.Forwarded || a.Status != http.StatusOK || a.Started.Before(failed.ResponseEnded) {
			continue
		}
		if !found || a.Started.Before(success.Started) {
			success, found = a, true
		}
	}
	return success, found
}

func watchNativeRegistrationAttemptCount(failed, success watchNativeRegistrationEvent, attempts []watchNativeRegistrationEvent) int {
	count := 0
	for _, a := range attempts {
		if a.Runner == failed.Runner && a.Owner == failed.Owner && a.RequestHash == failed.RequestHash && !a.Started.Before(failed.Started) && !a.Started.After(success.Started) {
			count++
		}
	}
	return count
}

// The failure warning is written by the one actual OS process whose registration
// request was rejected; exactly one such process may be bound to the deadline.
func watchNativeRegistrationProcess(failed watchNativeRegistrationEvent, processes []watchNativeProcessLog) (watchNativeProcessLog, bool) {
	var bound watchNativeProcessLog
	found, ambiguous := false, false
	// The client logs its unavailable warning as soon as the rejected response
	// arrives; a later retry's warning must not be attributed to this failure.
	windowEnd := failed.ResponseEnded.Add(2 * time.Second)
	for _, process := range processes {
		matches := 0
		for _, entry := range process.Entries {
			if entry.Message == "watch_coordinator_unavailable" && entry.Code == "REGISTRATION_UNAVAILABLE" && !entry.At.Before(failed.Started) && !entry.At.After(windowEnd) {
				matches++
			}
		}
		if matches == 0 {
			continue
		}
		if found || matches > 1 {
			ambiguous = true
			continue
		}
		bound, found = process, true
	}
	if ambiguous || !found {
		return watchNativeProcessLog{}, false
	}
	return bound, true
}

func watchNativeRegistrationCompletion(process watchNativeProcessLog, after time.Time) (claim, completion watchNativeProcessEntry, ok bool) {
	for i, candidate := range process.Entries {
		if candidate.Message != "watch_job_claimed" || candidate.At.Before(after) {
			continue
		}
		for _, done := range process.Entries[i+1:] {
			if done.Message == "watch_job_completed" && done.Run == candidate.Run && done.Fence == candidate.Fence && !done.At.Before(candidate.At) {
				if !ok || candidate.At.Before(claim.At) {
					claim, completion, ok = candidate, done, true
				}
				break
			}
		}
	}
	return
}

func sameWatchNativeCapabilities(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func watchNativeRegistrationProofFor(e watchNativeRegistrationEvidence) (watchNativeRegistrationProof, error) {
	var proof watchNativeRegistrationProof
	if e.Failed.Deadlines < 1 {
		return proof, errors.New("registration failure lacks a verified SDK commit/retry deadline")
	}
	success, found := watchNativeRegistrationSuccess(e.Failed, e.Attempts)
	if !found {
		return proof, errors.New("the same exact registration never succeeded after the deadline")
	}
	attempts := watchNativeRegistrationAttemptCount(e.Failed, success, e.Attempts)
	if attempts < 2 || attempts > 10 {
		return proof, fmt.Errorf("registration retry count %d is outside the existing client cadence", attempts)
	}
	process, found := watchNativeRegistrationProcess(e.Failed, e.Processes)
	if !found {
		return proof, errors.New("registration failure process is not uniquely bound")
	}
	// The unique per-process log must describe exactly one OS process lifetime
	// that began before the rejected registration request.
	lifetimes := 0
	for _, entry := range process.Entries {
		if entry.Message == "watch_runner_started" && !entry.At.After(e.Failed.Started) {
			lifetimes++
		}
	}
	if lifetimes != 1 {
		return proof, errors.New("registration failure process lifetime is not unique")
	}
	claim, completion, found := watchNativeRegistrationCompletion(process, success.ResponseEnded)
	if !found {
		return proof, errors.New("the same OS process did not claim and complete work after the recovered registration")
	}
	run := e.Run
	if run.ID != claim.Run || run.Fence != claim.Fence || run.State != "completed" ||
		run.RunnerID != e.Failed.Runner || run.Scope != e.ExpectedScope || run.ExecutionStatus == "" ||
		run.FinishedAt.IsZero() || run.FinishedAt.Before(claim.At) {
		return proof, errors.New("durable run does not match the recovered registration process")
	}
	row := e.Runner
	if row.ID != e.Failed.Runner || row.Scope != e.ExpectedScope || !sameWatchNativeCapabilities(row.Capabilities, e.ExpectedCapabilities) ||
		row.LastSeen.IsZero() || row.LastSeen.Before(e.Failed.Started) || row.LastSeen.Before(success.Started) {
		return proof, errors.New("durable runner row does not match the trusted registration identity, scope and capabilities")
	}
	boundMS := e.Bound.Milliseconds()
	registerEndMS := success.ResponseEnded.Sub(e.Failed.Started).Milliseconds()
	recoveryMS := completion.At.Sub(e.Failed.Started).Milliseconds()
	if boundMS <= 0 || registerEndMS < 0 || recoveryMS < registerEndMS || recoveryMS > boundMS {
		return proof, errors.New("registration recovery exceeded the existing fixture wait")
	}
	proof = watchNativeRegistrationProof{
		Correlation: e.Failed.Correlation, RunnerID: e.Failed.Runner, Owner: e.Failed.Owner,
		RequestHash: e.Failed.RequestHash, Deadlines: e.Failed.Deadlines, Attempts: attempts,
		RegisterAccepted: success.Accepted && success.Forwarded, ProcessBound: true,
		RunID: run.ID, Fence: run.Fence, ClaimBeforeCompletion: !completion.At.Before(claim.At) && !claim.At.Before(success.ResponseEnded),
		RunnerRowMatched: true, RegisterEndMS: registerEndMS, RecoveryMS: recoveryMS,
		BoundMS: boundMS, Verified: true,
	}
	return proof, nil
}

func (f *watchNativeFixture) registrationProcessLogs(owner string) []watchNativeProcessLog {
	paths, _ := filepath.Glob(filepath.Join(f.dir, owner, "runner-*.log"))
	logs := make([]watchNativeProcessLog, 0, len(paths))
	for _, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			continue
		}
		log := watchNativeProcessLog{Path: path}
		scanner := bufio.NewScanner(io.LimitReader(file, 1<<20))
		for scanner.Scan() {
			var entry struct {
				Time    string `json:"time"`
				Message string `json:"msg"`
				Code    string `json:"code"`
				Run     string `json:"run"`
				Fence   int64  `json:"fence"`
			}
			if json.Unmarshal(scanner.Bytes(), &entry) != nil {
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, entry.Time)
			if err != nil {
				continue
			}
			log.Entries = append(log.Entries, watchNativeProcessEntry{At: at, Message: entry.Message, Code: entry.Code, Run: entry.Run, Fence: entry.Fence})
		}
		_ = file.Close()
		if scanner.Err() == nil {
			logs = append(logs, log)
		}
	}
	return logs
}

func (f *watchNativeFixture) registrationRunnerRow(ctx context.Context, id string) (watch.Runner, error) {
	rows, err := f.client.CollectionGroup("dt_watch_runners").Where("resource", "==", id).Limit(2).Documents(ctx).GetAll()
	if err != nil {
		return watch.Runner{}, errors.New("native runner row proof read failed")
	}
	values, err := nativePayload[watch.Runner](rows)
	if err != nil || len(values) != 1 || values[0].ID != id {
		return watch.Runner{}, errors.New("native runner row proof is not unique")
	}
	return values[0], nil
}

func (f *watchNativeFixture) registrationEvidence(failed *watchNativeRegistrationAttempt) (watchNativeRegistrationEvidence, bool) {
	state := f.registrationState()
	state.mu.Lock()
	attempts := make([]watchNativeRegistrationEvent, 0, len(state.attempts))
	var failedEvent watchNativeRegistrationEvent
	for _, a := range state.attempts {
		event := watchNativeRegistrationEvent{
			Correlation: a.correlation, Runner: a.runner, Owner: a.owner, RequestHash: a.requestHash,
			Started: a.started, ResponseEnded: a.responseEnded, Status: a.status,
			Accepted: a.accepted, Forwarded: a.forwarded, Deadlines: int(a.deadlineEvents.Load()),
		}
		attempts = append(attempts, event)
		if a == failed {
			failedEvent = event
		}
	}
	state.mu.Unlock()
	success, found := watchNativeRegistrationSuccess(failedEvent, attempts)
	if !found {
		return watchNativeRegistrationEvidence{}, false
	}
	processes := f.registrationProcessLogs(failed.owner)
	process, found := watchNativeRegistrationProcess(failedEvent, processes)
	if !found {
		return watchNativeRegistrationEvidence{}, false
	}
	claim, _, found := watchNativeRegistrationCompletion(process, success.ResponseEnded)
	if !found {
		return watchNativeRegistrationEvidence{}, false
	}
	run, err := f.completionRun(f.ctx, claim.Run)
	if err != nil {
		return watchNativeRegistrationEvidence{}, false
	}
	row, err := f.registrationRunnerRow(f.ctx, failed.runner)
	if err != nil {
		return watchNativeRegistrationEvidence{}, false
	}
	return watchNativeRegistrationEvidence{
		Failed: failedEvent, Attempts: attempts, Processes: processes, Run: run, Runner: row,
		ExpectedScope: failed.scope, ExpectedCapabilities: append([]string(nil), failed.capabilities...),
		Bound: watchNativeRegistrationBound,
	}, true
}

func (f *watchNativeFixture) registrationObservedRunners() []string {
	state := f.registrationState()
	state.mu.Lock()
	defer state.mu.Unlock()
	seen := map[string]bool{}
	for _, a := range state.attempts {
		seen[a.owner] = true
	}
	owners := make([]string, 0, len(seen))
	for owner := range seen {
		owners = append(owners, owner)
	}
	sort.Strings(owners)
	return owners
}

func (f *watchNativeFixture) verifyRegistrationRecoveries() []watchNativeRegistrationProof {
	f.t.Helper()
	state := f.registrationState()
	state.mu.Lock()
	failures := make([]*watchNativeRegistrationAttempt, 0)
	for _, a := range state.attempts {
		switch a.deadline.Load() {
		case 0:
		case 1:
			failures = append(failures, a)
		default:
			state.mu.Unlock()
			f.t.Fatal("registration deadline outside the actual RegisterRunner SDK commit/retry stage cannot acquire recovery proof")
		}
	}
	state.mu.Unlock()
	sort.Slice(failures, func(i, j int) bool { return failures[i].started.Before(failures[j].started) })
	proofs := []watchNativeRegistrationProof{}
	for _, failed := range failures {
		reported := false
		f.wait("exact same-process registration recovery within the existing fixture wait", func() bool {
			evidence, ready := f.registrationEvidence(failed)
			if !ready {
				return false
			}
			if _, err := watchNativeRegistrationProofFor(evidence); err != nil {
				if !reported {
					f.t.Logf("WATCH_NATIVE_REGISTRATION_PENDING %v", err)
					reported = true
				}
				return false
			}
			return true
		})
		evidence, ready := f.registrationEvidence(failed)
		if !ready {
			f.t.Fatal("registration recovery evidence disappeared after the existing wait")
		}
		proof, err := watchNativeRegistrationProofFor(evidence)
		if err != nil {
			f.t.Fatalf("registration recovery proof: %v", err)
		}
		f.t.Logf("WATCH_NATIVE_REGISTRATION correlation=%s runner=%s run=%s fence=%d attempts=%d deadlines=%d registerEndMS=%d recoveryMS=%d", proof.Correlation, proof.RunnerID, proof.RunID, proof.Fence, proof.Attempts, proof.Deadlines, proof.RegisterEndMS, proof.RecoveryMS)
		proofs = append(proofs, proof)
	}
	return proofs
}

func TestWatchNativeRegistrationDeadlineRequiresActualRegisterRunnerCommit(t *testing.T) {
	const registerFrame = "github.com/datatug/datatug-cli/pkg/watch.(*Store).RegisterRunner"
	const foreignFrame = "github.com/datatug/backend/facade4datatug.(*CloudWatchService).ForRunner"
	for _, tc := range []struct {
		name           string
		attempt        bool
		boundary       bool
		functions      []string
		wantCorrelated bool
		wantKind       int32
	}{
		{"commit-boundary", true, true, []string{registerFrame}, true, 1},
		{"callback-deadline", true, false, []string{registerFrame}, false, 2},
		{"authorization-deadline", true, true, []string{foreignFrame}, false, 2},
		{"uncorrelated-deadline", false, true, []string{registerFrame}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &watchNativeRegistrationAttempt{correlation: strings.Repeat("c", 64)}
			if tc.boundary {
				a.commitBoundary.Store(true)
			}
			ctx := context.Background()
			if tc.attempt {
				ctx = context.WithValue(ctx, watchNativeRegistrationContext{}, a)
			}
			correlation, correlated := watchNativeRegistrationError(ctx, status.Error(codes.DeadlineExceeded, "fixture"), tc.functions)
			if correlated != tc.wantCorrelated || a.deadline.Load() != tc.wantKind {
				t.Fatalf("registration deadline classification correlated=%t kind=%d", correlated, a.deadline.Load())
			}
			if tc.wantCorrelated && correlation != a.correlation || !tc.wantCorrelated && correlation != "none" {
				t.Fatal("registration deadline correlation did not match its classification")
			}
			if tc.wantKind == 1 && a.deadlineEvents.Load() != 1 {
				t.Fatal("commit-boundary deadline was not counted exactly once")
			}
		})
	}
	a := &watchNativeRegistrationAttempt{correlation: strings.Repeat("d", 64)}
	a.commitBoundary.Store(true)
	ctx := context.WithValue(context.Background(), watchNativeRegistrationContext{}, a)
	if correlation, correlated := watchNativeRegistrationError(ctx, errors.New("registration unavailable"), []string{registerFrame}); !correlated || correlation != a.correlation {
		t.Fatal("non-deadline RegisterRunner error lost its caller correlation")
	}
	if a.deadline.Load() != 0 || a.deadlineEvents.Load() != 0 {
		t.Fatal("non-deadline RegisterRunner error acquired deadline proof")
	}
}

func watchNativeRegistrationTestEvidence() watchNativeRegistrationEvidence {
	const runner = "4b72cc78d13b131baee86f3898444725"
	scope := watch.Scope{Namespace: "space", Project: "project", Environment: "uat"}
	start := time.Date(2026, 10, 24, 15, 10, 5, 0, time.UTC)
	requestHash := strings.Repeat("a", 64)
	runID := strings.Repeat("b", 64)
	failed := watchNativeRegistrationEvent{
		Correlation: strings.Repeat("c", 64), Runner: runner, Owner: "bob", RequestHash: requestHash,
		Started: start, ResponseEnded: start.Add(10 * time.Second), Status: http.StatusServiceUnavailable, Deadlines: 1,
	}
	retry := watchNativeRegistrationEvent{
		Correlation: strings.Repeat("d", 64), Runner: runner, Owner: "bob", RequestHash: requestHash,
		Started: start.Add(15 * time.Second), ResponseEnded: start.Add(15*time.Second + 40*time.Millisecond), Status: http.StatusOK, Accepted: true, Forwarded: true,
	}
	claimed := start.Add(19 * time.Second)
	completed := start.Add(19*time.Second + 200*time.Millisecond)
	return watchNativeRegistrationEvidence{
		Failed:   failed,
		Attempts: []watchNativeRegistrationEvent{failed, retry},
		Processes: []watchNativeProcessLog{{Path: "/private/tmp/bob/runner-1.log", Entries: []watchNativeProcessEntry{
			{At: start, Message: "watch_runner_started"},
			{At: start.Add(10*time.Second + 10*time.Millisecond), Message: "watch_coordinator_unavailable", Code: "REGISTRATION_UNAVAILABLE"},
			{At: claimed, Message: "watch_job_claimed", Run: runID, Fence: 1},
			{At: completed, Message: "watch_job_completed", Run: runID, Fence: 1},
		}}},
		Run: watch.Run{Scope: scope, ID: runID, WatchID: "shared-assignment", State: "completed", RunnerID: runner, Fence: 1,
			ExecutionStatus: "completed", Outcome: "pass", FinishedAt: completed.Add(-50 * time.Millisecond)},
		Runner:               watch.Runner{Scope: scope, ID: runner, Capabilities: []string{}, LastSeen: retry.ResponseEnded},
		ExpectedScope:        scope,
		ExpectedCapabilities: nil,
		Bound:                watchNativeRegistrationBound,
	}
}

func TestWatchNativeRegistrationProofRejectsUncorrelatedEvidence(t *testing.T) {
	if _, err := watchNativeRegistrationProofFor(watchNativeRegistrationTestEvidence()); err != nil {
		t.Fatalf("focused registration evidence rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*watchNativeRegistrationEvidence)
	}{
		{"missing", func(e *watchNativeRegistrationEvidence) { e.Attempts = e.Attempts[:1] }},
		{"wrongscope", func(e *watchNativeRegistrationEvidence) { e.Runner.Namespace = "other-space" }},
		{"wrongcapabilities", func(e *watchNativeRegistrationEvidence) { e.Runner.Capabilities = []string{"shell"} }},
		{"wrongprocess", func(e *watchNativeRegistrationEvidence) {
			e.Processes = append(e.Processes, watchNativeProcessLog{Path: "/private/tmp/bob/runner-2.log", Entries: append([]watchNativeProcessEntry(nil), e.Processes[0].Entries[2:]...)})
			e.Processes[0].Entries = e.Processes[0].Entries[:2]
		}},
		{"unrecovered", func(e *watchNativeRegistrationEvidence) { e.Processes[0].Entries = e.Processes[0].Entries[:2] }},
		{"overbound", func(e *watchNativeRegistrationEvidence) {
			e.Processes[0].Entries[3].At = e.Failed.Started.Add(watchNativeRegistrationBound + time.Second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evidence := watchNativeRegistrationTestEvidence()
			tc.mutate(&evidence)
			if _, err := watchNativeRegistrationProofFor(evidence); err == nil {
				t.Fatal("uncorrelated registration evidence acquired proof")
			}
		})
	}
}
