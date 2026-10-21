package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func shippingCheckActionFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, HostedDetectiveAction) {
	t.Helper()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	check := shippingSaveTestCheck(t, s, a, "fault-check", "shipping/receipt")
	return s, a, HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "fault-check-run", Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: request.Inputs["order_id"].Scalar}}}}
}

func TestShippingCheckAdmissionAndReplayFailuresDoNotAttach(t *testing.T) {
	for _, mode := range []string{"case-mismatch", "wrong-order", "missing-session", "capacity", "replay-no-run", "replay-incomplete-run", "replay-node-missing"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, action := shippingCheckActionFixture(t)
			if mode == "case-mismatch" {
				action.Evidence.CaseID = "not-request-case"
			}
			if mode == "wrong-order" {
				value := apicontract.NewIntegerValue("11062")
				action.Inputs["order_id"] = detective.InputValue{Scalar: &value}
			}
			if mode == "missing-session" {
				action.Evidence.Context.SessionID = "missing-session"
			}
			if mode == "capacity" {
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					var counter shippingPinnedCounter
					r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingEvidenceCapacity", "pinned"), &counter)
					if e != nil {
						return e
					}
					counter.Count = shippingPinnedMax
					return tx.Set(ctx, r)
				}))
			}
			if len(mode) > 6 && mode[:6] == "replay" {
				produced, err := s.Action(ctx, "actor", action)
				assetAssert.NoError(t, err)
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if mode == "replay-node-missing" {
						r, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, produced.Run.Steps[0].Execution.ExecutionID)
						return tx.Delete(ctx, r.Key())
					}
					r, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", action.OperationID)
					if e := tx.Get(ctx, r); e != nil {
						return e
					}
					var response HostedDetectiveResponse
					if e := json.Unmarshal(receipt.Response, &response); e != nil {
						return e
					}
					if mode == "replay-no-run" {
						response.Run = nil
					} else {
						response.Run.ExecutionStatus = "error"
					}
					var e error
					receipt.Response, e = detectiveJSON(response)
					if e != nil {
						return e
					}
					return tx.Set(ctx, r)
				}))
			}
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", action.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			response, err := s.Action(ctx, "actor", action)
			assetAssert.Error(t, err)
			t.Logf("rejected: %v", err)
			assetAssert.Nil(t, response.Run)
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", action.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
		})
	}
}

type shippingFinalWriteFaultDB struct {
	dal.DB
	calls      *int
	collection string
}

func (db shippingFinalWriteFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, opts ...dal.TransactionOption) error {
	*db.calls++
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		fail := ""
		if *db.calls == 2 {
			fail = db.collection
		}
		return worker(ctx, &shippingFaultTx{ReadwriteTransaction: tx, fail: fail})
	}, opts...)
}

func TestShippingCheckFinalizationRefusalsRemainAtomic(t *testing.T) {
	for _, mode := range []string{"manifest", "capacity", "native-context", "attachment-read", models4datatug.DetectivePinnedQuerySnapshotsCollection, models4datatug.DetectiveIncidentRecordsCollection, "shippingEvidenceCapacity", models4datatug.DetectiveRunsCollection} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, action := shippingCheckActionFixture(t)
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", action.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			base := s.project.db
			calls, reads := 0, -1000
			if mode == "manifest" || mode == "capacity" || mode == "native-context" || mode == "attachment-read" {
				wrapped := dal.DB(base)
				if mode == "attachment-read" {
					wrapped = shippingReadFaultDB{DB: base, collection: models4datatug.DetectiveIncidentRecordsCollection, nth: 2, seen: &reads}
				}
				s.project.db = shippingFaultDB{DB: wrapped, before: func() {
					calls++
					if calls != 2 {
						return
					}
					reads = 0
					assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						if mode == "capacity" {
							var counter shippingPinnedCounter
							r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingEvidenceCapacity", "pinned"), &counter)
							if e != nil {
								return e
							}
							counter.Count = shippingPinnedMax
							return tx.Set(ctx, r)
						}
						if mode == "attachment-read" {
							return nil
						}
						r, accepted := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", action.OperationID)
						if e := tx.Get(ctx, r); e != nil {
							return e
						}
						if mode == "manifest" {
							accepted.Manifest.CaseVersion++
						} else {
							accepted.Manifest.Inputs = map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))}
						}
						return tx.Set(ctx, r)
					}))
				}}
			} else {
				s.project.db = shippingFinalWriteFaultDB{DB: base, calls: &calls, collection: mode}
			}
			result, err := s.Action(ctx, "actor", action)
			assetAssert.Error(t, err)
			assetAssert.Nil(t, result.Run)
			assetAssert.Equal(t, 2, calls)
			s.project.db = base
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", action.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
			r, accepted := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", action.OperationID)
			assetAssert.NoError(t, base.Get(ctx, r))
			assetAssert.Equal(t, false, accepted.Completed)
			receipt, _ := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", action.OperationID)
			err = base.Get(ctx, receipt)
			if err != nil && !record.IsNotFound(err) {
				t.Fatal(err)
			}
			assetAssert.Equal(t, false, receipt.Exists())
			snapshot, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, accepted.RunID+"-node-1")
			err = base.Get(ctx, snapshot)
			if err != nil && !record.IsNotFound(err) {
				t.Fatal(err)
			}
			assetAssert.Equal(t, false, snapshot.Exists())
		})
	}
}

