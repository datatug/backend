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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/datatug/datatug-cli/pkg/watch"
)

// Baseline readiness is not a product mutation: every read is for a run the
// coordinator already persisted. Slowing only this one gate from the generic
// 100ms wait to 500ms keeps the same 50s proof window while removing most of the
// repeated read-only transactions a still-pending owner used to cause.
const (
	watchNativeBaselinePoll  = 500 * time.Millisecond
	watchNativeBaselineBound = 50 * time.Second
)

type watchNativeBaselineItem struct{ User, ID string }

// watchNativeBaselineReady is the monotonic baseline condition the readiness
// gate always used: any completed run with a fail outcome in the actual HTTP
// Check history. A verified baseline is remembered rather than re-derived.
func watchNativeBaselineReady(runs []watch.Run) bool {
	for _, run := range runs {
		if run.ExecutionStatus == "completed" && run.Outcome == "fail" {
			return true
		}
	}
	return false
}

// watchNativeBaselines polls each owner that has not yet proved its baseline and
// remembers every verified baseline, so a known owner is never re-read while
// another owner is still pending. Evidence is never revoked: the gate only needs
// one completed fail run per owner.
//
// The bound is checked explicitly instead of being inferred from the timer,
// because a synchronous fetch can block well past the bound and then report
// readiness. A read that starts or finishes after the deadline, or after the
// context was cancelled, is never accepted: it returns an error instead of
// proving the baseline.
func watchNativeBaselines(ctx context.Context, items []watchNativeBaselineItem, fetch func(watchNativeBaselineItem) bool, poll, bound time.Duration) (map[watchNativeBaselineItem]bool, error) {
	known := make(map[watchNativeBaselineItem]bool, len(items))
	deadline := time.Now().Add(bound)
	timeout := time.NewTimer(bound)
	defer timeout.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	// expired is consulted before every read and again before any result is
	// accepted, so an overrunning fetch cannot outlive the bound and still count.
	expired := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("baseline readiness exceeded %s", bound)
		}
		return nil
	}
	for {
		pending := 0
		for _, item := range items {
			if known[item] {
				continue
			}
			if err := expired(); err != nil {
				return known, err
			}
			ready := fetch(item)
			if err := expired(); err != nil {
				return known, err
			}
			if ready {
				known[item] = true
				continue
			}
			pending++
		}
		if pending == 0 {
			if err := expired(); err != nil {
				return known, err
			}
			return known, nil
		}
		select {
		case <-ctx.Done():
			return known, ctx.Err()
		case <-timeout.C:
			return known, fmt.Errorf("baseline readiness exceeded %s", bound)
		case <-ticker.C:
		}
	}
}

// waitForBaselines keeps the original failure diagnosis and deadline while the
// actual HTTP Check proof stays per owner.
func (f *watchNativeFixture) waitForBaselines(items []watchNativeBaselineItem) {
	f.t.Helper()
	_, err := watchNativeBaselines(f.ctx, items, func(item watchNativeBaselineItem) bool {
		return watchNativeBaselineReady(f.runs(item.User, item.ID))
	}, watchNativeBaselinePoll, watchNativeBaselineBound)
	if err == nil {
		return
	}
	if f.ctx.Err() != nil {
		f.t.Fatal(f.ctx.Err())
	}
	for _, item := range items {
		f.t.Logf("latest %s runs: %+v", item.User, f.runs(item.User, item.ID))
	}
	f.t.Fatal("timed out: three independent real Check baselines")
}

// The sanitized process artifact is bounded and deliberately allowlisted. Raw
// runner logs, stderr, error strings, tokens, bodies, SQL, credentials, source
// parameters and configuration never cross into the uploaded evidence; only the
// whitelisted tokens below do.
const (
	watchNativeProcessEventsFile    = "process-events.json"
	watchNativeProcessEventsVersion = 1
	watchNativeProcessLogReadBound  = 1 << 20
	watchNativeProcessEventsBound   = 2048
)

var watchNativeProcessOwners = []string{"alice", "bob", "carol"}

