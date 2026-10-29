package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"reflect"
	"testing"
	"time"
)

func criterionAlternateEvidence(t *testing.T, s *DetectiveService, draft HostedIncidentAction) *models4datatug.ShippingEvidenceRequest {
	t.Helper()
	ctx := context.Background()
	scope, err := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", draft.Project, draft.SpaceID, draft.Project)
	assetAssert.NoError(t, err)
	_, core, _, p, err := s.shippingSessions.owner(ctx, "actor", scope)
	assetAssert.NoError(t, err)
	source, subject, err := s.ShippingContextScope(ctx, "actor", draft.SpaceID, draft.Project, draft.Environment)
	assetAssert.NoError(t, err)
	created, err := core.Execute(ctx, p, sessioncontext.Command{OpID: "alternate-create", Action: "createSession", SessionID: "alternate-session", BagID: "alternate-bag", DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Scope: &source, Title: "Alternate actual selection"})
	assetAssert.NoError(t, err)
	value := apicontract.NewIntegerValue("11045")
	put, err := core.Execute(ctx, p, sessioncontext.Command{OpID: "alternate-put", Action: "putEntry", SessionID: "alternate-session", BagID: "alternate-bag", EntryID: "alternate-entry", RevisionID: "alternate-revision", ExpectedVersion: created.Receipt.SessionVersion, ExpectedBagVersion: 1, Scope: &source, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
	assetAssert.NoError(t, err)
	snapshot, err := core.GetSnapshot(ctx, p, "alternate-session")
	assetAssert.NoError(t, err)
	enabled := true
	_, err = core.Execute(ctx, p, sessioncontext.Command{OpID: "alternate-apply", Action: "applyContext", SessionID: "alternate-session", BagID: "alternate-bag", ExpectedVersion: put.Receipt.SessionVersion, ExpectedBagVersion: snapshot.Bags[0].Version, ExpectedContextSetID: snapshot.ContextSet.ID, Scope: &source, Enabled: &enabled, Selection: []sessioncontext.EntryRef{{EntryID: "alternate-entry", RevisionID: "alternate-revision"}}})
	assetAssert.NoError(t, err)
	snapshot, err = core.GetSnapshot(ctx, p, "alternate-session")
	assetAssert.NoError(t, err)
	return &models4datatug.ShippingEvidenceRequest{Retention: "project-pinned", IncidentRef: draft.IncidentRef, Context: models4datatug.ShippingEvidenceContext{SessionID: snapshot.Session.ID, ExpectedSessionVersion: snapshot.Session.Version, ExpectedContextSetID: snapshot.ContextSet.ID, Scope: source, Bindings: []models4datatug.ShippingEvidenceBinding{{InputName: "order_id", EntryID: "alternate-entry", RevisionID: "alternate-revision"}}}}
}
func criterionReadOperation(t *testing.T, s *DetectiveService, r HostedIncidentAction) criterionOperation {
	t.Helper()
	var out criterionOperation
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, r.SpaceID, r.Project, models4datatug.DetectiveIncidentIntentsCollection, criterionOperationID("actor", r.OperationID), &out)
	}))
	return out
}
func criterionReplaceOperation(t *testing.T, s *DetectiveService, r HostedIncidentAction, op criterionOperation) {
	t.Helper()
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rec, doc, e := readDetectiveDocument(ctx, tx, r.SpaceID, r.Project, models4datatug.DetectiveIncidentIntentsCollection, criterionOperationID("actor", r.OperationID))
		if e != nil {
			return e
		}
		return writeDetectiveDocument(ctx, tx, rec, doc, r.SpaceID, r.Project, models4datatug.DetectiveIncidentIntentsCollection, doc.ID, doc.Revision+1, op, s.now())
	}))
}

type criterionReplayNoWritesDB struct {
	dal.DB
	writes *int
}
type criterionReplayNoWritesTx struct {
	dal.ReadwriteTransaction
	writes *int
}

