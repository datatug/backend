package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"reflect"
	"testing"
)

type criterionResidualAckDB struct {
	dal.DB
	committed bool
}

func (db *criterionResidualAckDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	e := db.DB.RunReadwriteTransaction(ctx, f, o...)
	if e == nil && !db.committed {
		db.committed = true
		return errors.New("lost acceptance response")
	}
	return e
}
func TestDetectiveResidualAcceptedLeaseCannotHideMissingPendingRun(t *testing.T) {
	ctx := context.Background()
	s, a, run, _ := criterionFixture(t)
	base := s.project.db
	lost := &criterionResidualAckDB{DB: base}
	s.project.db = lost
	out, e := s.Action(ctx, "actor", run)
	s.project.db = base
	if e == nil || out.Run != nil || !lost.committed {
		t.Fatal("missing lost-acceptance boundary", e)
	}
	accepted := readCriterionAcceptance(t, s, a, run)
	if accepted.Completed || accepted.Generation != 1 {
		t.Fatal("fixture did not retain genuine pending acceptance")
	}
	assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, models4datatug.NewDetectiveDocumentKey(a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, accepted.RunID))
	}))
	refused, e := s.Action(ctx, "actor", run)
	if !errors.Is(e, ErrDetectiveUnavailable) || refused.Run != nil {
		t.Fatal("leased acceptance hid missing pending run", e)
	}
}

func TestDetectiveResidualCheckReplayAndFinalizationRecheckRetainedQueryClosure(t *testing.T) {
	t.Run("replay", func(t *testing.T) {
		ctx := context.Background()
		s, a, run, _ := criterionFixture(t)
		_, e := s.Action(ctx, "actor", run)
		assetAssert.NoError(t, e)
		assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, v := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
			if e := tx.Get(ctx, r); e != nil {
				return e
			}
			for id, q := range v.AcceptedQueries {
				q.JSON = json.RawMessage(`{`)
				v.AcceptedQueries[id] = q
			}
			return tx.Set(ctx, r)
		}))
		out, e := s.Action(ctx, "actor", run)
		if !errors.Is(e, ErrDetectiveUnavailable) || out.Run != nil {
			t.Fatal("corrupt retained Check closure replayed", e)
		}
	})
	t.Run("completion", func(t *testing.T) {
		f, execution := newSessionNativeExecutionFixture(t)
		request := execution.action()
		changed := false
		f.detective.execute = &timeWarpExecutor{delegate: f.detective.execute, onExecute: func() {
			if changed {
				return
			}
			changed = true
			assetAssert.NoError(t, f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, v := models4datatug.NewDetectiveRunAcceptanceRecord(request.SpaceID, request.Project, "actor", request.OperationID)
				if e := tx.Get(ctx, r); e != nil {
					return e
				}
				for id, q := range v.AcceptedQueries {
					q.JSON = json.RawMessage(`{`)
					v.AcceptedQueries[id] = q
				}
				return tx.Set(ctx, r)
			}))
		}}
		out, e := f.detective.Action(f.ctx, "actor", request)
		if !changed || !errors.Is(e, ErrDetectiveUnavailable) || out.Run != nil {
			t.Fatal("changed accepted Check closure published at completion", changed, e)
		}
		r, _ := models4datatug.NewDetectiveReceiptRecord(request.SpaceID, request.Project, "actor", request.OperationID)
		e = f.db.Get(f.ctx, r)
		if e != nil && !record.IsNotFound(e) {
			t.Fatal(e)
		}
		if r.Exists() {
			t.Fatal("failed completion retained success receipt")
		}
	})
}

type criterionResidualRunWriteTx struct {
	dal.ReadwriteTransaction
	collection string
	hit        *bool
}

func (tx criterionResidualRunWriteTx) reject(r record.Record) error {
	if r.Key().Collection() == tx.collection {
		*tx.hit = true
		return errors.New("owning run publication write unavailable")
	}
	return nil
}
func (tx criterionResidualRunWriteTx) Set(ctx context.Context, r record.Record) error {
	if e := tx.reject(r); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}
func (tx criterionResidualRunWriteTx) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	if e := tx.reject(r); e != nil {
		return e
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}
func TestDetectiveResidualAcceptanceFenceAndAuditWriteFailuresRollBack(t *testing.T) {
	for _, collection := range []string{models4datatug.DetectiveIncidentIntentsCollection, models4datatug.DetectiveAuditCollection, models4datatug.DetectiveRunsCollection} {
		t.Run(collection, func(t *testing.T) {
			ctx := context.Background()
			s, a, run, draft := criterionFixture(t)
			first, e := s.IncidentAction(ctx, "actor", draft)
			assetAssert.NoError(t, e)
			_, e = s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
			assetAssert.NoError(t, e)
			before, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
			assetAssert.NoError(t, e)
			base := s.project.db
			hit := false
			s.project.db = incidentFaultDB{DB: base, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
				return criterionResidualRunWriteTx{tx, collection, &hit}
			}}
			out, e := s.Action(ctx, "actor", run)
			s.project.db = base
			if !hit || e == nil || out.Run != nil {
				t.Fatal("acceptance write failure swallowed", collection, e)
			}
			after, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", draft.IncidentRef)
			assetAssert.NoError(t, e)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("acceptance failure mutated Incident")
			}
			r, _ := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
			e = base.Get(ctx, r)
			if e != nil && !record.IsNotFound(e) {
				t.Fatal(e)
			}
			if r.Exists() {
				t.Fatal("failed acceptance left durable success")
			}
		})
	}
}

// A normal admitted non-native Demo query grants no native criterion proof.
func TestCriterionResidualOrdinarySourceCannotAcquireNativeDefinitionAdmission(t *testing.T) {
	ctx := context.Background()
	s, a, _, draft := criterionFixture(t)
	query := embeddedDemoQueries()[0]
	query.ID = "ordinary-criterion-query"
	query.FolderPath = "ordinary"
	query.CreatedAt = "2026-10-21T12:00:00Z"
	save := sharedQuerySaveRequest(a.ProjectID, "save-ordinary-criterion-query")
	save.Query = query
	_, e := s.project.SaveSharedProjectQuery(ctx, "actor", a.SpaceID, save)
	assetAssert.NoError(t, e)
	check := detective.Check{ID: "ordinary-criterion-check", Title: "Ordinary source", Steps: []detective.Step{{ID: "query", Kind: "query", QueryID: "ordinary/ordinary-criterion-query"}}}
	_, e = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-ordinary-criterion-check", ActionRequest: detective.ActionRequest{Project: a.ProjectID, Type: "save-check", Check: &check}})
	assetAssert.NoError(t, e)
	draft.Criterion.CheckID = check.ID
	out, e := s.IncidentAction(ctx, "actor", draft)
	if !errors.Is(e, ErrDetectiveInvalid) || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
		t.Fatal("ordinary source granted native criterion", e)
	}
}
