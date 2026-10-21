package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/datatug/datatug-core/pkg/dto"
)

func TestPublicEnvironmentTransportRejectsUntrustedResponses(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, body string
		code       int
		transport  error
	}{
		{"status", `{}`, 403, nil}, {"malformed", `{`, 200, nil}, {"oversized", strings.Repeat("x", maxProjectReadFile+1), 200, nil}, {"outage", "", 0, errors.New("offline")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &publicEnvironmentReader{client: &http.Client{Transport: cloneRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Authorization") != "" {
					t.Fatal("credential escaped")
				}
				if tc.transport != nil {
					return nil, tc.transport
				}
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}, base: "https://example.test"}
			if err := r.get(ctx, "", new(any)); err == nil {
				t.Fatal("untrusted response accepted")
			}
		})
	}
	r := &publicEnvironmentReader{base: ":", client: http.DefaultClient}
	if r.get(ctx, "", new(any)) == nil {
		t.Fatal("invalid URL accepted")
	}
	for _, body := range []string{`{}`, `{"ref":"refs/heads/wrong","object":{"type":"commit"}}`, `{"sha":"wrong"}`, `{"sha":"oid","tree":[],"truncated":true}`, `{"sha":"oid","encoding":"base64","content":"!","size":1}`, `{"sha":"oid","encoding":"base64","content":"eA==","size":2}`, `{"sha":"oid","encoding":"base64","content":"eA==","size":1}`} {
		r := &publicEnvironmentReader{base: "https://example.test", client: &http.Client{Transport: cloneRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
		if _, err := r.GetRef(ctx, "work"); err == nil {
			t.Fatal("wrong ref accepted")
		}
		if _, err := r.GetCommit(ctx, "expected"); err == nil {
			t.Fatal("wrong commit accepted")
		}
		if _, err := r.GetTree(ctx, "expected"); err == nil {
			t.Fatal("wrong tree accepted")
		}
		if _, err := r.GetBlob(ctx, "oid"); err == nil {
			t.Fatal("wrong blob accepted")
		}
	}
	r = &publicEnvironmentReader{base: "https://example.test", client: &http.Client{Transport: cloneRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"sha":"oid","parents":[{"sha":"parent"}]}`))}, nil
	})}}
	c, err := r.GetCommit(ctx, "oid")
	if err != nil || len(c.ParentOIDs) != 1 || c.ParentOIDs[0] != "parent" {
		t.Fatalf("parents lost %+v %v", c, err)
	}
}
func TestPublicEnvironmentScopeVisibilityAndSnapshotFailures(t *testing.T) {
	ctx := context.Background()
	old := publicDemoClient
	t.Cleanup(func() { publicDemoClient = old })
	publicDemoClient = func() *http.Client {
		return &http.Client{Transport: cloneRoundTripper(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })}
	}
	if _, err := PublicEnvironmentState(ctx, dto.EnvironmentScope{}, "owner", "repo", "folder"); err == nil {
		t.Fatal("public outage accepted")
	}
	for _, tc := range []struct{ owner, repo, folder string }{{"", "repo", "folder"}, {"owner/evil", "repo", "folder"}, {"owner", "repo", "../bad"}} {
		if _, err := publicEnvironmentState(ctx, http.DefaultClient, dto.EnvironmentScope{}, tc.owner, tc.repo, tc.folder); err == nil {
			t.Fatal("unsafe scope accepted")
		}
	}
	for _, tc := range []struct {
		branch string
		space  *string
	}{{"", nil}, {"work", new(string)}, {"work", nil}} {
		client := &http.Client{Transport: cloneRoundTripper(func(req *http.Request) (*http.Response, error) {
			var b []byte
			if strings.Contains(req.URL.Path, "/git/") {
				return nil, errors.New("snapshot unavailable")
			}
			b, _ = json.Marshal(map[string]any{"id": 123, "owner": map[string]string{"login": "owner"}, "name": "repo", "private": false, "default_branch": "main"})
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b)))}, nil
		})}
		if _, err := publicEnvironmentState(ctx, client, dto.EnvironmentScope{Branch: &tc.branch, SpaceID: tc.space}, "owner", "repo", "folder"); err == nil {
			t.Fatal("invalid scope/snapshot accepted")
		}
	}
}
