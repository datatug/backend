package api4datatug_test

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
)

type githubVisibilityFixture struct {
	project  *testsupport4datatug.ProtectedProject
	options  api4datatug.GitHubProjectRouteOptions
	mode     string
	refCalls int
	files    map[string][]byte
}

// All source HTTP is intercepted. The DataTug project, reciprocal contacts,
// admission, GitHub locator, OAuth grant and real API adapter remain concrete.
func newGitHubVisibilityFixture(t *testing.T) *githubVisibilityFixture {
	t.Helper()
	ctx := context.Background()
	f := &githubVisibilityFixture{project: testsupport4datatug.NewProtectedProject(t)}
	f.project.LinkMemberAsViewer(t)
	binding := m.GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "demo", Branch: "work"}
	err := f.project.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		pr, p := m.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, f.project.ProjectID)
		if e := tx.Get(ctx, pr); e != nil {
			return e
		}
		ar, a := m.NewProjectAdmissionRecord(testsupport4datatug.SpaceID, f.project.ProjectID)
		if e := tx.Get(ctx, ar); e != nil {
			return e
		}
		rr, r := m.NewSharedProjectCreateReceiptRecord(testsupport4datatug.SpaceID, a.CommandID)
		if e := tx.Get(ctx, rr); e != nil {
			return e
		}
		p.Storage = m.GithubStoreID
		p.GitHub = &binding
		p.Status = m.GitHubProjectReady
		source := m.GitHubCreateSource{Binding: binding, ExpectedHead: strings.Repeat("a", 40), TemplateID: template4datatug.DemoProjectID, TemplateCommit: template4datatug.DemoProjectCommit}
		r.Version = 2
		r.GitHub = &source
		r.RequestDigest = m.GitHubSharedProjectCreateDigest(r.ActorID, r.SpaceID, r.CommandID, r.Title, r.PayerID, r.Mode, r.Product, source)
		a.RequestDigest = r.RequestDigest
		if e := r.Validate(); e != nil {
			return e
		}
		lr, l := m.NewGitHubProjectLocatorRecord(123, "demo")
		*l = m.GitHubProjectLocator{Version: 1, RepositoryID: 123, Folder: "demo", SpaceID: testsupport4datatug.SpaceID, ProjectID: f.project.ProjectID, Status: m.GitHubProjectReady, CreatedAt: r.CreatedAt}
		for _, r := range []record.Record{pr, ar, rr, lr} {
			if e := tx.Set(ctx, r); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]string{"id": f.project.ProjectID, "title": "Owned", "access": "protected"})
	f.files = map[string][]byte{"demo/datatug-project.json": manifest, "demo/queries/q.query.json": []byte(`{"id":"q","title":"Retained query","type":"SQL","text":"SELECT 1"}`)}
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = environmentTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch {
		case r.URL.Host+r.URL.Path == "github.com/login/oauth/access_token":
			body = `{"access_token":"fixture-only","scope":"repo","token_type":"bearer"}`
		case r.URL.Host+r.URL.Path == "api.github.com/user":
			body = `{"id":5,"login":"actor"}`
		case r.URL.Host+r.URL.Path == "api.github.com/repos/owner/repo":
			if f.mode == "provider-denied" {
				return nil, errors.New("provider revoked")
			}
			body = `{"id":123,"node_id":"R_fixture","owner":{"login":"owner"},"name":"repo","full_name":"owner/repo","default_branch":"work","private":false,"permissions":{"pull":true,"push":false}}`
		case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/git/ref/heads/"):
			f.refCalls++
			if f.mode == "snapshot-unavailable" {
				return nil, errors.New("source unavailable")
			}
			branch := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/git/ref/heads/")
			b, _ := json.Marshal(map[string]any{"ref": "refs/heads/" + branch, "object": map[string]string{"sha": strings.Repeat("a", 40), "type": "commit"}})
			body = string(b)
		case r.URL.Path == "/repos/owner/repo/git/commits/"+strings.Repeat("a", 40):
			body = `{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","tree":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}`
		case r.URL.Path == "/repos/owner/repo/git/trees/"+strings.Repeat("b", 40):
			entries := []map[string]any{}
			for name, bytes := range f.files {
				entries = append(entries, map[string]any{"path": name, "type": "blob", "mode": "100644", "sha": visibilityOID(bytes), "size": len(bytes)})
			}
			b, _ := json.Marshal(map[string]any{"sha": strings.Repeat("b", 40), "truncated": false, "tree": entries})
			body = string(b)
		case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/git/blobs/"):
			if f.mode == "summary-unavailable" {
				return nil, errors.New("blob unavailable")
			}
			oid := strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/git/blobs/")
			found := false
			for _, bytes := range f.files {
				if visibilityOID(bytes) == oid {
					b, _ := json.Marshal(map[string]any{"sha": oid, "size": len(bytes), "encoding": "base64", "content": base64.StdEncoding.EncodeToString(bytes)})
					body = string(b)
					found = true
					break
				}
			}
			if !found {
				return nil, errors.New("unknown blob")
			}
		default:
			return nil, fmt.Errorf("unexpected source request %s%s", r.URL.Host, r.URL.Path)
		}
		response := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
		response.Header.Set("X-OAuth-Scopes", "repo")
		return response, nil
	})
	provider, err := githubauth4datatug.NewOAuthAppProvider(f.project.DB, githubauth4datatug.GitHubOAuthAppConfig{ClientID: "fixture", ClientSecret: "fixture-secret", CallbackURL: "https://example.test/callback"}, []byte("12345678901234567890123456789012"), githubauth4datatug.ProviderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID, testsupport4datatug.TargetUID} {
		authURL, e := provider.BeginAuthorizationWithScopes(ctx, actor, []string{"repo"})
		if e != nil {
			t.Fatal(e)
		}
		parsed, e := url.Parse(authURL)
		if e != nil {
			t.Fatal(e)
		}
		if e = provider.CompleteAuthorization(ctx, actor, parsed.Query().Get("state"), "fixture-code"); e != nil {
			t.Fatal(e)
		}
	}
	service, err := facade4datatug.NewBusinessSharedProjectService(f.project.DB, environmentUnusedAuthority{}, environmentUnusedAuthority{}, time.Now, f.project.Business)
	if err != nil {
		t.Fatal(err)
	}
	f.options = api4datatug.GitHubProjectRouteOptions{Service: service, Provider: provider}
	return f
}
func visibilityOID(body []byte) string {
	return fmt.Sprintf("%x", sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(body))), body...)))
}
func (f *githubVisibilityFixture) read(actor string, wrap func(dal.ReadTransaction) dal.ReadTransaction) (out facade4datatug.ProjectVisibilityTargets, err error) {
	scope := datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.GithubStoreID, Project: "repo@owner@demo", Branch: "work"}
	inventory := api4datatug.NewGitHubProjectVisibilityInventory(f.options)
	preparer := inventory.(interface {
		PrepareProjectVisibility(context.Context, datatug.ProjectLifecycleScope) (context.Context, error)
	})
	ctx, err := preparer.PrepareProjectVisibility(context.Background(), scope)
	if err != nil {
		return out, err
	}
	err = f.project.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if wrap != nil {
			tx = wrap(tx)
		}
		var e error
		out, e = inventory.ReadProjectVisibility(ctx, tx, scope)
		return e
	})
	return
}
func TestGitHubVisibilityRealAdapterPinsSourceAndRechecksRoles(t *testing.T) {
	f := newGitHubVisibilityFixture(t)
	for _, tc := range []struct {
		actor  string
		manage bool
	}{{testsupport4datatug.OwnerUID, true}, {testsupport4datatug.MemberUID, false}} {
		out, err := f.read(tc.actor, nil)
		if err != nil {
			t.Fatal(err)
		}
		if out.SpaceID != testsupport4datatug.SpaceID || out.ProjectID != f.project.ProjectID || out.SourceRevision != strings.Repeat("a", 40) || len(out.Objects) != 1 {
			t.Fatalf("wrong source identity %+v", out)
		}
		q := datatug.ProjectObjectRef{Kind: "query", ID: "q"}
		permission := out.Access[q]
		if !permission.CanRead || permission.CanManage != tc.manage {
			t.Fatalf("role %s: %+v", tc.actor, permission)
		}
	}
	if f.refCalls != 2 {
		t.Fatal("source branch not pinned once per request", f.refCalls)
	}
	if _, err := f.read(testsupport4datatug.TargetUID, nil); err == nil {
		t.Fatal("unlinked project member gained visibility")
	}
}

