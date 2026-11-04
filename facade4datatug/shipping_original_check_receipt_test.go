package facade4datatug

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"reflect"
	"testing"
	"time"
)

func shippingOriginalCheckFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, HostedDetectiveAction, ShippingEvidenceOpenRequest) {
	t.Helper()
	s, a, query, _, _ := shippingEvidenceFixtureWithCase(t, false)
	bundle, err := loadShippingComponent()
	assetAssert.NoError(t, err)
	for _, q := range bundle.queries {
		if q.ID == "events" {
			shippingSaveTestQuery(t, s, a, q)
		}
	}
	check := shippingSaveTestCheck(t, s, a, "original-events-check", "shipping/events")
	action := HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "original-events-check-run", Evidence: query.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: query.Inputs["order_id"].Scalar}}}}
	response, err := s.Action(context.Background(), "actor", action)
	assetAssert.NoError(t, err)
	ref, err := shippingCheckRunRef(a.ProjectID, *response.Run)
	assetAssert.NoError(t, err)
	held, err := s.ReadShippingCheckRun(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.NoError(t, err)
	e := held.Results[0].Result.RowEvidence
	request := ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, RowKey: e.Rows[0].RowKey, SlotColumn: "evidence_ref"}}
	opened, err := s.OpenShippingEvidence(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	if opened.OriginalEvidence == nil || opened.OriginalEvidence.Status != "available" {
		t.Fatal("actual retained check original missing")
	}
	return s, a, action, request
}
func mutateOriginalCheckReceipt(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, op string, change func(*models4datatug.DetectiveReceipt) bool) {
	t.Helper()
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", op)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if change(receipt) {
			return tx.Delete(ctx, r.Key())
		}
		return tx.Set(ctx, r)
	}))
}
func TestShippingOriginalCheckReceiptInitialAdmission(t *testing.T) {
	for _, mode := range []string{"missing", "malformed", "action", "digest", "actor", "scope", "run-id", "run-node", "swapped"} {
		t.Run(mode, func(t *testing.T) {
			s, a, action, request := shippingOriginalCheckFixture(t)
			var swapped []byte
			if mode == "swapped" {
				other := action
				other.OperationID += "-other"
				_, err := s.Action(context.Background(), "actor", other)
				assetAssert.NoError(t, err)
				r, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", other.OperationID)
				assetAssert.NoError(t, s.project.db.Get(context.Background(), r))
				swapped = append([]byte(nil), receipt.Response...)
			}
			mutateOriginalCheckReceipt(t, s, a, action.OperationID, func(receipt *models4datatug.DetectiveReceipt) bool {
				switch mode {
				case "missing":
					return true
				case "malformed":
					receipt.Response = []byte(`{`)
				case "action":
					receipt.Action = "save-check"
				case "digest":
					receipt.RequestDigest = "wrong"
				case "actor":
					receipt.ActorID = "other"
				case "scope":
					receipt.ProjectID = "other"
				case "swapped":
					receipt.Response = swapped
				default:
					var response HostedDetectiveResponse
					assetAssert.NoError(t, json.Unmarshal(receipt.Response, &response))
					if mode == "run-id" {
						response.Run.ID = "other-run"
					} else {
						response.Run.Steps[0].ResultFingerprint = "wrong"
					}
					receipt.Response, _ = json.Marshal(response)
				}
				return false
			})
			out, err := s.OpenShippingEvidence(context.Background(), "actor", request)
			if err == nil || !reflect.DeepEqual(out, ShippingEvidenceOpenResponse{}) {
				t.Fatal("receipt corruption returned protected original", mode, err)
			}
		})
	}
}

type originalCheckFinalMutationDB struct {
	dal.DB
	calls  *int
	change func()
}

func (db originalCheckFinalMutationDB) RunReadonlyTransaction(ctx context.Context, work dal.ROTxWorker, opts ...dal.TransactionOption) error {
	*db.calls++
	if *db.calls == 2 {
		db.change()
	}
	return db.DB.RunReadonlyTransaction(ctx, work, opts...)
}
func TestShippingOriginalCheckReceiptFinalFence(t *testing.T) {
	for _, mode := range []string{"missing", "changed"} {
		t.Run(mode, func(t *testing.T) {
			s, a, action, request := shippingOriginalCheckFixture(t)
			base := s.project.db
			calls := 0
			s.project.db = originalCheckFinalMutationDB{DB: base, calls: &calls, change: func() {
				s.project.db = base
				mutateOriginalCheckReceipt(t, s, a, action.OperationID, func(receipt *models4datatug.DetectiveReceipt) bool {
					if mode == "missing" {
						return true
					}
					receipt.CreatedAt = receipt.CreatedAt.Add(time.Second)
					return false
				})
			}}
			out, err := s.OpenShippingEvidence(context.Background(), "actor", request)
			if err == nil || !reflect.DeepEqual(out, ShippingEvidenceOpenResponse{}) {
				t.Fatal("changed receipt escaped final read", mode, err)
			}
			assetAssert.Equal(t, 2, calls)
			if mode == "changed" {
				assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
			} else {
				assetAssert.ErrorIs(t, err, ErrDetectiveSnapshot)
			}
		})
	}
}

func TestShippingOriginalCheckReceiptColdHistoricalAndExactRetry(t *testing.T) {
	s, a, action, request := shippingOriginalCheckFixture(t)
	before, err := s.OpenShippingEvidence(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	replayed, err := s.Action(context.Background(), "actor", action)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, detectiveRunID("actor", action.OperationID), replayed.Run.ID)
	reset := a
	reset.Action = "reset"
	reset.OperationID = "original-check-reset"
	reset.Expected = &before.SourcePin.Revision.ShippingPointer
	_, err = s.ShippingAction(context.Background(), "actor", reset)
	assetAssert.NoError(t, err)
	cold, err := NewDetectiveService(s.project, nil)
	assetAssert.NoError(t, err)
	cold.now = s.now
	assetAssert.NoError(t, cold.ConfigureShippingSQL())
	assetAssert.NoError(t, cold.ConfigureShippingOriginalLogs(testOriginalLogOpener))
	assetAssert.NoError(t, cold.ConfigureIncidents(s.incidentStore, s.incidentStoreID))
	options := s.shippingSessions.options
	options.Detective = cold
	host, err := NewHostedSessionDetectiveService(options)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, cold.ConfigureShippingSessionContext(host))
	after, err := cold.OpenShippingEvidence(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, before, after)
	denied, err := cold.OpenShippingEvidence(context.Background(), "foreign", request)
	if err == nil || !reflect.DeepEqual(denied, ShippingEvidenceOpenResponse{}) {
		t.Fatal("current denied actor received historical original")
	}
}
