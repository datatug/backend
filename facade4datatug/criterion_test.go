package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"os"
	"reflect"
	"sync"
	"testing"
)

func criterionFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, HostedDetectiveAction, HostedIncidentAction) {
	t.Helper()
	s, a, run := shippingCheckActionFixture(t)
	view, err := s.ProjectIncident(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo", run.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	seq := view.Incident.LastSeq
	draft := HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "criterion-draft", IncidentRef: run.Evidence.IncidentRef, ExpectedSeq: &seq, Type: "criterion-draft", Criterion: &HostedCriterionDraft{Version: 1, CheckID: run.CheckID, MaxAgeSeconds: 3600}, Evidence: run.Evidence}
	return s, a, run, draft
}
func criterionFinalizeRequest(draft HostedIncidentAction, seq uint64) HostedIncidentAction {
	return HostedIncidentAction{Storage: draft.Storage, SpaceID: draft.SpaceID, Project: draft.Project, Environment: draft.Environment, OperationID: "criterion-finalize", IncidentRef: draft.IncidentRef, ExpectedSeq: &seq, Type: "criterion-finalize", CriterionVersion: draft.Criterion.Version}
}
func readCriterionAcceptance(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, run HostedDetectiveAction) *models4datatug.DetectiveRunAcceptance {
	t.Helper()
	_, out := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		r, item := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		*out = *item
		return nil
	}))
	return out
}
func TestCriterionAtomicDraftFinalizeRetainedAcceptanceAndHistoricalReplay(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	first, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	if first.Event == nil || first.Incident.ResolutionCriterion == nil || first.Incident.ResolutionCriterion.Version != 1 || first.Incident.ResolutionCriterion.Finalized {
		t.Fatalf("draft %+v", first)
	}
	c := first.Incident.ResolutionCriterion
	if c.Scope.Project.ProjectID != a.ProjectID || c.Scope.Project.ProjectID == hostedIncidentProjectScope(a.SpaceID, a.ProjectID) || c.Scope.AppliedManifestRef == "" || c.DefinitionDigest == "" {
		t.Fatal("native/selected scope missing")
	}
	final := criterionFinalizeRequest(draft, first.Event.Seq)
	finalized, err := s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, err)
	if finalized.Incident.ResolutionCriterion == nil || finalized.Incident.ResolutionCriterion.Version != 2 || !finalized.Incident.ResolutionCriterion.Finalized {
		t.Fatalf("finalize %+v", finalized)
	}
	produced, err := s.Action(ctx, "actor", run)
	assetAssert.NoError(t, err)
	acceptance := readCriterionAcceptance(t, s, a, run)
	if acceptance.Root == nil || acceptance.Root.Criterion == nil || acceptance.Root.Criterion.Version != 2 || acceptance.Root.DefinitionDigest != c.DefinitionDigest || len(acceptance.Root.Definition.Queries) != 1 || !produced.Run.StartedAt.Equal(acceptance.Root.ServerStartedAt) {
		t.Fatalf("missing accepted proof metadata %+v", acceptance.Root)
	}
	fixture, _ := json.MarshalIndent(map[string]any{"draftRequest": draft, "draftSuccess": first, "finalizeRequest": final, "finalizeSuccess": finalized, "retainedAcceptance": acceptance}, "", "  ")
	if fixturePath := os.Getenv("DATATUG_CRITERION_FIXTURE_OUTPUT"); fixturePath != "" {
		assetAssert.NoError(t, os.WriteFile(fixturePath, fixture, 0600))
	}
	replay, err := s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, err)
	if !replay.Replayed || replay.Event.ID != finalized.Event.ID {
		t.Fatal("finalize retry appended")
	}
	// Rename advances Session bookkeeping; exact historical successes do not
	// recapture the obsolete expectedSessionVersion or change their intent.
	opScope, _ := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	_, core, _, principal, err := s.shippingSessions.owner(ctx, "actor", opScope)
	assetAssert.NoError(t, err)
	snapshot, err := core.GetSnapshot(ctx, principal, draft.Evidence.Context.SessionID)
	assetAssert.NoError(t, err)
	_, err = core.Execute(ctx, principal, sessioncontext.Command{OpID: "criterion-bookkeeping", Action: "renameSession", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, Title: "Renamed after acceptance"})
	assetAssert.NoError(t, err)
	replay, err = s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	if !replay.Replayed || replay.Event.ID != first.Event.ID {
		t.Fatal("draft historical replay changed")
	}
	revision, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	a.Action = "reset"
	a.OperationID = "criterion-reset"
	a.Expected = &revision.ShippingPointer
	_, err = s.ShippingAction(ctx, "actor", a)
	assetAssert.NoError(t, err)
	replay, err = s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, err)
	if !replay.Replayed {
		t.Fatal("reset prevented historical success")
	}
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "criterion-revoke", ExpectedRevision: 1, Enabled: false})
	assetAssert.NoError(t, err)
	denied, err := s.IncidentAction(ctx, "actor", final)
	if err == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
		t.Fatal("revoked replay returned protected receipt")
	}
}
func TestCriterionDraftBlocksFirstMatchingRootAndPreservesOrdinaryUnrelatedRoots(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	accepted, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	out, err := s.Action(ctx, "actor", run)
	if !errors.Is(err, ErrDetectiveConflict) || out.Run != nil {
		t.Fatalf("draft admitted first root %+v %v", out, err)
	}
	// A different root may use the designated Check as a nested dependency.
	wrapper := detective.Check{ID: "unrelated-wrapper", Title: "Unrelated baseline", Inputs: []detective.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: run.CheckID, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
	_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-wrapper", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &wrapper}})
	assetAssert.NoError(t, err)
	baseline := run
	baseline.CheckID = wrapper.ID
	baseline.OperationID = "unrelated-baseline"
	_, err = s.Action(ctx, "actor", baseline)
	assetAssert.NoError(t, err)
	current, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, err)
	final := criterionFinalizeRequest(draft, current.Incident.LastSeq)
	finalized, err := s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, err)
	if finalized.Event.Seq <= accepted.Event.Seq {
		t.Fatal("finalization absent")
	}
}
func TestCriterionPreDraftPendingFailedCompletedAndVersionHistoryCannotEvade(t *testing.T) {
	for _, kind := range []string{"completed", "pending", "failed", "old-version", "missing-run", "corrupt-root"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s, a, run, draft := criterionFixture(t)
			_, err := s.Action(ctx, "actor", run)
			assetAssert.NoError(t, err)
			assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				ar, ac := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
				if e := tx.Get(ctx, ar); e != nil {
					return e
				}
				rr, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, ac.RunID)
				if e != nil {
					return e
				}
				var value detective.CheckRun
				if e = json.Unmarshal(doc.Payload, &value); e != nil {
					return e
				}
				if kind == "pending" {
					value.ExecutionStatus = "pending"
					ac.Completed = false
				}
				if kind == "failed" {
					value.ExecutionStatus = "error"
					value.Outcome = "unknown"
				}
				if kind == "corrupt-root" {
					ac.Root.DefinitionDigest = "corrupt"
				}
				if kind == "missing-run" {
					return tx.Delete(ctx, rr.Key())
				}
				if e = writeDetectiveDocument(ctx, tx, rr, doc, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, ac.RunID, 2, value, s.now()); e != nil {
					return e
				}
				return tx.Set(ctx, ar)
			}))
			if kind == "old-version" {
				var check detective.Check
				assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
					return readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveChecksCollection, run.CheckID, &check)
				}))
				check.Title = "Changed root version"
				_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "change-root-version", IfMatch: check.Version, ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
				assetAssert.NoError(t, err)
			}
			view, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
			assetAssert.NoError(t, err)
			seq := view.Incident.LastSeq
			draft.ExpectedSeq = &seq
			staged, err := s.IncidentAction(ctx, "actor", draft)
			assetAssert.NoError(t, err)
			result, err := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, staged.Event.Seq))
			if err == nil || !reflect.DeepEqual(result, HostedIncidentResponse{}) {
				t.Fatalf("history %s admitted %+v %v", kind, result, err)
			}
		})
	}
}

