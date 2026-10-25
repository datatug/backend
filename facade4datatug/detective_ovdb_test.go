package facade4datatug

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type detectiveRoundTrip func(*http.Request) (*http.Response, error)

func (f detectiveRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHostedOVDBExecutorUsesPinnedSourceAndConvertsRealWireRows(t *testing.T) {
	files, err := template4datatug.DemoProjectFiles("datatug")
	if err != nil {
		t.Fatal(err)
	}
	var definition datatug.QueryDefWithFolderPath
	if err := json.Unmarshal(files["datatug/queries/hosted/chinook-customer-preview.query.json"], &definition.QueryDef); err != nil {
		t.Fatal(err)
	}
	definition.FolderPath = "hosted"
	definition.Text = string(files["datatug/queries/hosted/chinook-customer-preview.query.tugql.yaml"])
	definition.StructuredBody = true
	encoded, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	called := 0
	executor := &HostedOVDBExecutor{
		Origin:         "https://demodb.dev/ovdb",
		AllowedSources: map[string]map[string]bool{"chinook": {"Customer": true}},
		Now:            func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC) },
		Client: &http.Client{Transport: detectiveRoundTrip(func(r *http.Request) (*http.Response, error) {
			called++
			if r.Method != http.MethodPost || r.URL.String() != "https://demodb.dev/ovdb/v1/databases/chinook/tugql" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL)
			}
			var body struct {
				Query      string         `json:"query"`
				Parameters map[string]any `json:"parameters"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.Query != definition.Text || body.Parameters["customer"] != float64(7) {
				t.Errorf("query/parameters mismatch")
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"records":[{"data":{"CustomerId":7,"FirstName":"Alice","LastName":"Able","Country":"IE"}}],"complete":true}`)), Header: make(http.Header)}, nil
		})},
	}
	receipt, err := executor.ExecuteSavedQuery(context.Background(), HostedSavedQueryExecution{ProjectID: "demo", QueryID: "hosted/chinook-customer-preview", Revision: "r1", QueryJSON: encoded, Inputs: map[string]apicontract.TypedValueOrSet{"customer": apicontract.ScalarValue(apicontract.NewIntegerValue("7"))}})
	if err != nil {
		t.Fatal(err)
	}
	if called != 1 || receipt.Revision != "r1" || receipt.Fingerprint == "" {
		t.Fatalf("called=%d receipt=%+v", called, receipt)
	}
	var result apicontract.Result
	if err := json.Unmarshal(receipt.ResultJSON, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Recordset.Rows) != 1 || result.Recordset.Rows[0][0].Str != "7" || result.Recordset.Rows[0][1].Str != "Alice" || result.Execution == nil || result.Provenance.Mode != apicontract.ProvenanceModeLive {
		t.Fatalf("invalid converted result %+v", result)
	}
	delegated, err := (&HostedDemoExecutor{Public: executor}).ExecuteSavedQuery(context.Background(), HostedSavedQueryExecution{ProjectID: "demo", QueryID: "hosted/chinook-customer-preview", Revision: "r1", QueryJSON: encoded, Inputs: map[string]apicontract.TypedValueOrSet{"customer": apicontract.ScalarValue(apicontract.NewIntegerValue("7"))}})
	if err != nil || delegated.Fingerprint != receipt.Fingerprint || called != 2 {
		t.Fatalf("pinned public dispatch: %+v calls=%d err=%v", delegated, called, err)
	}
	definition.Federation.Tables[0].Database = "private"
	encoded, _ = json.Marshal(definition)
	if _, err := executor.ExecuteSavedQuery(context.Background(), HostedSavedQueryExecution{ProjectID: "demo", QueryID: "hosted/chinook-customer-preview", Revision: "r1", QueryJSON: encoded}); err == nil || called != 2 {
		t.Fatal("unadmitted source reached transport")
	}
	definition.Federation.Tables[0].Database = "chinook"
	encoded, _ = json.Marshal(definition)
	executor.Client.Transport = detectiveRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"records":[],"complete":true,"providerReads":[{"filtered":true}]}`)), Header: make(http.Header)}, nil
	})
	if _, err := executor.ExecuteSavedQuery(context.Background(), HostedSavedQueryExecution{ProjectID: "demo", QueryID: "hosted/chinook-customer-preview", Revision: "r1", QueryJSON: encoded}); err == nil {
		t.Fatal("unmapped policy footer was silently treated as complete evidence")
	}
}

func TestHostedOVDBExecutorLivePublicChinook(t *testing.T) {
	if os.Getenv("DATATUG_DETECTIVE_LIVE_OVDB") != "1" {
		t.Skip("requires an explicitly owned public-network check")
	}
	files, err := template4datatug.DemoProjectFiles("datatug")
	if err != nil {
		t.Fatal(err)
	}
	var definition datatug.QueryDefWithFolderPath
	if err := json.Unmarshal(files["datatug/queries/hosted/chinook-customer-preview.query.json"], &definition.QueryDef); err != nil {
		t.Fatal(err)
	}
	definition.FolderPath = "hosted"
	definition.Text = string(files["datatug/queries/hosted/chinook-customer-preview.query.tugql.yaml"])
	definition.StructuredBody = true
	encoded, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	executor := &HostedOVDBExecutor{Origin: "https://demodb.dev/ovdb", AllowedSources: map[string]map[string]bool{"chinook": {"Customer": true}}, Now: time.Now}
	receipt, err := executor.ExecuteSavedQuery(context.Background(), HostedSavedQueryExecution{ProjectID: "demo", QueryID: "hosted/chinook-customer-preview", Revision: "r1", QueryJSON: encoded})
	if err != nil {
		t.Fatal(err)
	}
	var result apicontract.Result
	if err := json.Unmarshal(receipt.ResultJSON, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Recordset.Rows) == 0 || result.Recordset.Rows[0][0].Str == "" || result.Provenance.Source != "https://demodb.dev/ovdb" {
		t.Fatalf("unexpected public result %+v", result)
	}
}
