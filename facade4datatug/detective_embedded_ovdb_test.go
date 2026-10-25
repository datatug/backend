package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/openvaultdb/openvaultdb-go/pkg/core"
	"github.com/openvaultdb/openvaultdb-go/pkg/mount"
	"github.com/openvaultdb/openvaultdb-go/pkg/server"
)

func TestHostedEmbeddedDemoExecutorReadsTwoActualSQLiteSnapshots(t *testing.T) {
	executor, err := NewHostedEmbeddedDemoExecutor(func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	dir := executor.dir
	t.Cleanup(func() { _ = executor.Close() })
	definitions := embeddedDemoQueries()
	byID := make(map[string]apicontract.Result)
	for _, query := range definitions {
		encoded, err := json.Marshal(query)
		if err != nil {
			t.Fatal(err)
		}
		request := HostedSavedQueryExecution{ProjectID: "demo", QueryID: query.ID, Revision: "r1", QueryJSON: encoded}
		if len(query.Parameters) != 0 {
			if query.ID == "invoice-list-set" {
				values := make([]apicontract.TypedValue, 0, 7)
				for i := 1; i <= 7; i++ {
					values = append(values, apicontract.NewIntegerValue(fmt.Sprint(i)))
				}
				set, err := apicontract.NewTypedValueSet(values...)
				if err != nil {
					t.Fatal(err)
				}
				request.Inputs = map[string]apicontract.TypedValueOrSet{"invoice_ids": apicontract.SetValue(set)}
			} else {
				input := "7"
				if query.ID == "crm-customer" {
					input = "9"
				}
				request.Inputs = map[string]apicontract.TypedValueOrSet{query.Parameters[0].ID: apicontract.ScalarValue(apicontract.NewIntegerValue(input))}
			}
		}
		receipt, err := executor.ExecuteSavedQuery(context.Background(), request)
		if err != nil {
			t.Fatalf("%s: %v", query.ID, err)
		}
		var result apicontract.Result
		if err := json.Unmarshal(receipt.ResultJSON, &result); err != nil {
			t.Fatal(err)
		}
		if result.Execution == nil || result.Execution.ProjectID != "demo" || result.Truncated || receipt.Fingerprint == "" {
			t.Fatalf("%s: invalid receipt %+v", query.ID, result)
		}
		byID[query.ID] = result
	}
	list := byID["invoice-list"].Recordset.Rows
	if len(list) != 10 || list[6][0].Str != "7" || list[6][2].Str != "12" || list[9][2].Type != apicontract.ValueTypeNull {
		t.Fatalf("invoice data changed: %+v", list)
	}
	if selected := byID["invoice-list-set"].Recordset.Rows; len(selected) != 7 || selected[6][0].Str != "7" {
		t.Fatalf("Case set did not select exactly seven invoices: %+v", selected)
	}
	if len(byID["invoice-lines"].Recordset.Rows) != 2 || len(byID["crm-customer"].Recordset.Rows) != 0 {
		t.Fatalf("expected two lines and missing CRM customer: %+v", byID)
	}
	if err := executor.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("private extracted source was not removed: %v", err)
	}
}