// Messages the pinned CLI source can write for the daemon/runner journey.
var watchNativeProcessMessages = map[string]bool{
	"watch_coordinator_started":     true,
	"watch_runner_started":          true,
	"watch_daemon_stopped":          true,
	"watch_coordinator_unavailable": true,
	"watch_job_claimed":             true,
	"watch_job_unacknowledged":      true,
	"watch_job_completed":           true,
	"watch_reconcile_failed":        true,
	"watch_delivery_claim_failed":   true,
	"watch_delivery_ack_failed":     true,
	"watch_telegram_unavailable":    true,
}

// Code tokens the pinned CLI source can attach to a recognized message.
var watchNativeProcessCodes = map[string]bool{
	"REGISTRATION_UNAVAILABLE":         true,
	"LEASE_OR_COORDINATOR_UNAVAILABLE": true,
	"STORAGE_UNAVAILABLE":              true,
	"PROVIDER_OR_LEASE_UNAVAILABLE":    true,
}

type watchNativeProcessEvent struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
	Run     string    `json:"run,omitempty"`
	Fence   int64     `json:"fence,omitempty"`
	Code    string    `json:"code,omitempty"`
}

type watchNativeProcessLogEvidence struct {
	Owner      string                    `json:"owner"`
	Process    string                    `json:"process"`
	ExitStatus *int                      `json:"exitStatus,omitempty"`
	Truncated  bool                      `json:"truncated"`
	Events     []watchNativeProcessEvent `json:"events"`
}

type watchNativeProcessEvents struct {
	Version         int                             `json:"version"`
	GeneratedAt     time.Time                       `json:"generatedAt"`
	Owners          []string                        `json:"owners"`
	Processes       []watchNativeProcessLogEvidence `json:"processes"`
	EventCount      int                             `json:"eventCount"`
	RejectedLines   int                             `json:"rejectedLines"`
	TruncatedEvents int                             `json:"truncatedEvents"`
	EventLimit      int                             `json:"eventLimit"`
	Truncated       bool                            `json:"truncated"`
	// Optional local diagnostic projection. It is observation-only, carries no
	// acceptance signal and never replaces receipt.json or the proof logs.
	RegistrationObservation *watchNativeRegistrationObservationSection `json:"registrationObservation,omitempty"`
}

func watchNativeProcessOwnerAllowed(owner string) bool {
	for _, allowed := range watchNativeProcessOwners {
		if owner == allowed {
			return true
		}
	}
	return false
}

func watchNativeProcessRunAllowed(run string) bool {
	if len(run) != 64 {
		return false
	}
	for _, char := range run {
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f') {
			return false
		}
	}
	return true
}

// The process ID is an opaque digest of the unique per-process log path: it
// correlates events without exposing a temporary path.
func watchNativeProcessOpaqueID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:8])
}

// Only whitelisted JSON fields survive; unknown keys are never decoded into the
// exported shape, and an unrecognized message or unusable timestamp drops the
// whole line.
func watchNativeSanitizeProcessLine(line []byte) (watchNativeProcessEvent, bool) {
	var raw struct {
		Time  string `json:"time"`
		Msg   string `json:"msg"`
		Code  string `json:"code"`
		Run   string `json:"run"`
		Fence int64  `json:"fence"`
	}
	if json.Unmarshal(line, &raw) != nil || !watchNativeProcessMessages[raw.Msg] {
		return watchNativeProcessEvent{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, raw.Time)
	if err != nil {
		return watchNativeProcessEvent{}, false
	}
	event := watchNativeProcessEvent{At: at.UTC(), Message: raw.Msg}
	if watchNativeProcessRunAllowed(raw.Run) {
		event.Run = raw.Run
	}
	if raw.Fence > 0 {
		event.Fence = raw.Fence
	}
	if watchNativeProcessCodes[raw.Code] {
		event.Code = raw.Code
	}
	return event, true
}

func watchNativeSanitizeProcessLog(path, owner string, exit *int, limit int) (watchNativeProcessLogEvidence, int, int) {
	evidence := watchNativeProcessLogEvidence{
		Owner: owner, Process: watchNativeProcessOpaqueID(path), ExitStatus: exit,
		Events: []watchNativeProcessEvent{},
	}
	file, err := os.Open(path)
	if err != nil {
		return evidence, 0, 0
	}
	defer func() { _ = file.Close() }()
	if info, statErr := file.Stat(); statErr == nil && info.Size() > watchNativeProcessLogReadBound {
		evidence.Truncated = true
	}
	scanner := bufio.NewScanner(io.LimitReader(file, watchNativeProcessLogReadBound))
	scanner.Buffer(nil, watchNativeProcessLogReadBound)
	rejected, dropped := 0, 0
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		event, ok := watchNativeSanitizeProcessLine(scanner.Bytes())
		if !ok {
			rejected++
			continue
		}
		if len(evidence.Events) >= limit {
			dropped++
			continue
		}
		evidence.Events = append(evidence.Events, event)
	}
	if scanner.Err() != nil {
		evidence.Truncated = true
	}
	return evidence, rejected, dropped
}