type criterionFaultDB struct {
	dal.DB
	fail       int
	completion error
}
type criterionFaultTx struct {
	dal.ReadwriteTransaction
	writes int
	fail   int
}

func (db criterionFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	err := db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, &criterionFaultTx{ReadwriteTransaction: tx, fail: db.fail})
	}, opts...)
	if err != nil {
		return err
	}
	return db.completion
}
func (tx *criterionFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.writes > 0 {
		return errors.New("criterion read after write")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx *criterionFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.writes > 0 {
		return nil, errors.New("criterion query after write")
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func (tx *criterionFaultTx) Set(ctx context.Context, r record.Record) error {
	tx.writes++
	if tx.writes == tx.fail {
		return errors.New("criterion write fault")
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func (tx *criterionFaultTx) Insert(ctx context.Context, r record.Record, opts ...dal.InsertOption) error {
	tx.writes++
	if tx.writes == tx.fail {
		return errors.New("criterion write fault")
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, opts...)
}
func TestCriterionEveryDraftWriteAtomicAndLostSuccess(t *testing.T) {
	for fail := 1; fail <= 7; fail++ {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			s, _, _, draft := criterionFixture(t)
			base := s.project.db
			s.project.db = criterionFaultDB{DB: base, fail: fail}
			out, err := s.IncidentAction(context.Background(), "actor", draft)
			if err == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
				t.Fatalf("write %d leaked success %+v %v", fail, out, err)
			}
			s.project.db = base
			view, err := s.ProjectIncident(context.Background(), "actor", draft.SpaceID, draft.Project, draft.Environment, draft.IncidentRef)
			assetAssert.NoError(t, err)
			if view.Incident.ResolutionCriterion != nil || view.Incident.LastSeq != *draft.ExpectedSeq {
				t.Fatal("partial criterion commit")
			}
			_, err = s.IncidentAction(context.Background(), "actor", draft)
			assetAssert.NoError(t, err)
		})
	}
	s, _, _, draft := criterionFixture(t)
	base := s.project.db
	s.project.db = criterionFaultDB{DB: base, completion: errors.New("lost acknowledgement")}
	out, err := s.IncidentAction(context.Background(), "actor", draft)
	if err == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
		t.Fatal("completion leaked success")
	}
	s.project.db = base
	ack, err := s.IncidentAction(context.Background(), "actor", draft)
	assetAssert.NoError(t, err)
	if !ack.Replayed {
		t.Fatal("lost commit was repeated")
	}
}
func TestCriterionFinalizeAndFirstRootSerialize(t *testing.T) {
	for i := 0; i < 3; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			s, _, run, draft := criterionFixture(t)
			ctx := context.Background()
			staged, err := s.IncidentAction(ctx, "actor", draft)
			assetAssert.NoError(t, err)
			final := criterionFinalizeRequest(draft, staged.Event.Seq)
			s.project.db = newCriterionBarrierDB(s.project.db)
			start := make(chan struct{})
			finalDone := make(chan error, 1)
			runDone := make(chan error, 1)
			go func() { <-start; _, e := s.IncidentAction(ctx, "actor", final); finalDone <- e }()
			go func() { <-start; _, e := s.Action(ctx, "actor", run); runDone <- e }()
			close(start)
			assetAssert.NoError(t, <-finalDone)
			runErr := <-runDone
			if runErr != nil && !errors.Is(runErr, ErrDetectiveConflict) {
				t.Fatalf("unexpected first root error %v", runErr)
			}
			if runErr != nil {
				_, err = s.Action(ctx, "actor", run)
				assetAssert.NoError(t, err)
			}
		})
	}
}
func TestCriterionPreDraftRaceCannotLoseAcceptedRoot(t *testing.T) {
	for i := 0; i < 3; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			s, _, run, draft := criterionFixture(t)
			ctx := context.Background()
			s.project.db = newCriterionBarrierDB(s.project.db)
			start := make(chan struct{})
			draftDone := make(chan HostedIncidentResponse, 1)
			draftErr := make(chan error, 1)
			runDone := make(chan error, 1)
			go func() { <-start; r, e := s.IncidentAction(ctx, "actor", draft); draftDone <- r; draftErr <- e }()
			go func() { <-start; _, e := s.Action(ctx, "actor", run); runDone <- e }()
			close(start)
			staged := <-draftDone
			assetAssert.NoError(t, <-draftErr)
			runErr := <-runDone
			if runErr != nil && !errors.Is(runErr, ErrDetectiveConflict) {
				t.Fatalf("unexpected race error %v", runErr)
			}
			_, err := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, staged.Event.Seq))
			if runErr == nil && err == nil {
				t.Fatal("finalized after accepted predraft root")
			}
			if runErr != nil {
				assetAssert.NoError(t, err)
			}
		})
	}
}
func TestCriterionWholeClosureAndChangedChildCannotFinalize(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	var child detective.Check
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveChecksCollection, run.CheckID, &child)
	}))
	published := detective.PublishedValidator{ID: "criterion-published", Title: "One received request", Validator: detective.Validator{ID: "one-request", Scope: "set", Kind: "row-count", Severity: "error", Expected: valuePointerForCriterion()}}
	_, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "criterion-publish-validator", ActionRequest: detective.ActionRequest{Type: "save-validator", Project: a.ProjectID, Validator: &published}})
	assetAssert.NoError(t, err)
	locals := detective.QueryValidators{QueryID: "shipping/receipt", Validators: []detective.Validator{{ID: "published-use", ValidatorID: published.ID}}}
	_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "criterion-query-local", ActionRequest: detective.ActionRequest{Type: "save-query-validators", Project: a.ProjectID, QueryValidators: &locals}})
	assetAssert.NoError(t, err)
	root := detective.Check{ID: "criterion-parent", Title: "Parent", Inputs: child.Inputs, Steps: []detective.Step{{ID: "child", Kind: "check", CheckID: child.ID, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
	_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "criterion-parent-save", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &root}})
	assetAssert.NoError(t, err)
	draft.Criterion.CheckID = root.ID
	staged, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	var state nativeCriterionState
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		state, _, e = readCriterionState(ctx, tx, scope, criterionStateID(draft.IncidentRef))
		return e
	}))
	if len(state.Definition.Dependencies) != 1 || len(state.Definition.Queries) != 1 || len(state.Definition.PublishedValidators) != 1 || len(state.Definition.QueryValidators) != 1 {
		t.Fatalf("incomplete closure %+v", state.Definition)
	}
	child.Title = "Changed child"
	_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "criterion-child-change", IfMatch: child.Version, ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &child}})
	assetAssert.NoError(t, err)
	_, err = s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, staged.Event.Seq))
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("changed closure finalized %v", err)
	}
}

