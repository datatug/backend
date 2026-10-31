package models4datatug

import (
	"bytes"
	"encoding/json"
	"github.com/datatug/datatug-core/pkg/datatug"
	"strings"
	"testing"
	"time"
)

func TestCopiedQueryReadPreservesUnknownMetadata(t *testing.T) {
	query := SharedProjectQuery{CloneDefinition: `{"title":"Original","future":{"nested":[1,2]},"text":"old","parameters":[{"legacy":true}]}`}
	query.Query.ID = "q"
	query.Query.Title = "Edited"
	query.Query.Type = datatug.QueryTypeSQL
	query.Query.Text = "select 1"
	body, err := query.ReadJSON()
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(body, &result) != nil || string(result["future"]) != `{"nested":[1,2]}` || string(result["title"]) != `"Edited"` || string(result["text"]) != `"select 1"` {
		t.Fatalf("read=%s", body)
	}
	if _, found := result["parameters"]; found {
		t.Fatalf("stale known field retained: %s", body)
	}
	query.CloneReadOnly = true
	body, err = query.ReadJSON()
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal(body, &result) != nil || string(result["parameters"]) != `[{"legacy":true}]` {
		t.Fatalf("legacy metadata lost: %s", body)
	}
}

func TestCloudCloneSourceValidationAndDigestBindings(t *testing.T) {
	source := CloudProjectCloneSource{RepositoryID: 330379815, Owner: "datatug", Name: "datatug-demo-project", Folder: "demo-project-1", Branch: "main", Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Tree: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", VersionStatus: "unavailable"}
	if err := source.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*CloudProjectCloneSource){func(s *CloudProjectCloneSource) { s.Owner = "someone" }, func(s *CloudProjectCloneSource) { s.Commit = "main" }, func(s *CloudProjectCloneSource) { s.Tree = "" }, func(s *CloudProjectCloneSource) { s.Branch = "main\n" }, func(s *CloudProjectCloneSource) { s.Version = "1.0" }, func(s *CloudProjectCloneSource) { s.VersionStatus = "guessed" }, func(s *CloudProjectCloneSource) { s.VersionStatus = "declared" }} {
		invalid := source
		mutate(&invalid)
		if invalid.Validate() == nil {
			t.Fatalf("accepted invalid source: %+v", invalid)
		}
	}
	declared := source
	declared.VersionStatus = "declared"
	declared.Version = "1.2.3"
	if declared.Validate() != nil {
		t.Fatal("declared version rejected")
	}
	first := CloudProjectCloneCreateDigest("actor", "space", "command", "Title", source)
	if first == CloudProjectCloneCreateDigest("actor", "space", "command", "Title", declared) || first == CloudProjectCloneCreateDigest("other", "space", "command", "Title", source) || first == CloudProjectCloneCreateDigest("actor", "other", "command", "Title", source) {
		t.Fatal("clone create digest omitted binding")
	}
}

func TestCloudCloneReceiptRejectsSourceRebinding(t *testing.T) {
	source := CloudProjectCloneSource{RepositoryID: 330379815, Owner: "datatug", Name: "datatug-demo-project", Folder: "demo-project-1", Branch: "main", Commit: strings.Repeat("a", 40), Tree: strings.Repeat("b", 40), VersionStatus: "unavailable"}
	receipt := SharedProjectCreateReceipt{Version: 3, ActorID: "actor", SpaceID: "space", ProjectID: "project", CommandID: "copy", Title: "Copy", CreatedAt: time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC), CloneSource: &source}
	receipt.RequestDigest = CloudProjectCloneCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, source)
	if err := receipt.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*SharedProjectCreateReceipt){func(r *SharedProjectCreateReceipt) { r.CloneSource = nil }, func(r *SharedProjectCreateReceipt) { r.Version = 1 }, func(r *SharedProjectCreateReceipt) {
		copy := *r.CloneSource
		copy.Commit = strings.Repeat("c", 40)
		r.CloneSource = &copy
	}, func(r *SharedProjectCreateReceipt) { r.PayerID = "payer"; r.Mode = "live"; r.Product = "datatug" }} {
		invalid := receipt
		mutate(&invalid)
		if invalid.Validate() == nil {
			t.Fatalf("accepted rebound clone receipt: %+v", invalid)
		}
	}
}

func TestCopiedQueryRejectsCorruptMetadataAndKeepsNativeReads(t *testing.T) {
	native := SharedProjectQuery{}
	native.Query.ID = "q"
	native.Query.Type = datatug.QueryTypeSQL
	native.Query.Text = "select 1"
	if body, err := native.ReadJSON(); err != nil || !bytes.Contains(body, []byte(`"text":"select 1"`)) {
		t.Fatalf("native=%s %v", body, err)
	}
	for _, raw := range []string{`{`, `[]`, `null`, strings.Repeat("x", MaxSharedProjectQueryBytes+1)} {
		corrupt := native
		corrupt.CloneDefinition = raw
		if _, err := corrupt.ReadJSON(); err == nil {
			t.Fatalf("read corrupt source %q", raw[:min(len(raw), 20)])
		}
		if raw != "[]" && raw != "null" && corrupt.Validate() == nil {
			t.Fatal("corrupt source model accepted")
		}
	}
	broken := native
	broken.Query.Parameters = []datatug.ParameterDef{{DefaultValue: func() {}}}
	if _, err := broken.ReadJSON(); err == nil {
		t.Fatal("unencodable native query read succeeded")
	}
}
