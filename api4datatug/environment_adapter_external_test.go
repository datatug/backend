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
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

type environmentTransport func(*http.Request) (*http.Response, error)

func (f environmentTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type environmentUnusedAuthority struct{}

func (environmentUnusedAuthority) NewID(context.Context) (string, error) {
	return "", errors.New("unexpected creation")
}
func (environmentUnusedAuthority) PrepareSharedProjectCreate(context.Context, facade4datatug.SharedProjectCreateBinding) (facade4datatug.PreparedSharedProjectCreate, error) {
	return facade4datatug.PreparedSharedProjectCreate{}, errors.New("unexpected creation")
}
func TestEnvironmentAdapterRealAdmissionAndProvider(t *testing.T) {
	ctx := context.Background()
	f := testsupport4datatug.NewProtectedProject(t)
	binding := models4datatug.GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "demo", Branch: "work"}
	err := f.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		pr, p := models4datatug.NewSharedLinkedProjectRecord(testsupport4datatug.SpaceID, f.ProjectID)
		if e := tx.Get(ctx, pr); e != nil {
			return e
		}
		ar, a := models4datatug.NewProjectAdmissionRecord(testsupport4datatug.SpaceID, f.ProjectID)
		if e := tx.Get(ctx, ar); e != nil {
			return e
		}
		rr, r := models4datatug.NewSharedProjectCreateReceiptRecord(testsupport4datatug.SpaceID, a.CommandID)
		if e := tx.Get(ctx, rr); e != nil {
			return e
		}
		p.Storage = models4datatug.GithubStoreID
		p.GitHub = &binding
		p.Status = models4datatug.GitHubProjectReady
		source := models4datatug.GitHubCreateSource{Binding: binding, ExpectedHead: strings.Repeat("a", 40), TemplateID: template4datatug.DemoProjectID, TemplateCommit: template4datatug.DemoProjectCommit}
		r.Version = 2
		r.GitHub = &source
		r.RequestDigest = models4datatug.GitHubSharedProjectCreateDigest(r.ActorID, r.SpaceID, r.CommandID, r.Title, r.PayerID, r.Mode, r.Product, source)
		a.RequestDigest = r.RequestDigest
		if e := r.Validate(); e != nil {
			return e
		}
		lr, l := models4datatug.NewGitHubProjectLocatorRecord(123, "demo")
		*l = models4datatug.GitHubProjectLocator{Version: 1, RepositoryID: 123, Folder: "demo", SpaceID: testsupport4datatug.SpaceID, ProjectID: f.ProjectID, Status: models4datatug.GitHubProjectReady, CreatedAt: r.CreatedAt}
		for _, record := range []record.Record{pr, ar, rr, lr} {
			if e := tx.Set(ctx, record); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(map[string]string{"id": f.ProjectID, "title": "Owned", "access": "protected"})
	oid := fmt.Sprintf("%x", sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(manifest))), manifest...)))
	deny, historyFail := false, false
	writeAllowed := true
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = environmentTransport(func(r *http.Request) (*http.Response, error) {
		var body string
		switch r.URL.Host + r.URL.Path {
		case "github.com/login/oauth/access_token":
			body = `{"access_token":"fixture-only","scope":"repo","token_type":"bearer"}`
		case "api.github.com/user":
			body = `{"id":5,"login":"actor"}`
		case "api.github.com/repos/owner/repo":
			body = `{"id":123,"node_id":"R_fixture","owner":{"login":"owner"},"name":"repo","full_name":"owner/repo","default_branch":"work","private":false,"permissions":{"pull":true,"push":true}}`
			body = strings.Replace(body, `"push":true`, fmt.Sprintf(`"push":%t`, writeAllowed), 1)
			if deny {
				return nil, errors.New("provider revoked")
			}
		case "api.github.com/repos/owner/repo/git/ref/heads/work":
			if historyFail {
				return nil, errors.New("history unavailable")
			}
			body = `{"ref":"refs/heads/work","object":{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","type":"commit"}}`
		case "api.github.com/repos/owner/repo/git/commits/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa":
			body = `{"sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","tree":{"sha":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}}`
		case "api.github.com/repos/owner/repo/git/trees/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb":
			b, _ := json.Marshal(map[string]any{"sha": strings.Repeat("b", 40), "truncated": false, "tree": []map[string]any{{"path": "demo/datatug-project.json", "type": "blob", "mode": "100644", "sha": oid, "size": len(manifest)}}})
			body = string(b)
		case "api.github.com/repos/owner/repo/git/blobs/" + oid:
			b, _ := json.Marshal(map[string]any{"sha": oid, "size": len(manifest), "encoding": "base64", "content": base64.StdEncoding.EncodeToString(manifest)})
			body = string(b)
		default:
			return nil, fmt.Errorf("unexpected fixture request: %s", r.URL.Path)
		}
		response := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
		response.Header.Set("X-OAuth-Scopes", "repo, workflow")
		return response, nil
	})
	provider, err := githubauth4datatug.NewOAuthAppProvider(f.DB, githubauth4datatug.GitHubOAuthAppConfig{ClientID: "fixture", ClientSecret: "fixture-secret", CallbackURL: "https://example.test/callback"}, []byte("12345678901234567890123456789012"), githubauth4datatug.ProviderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	authURL, err := provider.BeginAuthorizationWithScopes(ctx, testsupport4datatug.OwnerUID, []string{"repo"})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if err = provider.CompleteAuthorization(ctx, testsupport4datatug.OwnerUID, parsed.Query().Get("state"), "fixture-code"); err != nil {
		t.Fatal(err)
	}
	hosted, err := facade4datatug.NewBusinessSharedProjectService(f.DB, environmentUnusedAuthority{}, environmentUnusedAuthority{}, time.Now, f.Business)
	if err != nil {
		t.Fatal(err)
	}
	service := api4datatug.NewEnvironmentRouteService(hosted, api4datatug.GitHubProjectRouteOptions{Service: hosted, Provider: provider})
	state, err := service.ReadEnvironmentState(ctx, testsupport4datatug.OwnerUID, dto.EnvironmentScope{StoreID: "github.com", ProjectID: "repo@owner@demo"})
	if err != nil || !state.Capabilities.CanCreateEnvironment {
		t.Fatalf("authorized state %+v %v", state, err)
	}
	mutation := dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".11111111-1111-4111-8111-111111111111"}

	public := service.(interface {
		ReadPublicEnvironmentState(context.Context, dto.EnvironmentScope) (*dto.EnvironmentState, error)
	})
	if state, e := public.ReadPublicEnvironmentState(ctx, dto.EnvironmentScope{StoreID: "github.com", ProjectID: "repo@owner@demo"}); e != nil || state.Capabilities.CanWriteOrder {
		t.Fatalf("public %+v %v", state, e)
	}
	statusRequest := dto.EnvironmentOperationStatusRequest{Scope: state.Scope, OperationID: mutation.OperationID}
	receipt, op := models4datatug.NewEnvironmentOperationRecord(testsupport4datatug.OwnerUID, mutation.OperationID)
	*op = models4datatug.EnvironmentOperation{Version: 1, ActorID: testsupport4datatug.OwnerUID, Scope: state.Scope, Binding: state.ScopeBinding, CommittedHead: strings.Repeat("a", 40), Result: dto.EnvironmentOperationResult{OperationID: mutation.OperationID, Status: "committed", ReplayUntil: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}}
	if e := f.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, receipt) }); e != nil {
		t.Fatal(e)
	}
	if got, e := service.EnvironmentOperationStatus(ctx, testsupport4datatug.OwnerUID, statusRequest); e != nil || got.Status != "committed" {
		t.Fatalf("status %+v %v", got, e)
	}
	unresolved := statusRequest
	unresolved.Scope.AuthorityID = ""
	if _, e := service.EnvironmentOperationStatus(ctx, testsupport4datatug.OwnerUID, unresolved); e == nil {
		t.Fatal("unfrozen status admitted")
	}
	writeAllowed = false
	if state, e := service.ReadEnvironmentState(ctx, testsupport4datatug.OwnerUID, mutation.Scope); e != nil || state.Capabilities.CanWriteOrder {
		t.Fatalf("provider write downgrade %+v %v", state, e)
	}
	if _, e := service.CreateEnvironment(ctx, testsupport4datatug.OwnerUID, dto.CreateEnvironmentRequest{EnvironmentMutation: mutation, Name: "QA"}); e == nil {
		t.Fatal("provider write denial ignored")
	}
	writeAllowed = true
	historyFail = true
	if _, err = service.CreateEnvironment(ctx, testsupport4datatug.OwnerUID, dto.CreateEnvironmentRequest{EnvironmentMutation: mutation, Name: "QA"}); err == nil {
		t.Fatal("snapshot outage admitted")
	}
	if _, err = service.SaveEnvironmentOrder(ctx, testsupport4datatug.OwnerUID, dto.SaveEnvironmentOrderRequest{EnvironmentMutation: mutation, EnvironmentOrder: []string{}}); err == nil {
		t.Fatal("snapshot outage admitted")
	}
	if _, err = service.EnvironmentOperationStatus(ctx, testsupport4datatug.OwnerUID, dto.EnvironmentOperationStatusRequest{Scope: state.Scope, OperationID: state.ScopeBinding + ".22222222-2222-4222-8222-222222222222"}); err == nil {
		t.Fatal("missing operation admitted")
	}
	bad := mutation
	bad.Scope.ProjectID = "invalid"
	if _, err = service.CreateEnvironment(ctx, testsupport4datatug.OwnerUID, dto.CreateEnvironmentRequest{EnvironmentMutation: bad, Name: "QA"}); err == nil {
		t.Fatal("bad scope admitted")
	}
	if _, err = service.EnvironmentOperationStatus(ctx, testsupport4datatug.OwnerUID, dto.EnvironmentOperationStatusRequest{Scope: bad.Scope}); err == nil {
		t.Fatal("bad status scope admitted")
	}
	deny = true
	if _, err = service.SaveEnvironmentOrder(ctx, testsupport4datatug.OwnerUID, dto.SaveEnvironmentOrderRequest{EnvironmentMutation: mutation}); err == nil {
		t.Fatal("revoked provider admitted")
	}
}
