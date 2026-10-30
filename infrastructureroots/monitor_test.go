package infrastructureroots

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/detective"
	firebase "github.com/sneat-co/sneat-go-core/firestorepolicy"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type fixture struct {
	m                    *Monitor
	now                  time.Time
	names                []string
	sourceErr, errorSend error
	sent                 []Alert
	calls                int
	authErr              error
}

func setup(t *testing.T) *fixture {
	t.Helper()
	return setupWithDB(t, sneatcoretesting.NewMemoryDB())
}

func setupWithDB(t *testing.T, db dal.DB) *fixture {
	t.Helper()
	f := &fixture{now: time.Date(2026, 10, 25, 10, 0, 0, 0, time.UTC), names: []string{"ext"}}
	_, d, e := firebase.DefaultRootRegistry()
	if e != nil {
		t.Fatal(e)
	}
	artifact := DefaultCatalogArtifact()
	sum := digestBytes(artifact)
	f.m, e = New(Options{DB: db, RegistryDigest: d, CatalogArtifact: artifact, CatalogDigest: sum, CatalogRevision: strings.Repeat("a", 40), Now: func() time.Time { return f.now }, ListRoots: func(_ context.Context, p, d string) ([]string, error) {
		if p != Project || d != Database {
			t.Fatal("wrong target")
		}
		f.calls++
		return f.names, f.sourceErr
	}, AuthorizeDelivery: func(context.Context) error { return f.authErr }, SendAlert: func(_ context.Context, a Alert) error { f.sent = append(f.sent, a); return f.errorSend }})
	if e != nil {
		t.Fatal(e)
	}
	return f
}
func digestBytes(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
func (f *fixture) state(t *testing.T) State {
	t.Helper()
	var s State
	if e := f.m.o.DB.Get(context.Background(), record.NewRecordWithData(stateKey(), &s)); e != nil {
		t.Fatal(e)
	}
	return s
}
func (f *fixture) put(t *testing.T, s State) {
	t.Helper()
	if e := f.m.o.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return saveState(ctx, tx, &s) }); e != nil {
		t.Fatal(e)
	}
}
func (f *fixture) run(t *testing.T) {
	t.Helper()
	ran, e := f.m.RunDue(context.Background())
	if e != nil || !ran {
		t.Fatalf("ran=%v err=%v", ran, e)
	}
}
func TestTransitionsAndDurableDelivery(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.run(t)
	if s := f.state(t); s.Status != "healthy" || len(s.Pending) != 0 || s.LastSuccess != f.now {
		t.Fatalf("%+v", s)
	}
	if ran, e := f.m.RunDue(ctx); ran || e != nil || f.calls != 1 {
		t.Fatal(ran, e, f.calls)
	}
	for _, names := range [][]string{{"first"}, {"first", "second"}, {"second", "first"}, {"ext"}} {
		f.now = f.now.Add(24 * time.Hour)
		f.names = names
		f.run(t)
	}
	s := f.state(t)
	if len(s.Pending) != 3 || s.Pending[0].Kind != "unexpected-roots" || s.Pending[2].Kind != "healthy" {
		t.Fatalf("%+v", s)
	}
	restart, e := New(f.m.o)
	if e != nil {
		t.Fatal(e)
	}
	f.m = restart
	f.errorSend = errors.New("provider failed")
	if sent, e := f.m.DeliverPending(ctx); !sent || e == nil {
		t.Fatal(sent, e)
	}
	if len(f.state(t).Pending) != 3 {
		t.Fatal("lost failed delivery")
	}
	f.errorSend = nil
	for range 3 {
		if sent, e := f.m.DeliverPending(ctx); !sent || e != nil {
			t.Fatal(sent, e)
		}
	}
	if f.sent[0].ID != f.sent[1].ID {
		t.Fatal("retry changed ID")
	}
	if sent, e := f.m.DeliverPending(ctx); sent || e != nil {
		t.Fatal(sent, e)
	}
}
func TestFailureFreshnessAndRecovery(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.run(t)
	success := f.now
	f.now = f.now.Add(30 * time.Hour)
	f.sourceErr = errors.New("private credentials must not persist")
	f.names = []string{"partial"}
	if _, e := f.m.RunDue(ctx); e == nil {
		t.Fatal("expected source failure")
	}
	if e := f.m.CheckFreshness(ctx); e != nil {
		t.Fatal(e)
	}
	if e := f.m.CheckFreshness(ctx); e != nil {
		t.Fatal(e)
	}
	s := f.state(t)
	if s.LastSuccess != success || s.Status != "source-failure" || len(s.Pending) != 2 || s.Pending[0].Unexpected != nil || !s.Stale {
		t.Fatalf("%+v", s)
	}
	f.now = f.now.Add(15 * time.Minute)
	f.sourceErr = nil
	f.names = []string{"ext"}
	f.run(t)
	if e := f.m.CheckFreshness(ctx); e != nil {
		t.Fatal(e)
	}
	if s = f.state(t); s.Stale || len(s.Pending) != 4 {
		t.Fatalf("%+v", s)
	}
}
func TestIndependentObserverAndAuthorization(t *testing.T) {
	f := setup(t)
	o := f.m.o
	o.ListRoots = nil
	m, e := NewObserver(o)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.RunDue(context.Background()); e == nil {
		t.Fatal("observer enumerated")
	}
	if e = m.CheckFreshness(context.Background()); e != nil {
		t.Fatal(e)
	}
	f.authErr = errors.New("recipient blocked")
	if _, e = m.DeliverPending(context.Background()); e == nil {
		t.Fatal("authorization bypass")
	}
	if len(f.sent) != 0 || len(f.state(t).Pending) != 1 || f.calls != 0 {
		t.Fatal("authorization discarded or sent")
	}
}
func TestConfigAndCatalogFailClosed(t *testing.T) {
	f := setup(t)
	o := f.m.o
	for _, mutate := range []func(*Options){func(o *Options) { o.ListRoots = nil }, func(o *Options) { o.DB = nil }, func(o *Options) { o.AuthorizeDelivery = nil }, func(o *Options) { o.SendAlert = nil }, func(o *Options) { o.RegistryDigest = "other" }, func(o *Options) { o.CatalogDigest = "other" }, func(o *Options) { o.CatalogRevision = "branch" }, func(o *Options) { o.CatalogArtifact = []byte(`{"unknown":1}`) }, func(o *Options) {
		o.CatalogArtifact = append(o.CatalogArtifact, []byte(` {}`)...)
		o.CatalogDigest = digestBytes(o.CatalogArtifact)
	}, func(o *Options) { o.CatalogArtifact = []byte(strings.Repeat(" ", 65537)) }} {
		candidate := o
		mutate(&candidate)
		if _, e := New(candidate); e == nil {
			t.Fatal("accepted invalid config")
		}
	}
	o.Now = nil
	if _, e := New(o); e != nil {
		t.Fatal(e)
	}
	if _, e := newObserver(o, f.m.registry, f.m.digest, errors.New("registry invalid")); e == nil {
		t.Fatal("registry error ignored")
	}
	if _, e := (catalogReader{}).GetPublishedValidator(context.Background(), "x"); e == nil {
		t.Fatal("unapproved validator")
	}
	if _, e := evaluate(context.Background(), detective.Check{}, "run", nil); e == nil {
		t.Fatal("unsealed invalid catalog")
	}
}
func TestInvalidMetadataAndLegacyAlerts(t *testing.T) {
	for _, names := range [][]string{{"not/a/root"}, {strings.Repeat("a", 1501)}, make([]string, 1001)} {
		f := setup(t)
		f.names = names
		if _, e := f.m.RunDue(context.Background()); e == nil {
			t.Fatal("invalid list accepted")
		}
		if s := f.state(t); s.Status != "source-failure" || !s.LastSuccess.IsZero() {
			t.Fatalf("%+v", s)
		}
	}
	f := setup(t)
	f.names = append(f.names, f.m.registry.LegacyRoots[0])
	f.run(t)
	var e Evidence
	if err := f.m.o.DB.Get(context.Background(), record.NewRecordWithData(record.NewKeyWithParentAndID(rootKey(), "infrastructureEvidence", "roots-1"), &e)); err != nil {
		t.Fatal(err)
	}
	if len(e.Legacy) != 1 || len(e.Unexpected) != 1 || e.Unexpected[0] != e.Legacy[0] || e.Run == nil || e.Run.Outcome != "fail" {
		t.Fatalf("%+v", e)
	}
	if s := f.state(t); s.Status != "unexpected-roots" || len(s.Pending) != 1 || len(s.Pending[0].Unexpected) != 1 || s.Pending[0].Unexpected[0] != e.Legacy[0] {
		t.Fatalf("legacy root did not queue an alert: %+v", s)
	}
	if sent, err := f.m.DeliverPending(context.Background()); err != nil || !sent || len(f.sent) != 1 {
		t.Fatalf("legacy root alert was not delivered: sent=%v err=%v", sent, err)
	}
}

