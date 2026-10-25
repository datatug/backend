package githubstore4datatug

import (
	"context"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/template4datatug"
)

func minimalCloneSnapshotClient(t *testing.T) *snapshotFake {
	t.Helper()
	client := &snapshotFake{files: map[string][]byte{}}
	addSnapshotFile(t, client, "datatug-project.json", `{"id":"p","title":"Project","access":"public"}`)
	return client
}

func verifiedDemoTemplateSnapshot(t *testing.T) (*ProjectSnapshot, map[string][]byte) {
	t.Helper()
	full, err := template4datatug.DemoProjectFiles(template4datatug.DemoProjectID)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string][]byte, len(full))
	for name, body := range full {
		files[strings.TrimPrefix(name, template4datatug.DemoProjectID+"/")] = body
	}
	snapshot := meaningCloneSnapshot(files)
	snapshot.Head, snapshot.Folder = template4datatug.DemoProjectCommit, template4datatug.DemoProjectID
	return snapshot, files
}

type templateScopeClient struct {
	*cloneMemoryClient
	scope githubauth4datatug.RepositoryScope
}

func (c templateScopeClient) Scope() githubauth4datatug.RepositoryScope { return c.scope }

func TestVerifiedTemplateCloneAllowanceIsExactAndGenericLimitUnchanged(t *testing.T) {
	snapshot, files := verifiedDemoTemplateSnapshot(t)
	expected := map[string][]byte{}
	for name, body := range files {
		expected[name] = body
	}
	if err := snapshot.rewriteCloneMeaningUses(expected); err != nil {
		t.Fatal(err)
	}
	maxBytes := 0
	for name, body := range expected {
		maxBytes += len(name) + len(body)
	}
	limit, verified := snapshot.verifiedTemplateCloneLimit()
	if !verified || limit != max(maxBytes, facade4datatug.MaxGitHubCloneBytes) || facade4datatug.MaxGitHubCloneBytes != 600*1024 {
		t.Fatalf("template allowance=%d verified=%v exact=%d", limit, verified, maxBytes)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*ProjectSnapshot)
	}{
		{"other commit", func(s *ProjectSnapshot) { s.Head = strings.Repeat("a", 40) }},
		{"other folder", func(s *ProjectSnapshot) { s.Folder = "other" }},
		{"no source scope", func(s *ProjectSnapshot) { s.client = &snapshotFake{files: s.client.(*cloneMemoryClient).files} }},
		{"other repository ID", func(s *ProjectSnapshot) {
			scope := s.client.(*cloneMemoryClient).Scope()
			scope.Repository.ID++
			s.client = templateScopeClient{s.client.(*cloneMemoryClient), scope}
		}},
		{"other owner", func(s *ProjectSnapshot) {
			scope := s.client.(*cloneMemoryClient).Scope()
			scope.Repository.Owner = "other"
			s.client = templateScopeClient{s.client.(*cloneMemoryClient), scope}
		}},
		{"other repository", func(s *ProjectSnapshot) {
			scope := s.client.(*cloneMemoryClient).Scope()
			scope.Repository.Name = "other"
			s.client = templateScopeClient{s.client.(*cloneMemoryClient), scope}
		}},
		{"missing file", func(s *ProjectSnapshot) { delete(s.files, "README.md") }},
		{"foreign path", func(s *ProjectSnapshot) { s.files["foreign.md"] = s.files["README.md"]; delete(s.files, "README.md") }},
		{"changed mode", func(s *ProjectSnapshot) { e := s.files["README.md"]; e.Mode = "100755"; s.files["README.md"] = e }},
		{"changed type", func(s *ProjectSnapshot) { e := s.files["README.md"]; e.Type = "tree"; s.files["README.md"] = e }},
		{"changed size", func(s *ProjectSnapshot) { e := s.files["README.md"]; e.Size++; s.files["README.md"] = e }},
		{"changed blob", func(s *ProjectSnapshot) {
			e := s.files["README.md"]
			e.OID = strings.Repeat("b", 40)
			s.files["README.md"] = e
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := verifiedDemoTemplateSnapshot(t)
			tc.mutate(s)
			if limit, verified := s.verifiedTemplateCloneLimit(); verified || limit != facade4datatug.MaxGitHubCloneBytes {
				t.Fatalf("foreign source got allowance=%d verified=%v", limit, verified)
			}
			if cloned, err := s.CloneFiles(context.Background(), s.tree); err == nil || cloned != nil {
				t.Fatalf("foreign source cloned=%v err=%v", cloned, err)
			}
		})
	}
}
