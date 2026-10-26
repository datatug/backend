//go:build integration

package api4datatug

import (
	"context"
	"encoding/hex"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Exclusively observes http_watch.go's optional two-second post-commit publish.
// Other background, authorization, read or mutation deadlines receive no proof.
type watchNativePostCommitKey struct{}
type watchNativePostCommit struct {
	post      bool
	committed atomic.Bool
}
type watchNativePostCommitWriter struct {
	http.ResponseWriter
	state  *watchNativePostCommit
	status int
}

func (w *watchNativePostCommitWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		w.state.committed.Store(code >= 200 && code < 300)
	}
	w.ResponseWriter.WriteHeader(code)
}
func (w *watchNativePostCommitWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

type watchNativePublicationState struct {
	enqueues, processed, deadlines int
	processedAt                    time.Time
}
type watchNativePublications struct {
	mu     sync.Mutex
	events map[string]*watchNativePublicationState
}
type watchNativePublicationAttempt struct {
	state   *watchNativePublications
	id      string
	invalid bool
}
type watchNativePublicationProof struct {
	EventID    string `json:"eventID"`
	Deadlines  int    `json:"deadlines"`
	Enqueues   int    `json:"enqueues"`
	Processed  int    `json:"processed"`
	State      string `json:"state"`
	RecoveryMS int64  `json:"recoveryMS"`
	BoundMS    int64  `json:"boundMS"`
	Verified   bool   `json:"verified"`
}

func newWatchNativePublications() *watchNativePublications {
	return &watchNativePublications{events: map[string]*watchNativePublicationState{}}
}
func (s *watchNativePublications) event(id string) *watchNativePublicationState {
	if s.events[id] == nil {
		s.events[id] = &watchNativePublicationState{}
	}
	return s.events[id]
}
func (s *watchNativePublications) enqueued(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.event(id).enqueues++
}
func (s *watchNativePublications) processed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.event(id)
	v.processed++
	if v.processedAt.IsZero() {
		v.processedAt = time.Now()
	}
}
func watchNativePublicationAttemptFor(ctx context.Context, state *watchNativePublications) *watchNativePublicationAttempt {
	p, _ := ctx.Value(watchNativePostCommitKey{}).(*watchNativePostCommit)
	deadline, bounded := ctx.Deadline()
	if state == nil || p == nil || !p.post || !p.committed.Load() || !bounded || time.Until(deadline) > 2*time.Second {
		return nil
	}
	var pcs [32]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	publish, route := false, false
	for {
		frame, more := frames.Next()
		publish = publish || strings.HasSuffix(frame.Function, "(*CloudWatchService).PublishChanges")
		route = route || strings.Contains(frame.Function, ".httpCloudWatch.")
		if !more {
			break
		}
	}
	if !publish || !route {
		return nil
	}
	return &watchNativePublicationAttempt{state: state}
}
func (p *watchNativePublicationAttempt) readKey(key *record.Key) {
	if p == nil {
		return
	}
	id, ok := key.ID.(string)
	decoded, err := hex.DecodeString(id)
	if key.Collection() != "watchChanges" || !record.EqualKeys(key.Parent(), record.NewKeyWithID("ext", "datatug")) || !ok || err != nil || len(decoded) != 32 || p.id != "" && p.id != id {
		p.invalid = true
		return
	}
	p.id = id
}
func (p *watchNativePublicationAttempt) finish(err error, phase string) string {
	if p == nil || p.invalid || p.id == "" || phase != "sdk_commit_or_retry" || status.Code(err) != codes.DeadlineExceeded {
		return ""
	}
	p.state.mu.Lock()
	defer p.state.mu.Unlock()
	p.state.event(p.id).deadlines++
	return p.id
}
func (f *watchNativeFixture) verifyPublicationRecoveries() []watchNativePublicationProof {
	f.t.Helper()
	proofs := []watchNativePublicationProof{}
	f.publications.mu.Lock()
	ids := []string{}
	for id, event := range f.publications.events {
		if event.deadlines > 0 {
			ids = append(ids, id)
		}
	}
	f.publications.mu.Unlock()
	for _, id := range ids {
		var proof watchNativePublicationProof
		f.wait("exact optional publication event recovery", func() bool {
			f.publications.mu.Lock()
			event := *f.publications.events[id]
			f.publications.mu.Unlock()
			if event.enqueues == 0 || event.processed == 0 {
				return false
			}
			snapshot, err := f.client.Doc("ext/datatug").Collection("watchChanges").Doc(id).Get(f.ctx)
			if err != nil {
				return false
			}
			var change facade4datatug.WatchChange
			if snapshot.DataTo(&change) != nil || change.ID != id || change.State != "done" {
				return false
			}
			elapsed := event.processedAt.Sub(change.CreatedAt).Milliseconds()
			// PublishChanges already uses a two-minute queue redelivery lease.
			// This conservative proof must finish within that existing bound.
			if elapsed < 0 || elapsed > (2*time.Minute).Milliseconds() {
				f.t.Error("optional publication recovery exceeded its existing queue bound")
				return false
			}
			proof = watchNativePublicationProof{EventID: id, Deadlines: event.deadlines, Enqueues: event.enqueues, Processed: event.processed, State: change.State, RecoveryMS: elapsed, BoundMS: (2 * time.Minute).Milliseconds(), Verified: true}
			return true
		})
		proofs = append(proofs, proof)
	}
	return proofs
}

func TestWatchNativePublicationProofRejectsUnknownStagesAndIDs(t *testing.T) {
	id := strings.Repeat("a", 64)
	key := func(id string) *record.Key {
		return record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "datatug"), "watchChanges", id)
	}
	for _, mode := range []string{"known-commit", "callback-deadline", "wrong-table", "changed-id", "legacy-root", "foreign-extension"} {
		t.Run(mode, func(t *testing.T) {
			s := newWatchNativePublications()
			p := &watchNativePublicationAttempt{state: s}
			first := key(id)
			if mode == "legacy-root" {
				first = record.NewKeyWithID("datatugWatchChanges", id)
			} else if mode == "foreign-extension" {
				first = record.NewKeyWithParentAndID(record.NewKeyWithID("ext", "foreign"), "watchChanges", id)
			}
			p.readKey(first)
			phase := "sdk_commit_or_retry"
			switch mode {
			case "callback-deadline":
				phase = "sdk_after_callback_error"
			case "wrong-table":
				p.readKey(record.NewKeyWithID("users", id))
			case "changed-id":
				p.readKey(key(strings.Repeat("b", 64)))
			}
			got := p.finish(status.Error(codes.DeadlineExceeded, "fixture"), phase)
			if (got == id) != (mode == "known-commit") {
				t.Fatal("unknown publisher operation acquired proof correlation")
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	post := &watchNativePostCommit{post: true}
	post.committed.Store(true)
	ctx = context.WithValue(ctx, watchNativePostCommitKey{}, post)
	if watchNativePublicationAttemptFor(ctx, newWatchNativePublications()) != nil {
		t.Fatal("non-route or unbounded publisher acquired proof")
	}
}