func TestCanceledEvaluationIsNeverSuccessfulObservation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	check, _ := (catalogReader{}).defaultCheck()
	catalog, e := detective.LoadCatalog(context.Background(), checkID, "", catalogReader{check: check})
	if e != nil {
		t.Fatal(e)
	}
	run, err := evaluateCatalog(ctx, catalog, "canceled", nil)
	if err == nil || run.ExecutionStatus != "error" {
		t.Fatal(run, err)
	}
}
func TestByteBudgetsAndArtifactChange(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.run(t)
	f.m.o.CatalogRevision = strings.Repeat("b", 40)
	f.run(t)
	if s := f.state(t); s.CatalogRevision != f.m.o.CatalogRevision || s.Fence != 2 {
		t.Fatal(s)
	}
	large := []string{strings.Repeat("x", 1500)}
	s := State{}
	for i := 0; i < 100; i++ {
		e := f.m.enqueue(&s, "test", f.now, large)
		if errors.Is(e, ErrOutboxFull) {
			if len(s.Pending) >= maxPending {
				t.Fatal("hit count before bytes")
			}
			break
		}
		if e != nil {
			t.Fatal(e)
		}
	}
	f = setup(t)
	f.names = make([]string, 100)
	for i := range f.names {
		f.names[i] = strings.Repeat("n", 1000)
	}
	if _, e := f.m.RunDue(ctx); e == nil {
		t.Fatal("oversized source accepted")
	}
	if s := f.state(t); s.Status != "source-failure" || !s.LastSuccess.IsZero() {
		t.Fatal(s)
	}
}
func TestFreshnessRequiresExpectedEvaluatedIdentity(t *testing.T) {
	for _, field := range []string{"registry", "catalog", "revision"} {
		t.Run(field, func(t *testing.T) {
			f := setup(t)
			f.run(t)
			success := f.state(t).LastSuccess
			switch field {
			case "registry":
				f.m.digest = "new-registry"
			case "catalog":
				f.m.o.CatalogDigest = "new-catalog"
			case "revision":
				f.m.o.CatalogRevision = strings.Repeat("b", 40)
			}
			ctx := context.Background()
			if e := f.m.CheckFreshness(ctx); e != nil {
				t.Fatal(e)
			}
			if e := f.m.CheckFreshness(ctx); e != nil {
				t.Fatal(e)
			}
			s := f.state(t)
			if !s.Stale || len(s.Pending) != 1 || s.Pending[0].Kind != "config-mismatch" || s.LastSuccess != success {
				t.Fatalf("%+v", s)
			}
			// A continually successful obsolete scanner cannot clear the observer alert.
			s.LastSuccess = f.now.Add(time.Minute)
			f.put(t, s)
			if e := f.m.CheckFreshness(ctx); e != nil {
				t.Fatal(e)
			}
			if len(f.state(t).Pending) != 1 {
				t.Fatal("unchanged mismatch duplicated")
			}
			// Only an evaluated identity matching all operator pins permits recovery.
			s = f.state(t)
			s.RegistryDigest = f.m.digest
			s.CatalogDigest = f.m.o.CatalogDigest
			s.CatalogRevision = f.m.o.CatalogRevision
			s.SuccessRegistryDigest = f.m.digest
			s.SuccessCatalogDigest = f.m.o.CatalogDigest
			s.SuccessCatalogRevision = f.m.o.CatalogRevision
			f.put(t, s)
			if e := f.m.CheckFreshness(ctx); e != nil {
				t.Fatal(e)
			}
			s = f.state(t)
			if s.Stale || len(s.Pending) != 2 || s.Pending[1].Kind != "freshness-recovered" {
				t.Fatalf("%+v", s)
			}
		})
	}
}