// watchNativeSanitizedProcessEvents reads only allowlisted owners and returns
// the bounded, ordered warning/claim/lease/completion trail.
func watchNativeSanitizedProcessEvents(dir string, owners []string, exitStatus map[string]int, bound int) watchNativeProcessEvents {
	evidence := watchNativeProcessEvents{
		Version: watchNativeProcessEventsVersion, GeneratedAt: time.Now().UTC(),
		Owners: []string{}, Processes: []watchNativeProcessLogEvidence{}, EventLimit: bound,
	}
	if bound < 0 {
		bound = 0
	}
	for _, owner := range owners {
		if !watchNativeProcessOwnerAllowed(owner) {
			continue
		}
		evidence.Owners = append(evidence.Owners, owner)
		paths, _ := filepath.Glob(filepath.Join(dir, owner, "runner-*.log"))
		for _, path := range paths {
			remaining := bound - evidence.EventCount
			if remaining < 0 {
				remaining = 0
			}
			var exit *int
			if code, ok := exitStatus[path]; ok {
				value := code
				exit = &value
			}
			process, rejected, dropped := watchNativeSanitizeProcessLog(path, owner, exit, remaining)
			if dropped > 0 {
				process.Truncated = true
			}
			evidence.Processes = append(evidence.Processes, process)
			evidence.EventCount += len(process.Events)
			evidence.RejectedLines += rejected
			evidence.TruncatedEvents += dropped
			if process.Truncated {
				evidence.Truncated = true
			}
		}
	}
	return evidence
}

func (f *watchNativeFixture) recordExit(command *exec.Cmd, log *os.File) {
	if command == nil || log == nil || command.ProcessState == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exits == nil {
		f.exits = map[string]int{}
	}
	f.exits[log.Name()] = command.ProcessState.ExitCode()
}

// watchNativeRegistrationObservationBytes measures the section exactly as the
// existing artifact encodes it: writeProcessEvents marshals the containing
// object with json.MarshalIndent, so the subsection sits one level deeper and
// every line after the first gains two spaces. Measuring compact JSON would
// understate the written bytes and make the bound unreachable.
func watchNativeRegistrationObservationBytes(section *watchNativeRegistrationObservationSection) (int, error) {
	data, err := json.MarshalIndent(section, "", "  ")
	if err != nil {
		return 0, err
	}
	return len(data) + 2*bytes.Count(data, []byte("\n")), nil
}

// watchNativeBoundRegistrationObservation enforces the local 96KiB artifact
// bound on the section's actual indented representation by dropping projected
// entries only. It drops the oldest projected entries first so recent diagnostic
// evidence survives, counts artifact drops separately from live capture drops,
// never touches the scalar latest failed snapshot, and reports an error-type
// label rather than any retained bytes. It never drops or alters a request or a
// proof decision.
func watchNativeBoundRegistrationObservation(section *watchNativeRegistrationObservationSection) *watchNativeRegistrationObservationSection {
	if section == nil {
		return nil
	}
	section.Truncated = false
	section.Reason = ""
	section.ArtifactDroppedRequests = 0
	section.ArtifactDroppedFailedProofs = 0
	for {
		size, err := watchNativeRegistrationObservationBytes(section)
		if err != nil {
			section.Truncated = true
			section.Reason = "encode_error"
			section.Requests = nil
			section.RequestCount = 0
			section.FailedProofs = nil
			section.FailedCount = 0
			return section
		}
		if size <= watchNativeObservationArtifactLimit {
			return section
		}
		section.Truncated = true
		section.Reason = "artifact_bound"
		if len(section.Requests) > 0 {
			section.Requests = section.Requests[1:]
			section.RequestCount = len(section.Requests)
			section.ArtifactDroppedRequests++
			continue
		}
		if len(section.FailedProofs) > 0 {
			section.FailedProofs = section.FailedProofs[1:]
			section.FailedCount = len(section.FailedProofs)
			section.ArtifactDroppedFailedProofs++
			continue
		}
		return section
	}
}

