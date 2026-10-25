package facade4datatug

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

func nativeCoverageCopy[T any](t *testing.T, in T) T {
	t.Helper()
	body, e := json.Marshal(in)
	assetAssert.NoError(t, e)
	var out T
	assetAssert.NoError(t, json.Unmarshal(body, &out))
	return out
}
func TestNativeCoverageComparisonRetainedProofAndProfileAreClosed(t *testing.T) {
	ctx := context.Background()
	s, a, request, q := comparisonFixture(t)
	run, e := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, e)
	selector := comparisonSelector(t, run.Result, "11038")
	var snapshot shippingPinnedRead
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		snapshot, e = s.openShippingPinnedSnapshot(ctx, tx, "actor", a.SpaceID, a.ProjectID, "demo", *run.Result.Execution)
		return e
	}))
	for _, mode := range []string{"missing-admission", "inputs-disagree", "corrupt-result", "wrong-sidecar-column"} {
		t.Run(mode, func(t *testing.T) {
			copy := snapshot
			copy.Comparison = nativeCoverageCopy(t, snapshot.Comparison)
			copy.Pinned = nativeCoverageCopy(t, snapshot.Pinned)
			copy.Inputs = nativeCoverageCopy(t, snapshot.Inputs)
			switch mode {
			case "missing-admission":
				copy.Comparison = nil
			case "inputs-disagree":
				copy.Inputs["comparison_order_id"] = detective.InputValue{Scalar: request.Inputs["order_id"].Scalar}
			case "corrupt-result":
				copy.Result = []byte("{")
			case "wrong-sidecar-column":
				result := nativeCoverageCopy(t, run.Result)
				result.RowEvidence.RowKeyColumn = "source_record_key"
				copy.Result, _ = json.Marshal(result)
			}
			e := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return s.validateRetainedComparison(ctx, tx, "actor", a.SpaceID, a.ProjectID, "demo", copy, q)
			})
			assetAssert.ErrorIs(t, e, ErrDetectiveSnapshot)
		})
	}
	for _, mode := range []string{"nil-pin", "bad-definition", "wrong-column", "wrong-slot", "duplicate-row", "missing-row", "wrong-member", "wrong-generation", "wrong-artifact-type"} {
		t.Run("profile-"+mode, func(t *testing.T) {
			copy := snapshot
			copy.Pinned = nativeCoverageCopy(t, snapshot.Pinned)
			copy.Comparison = nativeCoverageCopy(t, snapshot.Comparison)
			copy.decoded = nativeCoverageCopy(t, run.Result)
			copy.decoded.RowEvidence = nil // Exercise the profile itself, after independent retained sidecar validation.
			sel := selector
			switch mode {
			case "nil-pin":
				copy.Pinned = nil
			case "bad-definition":
				copy.Pinned.SavedQuery = []byte("{")
			case "wrong-column":
				sel.RowKeyColumn = "row_key"
			case "wrong-slot":
				sel.SlotColumn = "other"
			case "duplicate-row":
				for _, row := range copy.decoded.Recordset.Rows {
					index := -1
					for i, c := range copy.decoded.Recordset.Columns {
						if c.Name == sel.RowKeyColumn {
							index = i
						}
					}
					if index >= 0 && row[index] == sel.RowKey {
						copy.decoded.Recordset.Rows = append(copy.decoded.Recordset.Rows, row)
						break
					}
				}
			case "missing-row":
				sel.RowKey = apicontract.NewStringValue("missing")
			default:
				names := map[string]string{"wrong-member": q.Comparison.Projection.MemberColumn, "wrong-generation": "source_generation", "wrong-artifact-type": "artifact"}
				for _, row := range copy.decoded.Recordset.Rows {
					for i, c := range copy.decoded.Recordset.Columns {
						if c.Name == names[mode] {
							row[i] = apicontract.NewStringValue("wrong")
							switch mode {
							case "wrong-member":
								row[i] = apicontract.NewIntegerValue("11062")
							case "wrong-artifact-type":
								row[i] = apicontract.NewIntegerValue("1")
							}
						}
					}
				}
			}
			selected, reason, e := shippingComparisonOriginalProfile(copy, sel)
			if e == nil && reason == "" {
				t.Fatal("incomplete comparison proof admitted", mode, selected)
			}
		})
	}
	for _, mode := range []string{"no-declaration", "wrong-result-column"} {
		t.Run("positions-"+mode, func(t *testing.T) {
			def := nativeCoverageCopy(t, q)
			result := nativeCoverageCopy(t, run.Result)
			if mode == "no-declaration" {
				def.Comparison = nil
			} else {
				result.RowEvidence = nil
				result.Recordset.Columns[0].Name = "other"
			}
			_, e := comparisonPositions(def.QueryDef, result)
			assetAssert.ErrorIs(t, e, ErrDetectiveSnapshot)
		})
	}
}
func TestNativeCoverageComparisonPublicationFenceUsesActualAcceptedOperation(t *testing.T) {
	ctx := context.Background()
	s, a, request, _ := comparisonFixture(t)
	run, e := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, e)
	rr, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	assetAssert.NoError(t, s.project.db.Get(ctx, rr))
	for _, mode := range []string{"nil-manifest", "wrong-pin", "invalid-query-path", "changed-accepted-input"} {
		t.Run(mode, func(t *testing.T) {
			copy := nativeCoverageCopy(t, *accepted)
			r := nativeCoverageCopy(t, request)
			response := nativeCoverageCopy(t, run.Comparison)
			switch mode {
			case "nil-manifest":
				copy.Manifest = nil
			case "wrong-pin":
				copy.SourcePin.Revision.SHA256 = "wrong"
			case "invalid-query-path":
				r.QueryID = "../bad"
			case "changed-accepted-input":
				copy.Comparison.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))
			}
			e := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return s.shippingComparisonPublicationFence(ctx, tx, "actor", r, copy, response)
			})
			if e == nil {
				t.Fatal("changed publication acceptance admitted")
			}
		})
	}
}
func TestNativeCoverageComparisonVerifierRefusesBrokenPhysicalChain(t *testing.T) {
	ctx := context.Background()
	s, a, request, q := comparisonFixture(t)
	run, e := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, e)
	rr, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	assetAssert.NoError(t, s.project.db.Get(ctx, rr))
	_, blob, e := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, &run.SourcePin.Revision.ShippingPointer)
	assetAssert.NoError(t, e)
	execution := HostedSavedQueryExecution{QueryID: request.QueryID, Revision: run.QueryRevision, comparison: run.Comparison, shippingManifest: accepted.Manifest}
	for _, tc := range []struct{ name, sql string }{
		{"missing-event", `DELETE FROM events`}, {"missing-attempt", `DELETE FROM attempts`}, {"missing-request", `DELETE FROM requests`}, {"invalid-time", `UPDATE events SET occurred_at='not-time'`}, {"unsupported-kind", `UPDATE events SET kind='unexpected'`}, {"foreign-member", `UPDATE requests SET order_id=99999 WHERE order_id=11038`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin, b := originalMutatedSQLite(t, *run.SourcePin, blob, tc.sql)
			err := withSemanticSQLite(ctx, b, pin, func(conn *sql.Conn) error { return verifyShippingComparisonRows(ctx, conn, q, execution, run.Result) })
			if err == nil {
				t.Fatal("invalid physical chain certified")
			}
		})
	}

	missingAdmission := execution
	missingAdmission.comparison = nil
	assetAssert.ErrorIs(t, withSemanticSQLite(ctx, blob, *run.SourcePin, func(conn *sql.Conn) error {
		return verifyShippingComparisonRows(ctx, conn, q, missingAdmission, run.Result)
	}), ErrDetectiveInvalid)
	duplicate := nativeCoverageCopy(t, run.Result)
	duplicate.RowEvidence = nil
	duplicate.Recordset.Rows = append(duplicate.Recordset.Rows, duplicate.Recordset.Rows[0])
	assetAssert.Error(t, withSemanticSQLite(ctx, blob, *run.SourcePin, func(conn *sql.Conn) error { return verifyShippingComparisonRows(ctx, conn, q, execution, duplicate) }))
	bad := nativeCoverageCopy(t, run.Result)
	bad.Recordset.Rows[0] = bad.Recordset.Rows[0][:1]
	err := withSemanticSQLite(ctx, blob, *run.SourcePin, func(conn *sql.Conn) error { return verifyShippingComparisonRows(ctx, conn, q, execution, bad) })
	if err == nil {
		t.Fatal("truncated row certified")
	}
	if reflect.DeepEqual(execution.comparison, nil) {
		t.Fatal("comparison fixture absent")
	}
}

func TestNativeCoverageComparisonPublicationRefusesEveryOwningReadFailure(t *testing.T) {
	ctx := context.Background()
	s, a, request, _ := comparisonFixture(t)
	run, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	r, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	assetAssert.NoError(t, s.project.db.Get(ctx, r))
	nativeCoverageEveryRead(t, s, func() (any, error) {
		err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			return s.shippingComparisonPublicationFence(ctx, tx, "actor", request, *accepted, run.Comparison)
		})
		return err == nil, err
	})
}
