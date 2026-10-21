package githubstore4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/datatug/datatug-core/pkg/dto"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestEnvironmentPublicReadVerifiesVisibilityAndPinsSnapshot(t *testing.T) {
	fake := newSnapshotFake(t)
	private := false
	repoReads := 0
	refReads := 0
	client := &http.Client{Transport: cloneRoundTripper(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" {
			t.Fatal("public reader sent credential")
		}
		var value any
		switch {
		case r.URL.Path == "/repos/owner/repo":
			repoReads++
			value = map[string]any{"id": 123, "name": "repo", "owner": map[string]string{"login": "owner"}, "private": private, "default_branch": "work"}
		case strings.Contains(r.URL.Path, "/git/ref/"):
			refReads++
			value = map[string]any{"ref": "refs/heads/work", "object": map[string]string{"sha": createCommittedHead, "type": "commit"}}
		case strings.Contains(r.URL.Path, "/git/commits/"):
			value = map[string]any{"sha": createCommittedHead, "tree": map[string]string{"sha": createTreeOID}}
		case strings.Contains(r.URL.Path, "/git/trees/"):
			tree := make([]map[string]any, 0, len(fake.tree))
			for _, entry := range fake.tree {
				tree = append(tree, map[string]any{"path": entry.Path, "mode": entry.Mode, "type": entry.Type, "sha": entry.OID, "size": entry.Size})
			}
			value = map[string]any{"sha": createTreeOID, "tree": tree, "truncated": false}
		case strings.Contains(r.URL.Path, "/git/blobs/"):
			parts := strings.Split(r.URL.Path, "/")
			oid := parts[len(parts)-1]
			data := fake.files[oid]
			value = map[string]any{"sha": oid, "encoding": "base64", "content": base64.StdEncoding.EncodeToString(data), "size": len(data)}
		default:
			t.Fatalf("unexpected request %s", r.URL)
		}
		b, _ := json.Marshal(value)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b))), Header: make(http.Header)}, nil
	})}
	scope := dto.EnvironmentScope{StoreID: "github.com", ProjectID: "repo@owner@demo-project-1"}
	state, err := publicEnvironmentState(context.Background(), client, scope, "owner", "repo", "demo-project-1")
	if err != nil {
		t.Fatal(err)
	}
	if !state.Capabilities.CanReadOrder || state.Capabilities.CanWriteOrder || state.Capabilities.CanCreateEnvironment || len(state.Environments) == 0 || refReads != 1 {
		t.Fatalf("public state %+v refs %d", state, refReads)
	}
	private = true
	if _, err = publicEnvironmentState(context.Background(), client, scope, "owner", "repo", "demo-project-1"); err == nil {
		t.Fatal("private repository accepted")
	}
	if refReads != 1 || repoReads != 2 {
		t.Fatal("read private source tree")
	}
}