// writeProcessEvents is registered as test cleanup so it also runs after a
// t.Fatal and after the owned processes were stopped and their logs closed. It
// reports only a local error type, never raw process content.
func (f *watchNativeFixture) writeProcessEvents() {
	if f.dir == "" {
		return
	}
	f.mu.Lock()
	exitStatus := make(map[string]int, len(f.exits))
	for path, code := range f.exits {
		exitStatus[path] = code
	}
	registrations := f.registrations
	f.mu.Unlock()
	evidence := watchNativeSanitizedProcessEvents(f.dir, watchNativeProcessOwners, exitStatus, watchNativeProcessEventsBound)
	if registrations != nil {
		section := watchNativeBoundRegistrationObservation(registrations.observationSnapshot())
		if section != nil {
			section.JourneyFailed = f.t.Failed()
			evidence.RegistrationObservation = section
			if section.JourneyFailed && section.LatestFailedProof != nil {
				f.t.Logf("WATCH_NATIVE_REGISTRATION_FAILED_PROOF %s", section.LatestFailedProof.summary())
			}
		}
	}
	data, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		f.t.Errorf("watch native process events could not be encoded: %T", err)
		return
	}
	if err = os.WriteFile(filepath.Join(f.dir, watchNativeProcessEventsFile), data, 0600); err != nil {
		f.t.Errorf("watch native process events could not be written: %T", err)
	}
}

func TestWatchNativeBaselineReadinessRemembersVerifiedOwners(t *testing.T) {
	items := []watchNativeBaselineItem{
		{"alice", "alice-assignment"},
		{"bob", "shared-assignment"},
		{"carol", "carol-assignment"},
	}
	reads := map[string]int{}
	fetch := func(item watchNativeBaselineItem) bool {
		reads[item.User]++
		switch item.User {
		case "alice":
			// Known after the first read; a non-caching loop would see false.
			return reads[item.User] == 1
		case "bob":
			return reads[item.User] >= 2
		default:
			return true
		}
	}
	known, err := watchNativeBaselines(context.Background(), items, fetch, 2*time.Millisecond, 2*time.Second)
	if err != nil {
		t.Fatalf("baseline readiness: %v", err)
	}
	if reads["alice"] != 1 || reads["carol"] != 1 {
		t.Fatalf("verified baseline owners were re-read: %v", reads)
	}
	if reads["bob"] < 2 {
		t.Fatalf("pending owner was not polled until ready: %v", reads)
	}
	for _, item := range items {
		if !known[item] {
			t.Fatalf("baseline owner %s was not remembered", item.User)
		}
	}
}

