package facade4datatug

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func comparisonFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, HostedQueryRunRequest, datatug.QueryDefWithFolderPath) {
	t.Helper()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	raw, err := os.ReadFile("testdata/shipping-comparison.query.json")
	assetAssert.NoError(t, err)
	var q datatug.QueryDefWithFolderPath
	assetAssert.NoError(t, strictAssetDecode(raw, &q))
	shippingSaveTestQuery(t, s, a, q)
	request.QueryID = "shipping/comparison"
	request.Comparison = q.Comparison
	request.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11038"))
	return s, a, request, q
}
func comparisonSelector(t *testing.T, result apicontract.Result, member string) apicontract.RowEvidenceSelector {
	t.Helper()
	e := result.RowEvidence
	if e == nil || e.RowKeyColumn != "observed_event" {
		t.Fatal("missing aliased held row identity", e)
	}
	for i, row := range result.Recordset.Rows {
		if row[0] == apicontract.NewIntegerValue(member) {
			return apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, RowKey: e.Rows[i].RowKey, SlotColumn: "evidence_ref"}
		}
	}
	t.Fatal("missing actual member", member)
	return apicontract.RowEvidenceSelector{}
}
func TestShippingComparisonActualPairAliasRetryColdAndOriginal(t *testing.T) {
	ctx := context.Background()
	s, a, request, q := comparisonFixture(t)
	run, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, run.Result.Recordset.Rows, 9)
	if run.Comparison == nil {
		t.Fatal("missing provider admission")
	}
	for _, c := range run.Result.Recordset.Columns {
		if c.Name == "row_key" {
			t.Fatal("duplicate identity column required")
		}
	}
	retry, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, run, retry)
	selector := comparisonSelector(t, run.Result, "11038")
	openRequest := ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector}
	opened, err := s.OpenShippingEvidence(ctx, "actor", openRequest)
	assetAssert.NoError(t, err)
	if opened.OriginalEvidence == nil || opened.OriginalEvidence.Status != "available" {
		t.Fatal("actual control original unavailable", opened.OriginalEvidence)
	}
	assetAssert.Equal(t, "11038", opened.OriginalEvidence.Records[2].Fields["order_id"].Str)
	assetAssert.Equal(t, "11045", opened.Manifest.Inputs["order_id"].Scalar.Str)
	assetAssert.Equal(t, run.Comparison, opened.Comparison)
	q.Text = "SELECT 1"
	q.ConnectionID = "changed-current-source"
	shippingSaveTestQuery(t, s, a, q)
	reset := a
	reset.Action = "reset"
	reset.OperationID = "comparison-reset"
	reset.Expected = &run.SourcePin.Revision.ShippingPointer
	_, err = s.ShippingAction(ctx, "actor", reset)
	assetAssert.NoError(t, err)
	other, err := NewDetectiveService(s.project, nil)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, other.ConfigureShippingSQL())
	assetAssert.NoError(t, other.ConfigureShippingOriginalLogs(testOriginalLogOpener))
	assetAssert.NoError(t, other.ConfigureIncidents(s.incidentStore, s.incidentStoreID))
	opts := s.shippingSessions.options
	opts.Detective = other
	host, err := NewHostedSessionDetectiveService(opts)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, other.ConfigureShippingSessionContext(host))
	cold, err := other.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *run.Result.Execution)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, run.Result, cold.Result)
	assetAssert.Equal(t, run.Comparison, cold.Comparison)
	original, err := other.OpenShippingEvidence(ctx, "actor", openRequest)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, opened.OriginalEvidence, original.OriginalEvidence)
	if path := os.Getenv("DATATUG_COMPARISON_FIXTURE"); path != "" {
		raw, e := json.MarshalIndent(struct {
			Request HostedQueryRunRequest        `json:"request"`
			Run     HostedQueryRunResponse       `json:"run"`
			Open    ShippingEvidenceOpenResponse `json:"open"`
			Cold    ShippingEvidenceOpenResponse `json:"cold"`
		}{request, run, opened, cold}, "", "  ")
		assetAssert.NoError(t, e)
		assetAssert.NoError(t, os.WriteFile(path, append(raw, '\n'), 0600))
	}
}
func TestShippingComparisonPairAndProjectionRefusals(t *testing.T) {
	for _, mode := range []string{"missing-marker", "missing-evidence", "missing-control", "extra-input", "equal", "zero", "negative", "overflow", "fraction", "set", "changed-declaration", "foreign-primary", "spoof-event", "spoof-member", "spoof-lane", "spoof-kind", "spoof-time", "spoof-clock", "spoof-precision", "spoof-start", "spoof-status", "duplicate-observation"} {
		t.Run(mode, func(t *testing.T) {
			s, a, r, q := comparisonFixture(t)
			switch mode {
			case "missing-marker":
				r.Comparison = nil
			case "missing-evidence":
				r.Evidence = nil
			case "missing-control":
				delete(r.Inputs, "comparison_order_id")
			case "extra-input":
				r.Inputs["other"] = apicontract.ScalarValue(apicontract.NewIntegerValue("1"))
			case "equal":
				r.Inputs["comparison_order_id"] = r.Inputs["order_id"]
			case "zero", "negative", "overflow", "fraction":
				values := map[string]string{"zero": "0", "negative": "-1", "overflow": "9223372036854775808", "fraction": "1.5"}
				r.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue(values[mode]))
			case "set":
				r.Inputs["comparison_order_id"] = apicontract.TypedValueOrSet{}
			case "changed-declaration":
				copy := *r.Comparison
				copy.ControlInput = "different"
				r.Comparison = &copy
			case "foreign-primary":
				r.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))
			default:
				replacements := map[string][2]string{
					"spoof-event": {"e.event_id AS observed_event", "'invented' AS observed_event"}, "spoof-member": {"r.order_id AS pair_member", "11045 AS pair_member"}, "spoof-lane": {"a.attempt_id AS observed_attempt", "'invented' AS observed_attempt"}, "spoof-kind": {"e.kind AS observed_kind", "'request-created' AS observed_kind"}, "spoof-time": {"e.occurred_at AS observed_time", "'2018-05-20T10:00:00Z' AS observed_time"}, "spoof-clock": {"e.clock_domain AS observed_clock", "'invented' AS observed_clock"}, "spoof-precision": {"e.precision_ms AS observed_precision", "1 AS observed_precision"}, "spoof-start": {"THEN 1 ELSE 0 END AS observed_start", "THEN 0 ELSE 1 END AS observed_start"}, "spoof-status": {"THEN 'fail' ELSE 'pass' END AS observed_status", "THEN 'pass' ELSE 'pass' END AS observed_status"}, "duplicate-observation": {"e.event_id AS observed_event", "'attempt-11045-1-e1' AS observed_event"}}
				pair := replacements[mode]
				q.Text = strings.Replace(q.Text, pair[0], pair[1], 1)
				shippingSaveTestQuery(t, s, a, q)
			}
			result, err := s.RunSavedQuery(context.Background(), "actor", r)
			if err == nil || result.Result.Execution != nil {
				t.Fatal("unverified comparison admitted", mode, result, err)
			}
		})
	}
}
func TestShippingComparisonAccountAndSelectorRefusal(t *testing.T) {
	s, a, r, _ := comparisonFixture(t)
	ctx := context.Background()
	first, err := s.RunSavedQuery(ctx, "actor", r)
	assetAssert.NoError(t, err)
	selector := comparisonSelector(t, first.Result, "11045")
	bad := selector
	bad.RowKeyColumn = "row_key"
	_, err = s.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: bad})
	assetAssert.Error(t, err)
	s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
	_, err = s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
	assetAssert.Error(t, err)
	_, err = s.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
	assetAssert.Error(t, err)
	_, err = s.RunSavedQuery(ctx, "actor", r)
	assetAssert.Error(t, err)
}
func TestShippingComparisonReceiptCorruptionDenied(t *testing.T) {
	s, a, r, _ := comparisonFixture(t)
	ctx := context.Background()
	run, err := s.RunSavedQuery(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		key, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", r.OperationID)
		if err := tx.Get(ctx, key); err != nil {
			return err
		}
		var response HostedQueryRunResponse
		if json.Unmarshal(receipt.Response, &response) != nil {
			t.Fatal("receipt")
		}
		response.Comparison.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))
		receipt.Response, _ = json.Marshal(response)
		return tx.Set(ctx, key)
	}))
	_, err = s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *run.Result.Execution)
	assetAssert.Error(t, err)
}

