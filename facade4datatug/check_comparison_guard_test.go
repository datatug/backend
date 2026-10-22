package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

type checkGuardWritesDB struct {
	dal.DB
	writes *int
}
type checkGuardWritesTx struct {
	dal.ReadwriteTransaction
	writes *int
}

func (db checkGuardWritesDB) RunReadwriteTransaction(ctx context.Context, work dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return work(ctx, checkGuardWritesTx{tx, db.writes})
	}, opts...)
}
func (tx checkGuardWritesTx) Set(context.Context, record.Record) error {
	*tx.writes++
	return errors.New("unexpected Check admission write")
}
func (tx checkGuardWritesTx) Insert(context.Context, record.Record, ...dal.InsertOption) error {
	*tx.writes++
	return errors.New("unexpected Check admission insert")
}
func checkComparisonQuery() datatug.QueryDefWithFolderPath {
	q := shippingSQLDefinition("SELECT r.order_id AS member,r.request_id AS observation,'lane' AS lane,r.request_id AS event,1 AS sequence,'2018-05-20T10:00:00Z' AS time,'synthetic-shipping-utc' AS clock,1000 AS precision,'pass' AS status,@control_id AS anchor FROM requests r WHERE r.order_id=@order_id")
	q.ID = "comparison-guard"
	q.FolderPath = "shipping"
	q.Parameters = datatug.Parameters{{ID: "order_id", Type: "integer", IsRequired: true}, {ID: "control_id", Type: "integer", IsRequired: true}}
	q.Recordsets = []datatug.RecordsetDefinition{{Columns: datatug.RecordsetColumnDefs{{Name: "member", Type: "integer"}, {Name: "observation", Type: "string"}, {Name: "lane", Type: "string"}, {Name: "event", Type: "string"}, {Name: "sequence", Type: "integer"}, {Name: "time", Type: "string"}, {Name: "clock", Type: "string"}, {Name: "precision", Type: "integer"}, {Name: "status", Type: "string"}, {Name: "anchor", Type: "integer"}}}}
	q.Comparison = &datatug.QueryComparison{Kind: "pair", PrimaryInput: "order_id", ControlInput: "control_id", Projection: datatug.QueryComparisonProjection{MemberColumn: "member", ObservationColumn: "observation", LaneColumn: "lane", EventColumn: "event", SequenceColumn: "sequence", TimeColumn: "time", ClockDomainColumn: "clock", PrecisionColumn: "precision", StatusColumn: "status", AnchorColumn: "anchor"}}
	return q
}
func TestCheckComparisonDirectAndTransitiveClosureRefusesBeforeWrites(t *testing.T) {
	for _, nested := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "transitive"}[nested], func(t *testing.T) {
			s, a, query, _, _ := shippingEvidenceFixtureWithCase(t, false)
			ctx := context.Background()
			comparison := checkComparisonQuery()
			assetAssert.NoError(t, comparison.Validate())
			assetAssert.NoError(t, admitShippingSQL(comparison.QueryDef))
			shippingSaveTestQuery(t, s, a, comparison)
			input := detective.Input{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}
			child := detective.Check{ID: "comparison-child", Title: "Comparison child", Inputs: []detective.Input{input}, Steps: []detective.Step{{ID: "pair", Kind: "query", QueryID: "shipping/comparison-guard", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}, {Input: "control_id", FromInput: "order_id"}}}}}
			child = saveSemanticPreflightCheck(t, s, a, child, "comparison-save-child")
			root := child
			if nested {
				root = detective.Check{ID: "comparison-parent", Title: "Parent", Inputs: []detective.Input{input}, Steps: []detective.Step{{ID: "child", Kind: "check", CheckID: child.ID, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
				root = saveSemanticPreflightCheck(t, s, a, root, "comparison-save-parent")
			}
			executor := &detectiveFixtureExecutor{}
			s.execute = executor
			writes := 0
			s.project.db = checkGuardWritesDB{DB: s.project.db, writes: &writes}
			_, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "comparison-run-refused", ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, Environment: "demo", CheckID: root.ID, Inputs: map[string]detective.InputValue{"order_id": {Scalar: query.Inputs["order_id"].Scalar}}}})
			assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
			assetAssert.Equal(t, 0, writes)
			assetAssert.Equal(t, 0, executor.calls)
			view, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", query.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			seq := view.Incident.LastSeq
			_, err = s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "comparison-draft-refused", IncidentRef: query.Evidence.IncidentRef, ExpectedSeq: &seq, Type: "criterion-draft", Criterion: &HostedCriterionDraft{Version: 1, CheckID: root.ID, MaxAgeSeconds: 3600}, Evidence: query.Evidence})
			assetAssert.Error(t, err)
			assetAssert.Equal(t, 0, writes)
			assetAssert.Equal(t, 0, executor.calls)
		})
	}
}