func TestWatchNativeBaselineReadinessHonoursBound(t *testing.T) {
	items := []watchNativeBaselineItem{{"alice", "alice-assignment"}}
	if _, err := watchNativeBaselines(context.Background(), items, func(watchNativeBaselineItem) bool { return false }, 2*time.Millisecond, 25*time.Millisecond); err == nil {
		t.Fatal("unready baseline exceeded its bound without an error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := watchNativeBaselines(ctx, items, func(watchNativeBaselineItem) bool { return false }, time.Millisecond, time.Second); err == nil {
		t.Fatal("cancelled baseline readiness did not return the context error")
	}
}

// A synchronous fetch can outlive the bound and only then report readiness.
// That late success is not proof: it must be rejected rather than accepted just
// because the pending count reached zero.
func TestWatchNativeBaselineReadinessRejectsLateSuccess(t *testing.T) {
	bound := 20 * time.Millisecond
	item := watchNativeBaselineItem{"alice", "alice-assignment"}
	fetch := func(watchNativeBaselineItem) bool {
		// Sleep well past the bound, then claim success.
		time.Sleep(bound + 40*time.Millisecond)
		return true
	}
	known, err := watchNativeBaselines(context.Background(), []watchNativeBaselineItem{item}, fetch, time.Millisecond, bound)
	if err == nil {
		t.Fatal("success that arrived after the bound was accepted as proof")
	}
	if known[item] {
		t.Fatal("late success was cached as a verified baseline")
	}
}

// Cancellation is checked with the same strictness as the bound: a fetch that
// ignores a cancelled context and still reports success proves nothing.
func TestWatchNativeBaselineReadinessRejectsCancelledSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	item := watchNativeBaselineItem{"alice", "alice-assignment"}
	fetch := func(watchNativeBaselineItem) bool {
		cancel()
		return true
	}
	known, err := watchNativeBaselines(ctx, []watchNativeBaselineItem{item}, fetch, time.Millisecond, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled success returned %v, want context.Canceled", err)
	}
	if known[item] {
		t.Fatal("success after cancellation was cached as a verified baseline")
	}
}

func TestWatchNativeBaselineReadyRequiresCompletedFailRun(t *testing.T) {
	completed := watch.Run{ExecutionStatus: "completed", Outcome: "fail"}
	for _, tc := range []struct {
		name string
		runs []watch.Run
		want bool
	}{
		{"empty", nil, false},
		{"running", []watch.Run{{ExecutionStatus: "running"}}, false},
		{"completed-pass", []watch.Run{{ExecutionStatus: "completed", Outcome: "pass"}}, false},
		{"completed-fail", []watch.Run{{ExecutionStatus: "error", Outcome: "fail"}, completed}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := watchNativeBaselineReady(tc.runs); got != tc.want {
				t.Fatalf("baseline ready=%t want %t", got, tc.want)
			}
		})
	}
}