func TestShippingComparisonActualCorrectionReplayAndFreshOrder(t *testing.T) {
	// Export only responses produced by the actual provider, never assembled rows.
	path := os.Getenv("DATATUG_COMPARISON_RECOVERY_FIXTURE")
	exported := make(map[string]json.RawMessage)
	capture := func(name string, value any) {
		if path == "" {
			return
		}
		raw, err := json.Marshal(value)
		assetAssert.NoError(t, err)
		exported[name] = raw // Freeze request maps before later test mutations.
	}
	captureRun := func(name string, request HostedQueryRunRequest, run HostedQueryRunResponse) {
		if path == "" {
			return
		}
		evidence := run.Result.RowEvidence
		selectors := make([]apicontract.RowEvidenceSelector, 0, len(evidence.Rows))
		for _, row := range evidence.Rows {
			selectors = append(selectors, apicontract.RowEvidenceSelector{Execution: evidence.Execution, RecordsetFingerprint: evidence.RecordsetFingerprint, Scope: evidence.Scope, Source: evidence.Source, RowKeyColumn: evidence.RowKeyColumn, RowKey: row.RowKey, SlotColumn: "evidence_ref"})
		}
		capture(name, struct {
			Request          HostedQueryRunRequest             `json:"request"`
			Run              HostedQueryRunResponse            `json:"run"`
			InspectSelectors []apicontract.RowEvidenceSelector `json:"inspectSelectors"`
		}{request, run, selectors})
	}
	s, a, r, _ := comparisonFixture(t)
	ctx := context.Background()
	initial, err := s.RunSavedQuery(ctx, "actor", r)
	assetAssert.NoError(t, err)
	captureRun("initial", r, initial)
	correction := a
	correction.Action = "correct"
	correction.OperationID = "comparison-correction"
	correction.Expected = &initial.SourcePin.Revision.ShippingPointer
	corrected, err := s.ShippingAction(ctx, "actor", correction)
	assetAssert.NoError(t, err)
	r.OperationID = "comparison-after-correction"
	unchanged, err := s.RunSavedQuery(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, initial.Result.Recordset, unchanged.Result.Recordset)
	captureRun("correction", r, unchanged)
	replay := a
	replay.Action = "replay"
	replay.OperationID = "comparison-replay"
	replay.OrderID = 11045
	replay.Expected = &corrected.Current
	replayed, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	r.OperationID = "comparison-after-replay"
	recovery, err := s.RunSavedQuery(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, recovery.Result.Recordset.Rows, 12)
	captureRun("replay", r, recovery)
	count := 0
	for _, row := range recovery.Result.Recordset.Rows {
		if row[2].Str == "attempt-11045-2" {
			count++
			if row[4].Str == "1" {
				assetAssert.Equal(t, "replay-started", row[3].Str)
				assetAssert.Equal(t, "2018-05-20T10:05:00Z", row[5].Str)
				assetAssert.Equal(t, "1", row[9].Str)
			}
		}
	}
	assetAssert.Equal(t, 3, count)
	re := recovery.Result.RowEvidence
	for i, row := range recovery.Result.Recordset.Rows {
		if row[2].Str == "attempt-11045-2" {
			selector := apicontract.RowEvidenceSelector{Execution: re.Execution, RecordsetFingerprint: re.RecordsetFingerprint, Scope: re.Scope, Source: re.Source, RowKeyColumn: re.RowKeyColumn, RowKey: re.Rows[i].RowKey, SlotColumn: "evidence_ref"}
			opened, e := s.OpenShippingEvidence(ctx, "actor", ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector})
			assetAssert.NoError(t, e)
			if opened.OriginalEvidence == nil || opened.OriginalEvidence.Status != "available" || opened.OriginalEvidence.Log.Artifact != "logs/recovery-11045.jsonl" {
				t.Fatal("actual admitted recovery original missing", opened.OriginalEvidence)
			}
			capture("recoveryOriginalOpen", struct {
				Request  ShippingEvidenceOpenRequest  `json:"request"`
				Response ShippingEvidenceOpenResponse `json:"response"`
			}{ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector}, opened})
			break
		}
	}
	scope, err := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, err)
	_, core, _, principal, err := s.shippingSessions.owner(ctx, "actor", scope)
	assetAssert.NoError(t, err)
	r.Evidence = shippingFreshOrderContext(t, s, a, core, principal, "11062")
	r.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))
	r.OperationID = "comparison-fresh-before"
	fresh, err := s.RunSavedQuery(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, fresh.Result.Recordset.Rows, 9)
	captureRun("freshInitial", r, fresh)
	for _, row := range fresh.Result.Recordset.Rows {
		if strings.Contains(row[2].Str, "11045") || row[2].Str == "attempt-11062-2" {
			t.Fatal("foreign/future recovery lane", row)
		}
	}
	replay.OperationID = "comparison-fresh-replay"
	replay.OrderID = 11062
	replay.Expected = &replayed.Current
	_, err = s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	r.OperationID = "comparison-fresh-after"
	freshRecovery, err := s.RunSavedQuery(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, freshRecovery.Result.Recordset.Rows, 12)
	captureRun("freshReplay", r, freshRecovery)
	count = 0
	for _, row := range freshRecovery.Result.Recordset.Rows {
		if row[2].Str == "attempt-11062-2" {
			count++
		}
	}
	assetAssert.Equal(t, 3, count)
	held, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *initial.Result.Execution)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, initial.Result, held.Result)
	heldFresh, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *fresh.Result.Execution)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, fresh.Result, heldFresh.Result)
	capture("heldInitial", held)
	capture("heldFresh", heldFresh)
	if path != "" {
		raw, err := json.MarshalIndent(exported, "", "  ")
		assetAssert.NoError(t, err)
		assetAssert.NoError(t, os.WriteFile(path, append(raw, '\n'), 0600))
	}
}

