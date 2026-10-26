package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/sneat-co/sneat-go-core/facade"
)

const oldDemoCommit = "0000000000000000000000000000000000000001"

func txDo(t *testing.T, db dal.DB, f func(ctx context.Context, tx dal.ReadwriteTransaction) error) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), f); err != nil {
		t.Fatal(err)
	}
}

func readAdmission(t *testing.T, db dal.DB, ref models4datatug.SharedProjectRef) models4datatug.DetectiveDemoAdmission {
	t.Helper()
	var got models4datatug.DetectiveDemoAdmission
	txDo(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, a := models4datatug.NewDetectiveDemoAdmissionRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		got = *a
		return nil
	})
	return got
}

func mutateAdmission(t *testing.T, db dal.DB, ref models4datatug.SharedProjectRef, change func(*models4datatug.DetectiveDemoAdmission)) {
	t.Helper()
	txDo(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, a := models4datatug.NewDetectiveDemoAdmissionRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		change(a)
		return tx.Set(ctx, r)
	})
}

func docExists(t *testing.T, db dal.DB, ref models4datatug.SharedProjectRef, collection, id string) bool {
	t.Helper()
	found := false
	txDo(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, collection, id)
		err := tx.Get(ctx, r)
		if err != nil && !record.IsNotFound(err) {
			return err
		}
		found = err == nil
		return nil
	})
	return found
}

func queryText(t *testing.T, db dal.DB, ref models4datatug.SharedProjectRef, folder, id string) (string, bool) {
	t.Helper()
	var text string
	found := false
	txDo(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, q := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, folder, id)
		err := tx.Get(ctx, r)
		if err != nil && !record.IsNotFound(err) {
			return err
		}
		found, text = err == nil, q.Query.Text
		return nil
	})
	return text, found
}

// ageDemo makes the demo look as if it had been seeded from an older template:
// old pin, a tampered and a stale template-owned query, a stale template-owned
// Check, plus user-owned data that must survive.
func ageDemo(t *testing.T, db dal.DB, ref models4datatug.SharedProjectRef, actor string) {
	t.Helper()
	admission := readAdmission(t, db, ref)
	txDo(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, q := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "detective", "invoice-list")
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		q.Query.Text = "tampered"
		q.Revision = models4datatug.SharedProjectQueryRevision(q.Query)
		if err := tx.Set(ctx, r); err != nil {
			return err
		}
		sr, sq := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "detective", "retired-query")
		retired := q.Query
		retired.ID = "retired-query"
		*sq = *q
		sq.QueryID, sq.Query = "retired-query", retired
		sq.Revision = models4datatug.SharedProjectQueryRevision(retired)
		if err := tx.Set(ctx, sr); err != nil {
			return err
		}
		// A user query created later than the seed is not template-owned.
		ur, uq := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, "mine", "user-query")
		user := q.Query
		user.FolderPath, user.ID, user.CreatedAt = "mine", "user-query", admission.CreatedAt.Add(time.Hour).UTC().Format(time.RFC3339Nano)
		*uq = *q
		uq.FolderPath, uq.QueryID, uq.Query = "mine", "user-query", user
		uq.Revision = models4datatug.SharedProjectQueryRevision(user)
		if err := tx.Set(ctx, ur); err != nil {
			return err
		}
		if err := setDemoDocument(ctx, tx, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, "retired-check", detective.Check{ID: "retired-check", Title: "Retired", Version: 1, UpdatedAt: admission.CreatedAt, UpdatedBy: actor}, admission.CreatedAt); err != nil {
			return err
		}
		return setDemoDocument(ctx, tx, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, "user-check", detective.Check{ID: "user-check", Title: "Mine", Version: 1, UpdatedAt: admission.CreatedAt.Add(time.Hour), UpdatedBy: actor}, admission.CreatedAt.Add(time.Hour))
	})
	mutateAdmission(t, db, ref, func(a *models4datatug.DetectiveDemoAdmission) { a.TemplateCommit = oldDemoCommit })
}