func TestWatchNativeProcessEventsExportsOnlyWhitelistedFields(t *testing.T) {
	dir := t.TempDir()
	for _, owner := range []string{"alice", "bob", "mallory"} {
		if err := os.MkdirAll(filepath.Join(dir, owner), 0700); err != nil {
			t.Fatal(err)
		}
	}
	run := "d789a6eaca552938c257465da67590ee9404afdc88cb25a648987e1dd1e0cea5"
	lines := []string{
		`{"time":"2026-10-24T15:54:51.125147+01:00","level":"INFO","msg":"watch_runner_started","namespace":"space","token":"secret-token"}`,
		`{"time":"2026-10-24T15:55:01.156517+01:00","level":"WARN","msg":"watch_coordinator_unavailable","code":"REGISTRATION_UNAVAILABLE","error":"raw stderr detail","body":"request body","sql":"SELECT secret FROM credentials","password":"hunter2","path":"/private/tmp/secret","url":"https://user:pass@example.test"}`,
		`{"time":"2026-10-24T15:55:14.225178+01:00","level":"INFO","msg":"watch_job_claimed","run":"` + run + `","fence":1,"sourceParams":"order_id=11045"}`,
		`{"time":"2026-10-24T15:55:14.225179+01:00","level":"WARN","msg":"watch_job_unacknowledged","run":"` + run + `","code":"LEASE_OR_COORDINATOR_UNAVAILABLE","config":{"endpoint":"https://coordinator.test"}}`,
		`{"time":"2026-10-24T15:55:14.623848+01:00","level":"INFO","msg":"watch_job_completed","run":"` + run + `","fence":1}`,
		`{"time":"2026-10-24T15:55:15.000000+01:00","level":"INFO","msg":"unrecognized_fixture_tool_output","run":"` + run + `"}`,
		`{"time":"2026-10-24T15:55:16.000000+01:00","level":"INFO","msg":"watch_job_claimed","run":"not-a-64-hex-run","fence":2}`,
		`{"time":"2026-10-24T15:55:17.000000+01:00","level":"INFO","msg":"watch_job_unacknowledged","run":"` + run + `","code":"TOKEN_LOOKING_CODE"}`,
		`not json at all token=secret-token`,
		``,
		`   `,
		`{"time":"not-a-timestamp","level":"INFO","msg":"watch_job_completed","run":"` + run + `"}`,
	}
	aliceLog := filepath.Join(dir, "alice", "runner-1.log")
	if err := os.WriteFile(aliceLog, []byte(joinLines(lines)), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mallory", "runner-1.log"), []byte(lines[0]), 0600); err != nil {
		t.Fatal(err)
	}
	exit := 130
	evidence := watchNativeSanitizedProcessEvents(dir, []string{"alice", "bob", "carol", "mallory"}, map[string]int{aliceLog: exit}, 512)
	if len(evidence.Owners) != 3 {
		t.Fatalf("owner allowlist kept %v", evidence.Owners)
	}
	for _, owner := range evidence.Owners {
		if owner == "mallory" {
			t.Fatal("unknown owner directory was exported")
		}
	}
	if len(evidence.Processes) != 1 || evidence.Processes[0].Owner != "alice" {
		t.Fatalf("process allowlist exported %+v", evidence.Processes)
	}
	process := evidence.Processes[0]
	if process.ExitStatus == nil || *process.ExitStatus != exit {
		t.Fatal("known exit status was not exported")
	}
	if len(process.Process) != 16 {
		t.Fatalf("opaque process id is not a bounded digest: %q", process.Process)
	}
	if evidence.EventCount != 7 || len(process.Events) != 7 {
		t.Fatalf("whitelisted event count=%d events=%d", evidence.EventCount, len(process.Events))
	}
	if evidence.RejectedLines != 3 {
		t.Fatalf("rejected line count=%d want 3", evidence.RejectedLines)
	}
	wantMessages := []string{"watch_runner_started", "watch_coordinator_unavailable", "watch_job_claimed", "watch_job_unacknowledged", "watch_job_completed", "watch_job_claimed", "watch_job_unacknowledged"}
	for i, want := range wantMessages {
		if process.Events[i].Message != want {
			t.Fatalf("event %d=%s want %s", i, process.Events[i].Message, want)
		}
	}
	if process.Events[1].Code != "REGISTRATION_UNAVAILABLE" || process.Events[3].Code != "LEASE_OR_COORDINATOR_UNAVAILABLE" {
		t.Fatal("allowed code tokens were not exported")
	}
	if process.Events[2].Run != run || process.Events[2].Fence != 1 {
		t.Fatal("allowed run/fence tokens were not exported")
	}
	if process.Events[5].Run != "" || process.Events[6].Code != "" {
		t.Fatal("disallowed run/code tokens were exported")
	}
	encoded, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	exported := string(encoded)
	for _, key := range []string{"time", "level", "namespace", "error", "body", "sql", "password", "path", "url", "sourceParams", "config", "token"} {
		if strings.Contains(exported, `"`+key+`":`) {
			t.Fatalf("untrusted log field %q was exported", key)
		}
	}
	for _, secret := range []string{"secret-token", "raw stderr detail", "request body", "SELECT secret", "hunter2", "/private/tmp/secret", "user:pass", "order_id=11045", "coordinator.test", "TOKEN_LOOKING_CODE", "not-a-64-hex-run", "unrecognized_fixture_tool_output"} {
		if strings.Contains(exported, secret) {
			t.Fatalf("untrusted log value %q was exported", secret)
		}
	}
	for _, event := range process.Events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		for key := range fields {
			switch key {
			case "at", "message", "run", "fence", "code":
			default:
				t.Fatalf("event exported non-whitelisted field %q", key)
			}
		}
	}
}

