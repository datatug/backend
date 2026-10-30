package facade4datatug

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestHostedOVDBExecutorDeclinesIncompleteOrMisroutedEvidence(t *testing.T) {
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
	encode := func() []byte {
		b, err := json.Marshal(definition)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	request := HostedSavedQueryExecution{ProjectID: "demo", QueryID: "hosted/chinook-customer-preview", Revision: "r1", QueryJSON: encode()}
	called := 0
	executor := &HostedOVDBExecutor{Origin: "https://demodb.dev/ovdb", AllowedSources: map[string]map[string]bool{"chinook": {"Customer": true}}, Now: func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC) }}
	response := `{"records":[],"complete":true}`
	status := http.StatusOK
	executor.Client = &http.Client{Transport: detectiveRoundTrip(func(*http.Request) (*http.Response, error) {
		called++
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(response)), Header: make(http.Header)}, nil
	})}
	checkRejected := func(name string, adjust func()) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			before := called
			adjust()
			if _, err := executor.ExecuteSavedQuery(context.Background(), request); err == nil {
				t.Fatal("incomplete or unadmitted result was accepted")
			}
			if called < before {
				t.Fatal("transport counter regressed")
			}
		})
	}
	checkRejected("bad origin", func() { executor.Origin = "https://user:pass@demodb.dev/ovdb" })
	executor.Origin = "https://demodb.dev/ovdb"
	checkRejected("mismatched pinned origin", func() { definition.Federation.OVDBBaseURL = "https://other.example/ovdb"; request.QueryJSON = encode() })
	definition.Federation.OVDBBaseURL = executor.Origin
	checkRejected("unadmitted table", func() { definition.Federation.Tables[0].Name = "Secret"; request.QueryJSON = encode() })
	definition.Federation.Tables[0].Name = "Customer"
	checkRejected("malformed query", func() { definition.Text = "not valid TugQL"; request.QueryJSON = encode() })
	definition.Text = string(files["datatug/queries/hosted/chinook-customer-preview.query.tugql.yaml"])
	definition.StructuredBody = true
	request.QueryJSON = encode()
	checkRejected("invalid input shape", func() { request.Inputs = map[string]apicontract.TypedValueOrSet{"customer": {}} })
	request.Inputs = nil
	checkRejected("non-success upstream", func() { status = http.StatusFound })
	status = http.StatusOK
	checkRejected("incomplete upstream", func() { response = `{"records":[],"complete":false}` })
	checkRejected("error upstream", func() { response = `{"records":[],"complete":true,"error":{"code":"SOURCE_DOWN"}}` })
	checkRejected("malformed upstream", func() { response = `{` })
	checkRejected("hidden policy", func() { response = `{"records":[],"complete":true,"filtered":true}` })
	checkRejected("missing selected column", func() { response = `{"records":[{"data":{"CustomerId":7}}],"complete":true}` })
	checkRejected("wrong column type", func() {
		response = `{"records":[{"data":{"CustomerId":"7","FirstName":"Alice","LastName":"Able","Country":"IE"}}],"complete":true}`
	})
	checkRejected("oversized response", func() { response = strings.Repeat("x", maxHostedReplyBytes+1) })
	response = `{"records":[],"complete":true}`
	executor.Now = func() time.Time { return time.Time{} }
	checkRejected("missing observation time", func() {})
}

func TestHostedOVDBExecutor_NilAndPreconditions(t *testing.T) {
	ctx := context.Background()
	req := HostedSavedQueryExecution{ProjectID: "demo", QueryID: "q1", Revision: "r1", QueryJSON: []byte(`{}`)}
	var nilExec *HostedOVDBExecutor
	if _, err := nilExec.ExecuteSavedQuery(ctx, req); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
	}
	exec := &HostedOVDBExecutor{
		Origin:         "https://example.com/ovdb",
		AllowedSources: map[string]map[string]bool{"chinook": {"Customer": true}},
	}
	if _, err := exec.ExecuteSavedQuery(ctx, req); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
	}
	exec.Now = func() time.Time { return time.Now() }
	exec.AllowedSources = nil
	if _, err := exec.ExecuteSavedQuery(ctx, req); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
	}
	exec.AllowedSources = map[string]map[string]bool{"chinook": {"Customer": true}}
	emptyReq := req
	emptyReq.QueryJSON = nil
	if _, err := exec.ExecuteSavedQuery(ctx, emptyReq); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
	}
	oversizedReq := req
	oversizedReq.QueryJSON = make([]byte, maxHostedQueryBytes+1)
	if _, err := exec.ExecuteSavedQuery(ctx, oversizedReq); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
	}
	noRevReq := req
	noRevReq.Revision = ""
	if _, err := exec.ExecuteSavedQuery(ctx, noRevReq); err != ErrDetectiveUnavailable {
		t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
	}
}

