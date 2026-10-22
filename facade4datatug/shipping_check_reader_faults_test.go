package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestShippingCheckColdReaderRefusesCorruptRetainedRun(t *testing.T) {
	for _, mode := range []string{"rewrite-control", "node-read", "run-read", "revision", "deleted-check", "empty-steps", "count", "actor", "step-revision", "definition", "definition-valid-mismatch", "run-binding", "invalid-scope", "environment"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			check := shippingSaveTestCheck(t, s, a, "cold-corruption", "shipping/receipt")
			produced, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "actual-corruption-control", Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: request.Inputs["order_id"].Scalar}}}})
			assetAssert.NoError(t, err)
			ref, err := shippingCheckRunRef(a.ProjectID, *produced.Run)
			assetAssert.NoError(t, err)
			control, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
			assetAssert.NoError(t, err)
			assetAssert.Len(t, control.Results, 1)
			if mode == "node-read" {
				seen := 0
				s.project.db = shippingReadFaultDB{DB: s.project.db, collection: models4datatug.DetectivePinnedQuerySnapshotsCollection, nth: 1, seen: &seen}
			} else if mode == "run-read" {
				seen := 0
				s.project.db = shippingReadFaultDB{DB: s.project.db, collection: models4datatug.DetectiveRunsCollection, nth: 1, seen: &seen}
			} else if mode != "invalid-scope" && mode != "environment" {
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if mode == "deleted-check" {
						r, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveChecksCollection, check.ID)
						return tx.Delete(ctx, r.Key())
					}
					r, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, ref.RunID)
					if e != nil {
						return e
					}
					var run detective.CheckRun
					if e = json.Unmarshal(doc.Payload, &run); e != nil {
						return e
					}
					if mode == "definition" || mode == "definition-valid-mismatch" || mode == "run-binding" {
						nr, nd, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, run.Steps[0].Execution.ExecutionID)
						if e != nil {
							return e
						}
						var node models4datatug.DetectiveQuerySnapshot
						if e = json.Unmarshal(nd.Payload, &node); e != nil {
							return e
						}
						if mode == "definition" {
							node.Pinned.CheckDefinition = json.RawMessage(`{}`)
						} else if mode == "definition-valid-mismatch" {
							definition := run.Definition
							definition.Title = "Changed retained definition"
							node.Pinned.CheckDefinition, e = json.Marshal(definition)
							if e != nil {
								return e
							}
						} else {
							node.Pinned.CheckRun.CheckVersion++
						}
						nd.Payload, e = detectiveJSON(node)
						if e != nil {
							return e
						}
						return tx.Set(ctx, nr)
					}
					switch mode {
					case "revision":
						doc.Revision = 1
					case "empty-steps":
						run.Steps = nil
					case "count":
						run.QueryExecutions++
					case "actor":
						run.Actor = "other"
					case "step-revision":
						run.Steps[0].QueryRevision = "substituted"
					}
					doc.Payload, e = detectiveJSON(run)
					if e != nil {
						return e
					}
					return tx.Set(ctx, r)
				}))
			}
			actor := "actor"
			if mode == "invalid-scope" {
				actor = ""
			}
			environment := "demo"
			if mode == "environment" {
				environment = "other"
				ref.Environment = environment
			}
			denied, err := s.ReadShippingCheckRun(ctx, actor, a.SpaceID, a.ProjectID, environment, ref)
			if mode == "rewrite-control" {
				assetAssert.NoError(t, err)
				assetAssert.Len(t, denied.Results, 1)
				return
			}
			assetAssert.Error(t, err)
			t.Logf("refused: %v", err)
			assetAssert.Empty(t, denied.Results)
			assetAssert.Equal(t, "", denied.Run.ID)
		})
	}
}