func TestHostedDemoRefreshesOlderTemplateInPlace(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	request := DetectiveDemoProjectRequest{OperationID: "old-template-1"}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", request)
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "case-op", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "case-1", Title: "Mine"}}})
	if err != nil || created.Case == nil {
		t.Fatalf("create case: %+v %v", created, err)
	}
	ageDemo(t, db, ref, "actor")
	// Every other gate stays strict: an aged pin is refused until refreshed.
	if err := service.ConfigureBuiltinDemoAndPaidEnvironments(paidEnvironmentFixture{}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, ""); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("aged demo must be refused by the strict pin gate: %v", err)
	}

	resumed, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "old-template-2"})
	if err != nil || resumed != ref {
		t.Fatalf("older-template demo must resume with the same ref: %+v %v", resumed, err)
	}
	if got := readAdmission(t, db, ref); got.TemplateCommit != template4datatug.DemoProjectCommit || got.ActorID != "actor" {
		t.Fatalf("admission not re-pinned: %+v", got)
	}
	if text, _ := queryText(t, db, ref, "detective", "invoice-list"); text == "tampered" || text == "" {
		t.Fatalf("template-owned query not refreshed: %q", text)
	}
	if _, found := queryText(t, db, ref, "detective", "retired-query"); found {
		t.Fatal("stale template query survived")
	}
	if _, found := queryText(t, db, ref, "mine", "user-query"); !found {
		t.Fatal("user query was removed")
	}
	if docExists(t, db, ref, models4datatug.DetectiveChecksCollection, "retired-check") {
		t.Fatal("stale template check survived")
	}
	if !docExists(t, db, ref, models4datatug.DetectiveChecksCollection, "user-check") || !docExists(t, db, ref, models4datatug.DetectiveChecksCollection, "validate-invoice") {
		t.Fatal("user check lost or template check missing")
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 1 || state.Cases[0].ID != "case-1" {
		t.Fatalf("state after refresh (user case must survive): %+v %v", state.Cases, err)
	}
	// Idempotent and replay-safe.
	if replay, err := service.CreateOrResumeDemo(ctx, "actor", request); err != nil || replay != ref {
		t.Fatalf("receipt replay after refresh: %+v %v", replay, err)
	}
	if again, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "old-template-3"}); err != nil || again != ref {
		t.Fatalf("second resume: %+v %v", again, err)
	}

	// Receipt replay of an operation made before the template moved.
	ageDemo(t, db, ref, "actor")
	if replay, err := service.CreateOrResumeDemo(ctx, "actor", request); err != nil || replay != ref {
		t.Fatalf("receipt replay on a stale demo: %+v %v", replay, err)
	}
	if got := readAdmission(t, db, ref); got.TemplateCommit != template4datatug.DemoProjectCommit {
		t.Fatalf("replay did not refresh: %+v", got)
	}
}

func TestHostedDemoStaleTemplateGenuineConflicts(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	request := DetectiveDemoProjectRequest{OperationID: "conflict-1"}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", request)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(*models4datatug.DetectiveDemoAdmission){
		"other actor":   func(a *models4datatug.DetectiveDemoAdmission) { a.ActorID = "someone-else" },
		"version":       func(a *models4datatug.DetectiveDemoAdmission) { a.Version = 2 },
		"creation time": func(a *models4datatug.DetectiveDemoAdmission) { a.CreatedAt = a.CreatedAt.Add(-time.Hour) },
	}
	for name, change := range cases {
		original := readAdmission(t, db, ref)
		mutateAdmission(t, db, ref, func(a *models4datatug.DetectiveDemoAdmission) {
			a.TemplateCommit = oldDemoCommit
			change(a)
		})
		if _, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "conflict-new"}); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("%s on resume: %v", name, err)
		}
		if _, err := service.CreateOrResumeDemo(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("%s on replay: %v", name, err)
		}
		if got := readAdmission(t, db, ref); got.TemplateCommit != oldDemoCommit {
			t.Fatalf("%s: refresh must not commit on conflict: %+v", name, got)
		}
		mutateAdmission(t, db, ref, func(a *models4datatug.DetectiveDemoAdmission) { *a = original })
	}
	// Digest mismatch on a stale demo's receipt.
	txDo(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, receipt := models4datatug.NewDetectiveDemoCreateReceiptRecord(ref.SpaceID, ref.ProjectID, "actor", request.OperationID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		receipt.RequestDigest = "other"
		return tx.Set(ctx, r)
	})
	mutateAdmission(t, db, ref, func(a *models4datatug.DetectiveDemoAdmission) { a.TemplateCommit = oldDemoCommit })
	if _, err := service.CreateOrResumeDemo(ctx, "actor", request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("digest mismatch: %v", err)
	}
	if got := readAdmission(t, db, ref); got.TemplateCommit != oldDemoCommit {
		t.Fatalf("refresh committed despite conflict: %+v", got)
	}
}

func TestDetectiveDemoActivationRefreshesOlderTemplate(t *testing.T) {
	db, service := demoActivationFixture(t, demoPersonalOwner{}, true)
	ctx := facade.NewContextWithUserID(context.Background(), "actor")
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "act-1"})
	if err != nil {
		t.Fatal(err)
	}
	ageDemo(t, db, ref, "actor")
	resumed, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "act-2"})
	if err != nil || resumed != ref {
		t.Fatalf("activation resume: %+v %v", resumed, err)
	}
	if _, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, ""); err != nil {
		t.Fatalf("state after refresh: %v", err)
	}
	// The creation-instant equality stays enforced on the access path too.
	ageDemo(t, db, ref, "actor")
	mutateAdmission(t, db, ref, func(a *models4datatug.DetectiveDemoAdmission) { a.CreatedAt = a.CreatedAt.Add(-time.Hour) })
	if _, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "act-3"}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("creation instant mismatch: %v", err)
	}
}