func TestWatchNativeProcessEventsStayBoundedAndTruncated(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bob"), 0700); err != nil {
		t.Fatal(err)
	}
	line := `{"time":"2026-10-24T15:55:14.225178+01:00","level":"INFO","msg":"watch_job_claimed","run":"` + "d789a6eaca552938c257465da67590ee9404afdc88cb25a648987e1dd1e0cea5" + `","fence":1}`
	if err := os.WriteFile(filepath.Join(dir, "bob", "runner-1.log"), []byte(joinLines([]string{line, line, line, line})), 0600); err != nil {
		t.Fatal(err)
	}
	evidence := watchNativeSanitizedProcessEvents(dir, []string{"bob"}, nil, 2)
	if evidence.EventCount != 2 || !evidence.Truncated || evidence.TruncatedEvents != 2 {
		t.Fatalf("bounded evidence count=%d truncated=%t dropped=%d", evidence.EventCount, evidence.Truncated, evidence.TruncatedEvents)
	}
	if !evidence.Processes[0].Truncated {
		t.Fatal("bound hit was not reported per process")
	}
}

func joinLines(lines []string) string {
	return strings.Join(lines, "\n") + "\n"
}

// The optional registration observation subsection must stay inside its local
// 96KiB bound as actually written (indented and nested), disclose truncation
// without bytes, keep the scalar latest failed proof, prefer recent projected
// evidence and remain a clearly observation-only extension of process-events.
func TestWatchNativeRegistrationObservationArtifactStaysBounded(t *testing.T) {
	t.Parallel()
	f := &watchNativeFixture{t: t, dir: t.TempDir()}
	state := f.registrationState()
	state.mu.Lock()
	state.observation.droppedRequests, state.observation.failedDropped = 7, 3
	for i := 0; i < watchNativeObservationRequestLimit; i++ {
		state.observation.requests = append(state.observation.requests, watchNativeObservation{
			Ordinal: 100000 + i, RunnerOrdinal: watchNativeObservationRunnerSlots,
			Owner: "carol", Kind: watchNativeObservationRegister,
			StartMS: int64(900000 + i), EndMS: int64(999999 + i), DurationMS: 99999,
			Status: http.StatusServiceUnavailable, Deadlines: 999999,
			DeadlineClass: watchNativeDeadlineRegisterCommit, Claim: watchNativeClaimObject,
			Truncated: i%2 == 0, ShortWrite: i%3 == 0,
		})
	}
	for i := 0; i < watchNativeObservationFailedLimit; i++ {
		state.observation.failedProofs = append(state.observation.failedProofs, watchNativeFailedProof{
			ObservationOnly: true, FailedOrdinal: 500000 + i, RunnerOrdinal: watchNativeObservationRunnerSlots,
			Owner: "carol", Stage: watchNativeStageReady, Predicate: "no_accepted_same_match_registration",
			FirstPredicate: "missing_deadline", Rejections: 999999,
			FailedStatus: http.StatusServiceUnavailable, Deadlines: 999999,
			Attempts: 999999, AttemptsAvailable: true, FailedStartMS: 111111, FailedEndMS: 222222,
			SuccessAvailable: true, SuccessOrdinal: 888888, SuccessStartMS: 333333, SuccessEndMS: 444444,
			SuccessAccepted: true, SuccessForwarded: true, ProcessBound: true, LifetimeKnown: true,
			LifetimeUnique: true, ClaimAvailable: true, CompletionAvailable: true, ClaimMS: 555555,
			CompletionMS: 666666, RegisterEndMS: 777777, RecoveryMS: 888888, BoundMS: 50000,
			RunAvailable: true, RunMatch: true, RunnerAvailable: true, RunnerMatch: true,
			ScopeAvailable: true, ScopeMatch: true, CapabilityAvailable: true, CapabilityMatch: true,
		})
	}
	latest := watchNativeFailedProof{
		FailedOrdinal: 999999, Owner: "carol", Stage: watchNativeStageReady,
		Predicate: "recovery_over_bound", BoundMS: 50000, RecoveryMS: 50001,
	}
	state.observation.lastFailed = &latest
	state.mu.Unlock()

	f.writeProcessEvents()
	raw, err := os.ReadFile(filepath.Join(f.dir, watchNativeProcessEventsFile))
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]json.RawMessage
	if err = json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	sectionRaw := top["registrationObservation"]
	if len(sectionRaw) == 0 {
		t.Fatal("process-events artifact omitted the registration observation subsection")
	}
	if len(sectionRaw) > watchNativeObservationArtifactLimit {
		t.Fatalf("registration observation subsection as written=%d bytes exceeds %d", len(sectionRaw), watchNativeObservationArtifactLimit)
	}
	var bounded watchNativeRegistrationObservationSection
	if err = json.Unmarshal(sectionRaw, &bounded); err != nil {
		t.Fatal(err)
	}
	if !bounded.Truncated || bounded.Reason != "artifact_bound" {
		t.Fatalf("truncation was not disclosed: truncated=%t reason=%q", bounded.Truncated, bounded.Reason)
	}
	if measured, sizeErr := watchNativeRegistrationObservationBytes(&bounded); sizeErr != nil || measured != len(sectionRaw) {
		t.Fatalf("bound measurement=%d written=%d err=%v", measured, len(sectionRaw), sizeErr)
	}
	if bounded.RequestCount != len(bounded.Requests) || bounded.FailedCount != len(bounded.FailedProofs) {
		t.Fatalf("retained counters do not match retained entries: %d/%d", bounded.RequestCount, bounded.FailedCount)
	}
	if bounded.ArtifactDroppedRequests == 0 {
		t.Fatal("artifact request drops were not counted")
	}
	if bounded.DroppedRequests != 7 || bounded.FailedDropped != 3 {
		t.Fatalf("session capture counters changed: dropped=%d failed=%d", bounded.DroppedRequests, bounded.FailedDropped)
	}
	if len(bounded.Requests) == 0 || bounded.Requests[len(bounded.Requests)-1].Ordinal != 100000+watchNativeObservationRequestLimit-1 {
		t.Fatal("artifact bound did not retain the newest projected request")
	}
	if bounded.Requests[0].Ordinal == 100000 {
		t.Fatal("artifact bound retained the oldest projected request instead of dropping it")
	}
	if bounded.LatestFailedProof == nil || bounded.LatestFailedProof.Predicate != "recovery_over_bound" {
		t.Fatalf("scalar latest failed proof was dropped: %+v", bounded.LatestFailedProof)
	}
	if info, statErr := os.Stat(filepath.Join(f.dir, watchNativeProcessEventsFile)); statErr != nil {
		t.Fatalf("process-events stat: %v", statErr)
	} else if info.Mode().Perm() != 0600 {
		t.Fatalf("process-events mode=%v want 0600", info.Mode().Perm())
	}
	if !strings.Contains(string(raw), `"registrationObservation"`) || !strings.Contains(string(raw), `"observationOnly": true`) {
		t.Fatal("process-events artifact did not carry the observation-only subsection")
	}
}