func TestHostedOVDBExecutor_EdgeCases(t *testing.T) {
	files, err := template4datatug.DemoProjectFiles("datatug")
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"records":[{"data":{"CustomerId":7,"FirstName":"Alice","LastName":"Able","Country":"IE"}}],"complete":true}`))
	}))
	defer ts.Close()

	newDefinition := func(baseURL string) datatug.QueryDefWithFolderPath {
		var def datatug.QueryDefWithFolderPath
		if err := json.Unmarshal(files["datatug/queries/hosted/chinook-customer-preview.query.json"], &def.QueryDef); err != nil {
			t.Fatal(err)
		}
		def.FolderPath = "hosted"
		def.Text = string(files["datatug/queries/hosted/chinook-customer-preview.query.tugql.yaml"])
		def.StructuredBody = true
		def.Federation.OVDBBaseURL = baseURL
		return def
	}

	executor := &HostedOVDBExecutor{
		Origin:         ts.URL,
		AllowedSources: map[string]map[string]bool{"chinook": {"Customer": true, "Invoice": true}, "otherdb": {"Orders": true}},
		Now:            func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC) },
	}

	t.Run("table count mismatch", func(t *testing.T) {
		def := newDefinition(ts.URL)
		def.Federation.Tables = append(def.Federation.Tables, datatug.QueryFederationTable{
			Database: "chinook",
			Name:     "Invoice",
		})
		b, _ := json.Marshal(def)
		req := HostedSavedQueryExecution{ProjectID: "demo", QueryID: "q1", Revision: "r1", QueryJSON: b}
		if _, err := executor.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveInvalid {
			t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
		}
	})

	t.Run("cross database query", func(t *testing.T) {
		def := newDefinition(ts.URL)
		def.Federation.Tables = append(def.Federation.Tables, datatug.QueryFederationTable{
			Database: "otherdb",
			Name:     "Orders",
		})
		def.Text = "from:\n  database: chinook\n  name: Customer\n  alias: c\n  joins:\n    - type: inner\n      from: {database: otherdb, name: Orders, alias: o}\n      on:\n        - left: {field: CustomerId, source: c}\n          op: '=='\n          right: {field: CustomerId, source: o}\nlimit: 10\n"
		b, _ := json.Marshal(def)
		req := HostedSavedQueryExecution{ProjectID: "demo", QueryID: "q1", Revision: "r1", QueryJSON: b}
		if _, err := executor.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveUnavailable {
			t.Fatalf("expected ErrDetectiveUnavailable for cross-db query, got %v", err)
		}
	})

	t.Run("invalid scalar input", func(t *testing.T) {
		def := newDefinition(ts.URL)
		b, _ := json.Marshal(def)
		req := HostedSavedQueryExecution{
			ProjectID: "demo",
			QueryID:   "q1",
			Revision:  "r1",
			QueryJSON: b,
			Inputs:    map[string]apicontract.TypedValueOrSet{"p": apicontract.ScalarValue(apicontract.NewDecimalValue("12.34"))},
		}
		if _, err := executor.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveInvalid {
			t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
		}
	})

	t.Run("invalid set input", func(t *testing.T) {
		def := newDefinition(ts.URL)
		b, _ := json.Marshal(def)
		req := HostedSavedQueryExecution{
			ProjectID: "demo",
			QueryID:   "q1",
			Revision:  "r1",
			QueryJSON: b,
			Inputs:    map[string]apicontract.TypedValueOrSet{"p": apicontract.SetValue(apicontract.TypedValueSet{Values: []apicontract.TypedValue{apicontract.NewDecimalValue("12.34")}})},
		}
		if _, err := executor.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveInvalid {
			t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
		}
	})

	t.Run("body exceeds maxHostedQueryBytes", func(t *testing.T) {
		def := newDefinition(ts.URL)
		b, _ := json.Marshal(def)
		inputs := make(map[string]apicontract.TypedValueOrSet)
		for i := 0; i < 2000; i++ {
			inputs[strconv.Itoa(i)] = apicontract.ScalarValue(apicontract.NewStringValue(strings.Repeat("a", 50)))
		}
		req := HostedSavedQueryExecution{
			ProjectID: "demo",
			QueryID:   "q1",
			Revision:  "r1",
			QueryJSON: b,
			Inputs:    inputs,
		}
		if _, err := executor.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveInvalid {
			t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
		}
	})

	t.Run("client nil and redirect", func(t *testing.T) {
		redirServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/other", http.StatusFound)
		}))
		defer redirServer.Close()

		def := newDefinition(redirServer.URL)
		b, _ := json.Marshal(def)
		req := HostedSavedQueryExecution{ProjectID: "demo", QueryID: "q1", Revision: "r1", QueryJSON: b}

		execCopy := *executor
		execCopy.Origin = redirServer.URL
		execCopy.Client = nil
		if _, err := execCopy.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveUnavailable {
			t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
		}

		execCopy.Client = &http.Client{}
		if _, err := execCopy.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveUnavailable {
			t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
		}
	})

	t.Run("client do error", func(t *testing.T) {
		closedServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		closedURL := closedServer.URL
		closedServer.Close()

		def := newDefinition(closedURL)
		b, _ := json.Marshal(def)
		req := HostedSavedQueryExecution{ProjectID: "demo", QueryID: "q1", Revision: "r1", QueryJSON: b}

		execCopy := *executor
		execCopy.Origin = closedURL
		if _, err := execCopy.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveUnavailable {
			t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
		}
	})

	t.Run("invalid recordset column type", func(t *testing.T) {
		def := newDefinition(ts.URL)
		def.Recordsets[0].Columns[0].Type = "unsupported_type_xyz"
		b, _ := json.Marshal(def)
		req := HostedSavedQueryExecution{ProjectID: "demo", QueryID: "q1", Revision: "r1", QueryJSON: b}
		if _, err := executor.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveInvalid {
			t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
		}
	})

	t.Run("invalid project id in execution", func(t *testing.T) {
		def := newDefinition(ts.URL)
		b, _ := json.Marshal(def)
		req := HostedSavedQueryExecution{
			ProjectID: " invalid project id with spaces ",
			QueryID:   "q1",
			Revision:  "r1",
			QueryJSON: b,
		}
		if _, err := executor.ExecuteSavedQuery(context.Background(), req); err != ErrDetectiveUnavailable {
			t.Fatalf("expected ErrDetectiveUnavailable, got %v", err)
		}
	})
}

func TestHostedOVDBExecutor_AdmittedOVDBFrom_Direct(t *testing.T) {
	if err := admittedOVDBFrom(nil, nil, nil); err == nil || err.Error() != "missing source" {
		t.Fatalf("expected missing source, got %v", err)
	}

	col1 := dal.NewDatabaseCollectionRef("db", "", "t1", "")
	col2 := dal.NewDatabaseCollectionRef("db", "", "t2", "")

	joinSrc := dal.NewJoinedSource(col2, dal.JoinInner)
	from1 := dal.From(col1).Join(joinSrc)

	seen := make(map[string]bool)
	declared := map[string]bool{"db/t1": true, "db/t2": true}
	if err := admittedOVDBFrom(from1, declared, seen); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !seen["db/t1"] || !seen["db/t2"] {
		t.Fatalf("missing seen sources: %v", seen)
	}

	if err := admittedOVDBFrom(from1, map[string]bool{"db/t1": true}, make(map[string]bool)); err == nil {
		t.Fatal("expected error for unadmitted join source")
	}

	fromNested := dal.From(col2)
	joinFrom := dal.NewJoinedFrom(fromNested, dal.JoinInner)
	from2 := dal.From(col1).Join(joinFrom)

	seen2 := make(map[string]bool)
	if err := admittedOVDBFrom(from2, declared, seen2); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if err := admittedOVDBFrom(from2, map[string]bool{"db/t1": true}, make(map[string]bool)); err == nil {
		t.Fatal("expected error for unadmitted nested join source")
	}
}

func TestHostedTypedValue_EdgeCases(t *testing.T) {
	if _, err := hostedTypedValue(json.RawMessage(`{}`), "integer"); err == nil {
		t.Fatal("expected error for non-number object as integer")
	}
	if _, err := hostedTypedValue(json.RawMessage(`{}`), "decimal"); err == nil {
		t.Fatal("expected error for non-number object as decimal")
	}
}