func TestHostedEmbeddedDemoTransportCannotEscapeOrRunAfterClose(t *testing.T) {
	if _, err := NewHostedEmbeddedDemoExecutor(nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("demo without trusted clock: %v", err)
	}
	if err := (*HostedEmbeddedDemoExecutor)(nil).Close(); err != nil {
		t.Fatalf("nil executor close: %v", err)
	}
	owner, err := NewHostedEmbeddedDemoExecutor(time.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	valid, err := http.NewRequest(http.MethodPost, HostedEmbeddedDemoOrigin+"/v1/databases/crm/tugql", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []struct {
		name      string
		transport *hostedDemoTransport
		request   *http.Request
	}{
		{"nil-transport", nil, valid},
		{"nil-owner", &hostedDemoTransport{}, valid},
		{"nil-request", &hostedDemoTransport{owner: owner}, nil},
		{"no-url", &hostedDemoTransport{owner: owner}, &http.Request{Method: http.MethodPost}},
		{"foreign-host", &hostedDemoTransport{owner: owner}, mustDemoRequest(t, http.MethodPost, "https://elsewhere.invalid/query")},
		{"non-post", &hostedDemoTransport{owner: owner}, mustDemoRequest(t, http.MethodGet, valid.URL.String())},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			if _, err := invalid.transport.RoundTrip(invalid.request); !errors.Is(err, ErrDetectiveUnavailable) {
				t.Fatalf("transport accepted %s: %v", invalid.name, err)
			}
		})
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if err := owner.Close(); err != nil {
		t.Fatalf("idempotent close: %v", err)
	}
	if _, err := (&hostedDemoTransport{owner: owner}).RoundTrip(valid); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("closed transport still dispatched: %v", err)
	}
}

func mustDemoRequest(t *testing.T, method, url string) *http.Request {
	t.Helper()
	r, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestHostedEmbeddedDemoRejectsAssetCorruptionAndCleansPrivateExtraction(t *testing.T) {
	t.Run("temporary-storage-unavailable", func(t *testing.T) {
		t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
		if _, err := NewHostedEmbeddedDemoExecutor(time.Now); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("private extraction accepted unavailable directory: %v", err)
		}
	})
	t.Run("immutable-asset-digest", func(t *testing.T) {
		privateDir := t.TempDir()
		t.Setenv("TMPDIR", privateDir)
		original := hostedDemoAssetHashes["crm.sqlite"]
		hostedDemoAssetHashes["crm.sqlite"] = "tampered-asset-digest"
		t.Cleanup(func() { hostedDemoAssetHashes["crm.sqlite"] = original })
		if _, err := NewHostedEmbeddedDemoExecutor(time.Now); err == nil {
			t.Fatal("synthetic demo source with corrupted integrity proof was admitted")
		}
		entries, err := os.ReadDir(privateDir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("failed extraction left private source material behind: %+v %v", entries, err)
		}
	})
	t.Run("asset-read-failure", func(t *testing.T) {
		want := errors.New("read asset failed")
		orig := demoAssetReadFile
		demoAssetReadFile = func(string) ([]byte, error) { return nil, want }
		t.Cleanup(func() { demoAssetReadFile = orig })
		if _, err := NewHostedEmbeddedDemoExecutor(time.Now); !errors.Is(err, want) {
			t.Fatalf("expected error %v, got %v", want, err)
		}
	})
	t.Run("file-write-failure", func(t *testing.T) {
		want := errors.New("write asset failed")
		orig := demoOSWriteFile
		demoOSWriteFile = func(string, []byte, os.FileMode) error { return want }
		t.Cleanup(func() { demoOSWriteFile = orig })
		if _, err := NewHostedEmbeddedDemoExecutor(time.Now); !errors.Is(err, want) {
			t.Fatalf("expected error %v, got %v", want, err)
		}
	})
	t.Run("mount-failure", func(t *testing.T) {
		want := errors.New("mount failed")
		orig := demoMountFile
		demoMountFile = func(string, mount.Options) (*core.Database, error) { return nil, want }
		t.Cleanup(func() { demoMountFile = orig })
		if _, err := NewHostedEmbeddedDemoExecutor(time.Now); !errors.Is(err, want) {
			t.Fatalf("expected error %v, got %v", want, err)
		}
	})
	t.Run("server-failure", func(t *testing.T) {
		want := errors.New("server failed")
		orig := demoServerNewChecked
		demoServerNewChecked = func(string, map[string]*core.Database, ...server.Option) (*server.Server, error) {
			return nil, want
		}
		t.Cleanup(func() { demoServerNewChecked = orig })
		if _, err := NewHostedEmbeddedDemoExecutor(time.Now); !errors.Is(err, want) {
			t.Fatalf("expected error %v, got %v", want, err)
		}
	})
}