func TestShippingCheckFinalizationPreflightRejectsIncompleteAndExcessiveProof(t *testing.T) {
	for _, mode := range []string{"account-revoked", "missing-pin", "excessive"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, action := shippingCheckActionFixture(t)
			produced, err := s.Action(ctx, "actor", action)
			assetAssert.NoError(t, err)
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", action.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			snapshots := []hostedRunNodeSnapshot{{id: "invalid", data: models4datatug.DetectiveQuerySnapshot{}}}
			if mode == "account-revoked" {
				s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
			}
			if mode == "excessive" {
				snapshots[0].data.Pinned = &models4datatug.ShippingRetainedExecution{}
				snapshots[0].data.Result = make([]byte, maxSessionProducedSnapshotBytes)
			}
			_, err = s.finalizeRun(ctx, "actor", action, "unused", 1, *produced.Run, snapshots)
			assetAssert.Error(t, err)
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", action.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
		})
	}
}

func TestShippingCheckRejectsLegacySourceAndRangeContext(t *testing.T) {
	for _, mode := range []string{"legacy", "range"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, action := shippingCheckActionFixture(t)
			if mode == "legacy" {
				action.CheckID = "validate-invoice-list"
				action.Inputs = nil
			} else {
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveChecksCollection, action.CheckID)
					if e != nil {
						return e
					}
					var check detective.Check
					if e = json.Unmarshal(doc.Payload, &check); e != nil {
						return e
					}
					check.Inputs[0].Cardinality = "range"
					check.Steps[0].Bindings[0].Part = "start"
					doc.Payload, e = detectiveJSON(check)
					if e != nil {
						return e
					}

					return tx.Set(ctx, r)
				}))
				value := *action.Inputs["order_id"].Scalar
				action.Inputs = map[string]detective.InputValue{"order_id": {Range: &detective.ValueRange{Type: "range", Start: value, End: value}}}
			}
			response, err := s.Action(ctx, "actor", action)
			assetAssert.Error(t, err)
			assetAssert.Nil(t, response.Run)
		})
	}
}