// writeProcessEvents must include the optional subsection through the existing
// always-uploaded process-events.json route, write it 0600 and must not create a
// receipt. The journeyFailed cleanup-log branch is observed only by the real CI
// journey; it is not faked here through a synthetic failed test lifecycle.
func TestWatchNativeRegistrationObservationProcessEventsRoute(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := &watchNativeFixture{t: t, dir: dir}
	state := f.registrationState()
	state.mu.Lock()
	token := state.observation.begin(watchNativeObservationClaim, "bob", "fixture-runner-bob-one", time.Now())
	state.observation.finish(token, http.StatusOK, true, true, 0, watchNativeDeadlineNone, watchNativeClaimNull, time.Now(), false, false)
	state.mu.Unlock()
	f.writeProcessEvents()
	path := filepath.Join(dir, watchNativeProcessEventsFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("process-events mode=%v want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded watchNativeProcessEvents
	if err = json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.RegistrationObservation == nil {
		t.Fatal("process-events artifact omitted the registration observation subsection")
	}
	if !decoded.RegistrationObservation.ObservationOnly || decoded.RegistrationObservation.JourneyFailed ||
		decoded.RegistrationObservation.RequestCount != 1 {
		t.Fatalf("registration observation=%+v", decoded.RegistrationObservation)
	}
	if _, err = os.Stat(filepath.Join(dir, "receipt.json")); err == nil {
		t.Fatal("a receipt was created without a successful proof")
	}
}
