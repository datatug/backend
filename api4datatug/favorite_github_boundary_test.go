package api4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/datatug/backend/githubauth4datatug"
	m "github.com/datatug/backend/models4datatug"
)

func favoriteGitHubFile(repo *routeRepo, name string, body []byte) {
	oid := routeBlobOID(body)
	repo.blobs[oid] = body
	for i := range repo.tree {
		if repo.tree[i].Path == name {
			repo.tree[i].OID = oid
			repo.tree[i].Size = int64(len(body))
			return
		}
	}
	repo.tree = append(repo.tree, githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(body))})
}
func favoriteGitHubTargets(repo *routeRepo) {
	favoriteGitHubFile(repo, "datatug/cards/favorite.card.json", []byte(`{"id":"favorite","title":"Favorite","widget":{"name":"text","data":{"markdown":"Reference"}}}`))
	favoriteGitHubFile(repo, "datatug/datatug-meanings.json", []byte(`{"version":1,"entities":[{"documentId":"project","conceptId":"person","origin":"project","name":"Person","description":"Person","resources":[],"fields":[{"documentId":"project","conceptId":"person-id","name":"ID","description":"ID","resources":[]}]}]}`))
}
func favoritePublicGitHubTransport(t *testing.T, repo *routeRepo, public bool) *int {
	t.Helper()
	prior := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prior })
	calls := new(int)
	http.DefaultTransport = diagnosticRoundTripper(func(r *http.Request) (*http.Response, error) {
		*calls++
		if r.URL.Host != "api.github.com" || r.Header.Get("Authorization") != "" {
			t.Error("public navigation tried foreign authority or actor credentials")
			return nil, errors.New("wrong public authority")
		}
		if !public {
			return &http.Response{StatusCode: 403, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
		}
		prefix := "/repos/owner/repo"
		suffix := strings.TrimPrefix(r.URL.Path, prefix)
		var value any
		switch {
		case suffix == "":
			value = map[string]any{"id": 91, "owner": map[string]any{"login": "owner"}, "name": "repo", "private": false, "default_branch": "main"}
		case strings.HasPrefix(suffix, "/git/ref/heads/"):
			branch := strings.TrimPrefix(suffix, "/git/ref/heads/")
			value = map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"sha": routeHead, "type": "commit"}}
		case suffix == "/git/commits/"+routeHead:
			value = map[string]any{"sha": routeHead, "tree": map[string]any{"sha": routeTree}}
		case suffix == "/git/trees/"+routeTree:
			tree := []map[string]any{}
			for _, entry := range repo.tree {
				tree = append(tree, map[string]any{"path": entry.Path, "mode": entry.Mode, "type": entry.Type, "sha": entry.OID, "size": entry.Size})
			}
			value = map[string]any{"sha": routeTree, "truncated": false, "tree": tree}
		case strings.HasPrefix(suffix, "/git/blobs/"):
			oid := strings.TrimPrefix(suffix, "/git/blobs/")
			body, ok := repo.blobs[oid]
			if !ok {
				return nil, errors.New("missing pinned blob")
			}
			value = map[string]any{"sha": oid, "encoding": "base64", "content": base64.StdEncoding.EncodeToString(body), "size": len(body)}
		default:
			t.Errorf("unexpected public navigation request %s", r.URL.Path)
			return nil, errors.New("unexpected public route")
		}
		body, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
	})
	return calls
}
func TestFavoriteGitHubNavigationUsesExactPinnedPublicOrPrivateTargets(t *testing.T) {
	for _, public := range []bool{false, true} {
		t.Run(map[bool]string{false: "private", true: "public"}[public], func(t *testing.T) {
			options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
			favoriteGitHubTargets(provider.repo)
			calls := favoritePublicGitHubTransport(t, provider.repo, public)
			admit := favoriteAdmissionForOptions(RouteOptions{GitHubProjects: options})
			project := m.FavoriteProject{StoreID: m.GithubStoreID, ProjectID: "repo@owner@datatug"}
			if public {
				project.Branch = "work"
			}
			for _, item := range []m.Favorite{{Type: "board", ID: "board1"}, {Type: "card", ID: "favorite"}, {Type: "query", ID: "demodb/chinook-top-customer-spend"}, {Type: "meaning", ID: "person"}, {Type: "meaning", ID: "person-id"}} {
				ctx, cancel := context.WithCancel(context.Background())
				persist, err := admit(ctx, nil, "firebase-actor", project, item)
				if err != nil || persist == nil {
					t.Fatal("exact pinned favorite target denied", public, item, err)
				}
				if err = persist(); err != nil {
					t.Fatal(err)
				}
				cancel()
				if !errors.Is(persist(), context.Canceled) {
					t.Fatal("favorite admission closure ignored cancellation")
				}
			}
			if *calls == 0 || public && (provider.resolved != 0 || service.readCalls != 0) || !public && (provider.authorized != 5 || service.readCalls != 5) {
				t.Fatal("favorite navigation crossed public/private authority", *calls, provider.resolved, provider.authorized, service.readCalls)
			}
			for _, item := range []m.Favorite{{Type: "board", ID: "missing"}, {Type: "query", ID: "missing"}, {Type: "meaning", ID: "missing"}, {Type: "database", ID: "browser"}} {
				if persist, err := admit(context.Background(), nil, "firebase-actor", project, item); err == nil || persist != nil {
					t.Fatal("unresolved GitHub navigation accepted", item, err)
				}
			}
		})
	}
}
func TestFavoriteGitHubNavigationRefusesUnboundRevokedAndMismatchedAuthority(t *testing.T) {
	for _, mode := range []string{"unbound", "wrong actor", "snapshot", "manifest missing", "project identity", "meaning document", "space alias", "invalid project"} {
		t.Run(mode, func(t *testing.T) {
			options, provider, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
			favoriteGitHubTargets(provider.repo)
			calls := favoritePublicGitHubTransport(t, provider.repo, false)
			project := m.FavoriteProject{StoreID: m.GithubStoreID, ProjectID: "repo@owner@datatug", Branch: "work"}
			actor := "firebase-actor"
			item := m.Favorite{Type: "board", ID: "board1"}
			switch mode {
			case "unbound":
				options = GitHubProjectRouteOptions{}
			case "wrong actor":
				actor = "other"
			case "snapshot":
				provider.repo.refErr = errors.New("private branch read failed")
			case "manifest missing":
				for _, entry := range provider.repo.tree {
					if entry.Path == "datatug/datatug-project.json" {
						delete(provider.repo.blobs, entry.OID)
					}
				}
			case "project identity":
				favoriteGitHubFile(provider.repo, "datatug/datatug-project.json", []byte(`{"id":"different","title":"Different","access":"protected"}`))
			case "meaning document":
				favoriteGitHubFile(provider.repo, "datatug/datatug-meanings.json", []byte(`{"version":0}`))
				item = m.Favorite{Type: "meaning", ID: "person"}
			case "space alias":
				project.SpaceID = "space"
			case "invalid project":
				project.ProjectID = "invalid"
			}
			persist, err := favoriteAdmissionForOptions(RouteOptions{GitHubProjects: options})(context.Background(), nil, actor, project, item)
			if err == nil || persist != nil {
				t.Fatal("unproven GitHub navigation target admitted", mode, err)
			}
			if (mode == "space alias" || mode == "invalid project") && *calls != 0 {
				t.Fatal("invalid project selector reached network")
			}
		})
	}
}