// faultTx injects failures into refreshDemoTemplate's reads and writes.
type faultTx struct {
	dal.ReadwriteTransaction
	failSet, sets int
	failDelete    bool
	failQuery     int
	queries       int
	readerFor     func(call int) dal.RecordsReader
}

func (f *faultTx) Set(ctx context.Context, r record.Record) error {
	f.sets++
	if f.sets == f.failSet {
		return errors.New("set fault")
	}
	return f.ReadwriteTransaction.Set(ctx, r)
}

func (f *faultTx) Delete(ctx context.Context, key *record.Key) error {
	if f.failDelete {
		return errors.New("delete fault")
	}
	return f.ReadwriteTransaction.Delete(ctx, key)
}

func (f *faultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	f.queries++
	if f.queries == f.failQuery {
		return nil, errors.New("query fault")
	}
	if f.readerFor != nil {
		if r := f.readerFor(f.queries); r != nil {
			return r, nil
		}
	}
	return f.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

type repeatReader struct {
	n    int
	data func() any
	err  error
}

func (r *repeatReader) Cursor() (string, error) { return "", nil }
func (r *repeatReader) Close() error            { return nil }
func (r *repeatReader) Next() (record.Record, error) {
	if r.n == 0 {
		return nil, r.err
	}
	r.n--
	k, _ := models4datatug.NewDetectiveDemoAdmissionRecord("s", "p")
	return record.NewRecordWithData(k.Key(), r.data()), nil
}

func TestRefreshDemoTemplateFaults(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ref, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "fault-1"})
	if err != nil {
		t.Fatal(err)
	}
	seed, err := loadAdmittedDemoQueries()
	if err != nil {
		t.Fatal(err)
	}
	run := func(f *faultTx) error {
		return db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			f.ReadwriteTransaction = tx
			r, a := models4datatug.NewDetectiveDemoAdmissionRecord(ref.SpaceID, ref.ProjectID)
			if err := tx.Get(ctx, r); err != nil {
				return err
			}
			return refreshDemoTemplate(ctx, f, r, a, seed, ref.SpaceID, ref.ProjectID, "actor")
		})
	}
	// Every write fails in turn, then none does.
	for n := 1; ; n++ {
		f := &faultTx{failSet: n}
		err := run(f)
		if f.sets < n {
			if err != nil {
				t.Fatalf("clean run: %v", err)
			}
			break
		}
		if err == nil {
			t.Fatalf("set %d did not fail the refresh", n)
		}
	}
	for q := 1; q <= 3; q++ {
		if err := run(&faultTx{failQuery: q}); err == nil {
			t.Fatalf("query %d fault ignored", q)
		}
	}
	readerErr := errors.New("reader fault")
	for q := 1; q <= 3; q++ {
		q := q
		if err := run(&faultTx{readerFor: func(call int) dal.RecordsReader {
			if call == q {
				return &repeatReader{err: readerErr}
			}
			return nil
		}}); !errors.Is(err, readerErr) {
			t.Fatalf("reader %d fault: %v", q, err)
		}
	}
	// Capacity, plus rows that are not template-owned (empty creation time).
	if err := run(&faultTx{readerFor: func(call int) dal.RecordsReader {
		if call == 1 {
			return &repeatReader{n: detectiveCatalogLimit + 1, data: func() any { return new(models4datatug.SharedProjectQuery) }}
		}
		return nil
	}}); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("capacity: %v", err)
	}
	// A stale seeded query and document make Delete run, and its failure is reported.
	ageDemo(t, db, ref, "actor")
	if err := run(&faultTx{failDelete: true}); err == nil {
		t.Fatal("delete fault ignored")
	}
	// A payload that cannot be encoded is refused.
	txDo(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := setDemoDocument(ctx, tx, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveChecksCollection, "bad", func() {}, time.Now()); err == nil {
			t.Fatal("unencodable payload accepted")
		}
		return nil
	})
	// A failing refresh fails the resume and commits nothing.
	service.project.db = mockDB{DB: db, rwTxWrapper: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &faultTx{ReadwriteTransaction: tx, failQuery: 1}
	}}
	if _, err := service.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "fault-2"}); err == nil {
		t.Fatal("refresh fault ignored by resume")
	}
}
