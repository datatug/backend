package facade4datatug

import (
	"context"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

type semanticPreflightMovingDB struct {
	dal.DB
	fired  bool
	change func()
}
type semanticPreflightMovingTx struct {
	dal.ReadTransaction
	listed *bool
}

func (tx semanticPreflightMovingTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if structured, ok := q.(dal.StructuredQuery); ok && structured.From().Base().Name() == models4datatug.DetectiveChecksCollection {
		*tx.listed = true
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func (db *semanticPreflightMovingDB) RunReadonlyTransaction(ctx context.Context, work dal.ROTxWorker, opts ...dal.TransactionOption) error {
	listed := false
	err := db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return work(ctx, semanticPreflightMovingTx{ReadTransaction: tx, listed: &listed})
	}, opts...)
	// The actual owning transaction has completed; mutate before the endpoint's
	// final admission, without replacing its reads/auth/fence/transaction work.
	if err == nil && listed && !db.fired {
		db.fired = true
		db.change()
	}
	return err
}
func saveSemanticPreflightCheck(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, check detective.Check, op string) detective.Check {
	t.Helper()
	response, err := s.Action(context.Background(), "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: op, IfMatch: check.Version, ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
	assetAssert.NoError(t, err)
	return *response.Check
}
func setupSemanticPreflightClosure(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction) (detective.Check, detective.PublishedValidator) {
	t.Helper()
	one := apicontract.NewIntegerValue("1")
	published := detective.PublishedValidator{ID: "preflight-published", Title: "Published rule", Validator: detective.Validator{ID: "rows", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}
	response, err := s.Action(context.Background(), "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-preflight-published", ActionRequest: detective.ActionRequest{Type: "save-validator", Project: a.ProjectID, Validator: &published}})
	assetAssert.NoError(t, err)
	published = *response.Validator
	child := detective.Check{ID: "preflight-child", Title: "Child", Inputs: []detective.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "receipt", Kind: "query", QueryID: "shipping/request-receipt", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detective.Validator{{ID: "published", ValidatorID: published.ID}}}}}
	child = saveSemanticPreflightCheck(t, s, a, child, "save-preflight-child")
	parent := detective.Check{ID: "preflight-parent", Title: "Parent", Inputs: child.Inputs, Steps: []detective.Step{{ID: "child", Kind: "check", CheckID: child.ID, Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}}}}
	saveSemanticPreflightCheck(t, s, a, parent, "save-preflight-parent")
	return child, published
}
func TestNativeSemanticPreflightFullClosureAndCurrentFence(t *testing.T) {
	for _, mode := range []string{"child", "published", "query-local", "query", "source", "publication", "rights"} {
		t.Run(mode, func(t *testing.T) {
			s, a, request := nativePreflightSelection(t)
			child, published := setupSemanticPreflightClosure(t, s, a)
			before, err := s.ApplicableNativeSemantic(context.Background(), "actor", request)
			assetAssert.NoError(t, err)
			var parent models4datatug.NativeSemanticCheckSuggestion
			for _, check := range before.Checks {
				if check.ID == "preflight-parent" {
					parent = check
				}
			}
			if !parent.Ready {
				t.Fatal("actual complete parent closure not input-bindable")
			}
			base := s.project.db
			changing := &semanticPreflightMovingDB{DB: base}
			changing.change = func() {
				switch mode {
				case "child":
					child.Title = "Changed child"
					saveSemanticPreflightCheck(t, s, a, child, "change-preflight-child")
				case "published":
					published.Title = "Changed published rule"
					_, err := s.Action(context.Background(), "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "change-preflight-published", IfMatch: published.Version, ActionRequest: detective.ActionRequest{Type: "save-validator", Project: a.ProjectID, Validator: &published}})
					assetAssert.NoError(t, err)
				case "query-local":
					one := apicontract.NewIntegerValue("1")
					local := detective.QueryValidators{QueryID: "shipping/request-receipt", Validators: []detective.Validator{{ID: "local-rows", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}
					_, err := s.Action(context.Background(), "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "change-preflight-local", ActionRequest: detective.ActionRequest{Type: "save-query-validators", Project: a.ProjectID, QueryValidators: &local}})
					assetAssert.NoError(t, err)
				case "query":
					r, q := models4datatug.NewSharedProjectQueryRecord(a.SpaceID, a.ProjectID, "shipping", "request-receipt")
					assetAssert.NoError(t, base.Get(context.Background(), r))
					q.Query.Title = "Changed query"
					shippingSaveTestQuery(t, s, a, q.Query)
				case "source":
					meta, _, err := s.ReadShippingRevision(context.Background(), "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
					assetAssert.NoError(t, err)
					action := a
					action.Action = "correct"
					action.OperationID = "change-preflight-source"
					action.Expected = &meta.ShippingPointer
					_, err = s.ShippingAction(context.Background(), "actor", action)
					assetAssert.NoError(t, err)
				case "publication":
					_, err := s.PublishShippingSource(context.Background(), "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "revoke-preflight-source", ExpectedRevision: 1, Enabled: false})
					assetAssert.NoError(t, err)
				case "rights":
					assetAssert.NoError(t, base.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						r, admission := models4datatug.NewDetectiveDemoAdmissionRecord(a.SpaceID, a.ProjectID)
						if err := tx.Get(ctx, r); err != nil {
							return err
						}
						admission.ActorID = "revoked"
						return tx.Set(ctx, r)
					}))
				}
			}
			s.project.db = changing
			out, err := s.ApplicableNativeSemantic(context.Background(), "actor", request)
			if !changing.fired || err == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticApplicable{}) {
				t.Fatal("stale suggestion escaped full final fence", mode, err)
			}
			if mode == "child" || mode == "published" || mode == "query-local" || mode == "query" {
				current, err := s.ApplicableNativeSemantic(context.Background(), "actor", request)
				assetAssert.NoError(t, err)
				for _, check := range current.Checks {
					if check.ID == parent.ID {
						if check.Revision != parent.Revision || check.DefinitionDigest == parent.DefinitionDigest {
							t.Fatal("closure digest failed to identify changed dependency", mode)
						}
					}
				}
			}
		})
	}
}
