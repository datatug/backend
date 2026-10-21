package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

// Opening retained evidence must remain read-only, including negative selector
// paths. A hidden execution/repair would need a native mutation transaction.
type shippingReaderNoWriteDB struct {
	dal.DB
	attempts *int
}

func (db shippingReaderNoWriteDB) RunReadwriteTransaction(context.Context, dal.RWTxWorker, ...dal.TransactionOption) error {
	*db.attempts++
	return errors.New("retained reader attempted a mutation")
}
func TestShippingRetainedRowSelectorRejectsSubstitutionWithoutMutation(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	e := first.Result.RowEvidence
	if e == nil || len(e.Rows) == 0 {
		t.Fatal("seed lacks actual retained row evidence")
	}
	original := ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: request.Environment, Selector: apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, RowKey: e.Rows[0].RowKey, SlotColumn: "evidence_ref"}}
	before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	writes := 0
	base := s.project.db
	s.project.db = shippingReaderNoWriteDB{DB: base, attempts: &writes}
	control, err := s.OpenShippingEvidence(ctx, "actor", original)
	assetAssert.NoError(t, err)
	if control.Evidence == nil || control.Evidence.State != "available" {
		t.Fatal("valid selector did not open retained slot")
	}
	for _, tc := range []struct {
		name   string
		change func(*ShippingEvidenceOpenRequest)
	}{
		{"execution", func(r *ShippingEvidenceOpenRequest) { r.Selector.Execution.ExecutionID = "missing-original" }},
		{"fingerprint", func(r *ShippingEvidenceOpenRequest) { r.Selector.RecordsetFingerprint = "wrong" }},
		{"store", func(r *ShippingEvidenceOpenRequest) { r.Selector.Scope.StoreID = "github" }},
		{"space", func(r *ShippingEvidenceOpenRequest) { r.Selector.Scope.SpaceID = "other" }},
		{"project", func(r *ShippingEvidenceOpenRequest) { r.Selector.Scope.ProjectID = "other" }},
		{"environment", func(r *ShippingEvidenceOpenRequest) { r.Selector.Scope.Environment = "other" }},
		{"source", func(r *ShippingEvidenceOpenRequest) { r.Selector.Source.ID = "other" }},
		{"generation", func(r *ShippingEvidenceOpenRequest) { r.Selector.Source.Generation = "other" }},
		{"row-key-column", func(r *ShippingEvidenceOpenRequest) { r.Selector.RowKeyColumn = "other" }},
		{"missing-row", func(r *ShippingEvidenceOpenRequest) {
			r.Selector.RowKey = apicontract.NewStringValue("missing-original-row")
		}},
		{"row-key-type", func(r *ShippingEvidenceOpenRequest) { r.Selector.RowKey = apicontract.NewIntegerValue("11045") }},
		{"missing-slot", func(r *ShippingEvidenceOpenRequest) { r.Selector.SlotColumn = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := original
			tc.change(&bad)
			out, err := s.OpenShippingEvidence(ctx, "actor", bad)
			assetAssert.Error(t, err)
			if !reflect.DeepEqual(out, ShippingEvidenceOpenResponse{}) {
				t.Fatal("rejected selector leaked retained protected projection")
			}
		})
	}
	assetAssert.Equal(t, 0, writes)
	after, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, request.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, before.Incident.LastSeq, after.Incident.LastSeq)
	// The exact original remains independently readable after every failed open;
	// rejected selectors neither consume nor repair the durable snapshot.
	again, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, e.Execution)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Result, again.Result)
	assetAssert.Equal(t, 0, writes)
}