func (db criterionReplayNoWritesDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, criterionReplayNoWritesTx{tx, db.writes})
	}, opts...)
}
func (tx criterionReplayNoWritesTx) Set(context.Context, record.Record) error {
	*tx.writes++
	return errors.New("unexpected replay Set")
}
func (tx criterionReplayNoWritesTx) Insert(context.Context, record.Record, ...dal.InsertOption) error {
	*tx.writes++
	return errors.New("unexpected replay Insert")
}
func TestCriterionReplayRefusesValidAlternateSelectedState(t *testing.T) {
	ctx := context.Background()
	s, _, _, draft := criterionFixture(t)
	first, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	original := criterionReadOperation(t, s, draft)
	alternate := draft
	alternate.OperationID = "alternate-draft"
	alternate.ExpectedSeq = &first.Event.Seq
	alternate.Criterion = &HostedCriterionDraft{Version: 2, CheckID: draft.Criterion.CheckID, MaxAgeSeconds: draft.Criterion.MaxAgeSeconds}
	alternate.Evidence = criterionAlternateEvidence(t, s, draft)
	_, err = s.IncidentAction(ctx, "actor", alternate)
	assetAssert.NoError(t, err)
	other := criterionReadOperation(t, s, alternate)
	scope := hostedIncidentScope{"actor", draft.SpaceID, draft.Project, draft.Environment}
	assetAssert.NoError(t, validateCriterionState(ctx, scope, other.State))
	// Retained pre-lifecycle history may contain an already-deleted original
	// context. Current command repositories must refuse that unreviewed deletion;
	// the independent alternate Session/Bag remains accessible to this actor.
	nativeScope, _ := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", draft.Project, draft.SpaceID, draft.Project)
	_, core, _, p, err := s.shippingSessions.owner(ctx, "actor", nativeScope)
	assetAssert.NoError(t, err)
	snapshot, err := core.GetSnapshot(ctx, p, draft.Evidence.Context.SessionID)
	assetAssert.NoError(t, err)
	deleteCommand := sessioncontext.Command{OpID: "delete-original", Action: "transitionSession", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, Transition: "delete"}
	_, err = core.Execute(ctx, p, deleteCommand)
	if !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatalf("unverified session deletion accepted: %v", err)
	}
	assetAssert.NoError(t, seedLegacySessionCommand(t, ctx, s.shippingSessions, p, nativeScope, deleteCommand))
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if e := s.authorizeShippingManifestOpen(ctx, tx, draft.SpaceID, draft.Project, draft.Environment, original.State.Manifest); e == nil {
			return errors.New("original deleted Session still open")
		}
		return s.authorizeShippingManifestOpen(ctx, tx, draft.SpaceID, draft.Project, draft.Environment, other.State.Manifest)
	}))
	original.State = other.State
	criterionReplaceOperation(t, s, draft, original)
	view, err := s.ProjectIncident(ctx, "actor", draft.SpaceID, draft.Project, draft.Environment, draft.IncidentRef)
	assetAssert.NoError(t, err)
	writes := 0
	s.project.db = criterionReplayNoWritesDB{s.project.db, &writes}
	out, err := s.IncidentAction(ctx, "actor", draft)
	if err == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) || writes != 0 {
		t.Fatalf("swapped selected State returned original protected success: %+v err=%v writes=%d", out, err, writes)
	}
	after, err := s.ProjectIncident(ctx, "actor", draft.SpaceID, draft.Project, draft.Environment, draft.IncidentRef)
	assetAssert.NoError(t, err)
	if after.Incident.LastSeq != view.Incident.LastSeq {
		t.Fatal("corrupt replay appended")
	}
}

