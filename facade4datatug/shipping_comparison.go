package facade4datatug

import (
	"context"
	"database/sql"
	"reflect"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func shippingComparisonSelectedInputs(q datatug.QueryDef, request HostedQueryRunRequest) (map[string]apicontract.TypedValueOrSet, error) {
	if q.Comparison == nil && request.Comparison == nil {
		return request.Inputs, nil
	}
	if q.Comparison == nil || request.Comparison == nil || request.Evidence == nil {
		return nil, ErrDetectiveInvalid
	}
	admission := models4datatug.ShippingComparisonAdmission{Version: 1, Declaration: *request.Comparison, Inputs: request.Inputs}
	if admission.ValidateInputs(q) != nil {
		return nil, ErrDetectiveInvalid
	}
	return map[string]apicontract.TypedValueOrSet{"order_id": request.Inputs["order_id"]}, nil
}
func (s *DetectiveService) shippingComparisonPublicationFence(ctx context.Context, tx dal.ReadTransaction, actor string, request HostedQueryRunRequest, acceptance models4datatug.DetectiveQueryAcceptance, response *models4datatug.ShippingComparisonAdmission) error {
	if acceptance.Comparison == nil && request.Comparison == nil && response == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if acceptance.Comparison == nil || request.Comparison == nil || acceptance.Manifest == nil || !reflect.DeepEqual(acceptance.Comparison, response) || !reflect.DeepEqual(&acceptance.Comparison.Declaration, request.Comparison) || !reflect.DeepEqual(acceptance.Comparison.Inputs, request.Inputs) {
		return ErrDetectiveConflict
	}
	authority, err := s.shippingOperationAccess(ctx, tx, actor, request.SpaceID, request.Project, request.Environment)
	if err != nil {
		return err
	}
	current, err := s.shippingSourceInTx(ctx, tx, request.SpaceID, request.Project, request.Environment, authority.Access, nil)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(current, acceptance.SourcePin) {
		return ErrDetectiveConflict
	}
	folder, id, err := splitDetectiveQueryID(request.QueryID)
	if err != nil {
		return err
	}
	r, q := models4datatug.NewSharedProjectQueryRecord(request.SpaceID, request.Project, folder, id)
	if err = tx.Get(ctx, r); err != nil {
		return err
	}
	if q.Validate() != nil || q.Revision != acceptance.Revision || acceptance.Comparison.Validate(q.Query.QueryDef, request.QueryID, acceptance.Revision, *acceptance.Manifest) != nil {
		return ErrDetectiveConflict
	}
	return ctx.Err()
}
func (s *DetectiveService) validateRetainedComparison(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, snapshot shippingPinnedRead, q datatug.QueryDefWithFolderPath) error {
	c := snapshot.Comparison
	if c == nil && q.Comparison == nil {
		return nil
	}
	if c == nil || snapshot.Pinned.CheckRun != nil || c.Validate(q.QueryDef, snapshot.QueryID, snapshot.Revision, snapshot.Pinned.Manifest) != nil || len(snapshot.Inputs) != len(c.Inputs) {
		return ErrDetectiveSnapshot
	}
	for name, input := range snapshot.Inputs {
		if !reflect.DeepEqual(apicontract.TypedValueOrSet{Scalar: input.Scalar, Set: input.Set}, c.Inputs[name]) {
			return ErrDetectiveSnapshot
		}
	}
	// Account proof uses the exact owning transaction reader; never a nested transaction.
	if _, err := s.shippingOperationAccess(ctx, tx, actor, space, project, environment); err != nil {
		return err
	}
	var result apicontract.Result
	if apicontract.DecodeStrict(snapshot.Result, &result) != nil || result.Validate() != nil {
		return ErrDetectiveSnapshot
	}
	if result.RowEvidence != nil && result.RowEvidence.RowKeyColumn != c.Declaration.Projection.ObservationColumn {
		return ErrDetectiveSnapshot
	}
	return nil
}
func attachShippingQueryRowEvidence(result *apicontract.Result, space, project, environment string, pin models4datatug.ShippingSourcePin, comparison *models4datatug.ShippingComparisonAdmission) error {
	if comparison == nil {
		return attachShippingRowEvidence(result, space, project, environment, pin)
	}
	return attachShippingRowEvidenceColumn(result, space, project, environment, pin, comparison.Declaration.Projection.ObservationColumn)
}
func comparisonPositions(q datatug.QueryDef, result apicontract.Result) (map[string]int, error) {
	positions := map[string]int{}
	if q.Comparison == nil || q.Validate() != nil || result.Validate() != nil || len(result.Recordset.Columns) != len(q.Recordsets[0].Columns) {
		return nil, ErrDetectiveSnapshot
	}
	for i, column := range result.Recordset.Columns {
		declared := q.Recordsets[0].Columns[i]
		if column.Name != declared.Name || column.Type != declared.Type {
			return nil, ErrDetectiveSnapshot
		}
		if _, exists := positions[column.Name]; exists {
			return nil, ErrDetectiveSnapshot
		}
		positions[column.Name] = i
	}
	return positions, nil
}

// The role mapping identifies claimed values, never their physical lineage.
// Only this owning pinned-source verifier can establish observation authority.
func verifyShippingComparisonRows(ctx context.Context, conn *sql.Conn, q datatug.QueryDefWithFolderPath, request HostedSavedQueryExecution, result apicontract.Result) error {
	c := request.comparison
	if c == nil || request.shippingManifest == nil || c.Validate(q.QueryDef, request.QueryID, request.Revision, *request.shippingManifest) != nil {
		return ErrDetectiveInvalid
	}
	positions, err := comparisonPositions(q.QueryDef, result)
	if err != nil {
		return err
	}
	schema, err := shippingFixture.ReadFile(shippingFixturePath + "schema.sql")
	if err != nil || shippingHash(schema) != shippingSchemaHash || shippingValidateSchema(ctx, conn, schema) != nil {
		return ErrDetectiveUnavailable
	}
	p := c.Declaration.Projection
	seen := map[string]bool{}
	one := func(collection, where string, args ...any) (ShippingOriginalRecord, error) {
		rows, e := readShippingOriginalRows(ctx, conn, collection, where, args, 2)
		if e != nil {
			return ShippingOriginalRecord{}, e
		}
		if len(rows) != 1 {
			return ShippingOriginalRecord{}, ErrDetectiveUnavailable
		}
		return rows[0], nil
	}
	for _, row := range result.Recordset.Rows {
		if len(row) != len(result.Recordset.Columns) {
			return ErrDetectiveUnavailable
		}
		value := func(column string) apicontract.TypedValue { return row[positions[column]] }
		observation := value(p.ObservationColumn)
		if observation.Type != apicontract.ValueTypeString || observation.Str == "" || seen[observation.Str] {
			return ErrDetectiveUnavailable
		}
		seen[observation.Str] = true
		event, e := one("events", "event_id=?", observation.Str)
		if e != nil {
			return e
		}
		attempt, e := one("attempts", "attempt_id=?", event.Fields["attempt_id"].Str)
		if e != nil {
			return e
		}
		member, e := one("requests", "request_id=?", attempt.Fields["request_id"].Str)
		if e != nil {
			return e
		}
		order := member.Fields["order_id"]
		if order != *c.Inputs[c.Declaration.PrimaryInput].Scalar && order != *c.Inputs[c.Declaration.ControlInput].Scalar {
			return ErrDetectiveUnavailable
		}
		expected := map[string]apicontract.TypedValue{p.MemberColumn: order, p.ObservationColumn: event.Key, p.LaneColumn: attempt.Key, p.EventColumn: event.Fields["kind"], p.SequenceColumn: event.Fields["sequence"], p.TimeColumn: event.Fields["occurred_at"], p.ClockDomainColumn: event.Fields["clock_domain"], p.PrecisionColumn: event.Fields["precision_ms"]}
		at, e := time.Parse(time.RFC3339Nano, event.Fields["occurred_at"].Str)
		if e != nil || at.IsZero() {
			return ErrDetectiveUnavailable
		}
		kind := event.Fields["kind"].Str
		status := "pass"
		switch kind {
		case "request-created", "replay-started", "publication-acknowledged", "receiver-received", "route-resolved", "assignment-accepted":
		case "routing-blocked":
			status = "fail"
		default:
			return ErrDetectiveUnavailable
		}
		anchor := "0"
		if (kind == "request-created" || kind == "replay-started") && event.Fields["sequence"] == apicontract.NewIntegerValue("1") && event.Fields["occurred_at"] == attempt.Fields["started_at"] {
			anchor = "1"
		}
		expected[p.AnchorColumn] = apicontract.NewIntegerValue(anchor)
		expected[p.StatusColumn] = apicontract.NewStringValue(status)
		for column, want := range expected {
			if value(column) != want {
				return ErrDetectiveUnavailable
			}
		}
	}
	return ctx.Err()
}
func shippingComparisonOriginalProfile(snapshot shippingPinnedRead, selector apicontract.RowEvidenceSelector) (map[string]apicontract.TypedValue, string, error) {
	var q datatug.QueryDefWithFolderPath
	c := snapshot.Comparison
	if snapshot.Pinned == nil || c == nil || strictAssetDecode(snapshot.Pinned.SavedQuery, &q) != nil || c.Validate(q.QueryDef, snapshot.QueryID, snapshot.Revision, snapshot.Pinned.Manifest) != nil {
		return nil, "", ErrDetectiveSnapshot
	}
	positions, err := comparisonPositions(q.QueryDef, snapshot.decoded)
	if err != nil || selector.RowKeyColumn != c.Declaration.Projection.ObservationColumn {
		return nil, "", ErrDetectiveSnapshot
	}
	if selector.SlotColumn != "evidence_ref" {
		return nil, "not-admitted", nil
	}
	var selected map[string]apicontract.TypedValue
	var selectedRow []apicontract.TypedValue
	for _, row := range snapshot.decoded.Recordset.Rows {
		if row[positions[selector.RowKeyColumn]] == selector.RowKey {
			if selected != nil {
				return nil, "", ErrDetectiveSnapshot
			}
			selectedRow = row
			selected = map[string]apicontract.TypedValue{}
			for name, i := range positions {
				selected[name] = row[i]
			}
		}
	}
	if selected == nil {
		return nil, "", ErrDetectiveSnapshot
	}
	p := c.Declaration.Projection
	// Internal source verification view only; held columns and typed rows are unchanged.
	for field, role := range map[string]string{"event_id": p.ObservationColumn, "attempt_id": p.LaneColumn, "order_id": p.MemberColumn, "sequence": p.SequenceColumn, "kind": p.EventColumn, "occurred_at": p.TimeColumn, "clock_domain": p.ClockDomainColumn, "precision_ms": p.PrecisionColumn} {
		selected[field] = selectedRow[positions[role]]
	}

	member := selected["order_id"]
	if member != *c.Inputs[c.Declaration.PrimaryInput].Scalar && member != *c.Inputs[c.Declaration.ControlInput].Scalar {
		return nil, "", ErrDetectiveSnapshot
	}
	if selected["source_collection"] != apicontract.NewStringValue("events") || selected["source_generation"] != apicontract.NewStringValue(snapshot.Pinned.SourcePin.Revision.Generation) || selected["source_record_key"] != selector.RowKey {
		return nil, "not-admitted", nil
	}
	for name, kind := range map[string]string{"config_revision": "integer", "artifact": "string", "artifact_sha256": "string", "byte_start": "integer", "byte_end": "integer"} {
		if selected[name].Type != apicontract.ValueType(kind) {
			return nil, "not-admitted", nil
		}
	}
	return selected, "", nil
}