func TestShippingComparisonPublicationMovementReturnsNoPartialEvidence(t *testing.T) {
	for _, mode := range []string{"query", "source", "account", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s, a, r, q := comparisonFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			before, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", r.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			base := s.project.db
			acceptRecord, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(r.SpaceID, r.Project, "actor", r.OperationID)
			moving := &shippingFinalizationFaultDB{DB: base, acceptanceKey: acceptRecord.Key()}
			moving.before = func() {
				s.project.db = base
				defer func() { s.project.db = moving }()
				switch mode {
				case "query":
					q.Title = "Changed during execution"
					shippingSaveTestQuery(t, s, a, q)
				case "source":
					meta, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
					assetAssert.NoError(t, err)
					changed := a
					changed.Action = "correct"
					changed.OperationID = "moving-correct"
					changed.Expected = &meta.ShippingPointer
					_, err = s.ShippingAction(ctx, "actor", changed)
					assetAssert.NoError(t, err)
				case "account":
					s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
				case "cancel":
					cancel()
				}
			}
			s.project.db = moving
			result, err := s.RunSavedQuery(ctx, "actor", r)
			if err == nil || result.Result.Execution != nil || result.Comparison != nil {
				t.Fatal("partial publication", result, err)
			}
			s.project.db = base
			if !moving.finalizationSelected {
				t.Fatal("did not select the actual final publication transaction")
			}
			if mode != "cancel" && !moving.finalizationEntered {
				t.Fatal("final publication transaction did not reach the acceptance read")
			}
			shippingAssertNoQueryPublication(t, s, r, before.Incident.LastSeq)
		})
	}
}