func TestShippingEndpointSidecarSlotsRequireObservedIdentityAndGeneration(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	first, err := s.RunSavedQuery(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	if first.SourcePin == nil || first.Result.Execution == nil {
		t.Fatal("seed lacks admitted source/execution")
	}
	for _, mode := range []string{"observed", "missing-start-id", "empty-start-id", "nonstring-end-id", "missing-generation", "wrong-generation", "missing-execution", "invalid-recordset"} {
		t.Run(mode, func(t *testing.T) {
			// Exercise the pure sidecar builder using an actual retained execution and
			// source pin. These synthetic negative cells are not provider evidence.
			result := first.Result
			result.RowEvidence = nil
			names := []string{"row_key", "source_generation", "start_event_id", "end_event_id", "start_ref", "end_ref"}
			values := []apicontract.TypedValue{apicontract.NewStringValue("held-row"), apicontract.NewStringValue(first.SourcePin.Revision.Generation), apicontract.NewStringValue("start-observation"), apicontract.NewStringValue("end-observation"), apicontract.NewNullValue(), apicontract.NewNullValue()}
			switch mode {
			case "missing-start-id":
				names[2] = "unrelated_start"
			case "empty-start-id":
				values[2] = apicontract.NewStringValue("")
			case "nonstring-end-id":
				values[3] = apicontract.NewNullValue()
			case "missing-generation":
				names[1] = "unrelated_generation"
			case "wrong-generation":
				values[1] = apicontract.NewStringValue("other-generation")
			case "missing-execution":
				result.Execution = nil
			}
			result.Recordset = apicontract.Recordset{Columns: []apicontract.Column{}, Rows: [][]apicontract.TypedValue{values}}
			for _, name := range names {
				result.Recordset.Columns = append(result.Recordset.Columns, apicontract.Column{Name: name, Type: "string"})
			}
			if mode == "invalid-recordset" {
				result.Recordset.Columns[0].Type = "NOT_A_CORE_TYPE"
			}
			err := attachShippingRowEvidence(&result, a.SpaceID, a.ProjectID, request.Environment, *first.SourcePin)
			if mode == "missing-execution" || mode == "invalid-recordset" {
				assetAssert.Error(t, err)
				if result.RowEvidence != nil {
					t.Fatal("invalid input published sidecar")
				}
				return
			}
			assetAssert.NoError(t, err)
			if result.RowEvidence == nil || len(result.RowEvidence.Rows) != 1 {
				t.Fatal("missing explicit slot metadata")
			}
			for _, name := range []string{"start_ref", "end_ref"} {
				slot := result.RowEvidence.Rows[0].Slots[name]
				unavailable := mode == "missing-generation" || mode == "wrong-generation" || (name == "start_ref" && (mode == "missing-start-id" || mode == "empty-start-id")) || (name == "end_ref" && mode == "nonstring-end-id")
				if unavailable {
					assetAssert.Equal(t, "unavailable", slot.State)
					assetAssert.Len(t, slot.Refs, 0)
				} else {
					assetAssert.Equal(t, "available", slot.State)
					if len(slot.Refs) != 1 || slot.Refs[0].Execution == nil || !reflect.DeepEqual(*slot.Refs[0].Execution, *first.Result.Execution) {
						t.Fatal("slot did not bind exact retained execution")
					}
				}
			}
			// NULL business cells remain NULL even when the separate slot is available.
			assetAssert.Equal(t, apicontract.ValueTypeNull, result.Recordset.Rows[0][4].Type)
			assetAssert.Equal(t, apicontract.ValueTypeNull, result.Recordset.Rows[0][5].Type)
		})
	}
}

func TestShippingColdReaderCurrentFencesAndHistoricalCasePolicy(t *testing.T) {
	for _, mode := range []string{"missing-native-session-service", "deleted-current-query", "deleted-historical-case"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixture(t)
			first, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.NoError(t, err)
			if first.Result.Execution == nil || first.Result.RowEvidence == nil {
				t.Fatal("seed lacks retained proof")
			}
			switch mode {
			case "missing-native-session-service":
				s.shippingSessions = nil
			case "deleted-current-query":
				r, _ := models4datatug.NewSharedProjectQueryRecord(a.SpaceID, a.ProjectID, "shipping", "receipt")
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, r.Key()) }))
			case "deleted-historical-case":
				if request.Evidence.CaseID == "" {
					t.Fatal("test requires an actual distinct Case")
				}
				r, _ := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveCasesCollection, request.Evidence.CaseID)
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, r.Key()) }))
			}
			writes := 0
			s.project.db = shippingReaderNoWriteDB{DB: s.project.db, attempts: &writes}
			e := first.Result.RowEvidence
			selected := ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: request.Environment, Selector: apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, RowKey: e.Rows[0].RowKey, SlotColumn: "evidence_ref"}}
			opened, openErr := s.OpenShippingEvidence(ctx, "actor", selected)
			execution, readErr := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, request.Environment, *first.Result.Execution)
			if mode == "deleted-historical-case" {
				assetAssert.NoError(t, openErr)
				assetAssert.NoError(t, readErr)
				assetAssert.Equal(t, first.Result, opened.Result)
				assetAssert.Equal(t, first.Result, execution.Result)
				assetAssert.Equal(t, request.Evidence.CaseID, opened.Manifest.CaseID)
			} else {
				assetAssert.Error(t, openErr)
				assetAssert.Error(t, readErr)
				if !reflect.DeepEqual(opened, ShippingEvidenceOpenResponse{}) || !reflect.DeepEqual(execution, ShippingEvidenceOpenResponse{}) {
					t.Fatal("denied cold reader returned retained protected fallback")
				}
			}
			assetAssert.Equal(t, 0, writes)
		})
	}
}