func TestGitHubVisibilityStoreUsesPreparedSourceWithoutNestedTransactions(t *testing.T) {
	f := newGitHubVisibilityFixture(t)
	store, err := facade4datatug.NewProjectVisibilityStore(facade4datatug.ProjectVisibilityOptions{Project: f.options.Service, GitHub: api4datatug.NewGitHubProjectVisibilityInventory(f.options)})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: testsupport4datatug.OwnerUID, Storage: m.GithubStoreID, Project: "repo@owner@demo", Branch: "work"}
	ctx := context.Background()
	catalog, err := store.ListProjectLifecycle(ctx, scope, false)
	if err != nil || len(catalog.Items) != 1 || !catalog.ArchiveSupported {
		t.Fatalf("real composed inventory: %+v %v", catalog, err)
	}
	ref := datatug.ProjectObjectRef{Kind: "query", ID: "q"}
	write := datatug.ProjectLifecycleWrite{OperationID: "archive-prepared-source", ExpectedRevision: catalog.Revision, Change: datatug.ProjectLifecycleChange{Action: "archive", Object: ref}}
	if _, err = store.ChangeProjectLifecycle(ctx, scope, write); err != nil {
		t.Fatal(err)
	}
	active, err := store.ListProjectLifecycle(ctx, scope, false)
	if err != nil || len(active.Items) != 0 {
		t.Fatalf("archived source remains in active discovery: %+v %v", active, err)
	}
	all, err := store.ListProjectLifecycle(ctx, scope, true)
	if err != nil || len(all.Items) != 1 || !all.Items[0].Archived {
		t.Fatalf("archived source lost: %+v %v", all, err)
	}
	// The immutable provider body remains usable through an existing reference.
	if !strings.Contains(string(f.files["demo/queries/q.query.json"]), "SELECT 1") {
		t.Fatal("metadata archive changed the source definition")
	}
}