func TestShippingComparisonHistoricalOpenFencesWithoutMutableQueryDependency(t *testing.T) {
	for _, mode := range []string{"query-edit", "account", "source", "publication", "receipt"} {
		t.Run(mode, func(t *testing.T) {
			s, a, r, q := comparisonFixture(t)
			ctx := context.Background()
			run, err := s.RunSavedQuery(ctx, "actor", r)
			assetAssert.NoError(t, err)
			selector := comparisonSelector(t, run.Result, "11038")
			request := ShippingEvidenceOpenRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", Selector: selector}
			base := s.project.db
			moving := &sourceOperationMovingDB{DB: base}
			moving.change = func() {
				s.project.db = base
				defer func() { s.project.db = moving }()
				switch mode {
				case "query-edit":
					q.Comparison = nil
					q.Parameters = nil
					q.Text = "SELECT 1"
					q.ConnectionID = "different-current-connection"
					shippingSaveTestQuery(t, s, a, q)
				case "account":
					s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
				case "source":
					change := a
					change.Action = "correct"
					change.OperationID = "open-moving-correct"
					change.Expected = &run.SourcePin.Revision.ShippingPointer
					_, err := s.ShippingAction(ctx, "actor", change)
					assetAssert.NoError(t, err)
				case "publication":
					_, err := s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "open-revoke", ExpectedRevision: 1, Enabled: false})
					assetAssert.NoError(t, err)
				case "receipt":
					assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						key, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", r.OperationID)
						if err := tx.Get(ctx, key); err != nil {
							return err
						}
						receipt.CreatedAt = receipt.CreatedAt.Add(time.Microsecond)
						return tx.Set(ctx, key)
					}))
				}
			}
			s.project.db = moving
			opened, err := s.OpenShippingEvidence(ctx, "actor", request)
			if !moving.fired {
				t.Fatal("did not cross outside-transaction original read")
			}
			if mode == "query-edit" {
				assetAssert.NoError(t, err)
				assetAssert.Equal(t, run.Result, opened.Result)
				if opened.OriginalEvidence == nil || opened.OriginalEvidence.Status != "available" {
					t.Fatal("mutable query blocked historical proof")
				}
			} else {
				assetAssert.Error(t, err)
				assetAssert.Equal(t, ShippingEvidenceOpenResponse{}, opened)
			}
		})
	}
}
func TestShippingComparisonMissingControlOrAnchorKeepsHonestTable(t *testing.T) {
	for _, mode := range []string{"control", "anchor"} {
		t.Run(mode, func(t *testing.T) {
			s, a, r, q := comparisonFixture(t)
			if mode == "control" {
				r.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("999999"))
			} else {
				q.Text = strings.Replace(q.Text, "WHERE r.order_id=@order_id OR r.order_id=@comparison_order_id", "WHERE (r.order_id=@order_id OR r.order_id=@comparison_order_id) AND e.sequence>1", 1)
				shippingSaveTestQuery(t, s, a, q)
			}
			run, err := s.RunSavedQuery(context.Background(), "actor", r)
			assetAssert.NoError(t, err)
			for _, row := range run.Result.Recordset.Rows {
				if mode == "control" && row[0] != apicontract.NewIntegerValue("11045") {
					t.Fatal("invented missing control", row)
				}
				if mode == "anchor" && row[9] != apicontract.NewIntegerValue("0") {
					t.Fatal("invented observed start", row)
				}
			}
		})
	}
}

