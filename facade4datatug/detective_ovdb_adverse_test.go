package facade4datatug

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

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
	definition.Text = string(files["datatug/queries/hosted/chinook-customer-preview.query.dtql"])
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
	checkRejected("malformed query", func() { definition.Text = "not valid DTQL"; request.QueryJSON = encode() })
	definition.Text = string(files["datatug/queries/hosted/chinook-customer-preview.query.dtql"])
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
