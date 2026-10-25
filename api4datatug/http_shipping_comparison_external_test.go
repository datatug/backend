package api4datatug_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

// Reuses the actual signed/native fixture's registered handlers and real DAL,
// never a comparison response stub. Called once after real native Apply.
func testShippingComparisonActualHTTP(t *testing.T, ctx context.Context, db dal.DB, ref models4datatug.SharedProjectRef, evidence *models4datatug.ShippingEvidenceRequest, handlers map[string]http.HandlerFunc) {
	t.Helper()
	raw, err := os.ReadFile("../facade4datatug/testdata/shipping-comparison.query.json")
	if err != nil {
		t.Fatal(err)
	}
	var q datatug.QueryDefWithFolderPath
	if json.Unmarshal(raw, &q) != nil {
		t.Fatal("query fixture")
	}
	q.CreatedAt = time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	if err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, item := models4datatug.NewSharedProjectQueryRecord(ref.SpaceID, ref.ProjectID, q.FolderPath, q.ID)
		*item = models4datatug.SharedProjectQuery{Version: 1, SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, FolderPath: q.FolderPath, QueryID: q.ID, Query: q, Revision: models4datatug.SharedProjectQueryRevision(q), UpdatedAt: time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)}
		if err := item.Validate(); err != nil {
			return err
		}
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	request := facade4datatug.HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "actual-http-comparison", QueryID: "shipping/comparison", Environment: "demo", Evidence: evidence, Comparison: q.Comparison, Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045")), "comparison_order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11038"))}}
	call := func(method, path, query string, body []byte) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path+query, strings.NewReader(string(body)))
		r.Header.Set("Authorization", "Bearer verified")
		r.Header.Set("Content-Type", "application/json")
		h := handlers[method+" "+path]
		if h == nil {
			t.Fatal("missing real registered handler", method, path)
		}
		w := httptest.NewRecorder()
		h(w, r)
		return w
	}
	body, _ := json.Marshal(request)
	runWire := call("POST", "/v0/datatug/queries/run_query", "", body)
	if runWire.Code != 200 {
		t.Fatalf("actual pair run %d %s", runWire.Code, runWire.Body)
	}
	var run facade4datatug.HostedQueryRunResponse
	if json.Unmarshal(runWire.Body.Bytes(), &run) != nil || run.Comparison == nil || len(run.Result.Recordset.Rows) != 9 || run.Result.RowEvidence == nil || run.Result.RowEvidence.RowKeyColumn != "observed_event" {
		t.Fatal("actual comparison wire invalid")
	}
	e := run.Result.RowEvidence
	selector := apicontract.RowEvidenceSelector{Execution: e.Execution, RecordsetFingerprint: e.RecordsetFingerprint, Scope: e.Scope, Source: e.Source, RowKeyColumn: e.RowKeyColumn, RowKey: e.Rows[0].RowKey, SlotColumn: "evidence_ref"}
	openRequest := facade4datatug.ShippingEvidenceOpenRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Environment: "demo", Selector: selector}
	openBody, _ := json.Marshal(openRequest)
	openWire := call("POST", "/v0/datatug/shipping/evidence/open", "", openBody)
	if openWire.Code != 200 {
		t.Fatalf("actual selected open %d %s", openWire.Code, openWire.Body)
	}
	var opened facade4datatug.ShippingEvidenceOpenResponse
	if json.Unmarshal(openWire.Body.Bytes(), &opened) != nil || opened.Comparison == nil || opened.OriginalEvidence == nil || opened.OriginalEvidence.Status != "available" || opened.OriginalEvidence.Records[2].Fields["order_id"].Str != "11038" || opened.Manifest.Inputs["order_id"].Scalar.Str != "11045" {
		t.Fatal("control original falsely rebound selected affected scope")
	}
	params := url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}, "environment": {"demo"}, "executionId": {e.Execution.ExecutionID}}
	executionWire := call("GET", "/v0/datatug/shipping/execution", "?"+params.Encode(), nil)
	if executionWire.Code != 200 {
		t.Fatalf("actual execution open %d %s", executionWire.Code, executionWire.Body)
	}
	var nullRoot map[string]json.RawMessage
	_ = json.Unmarshal(body, &nullRoot)
	nullRoot["comparison"] = json.RawMessage("null")
	nullBody, _ := json.Marshal(nullRoot)
	for name, malformed := range map[string]string{
		"null":       string(nullBody),
		"case-alias": strings.Replace(string(body), `"observationColumn":`, `"ObservationColumn":`, 1),
		"unknown":    strings.Replace(string(body), `"kind":"pair"`, `"kind":"pair","sourceGrant":true`, 1),
		"duplicate":  strings.Replace(string(body), `"kind":"pair"`, `"kind":"pair","kind":"pair"`, 1),
	} {
		w := call("POST", "/v0/datatug/queries/run_query", "", []byte(malformed))
		if w.Code != 400 {
			t.Fatalf("%s escaped strict HTTP boundary: %d %s", name, w.Code, w.Body)
		}
	}
	if path := os.Getenv("DATATUG_COMPARISON_HTTP_FIXTURE"); path != "" {
		wire := struct {
			Request     json.RawMessage `json:"request"`
			Run         json.RawMessage `json:"run"`
			OpenRequest json.RawMessage `json:"openRequest"`
			Open        json.RawMessage `json:"open"`
			Execution   json.RawMessage `json:"execution"`
		}{body, runWire.Body.Bytes(), openBody, openWire.Body.Bytes(), executionWire.Body.Bytes()}
		raw, err := json.MarshalIndent(wire, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, append(raw, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