// Each node remains within its native document/result bound, but their combined
// cold-open projection must also refuse a corrupt oversized historical run.
func TestShippingCheckColdReaderBoundsCombinedStoredProjection(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	q := shippingSQLDefinition("SELECT 'x' AS n WHERE @order_id=11045")
	q.Recordsets[0].Columns = datatug.RecordsetColumnDefs{{Name: "n", Type: "string"}}
	shippingSaveTestQuery(t, s, a, q)
	check := shippingSaveTestCheck(t, s, a, "many-cold-nodes", "shipping/receipt")
	prototype := check.Steps[0]
	check.Steps = nil
	for i := range 20 {
		step := prototype
		step.ID = fmt.Sprintf("node-%d", i)
		check.Steps = append(check.Steps, step)
	}
	saved, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-many-cold", IfMatch: check.Version, ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
	assetAssert.NoError(t, err)
	produced, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "produce-many-cold", Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: saved.Check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: request.Inputs["order_id"].Scalar}}}})
	assetAssert.NoError(t, err)
	ref, err := shippingCheckRunRef(a.ProjectID, *produced.Run)
	assetAssert.NoError(t, err)
	control, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, control.Results, 20)
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rr, rd, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, ref.RunID)
		if e != nil {
			return e
		}
		var run detective.CheckRun
		if e = json.Unmarshal(rd.Payload, &run); e != nil {
			return e
		}
		records := []record.Record{}
		for i := range run.Steps {
			nr, nd, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, run.Steps[i].Execution.ExecutionID)
			if e != nil {
				return e
			}
			var snapshot models4datatug.DetectiveQuerySnapshot
			if e = json.Unmarshal(nd.Payload, &snapshot); e != nil {
				return e
			}
			var result apicontract.Result
			if e = apicontract.DecodeStrict(snapshot.Result, &result); e != nil {
				return e
			}
			result.Recordset.Rows[0][0] = apicontract.NewStringValue(strings.Repeat("x", 120*1024))
			snapshot.Result, e = json.Marshal(result)
			if e != nil {
				return e
			}
			snapshot.Fingerprint = shippingHash(snapshot.Result)
			run.Steps[i].ResultFingerprint = snapshot.Fingerprint
			nd.Payload, e = detectiveJSON(snapshot)
			if e != nil {
				return e
			}
			records = append(records, nr)
		}
		rd.Payload, e = detectiveJSON(run)
		if e != nil {
			return e
		}
		// Keep the owning success receipt coherent with the enlarged held run;
		// this test exercises the combined response bound, not a swapped run.
		receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", "produce-many-cold")
		if e = tx.Get(ctx, receiptRecord); e != nil {
			return e
		}
		var response HostedDetectiveResponse
		if e = json.Unmarshal(receipt.Response, &response); e != nil {
			return e
		}
		response.Run = &run
		if receipt.Response, e = detectiveJSON(response); e != nil {
			return e
		}
		if e = tx.Set(ctx, receiptRecord); e != nil {
			return e
		}

		for _, r := range records {
			if e = tx.Set(ctx, r); e != nil {
				return e
			}
		}
		return tx.Set(ctx, rr)
	}))
	denied, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	assetAssert.Empty(t, denied.Results)
	assetAssert.Equal(t, "", denied.Run.ID)
}

func TestShippingCheckColdReaderRequiresCompletedExactQueryAcceptance(t *testing.T) {
	for _, mode := range []string{"incomplete", "query-proof"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			check := shippingSaveTestCheck(t, s, a, "accepted-cold-check", "shipping/receipt")
			produced, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "accepted-cold-run", Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: request.Inputs["order_id"].Scalar}}}})
			assetAssert.NoError(t, err)
			ref, err := shippingCheckRunRef(a.ProjectID, *produced.Run)
			assetAssert.NoError(t, err)
			control, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
			assetAssert.NoError(t, err)
			assetAssert.Len(t, control.Results, 1)
			assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, accepted := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", "accepted-cold-run")
				if e := tx.Get(ctx, r); e != nil {
					return e
				}
				if mode == "incomplete" {
					accepted.Completed = false
				} else {
					delete(accepted.AcceptedQueries, "shipping/receipt")
				}
				return tx.Set(ctx, r)
			}))
			denied, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
			assetAssert.Error(t, err)
			assetAssert.Empty(t, denied.Results)
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				assetAssert.Error(t, s.authorizeIncidentRefs(ctx, tx, "actor", a.SpaceID, a.ProjectID, "demo", []incidents.ArtifactRef{{Kind: incidents.RefCheckRun, CheckRun: &ref}}))
				return nil
			}))
		})
	}
}

func TestShippingCheckColdReaderRejectsCrossNodeSourceRevisionSplice(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	q := shippingSQLDefinition("SELECT @order_id AS n")
	q.ID = "second"
	shippingSaveTestQuery(t, s, a, q)
	check := shippingSaveTestCheck(t, s, a, "two-cold-nodes", "shipping/receipt")
	second := check.Steps[0]
	second.ID = "second"
	second.QueryID = "shipping/second"
	check.Steps = append(check.Steps, second)
	saved, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-two-cold", IfMatch: check.Version, ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
	assetAssert.NoError(t, err)
	produced, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "produce-two-cold", Evidence: request.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: saved.Check.ID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: request.Inputs["order_id"].Scalar}}}})
	assetAssert.NoError(t, err)
	ref, err := shippingCheckRunRef(a.ProjectID, *produced.Run)
	assetAssert.NoError(t, err)
	control, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, control.Results, 2)
	correction := a
	correction.Action = "correct"
	correction.OperationID = "correct-cross-node"
	correction.Expected = &control.SourcePin.Revision.ShippingPointer
	corrected, err := s.ShippingAction(ctx, "actor", correction)
	assetAssert.NoError(t, err)
	changed := control.SourcePin
	changed.Revision = corrected.Receipt.Revision
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		ar, accepted := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", "produce-two-cold")
		if e := tx.Get(ctx, ar); e != nil {
			return e
		}
		nr, nd, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, produced.Run.Steps[1].Execution.ExecutionID)
		if e != nil {
			return e
		}
		var node models4datatug.DetectiveQuerySnapshot
		if e = json.Unmarshal(nd.Payload, &node); e != nil {
			return e
		}
		node.SourcePin = &changed
		node.Pinned.SourcePin = changed
		query := accepted.AcceptedQueries["shipping/second"]
		query.SourcePin = &changed
		accepted.AcceptedQueries["shipping/second"] = query
		nd.Payload, e = detectiveJSON(node)
		if e != nil {
			return e
		}
		if e = tx.Set(ctx, nr); e != nil {
			return e
		}
		return tx.Set(ctx, ar)
	}))
	denied, err := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
	assetAssert.ErrorIs(t, err, ErrDetectiveSnapshot)
	assetAssert.Empty(t, denied.Results)
	assetAssert.Equal(t, "", denied.Run.ID)
}
