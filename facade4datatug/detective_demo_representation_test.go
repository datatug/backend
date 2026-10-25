package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/datatug/datatug-core/pkg/detectiveai"
)

func TestAdmittedDemoQueriesUseExplicitTugQLBodyRepresentation(t *testing.T) {
	previous := demoProjectFiles
	t.Cleanup(func() { demoProjectFiles = previous })
	body := []byte("# exact YAML-looking source\r\nfrom:\r\n  name: Customer\r\n")
	for _, tc := range []struct {
		name              string
		exts              []string
		structured, valid bool
	}{
		{"text", []string{"tugql"}, false, true},
		{"structured", []string{"tugql.yaml"}, true, true},
		{"missing", nil, false, false},
		{"ambiguous", []string{"tugql", "tugql.yaml"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string][]byte{
				"datatug/queries/q.query.json": []byte(`{"id":"q","title":"Q","type":"TugQL","createdAt":"2026-10-01T00:00:00Z","federation":{"ovdbBaseUrl":"https://demodb.dev/ovdb"}}`),
			}
			for _, ext := range tc.exts {
				files["datatug/queries/q.query."+ext] = append([]byte(nil), body...)
			}
			demoProjectFiles = func(string) (map[string][]byte, error) { return files, nil }
			queries, err := loadAdmittedDemoQueries()
			if !tc.valid {
				if !errors.Is(err, ErrDetectiveUnavailable) || queries != nil {
					t.Fatalf("unproven representation admitted=%v err=%v", queries, err)
				}
				return
			}
			if err != nil || len(queries) != 1+len(embeddedDemoQueries()) || queries[0].ID != "q" || queries[0].StructuredBody != tc.structured || queries[0].Text != string(body) || queries[0].FolderPath != "~" {
				t.Fatalf("admitted queries=%+v err=%v", queries, err)
			}
			for name, original := range files {
				if name != "datatug/queries/q.query.json" && !bytes.Equal(original, body) {
					t.Fatal("reader changed source bytes")
				}
			}
		})
	}
	for _, query := range embeddedDemoQueries() {
		if query.Type != "TugQL" || !query.StructuredBody {
			t.Fatalf("authored structured Demo query lost representation: %+v", query)
		}
	}
}

func TestHostedStructuredTugQLBoundariesRejectTextBeforeTransport(t *testing.T) {
	query := embeddedDemoQueries()[0]
	if err := validateAIQuerySource(query); err != nil {
		t.Fatalf("explicit structured positive control: %v", err)
	}
	calls := 0
	executor := &HostedOVDBExecutor{
		Origin:         HostedEmbeddedDemoOrigin,
		AllowedSources: map[string]map[string]bool{"invoices-db": {"Invoice": true}},
		Now:            func() time.Time { return time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC) },
		Client: &http.Client{Transport: detectiveRoundTrip(func(*http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("unsupported representation reached transport")
		})},
	}
	query.StructuredBody = false
	for _, body := range []string{query.Text, "from Invoice"} {
		query.Text = body
		encoded, err := json.Marshal(query)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateAIQuerySource(query); !errors.Is(err, detectiveai.ErrInvalid) {
			t.Fatalf("text representation accepted for AI structured source: %v", err)
		}
		result, err := executor.ExecuteSavedQuery(context.Background(), HostedSavedQueryExecution{ProjectID: "demo", QueryID: "detective/invoice-list", Revision: "r1", QueryJSON: encoded})
		if !errors.Is(err, ErrDetectiveInvalid) || len(result.ResultJSON) != 0 || calls != 0 {
			t.Fatalf("text representation result=%+v calls=%d err=%v", result, calls, err)
		}
		after, err := json.Marshal(query)
		if err != nil || !bytes.Equal(encoded, after) {
			t.Fatal("representation refusal mutated query metadata or bytes")
		}
	}
}