func TestFailedNewArtifactCannotReuseOldSuccessfulIdentity(t *testing.T) {
	f := setup(t)
	f.run(t)
	lastSuccess := f.state(t).LastSuccess
	f.m.o.CatalogRevision = strings.Repeat("c", 40)
	f.sourceErr = errors.New("source unavailable")
	if _, e := f.m.RunDue(context.Background()); e == nil {
		t.Fatal("expected source failure")
	}
	if e := f.m.CheckFreshness(context.Background()); e != nil {
		t.Fatal(e)
	}
	s := f.state(t)
	if !s.Stale || s.LastSuccess != lastSuccess || s.Pending[len(s.Pending)-1].Kind != "config-mismatch" {
		t.Fatalf("%+v", s)
	}
}
func TestFreshnessMigratesOnlySuccessfulLegacyState(t *testing.T) {
	for _, status := range []string{"healthy", "source-failure"} {
		t.Run(status, func(t *testing.T) {
			f := setup(t)
			f.run(t)
			s := f.state(t)
			s.Status = status
			s.SuccessRegistryDigest = ""
			s.SuccessCatalogDigest = ""
			s.SuccessCatalogRevision = ""
			f.put(t, s)
			if e := f.m.CheckFreshness(context.Background()); e != nil {
				t.Fatal(e)
			}
			s = f.state(t)
			if s.Stale != (status == "source-failure") {
				t.Fatal(s)
			}
		})
	}
}