func TestShippingComparisonImmutableOperationAndStoredAdmission(t *testing.T) {
	for _, mode := range []string{"pair-retry", "declaration-retry", "accepted", "snapshot", "sidecar"} {
		t.Run(mode, func(t *testing.T) {
			s, a, r, _ := comparisonFixture(t)
			ctx := context.Background()
			run, err := s.RunSavedQuery(ctx, "actor", r)
			assetAssert.NoError(t, err)
			if mode == "pair-retry" || mode == "declaration-retry" {
				if mode == "pair-retry" {
					r.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))
				} else {
					copy := *r.Comparison
					copy.ControlInput = "different"
					r.Comparison = &copy
				}
				result, err := s.RunSavedQuery(ctx, "actor", r)
				assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
				assetAssert.Equal(t, HostedQueryRunResponse{}, result)
				return
			}
			assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if mode == "accepted" {
					key, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", r.OperationID)
					if err := tx.Get(ctx, key); err != nil {
						return err
					}
					accepted.Comparison.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11062"))
					return tx.Set(ctx, key)
				}
				key, doc, err := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectivePinnedQuerySnapshotsCollection, run.Result.Execution.ExecutionID)
				if err != nil {
					return err
				}
				var snapshot models4datatug.DetectiveQuerySnapshot
				if err = json.Unmarshal(doc.Payload, &snapshot); err != nil {
					return err
				}
				if mode == "snapshot" {
					snapshot.Comparison.QueryRevision = "substituted"
				} else {
					var result apicontract.Result
					if err = json.Unmarshal(snapshot.Result, &result); err != nil {
						return err
					}
					result.RowEvidence.RowKeyColumn = "row_key"
					snapshot.Result, _ = json.Marshal(result)
					snapshot.Fingerprint = shippingHash(snapshot.Result)
				}
				doc.Payload, _ = json.Marshal(snapshot)
				return tx.Set(ctx, key)
			}))
			_, err = s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *run.Result.Execution)
			assetAssert.Error(t, err)
		})
	}
}