func TestShippingNativeSessionBridgeUsesCurrentSQLPublication(t *testing.T) {
	for _, publish := range []bool{false, true} {
		t.Run(fmt.Sprint(publish), func(t *testing.T) {
			f := newHostedSessionFixture(t)
			s := f.detective
			assetAssert.NoError(t, s.ConfigureShippingSQL())
			a := models4datatug.ShippingAction{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "native-shipping-init", Action: "initialize"}
			_, err := s.ShippingAction(f.ctx, "actor", a)
			assetAssert.NoError(t, err)
			if publish {
				_, err = s.PublishShippingSource(f.ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "native-shipping-publication", Enabled: true})
				assetAssert.NoError(t, err)
			}
			q := shippingSQLDefinition("SELECT @invoice_id AS n")
			q.FolderPath = "detective"
			q.ID = "native-shipping"
			q.Parameters = datatug.Parameters{{ID: "invoice_id", Type: "integer", IsRequired: true}}
			shippingSaveTestQuery(t, s, a, q)
			one := apicontract.NewIntegerValue("1")
			check := detective.Check{ID: "native-shipping-check", Title: "Native shipping source", Inputs: []detective.Input{{Name: "invoice_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "read", Kind: "query", QueryID: "detective/native-shipping", Bindings: []detective.Binding{{Input: "invoice_id", FromInput: "invoice_id"}}, Validators: []detective.Validator{{ID: "one", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}}}
			_, err = s.Action(f.ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-native-shipping-check", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
			assetAssert.NoError(t, err)
			f.request.CheckID = check.ID
			status, err := f.bridge.Dispatch(f.ctx, "actor", f.scope, f.request)
			if publish {
				assetAssert.NoError(t, err)
				assetAssert.Equal(t, "completed", status.Status.State)
			} else {
				if err == nil && status.Status.State == "completed" {
					t.Fatal("native bridge executed unpublished source")
				}
			}
		})
	}
}

func TestShippingCheckRefusesInvalidSidecarAndOversizedNativeDocument(t *testing.T) {
	for _, mode := range []string{"invalid-row-key", "document-capacity"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, action := shippingCheckActionFixture(t)
			q := shippingSQLDefinition("SELECT 1 AS row_key,NULL AS evidence_ref WHERE @order_id=11045")
			q.Recordsets[0].Columns = datatug.RecordsetColumnDefs{{Name: "row_key", Type: "boolean"}, {Name: "evidence_ref", Type: "string"}}
			if mode == "document-capacity" {
				q.Text = "SELECT replace('" + strings.Repeat("x", 49000) + "','x','abc') AS n WHERE @order_id=11045 /*" + strings.Repeat("padding", 2000) + "*/"
				q.Recordsets[0].Columns = datatug.RecordsetColumnDefs{{Name: "n", Type: "string"}}
			}
			shippingSaveTestQuery(t, s, a, q)
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", action.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			response, err := s.Action(ctx, "actor", action)
			assetAssert.Error(t, err)
			t.Logf("rejected: %v", err)
			assetAssert.Nil(t, response.Run)
			after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", action.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
		})
	}
}

func TestShippingRunnerCannotPromoteUnpinnedLegacyExecution(t *testing.T) {
	f := newHostedSessionFixture(t)
	s := f.detective
	var query models4datatug.DetectiveAcceptedQuery
	var access sharedProjectQueryAccess
	assetAssert.NoError(t, f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, q := models4datatug.NewSharedProjectQueryRecord(f.scope.SpaceID, f.scope.ProjectID, "detective", "invoice-list")
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		var e error
		query.JSON, e = json.Marshal(q.Query)
		if e != nil {
			return e
		}
		query.Revision = q.Revision
		access, e = s.detectiveExecutionAccess(ctx, tx, "actor", f.scope.SpaceID, f.scope.ProjectID)
		return e
	}))
	receipts := map[string]HostedSavedQueryResult{}
	ordinal := 0
	snapshots := []hostedRunNodeSnapshot{}
	runner := hostedQueryRunnerContext{s: s, actor: "actor", request: HostedDetectiveAction{SpaceID: f.scope.SpaceID, OperationID: "reject-legacy-promotion", ActionRequest: detective.ActionRequest{Project: f.scope.ProjectID, Environment: "demo"}}, runAccess: access, acceptedQueries: map[string]models4datatug.DetectiveAcceptedQuery{"detective/invoice-list": query}, receipts: receipts, receiptsMu: &sync.Mutex{}, nodeSnapshots: &snapshots, nodeOrdinal: &ordinal, nativeSourceMu: &sync.Mutex{}, producedBudget: &sessionProducedBudget{}, runID: "legacy-node-control"}
	control, err := runner.runner(f.ctx, "detective/invoice-list", "demo", nil)
	assetAssert.NoError(t, err)
	if control.Execution == nil {
		t.Fatal("actual legacy control lacks execution")
	}
	snapshots = nil
	runner.manifest = &models4datatug.ShippingAppliedManifest{}
	denied, err := runner.runner(f.ctx, "detective/invoice-list", "demo", nil)
	var failure *detective.QueryFailure
	if !errors.As(err, &failure) || failure.Code != "source_pin_missing" {
		t.Fatalf("expected source_pin_missing, got %v", err)
	}
	assetAssert.Nil(t, denied.Execution)
	assetAssert.Len(t, snapshots, 0)
}