func valuePointerForCriterion() *detective.Value { v := apicontract.NewIntegerValue("1"); return &v }

// Let both operations finish their owning native readonly preparation before
// competing at the actual DAL RW boundary. The memory adapter's outer readonly
// RLock cannot nest an authorization RLock once an unrelated writer is queued.
// No records, transaction outcomes or conflict checks are replaced.
type criterionBarrierDB struct {
	dal.DB
	mu          sync.Mutex
	arrivals    int
	ready       chan struct{}
	finished    chan struct{}
	completions int
}

func newCriterionBarrierDB(db dal.DB) *criterionBarrierDB {
	return &criterionBarrierDB{DB: db, ready: make(chan struct{}), finished: make(chan struct{})}
}
func (db *criterionBarrierDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	db.mu.Lock()
	db.arrivals++
	n := db.arrivals
	if n == 2 {
		close(db.ready)
	}
	db.mu.Unlock()
	if n <= 2 {
		select {
		case <-db.ready:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	err := db.DB.RunReadwriteTransaction(ctx, f, opts...)
	if n <= 2 {
		db.mu.Lock()
		db.completions++
		if db.completions == 2 {
			close(db.finished)
		}
		db.mu.Unlock()
		select {
		case <-db.finished:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}
func TestCriterionLegacyManifestStandaloneAndMissingIndex(t *testing.T) {
	t.Run("legacy selected manifest", func(t *testing.T) {
		ctx := context.Background()
		s, a, run, draft := criterionFixture(t)
		_, err := s.Action(ctx, "actor", run)
		assetAssert.NoError(t, err)
		assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, value := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
			if e := tx.Get(ctx, r); e != nil {
				return e
			}
			value.Root = nil
			return tx.Set(ctx, r)
		}))
		view, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
		assetAssert.NoError(t, err)
		draft.ExpectedSeq = &view.Incident.LastSeq
		staged, err := s.IncidentAction(ctx, "actor", draft)
		assetAssert.NoError(t, err)
		_, err = s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, staged.Event.Seq))
		if !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("legacy accepted root disappeared %v", err)
		}
	})
	t.Run("standalone baseline", func(t *testing.T) {
		ctx := context.Background()
		s, _, run, draft := criterionFixture(t)
		run.Evidence = nil
		_, err := s.Action(ctx, "actor", run)
		assetAssert.NoError(t, err)
		staged, err := s.IncidentAction(ctx, "actor", draft)
		assetAssert.NoError(t, err)
		_, err = s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, staged.Event.Seq))
		assetAssert.NoError(t, err)
	})
	t.Run("missing index", func(t *testing.T) {
		ctx := context.Background()
		s, a, run, draft := criterionFixture(t)
		_, err := s.IncidentAction(ctx, "actor", draft)
		assetAssert.NoError(t, err)
		assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, models4datatug.NewDetectiveDocumentKey(a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, criterionIndexID))
		}))
		out, err := s.Action(ctx, "actor", run)
		if !errors.Is(err, ErrDetectiveUnavailable) || out.Run != nil {
			t.Fatalf("missing index admitted root %+v %v", out, err)
		}
	})
}
func TestCriterionHistoryExhaustionCannotBecomeNoPriorRoots(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	result, err := s.Action(ctx, "actor", run)
	assetAssert.NoError(t, err)
	original := readCriterionAcceptance(t, s, a, run)
	// Valid typed raw historical records under the actual owner; >200 must
	// refuse even after encountering a matching root, rather than stop early.
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < criterionLimit; i++ {
			operation := fmt.Sprintf("historical-%03d", i)
			r, value := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", operation)
			*value = *original
			value.OperationID = operation
			value.RunID = detectiveRunID("actor", operation)
			if e := tx.Insert(ctx, r); e != nil {
				return e
			}
			rr, doc := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, value.RunID)
			snapshot := *result.Run
			snapshot.ID = value.RunID
			if e := writeDetectiveDocument(ctx, tx, rr, doc, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, value.RunID, 1, snapshot, s.now()); e != nil {
				return e
			}
		}
		return nil
	}))
	view, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
	assetAssert.NoError(t, err)
	draft.ExpectedSeq = &view.Incident.LastSeq
	staged, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	out, err := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, staged.Event.Seq))
	if !errors.Is(err, ErrDetectiveCapacity) || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
		t.Fatalf("exhausted history admitted %+v %v", out, err)
	}
}