func TestShippingComparisonFinalWriteFailuresAreAtomic(t *testing.T) {
	for _, collection := range []string{models4datatug.DetectivePinnedQuerySnapshotsCollection, "shippingEvidenceCapacity", models4datatug.DetectiveReceiptsCollection, models4datatug.DetectiveQueryAcceptancesCollection, models4datatug.DetectiveIncidentRecordsCollection} {
		t.Run(collection, func(t *testing.T) {
			s, _, r, _ := comparisonFixture(t)
			ctx := context.Background()
			before, err := s.ProjectIncident(ctx, "actor", r.SpaceID, r.Project, "demo", r.Evidence.IncidentRef)
			assetAssert.NoError(t, err)
			base := s.project.db
			acceptRecord, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(r.SpaceID, r.Project, "actor", r.OperationID)
			fault := &shippingFinalizationFaultDB{DB: base, acceptanceKey: acceptRecord.Key(), failCollection: collection}
			s.project.db = fault
			result, err := s.RunSavedQuery(ctx, "actor", r)
			assetAssert.Error(t, err)
			assetAssert.Equal(t, HostedQueryRunResponse{}, result)
			if !fault.finalizationSelected || !fault.finalizationEntered {
				t.Fatal("did not enter the actual final publication transaction")
			}
			if !fault.injected || fault.injectedCollection != collection || fault.injectedKey == "" {
				t.Fatalf("injected=%t collection=%q key=%q", fault.injected, fault.injectedCollection, fault.injectedKey)
			}
			s.project.db = base
			shippingAssertNoQueryPublication(t, s, r, before.Incident.LastSeq)
		})
	}
}

// A transaction may finish successfully immediately before its caller cancels.
// The provider must check the outer request after completion, not only inside it.
type comparisonCompletionCancelDB struct {
	dal.DB
	cancel   context.CancelFunc
	readOnly bool
	canceled bool
}

func (db *comparisonCompletionCancelDB) RunReadonlyTransaction(ctx context.Context, work dal.ROTxWorker, opts ...dal.TransactionOption) error {
	err := db.DB.RunReadonlyTransaction(ctx, work, opts...)
	if err == nil && db.readOnly {
		db.canceled = true
		db.cancel()
	}
	return err
}
func (db *comparisonCompletionCancelDB) RunReadwriteTransaction(ctx context.Context, work dal.RWTxWorker, opts ...dal.TransactionOption) error {
	err := db.DB.RunReadwriteTransaction(ctx, work, opts...)
	if err == nil && !db.readOnly {
		db.canceled = true
		db.cancel()
	}
	return err
}
func TestShippingComparisonCancellationAtTransactionCompletion(t *testing.T) {
	for _, replay := range []bool{false, true} {
		t.Run(map[bool]string{true: "receipt-replay", false: "execution-open"}[replay], func(t *testing.T) {
			s, a, r, _ := comparisonFixture(t)
			run, err := s.RunSavedQuery(context.Background(), "actor", r)
			assetAssert.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			db := &comparisonCompletionCancelDB{DB: s.project.db, cancel: cancel, readOnly: !replay}
			s.project.db = db
			if replay {
				result, err := s.RunSavedQuery(ctx, "actor", r)
				assetAssert.ErrorIs(t, err, context.Canceled)
				assetAssert.Equal(t, HostedQueryRunResponse{}, result)
			} else {
				result, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *run.Result.Execution)
				assetAssert.ErrorIs(t, err, context.Canceled)
				assetAssert.Equal(t, ShippingEvidenceOpenResponse{}, result)
			}
			if !db.canceled || ctx.Err() != context.Canceled {
				t.Fatal("did not cross actual successful transaction completion")
			}
		})
	}
}