func TestGitHubVisibilityPreparedSourceDoesNotRetainRevokedContactAuthority(t *testing.T) {
	f := newGitHubVisibilityFixture(t)
	scope := datatug.ProjectLifecycleScope{ActorID: testsupport4datatug.OwnerUID, Storage: m.GithubStoreID, Project: "repo@owner@demo", Branch: "work"}
	inventory := api4datatug.NewGitHubProjectVisibilityInventory(f.options)
	ctx, err := inventory.(facade4datatug.ProjectVisibilityPreparer).PrepareProjectVisibility(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	contact, _ := m.NewProjectContactLinkageRecord(contract4linkage.RelationshipEntityRef{SpaceID: testsupport4datatug.SpaceID, ItemRef: testsupport4datatug.ContactItemRef(testsupport4datatug.OwnerContactID)})
	if err = f.project.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, contact.Key()) }); err != nil {
		t.Fatal(err)
	}
	err = f.project.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		out, e := inventory.ReadProjectVisibility(ctx, tx, scope)
		if e == nil || len(out.Objects) != 0 || out.SourceRevision != "" {
			t.Fatalf("prepared source retained revoked authority: %+v %v", out, e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type visibilityFailedRead struct{ dal.ReadTransaction }

func (visibilityFailedRead) Get(context.Context, record.Record) error {
	return errors.New("transaction authority read unavailable")
}
func TestGitHubVisibilityRealAdapterReturnsNoPartialAuthorityOnFailures(t *testing.T) {
	for _, mode := range []string{"provider-denied", "snapshot-unavailable", "summary-unavailable", "identity-mismatch", "invalid-definition", "authority-read"} {
		t.Run(mode, func(t *testing.T) {
			f := newGitHubVisibilityFixture(t)
			f.mode = mode
			if mode == "identity-mismatch" {
				f.files["demo/datatug-project.json"] = []byte(`{"id":"foreign","title":"Other","access":"protected"}`)
			}
			if mode == "invalid-definition" {
				f.files["demo/boards/bad.board.json"] = []byte(`{`)
			}
			var wrap func(dal.ReadTransaction) dal.ReadTransaction
			if mode == "authority-read" {
				wrap = func(tx dal.ReadTransaction) dal.ReadTransaction { return visibilityFailedRead{tx} }
			}
			out, err := f.read(testsupport4datatug.OwnerUID, wrap)
			if err == nil || out.SourceRevision != "" || len(out.Objects) > 0 {
				t.Fatalf("partial or unauthorized inventory %+v %v", out, err)
			}
		})
	}
	inventory := api4datatug.NewGitHubProjectVisibilityInventory(api4datatug.GitHubProjectRouteOptions{})
	if _, err := inventory.ReadProjectVisibility(context.Background(), nil, datatug.ProjectLifecycleScope{Project: "invalid"}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
}