func TestCriterionReplayRefusesCorruptImmutableRelationships(t *testing.T) {
	setPayload := func(op *criterionOperation) {
		raw, err := json.Marshal(op.State.Criterion)
		if err != nil {
			panic(err)
		}
		op.Mutation.Event.Payload = raw
	}
	cases := map[string]func(*criterionOperation){
		"mutation identity":         func(op *criterionOperation) { op.Mutation.MutationID = "criterion-other-operation" },
		"mutation Incident":         func(op *criterionOperation) { op.Mutation.Incident.IncidentID = "INC-999" },
		"mutation type":             func(op *criterionOperation) { op.Mutation.Event.Type = "NoteAdded" },
		"actor kind":                func(op *criterionOperation) { op.Mutation.Event.Actor.Kind = "system" },
		"actor id":                  func(op *criterionOperation) { op.Mutation.Event.Actor.ID = "another-actor" },
		"actor via":                 func(op *criterionOperation) { op.Mutation.Event.Actor.Via = "cli" },
		"expected sequence missing": func(op *criterionOperation) { op.Mutation.ExpectedSeq = nil },
		"expected sequence changed": func(op *criterionOperation) { v := *op.Mutation.ExpectedSeq + 1; op.Mutation.ExpectedSeq = &v },
		"assertion":                 func(op *criterionOperation) { op.Mutation.Event.Assertion.Kind = "observation" },
		"invalid payload":           func(op *criterionOperation) { op.Mutation.Event.Payload = json.RawMessage(`{"version":1}`) },
		"payload state divergence": func(op *criterionOperation) {
			c := op.State.Criterion
			c.MaxAgeSeconds++
			raw, _ := json.Marshal(c)
			op.Mutation.Event.Payload = raw
		},
		"draft max age intent": func(op *criterionOperation) { op.State.Criterion.MaxAgeSeconds++; setPayload(op) },
		"draft version intent": func(op *criterionOperation) { op.State.Criterion.Version++; setPayload(op) },
		"draft becomes finalized": func(op *criterionOperation) {
			op.State.Criterion.Finalized = true
			op.State.Criterion.FinalizedAt = &op.Mutation.Event.At
			setPayload(op)
		},
		"original evidence audit version": func(op *criterionOperation) { op.State.Evidence.Context.ExpectedSessionVersion++ },
		"original evidence binding":       func(op *criterionOperation) { op.State.Evidence.Context.Bindings[0].RevisionID = "another-revision" },
		"original evidence Case":          func(op *criterionOperation) { op.State.Evidence.CaseID = "another-case" },
		"inactive operation snapshot":     func(op *criterionOperation) { op.State.Active = false },
		"accepted operation snapshot":     func(op *criterionOperation) { op.State.Accepted = true },
	}
	for name, alter := range cases {
		t.Run(name, func(t *testing.T) {
			s, _, _, draft := criterionFixture(t)
			_, err := s.IncidentAction(context.Background(), "actor", draft)
			assetAssert.NoError(t, err)
			op := criterionReadOperation(t, s, draft)
			alter(&op)
			criterionReplaceOperation(t, s, draft, op)
			writes := 0
			s.project.db = criterionReplayNoWritesDB{s.project.db, &writes}
			out, err := s.IncidentAction(context.Background(), "actor", draft)
			if err == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) || writes != 0 {
				t.Fatalf("corrupt relationship returned success %+v err=%v writes=%d", out, err, writes)
			}
		})
	}
	for name, alter := range map[string]func(*criterionOperation){
		"final version not N plus one": func(op *criterionOperation) { op.State.Criterion.Version++; setPayload(op) },
		"final event time mismatch": func(op *criterionOperation) {
			at := op.Mutation.Event.At.Add(time.Second)
			op.State.Criterion.FinalizedAt = &at
			setPayload(op)
		},
		"final not finalized": func(op *criterionOperation) {
			op.State.Criterion.Finalized = false
			op.State.Criterion.FinalizedAt = nil
			setPayload(op)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _, draft := criterionFixture(t)
			first, err := s.IncidentAction(context.Background(), "actor", draft)
			assetAssert.NoError(t, err)
			final := criterionFinalizeRequest(draft, first.Event.Seq)
			_, err = s.IncidentAction(context.Background(), "actor", final)
			assetAssert.NoError(t, err)
			op := criterionReadOperation(t, s, final)
			alter(&op)
			criterionReplaceOperation(t, s, final, op)
			writes := 0
			s.project.db = criterionReplayNoWritesDB{s.project.db, &writes}
			out, err := s.IncidentAction(context.Background(), "actor", final)
			if err == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) || writes != 0 {
				t.Fatalf("corrupt final relationship returned success %+v err=%v writes=%d", out, err, writes)
			}
		})
	}
}
