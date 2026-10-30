package api4datatug

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/datatug/backend/githubauth4datatug"
)

func TestHostedGitHubProjectAssetReadsUseOneAuthorizedPinnedSnapshot(t *testing.T) {
	stubRoutePrincipal(t)
	options, provider, service := routeOptions(t, githubauth4datatug.RepositoryRead)
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		query   string
		want    string
	}{
		{"boards", httpGetGitHubAllBoards(options), "", `"id":"board1"`},
		{"board", httpGetGitHubBoard(options), "&id=board1", `"id":"board1"`},
		{"entities", httpGetGitHubAllEntities(options), "", `"id":"Artist"`},
		{"entity", httpGetGitHubEntity(options), "&id=Artist", `"id":"Artist"`},
		{"environments", httpGetGitHubAllEnvironments(options), "", `"id":"local"`},
	} {
		w := httptest.NewRecorder()
		url := "/v0/datatug/assets?storage=github.com&project=repo@owner@datatug&branch=work" + tc.query
		tc.handler(w, httptest.NewRequest(http.MethodGet, url, nil))
		if w.Code != http.StatusOK || w.Header().Get("X-Datatug-Branch-Head") != routeHead || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("%s status=%d header=%v body=%s", tc.name, w.Code, w.Header(), w.Body.String())
		}
		if tc.name == "environments" {
			for _, unsafe := range []string{`"dbServers"`, `"editionConnections"`, `"userIds"`, `"access"`, `"vars"`, `"connections"`} {
				if strings.Contains(w.Body.String(), unsafe) {
					t.Fatalf("unsafe environment field %s in %s", unsafe, w.Body.String())
				}
			}
		}
	}
	if provider.listed != 0 || provider.resolved != 5 || provider.authorized != 5 || provider.repo.refCalls != 5 || service.readCalls != 5 {
		t.Fatalf("list=%d resolve=%d authorize=%d refs=%d membership=%d", provider.listed, provider.resolved, provider.authorized, provider.repo.refCalls, service.readCalls)
	}
}

func TestHostedGitHubProjectAssetReadsFailClosedForDeniedAndUnsupportedStore(t *testing.T) {
	stubRoutePrincipal(t)
	options, provider, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	provider.authErr = githubauth4datatug.ErrGitHubPermissionDenied
	w := httptest.NewRecorder()
	httpGetGitHubAllBoards(options)(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug&branch=work", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("denied status=%d body=%s", w.Code, w.Body.String())
	}
	if provider.repo.refCalls != 0 {
		t.Fatal("denied request read a branch ref")
	}
	resolved, authorized := provider.resolved, provider.authorized
	w = httptest.NewRecorder()
	httpGetGitHubAllBoards(options)(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&project=project&branch=main", nil))
	if w.Code != http.StatusNotImplemented || !strings.Contains(w.Body.String(), "unsupported_store") {
		t.Fatalf("unsupported store status=%d body=%s", w.Code, w.Body.String())
	}
	if provider.resolved != resolved || provider.authorized != authorized {
		t.Fatal("unsupported store reached GitHub authorization")
	}
}

func TestHostedGitHubProjectAssetDetailValidatesIDsAndMissingFiles(t *testing.T) {
	stubRoutePrincipal(t)
	options, _, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	for _, tc := range []struct {
		id     string
		status int
	}{
		{"../escape", http.StatusBadRequest},
		{"missing", http.StatusNotFound},
	} {
		w := httptest.NewRecorder()
		httpGetGitHubBoard(options)(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug&branch=work&id="+tc.id, nil))
		if w.Code != tc.status {
			t.Fatalf("id %q status=%d want=%d body=%s", tc.id, w.Code, tc.status, w.Body.String())
		}
	}
}

func TestGitHubProjectAssetHandlersReturnInvalidSnapshotErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler func(GitHubProjectRouteOptions) http.HandlerFunc
		asset   string
		query   string
	}{
		{name: "boards", handler: httpGetGitHubAllBoards, asset: "boards/bad@id.board.json", query: ""},
		{name: "board detail", handler: httpGetGitHubBoard, asset: "boards/board-check/board.json", query: "&id=board-check"},
		{name: "entities", handler: httpGetGitHubAllEntities, asset: "entities/bad@id.entity.json", query: ""},
		{name: "entity detail id", handler: httpGetGitHubEntity, query: "&id=../escape"},
		{name: "environments", handler: httpGetGitHubAllEnvironments, asset: "environments/bad@id/environment-summary.json", query: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubRoutePrincipal(t)
			options, provider, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
			if tc.asset != "" {
				content := []byte(`{"id":"bad@id","title":"Bad"}`)
				oid := routeBlobOID(content)
				provider.repo.blobs[oid] = content
				provider.repo.tree = append(provider.repo.tree, githubauth4datatug.GitHubTreeEntry{Path: "datatug/" + tc.asset, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(content))})
			}
			w := httptest.NewRecorder()
			tc.handler(options)(w, httptest.NewRequest(http.MethodGet, "/?storage=github.com&project=repo@owner@datatug&branch=work"+tc.query, nil))
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_project") {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
		})
	}
}

func TestWriteGitHubAssetSnapshotJSONRejectsUnencodableAndOversizedPayloads(t *testing.T) {
	for _, payload := range []any{make(chan int), strings.Repeat("x", maxProjectAssetResponse+1)} {
		w := httptest.NewRecorder()
		writeGitHubAssetSnapshotJSON(w, routeHead, payload)
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "project_asset_too_large") {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		if w.Header().Get("X-Datatug-Branch-Head") != "" {
			t.Fatalf("branch head advertised for failed response: %v", w.Header())
		}
	}
}

func TestHostedGitHubCardReadsListAndDetail(t *testing.T) {
	stubRoutePrincipal(t)
	options, provider, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	tree := provider.repo.tree[:0]
	for _, entry := range provider.repo.tree {
		if !strings.HasPrefix(entry.Path, "datatug/cards/") {
			tree = append(tree, entry)
		}
	}
	provider.repo.tree = tree
	add := func(path, body string) {
		content := []byte(body)
		oid := routeBlobOID(content)
		provider.repo.blobs[oid] = content
		provider.repo.tree = append(provider.repo.tree, githubauth4datatug.GitHubTreeEntry{Path: "datatug/" + path, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(content))})
	}
	add("cards/customer/card.json", `{"title":"Customer","parameters":[{"id":"customerId","type":"string","isRequired":true,"match":[{"column":"CustomerID"}]}],"widget":{"name":"text","data":{"markdown":"x"}}}`)
	const base = "/?storage=github.com&project=repo@owner@datatug&branch=work"
	w := httptest.NewRecorder()
	httpGetGitHubAllCards(options)(w, httptest.NewRequest(http.MethodGet, base, nil))
	if w.Code != http.StatusOK || w.Header().Get("X-Datatug-Branch-Head") != routeHead || !strings.Contains(w.Body.String(), `"match":[{"column":"CustomerID"}]`) {
		t.Fatalf("list status=%d header=%v body=%s", w.Code, w.Header(), w.Body.String())
	}
	w = httptest.NewRecorder()
	httpGetGitHubCard(options)(w, httptest.NewRequest(http.MethodGet, base+"&id=customer", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"customer"`) || !strings.Contains(w.Body.String(), `"markdown":"x"`) {
		t.Fatalf("detail status=%d body=%s", w.Code, w.Body.String())
	}
	for id, status := range map[string]int{"../escape": http.StatusBadRequest, "missing": http.StatusNotFound} {
		w = httptest.NewRecorder()
		httpGetGitHubCard(options)(w, httptest.NewRequest(http.MethodGet, base+"&id="+id, nil))
		if w.Code != status {
			t.Fatalf("id %q status=%d want=%d body=%s", id, w.Code, status, w.Body.String())
		}
	}
	// A stray file or a corrupt card is left out of the list; the single read fails closed.
	add("cards/bad@id.card.json", `{}`)
	add("cards/foo.bar.card.json", `{}`)
	add("cards/broken/card.json", `{not json`)
	w = httptest.NewRecorder()
	httpGetGitHubAllCards(options)(w, httptest.NewRequest(http.MethodGet, base, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"customer"`) || strings.Contains(w.Body.String(), "broken") {
		t.Fatalf("list with stray files status=%d body=%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	httpGetGitHubCard(options)(w, httptest.NewRequest(http.MethodGet, base+"&id=broken", nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_project") {
		t.Fatalf("corrupt detail status=%d body=%s", w.Code, w.Body.String())
	}
	// More cards than a project may hold fail the list closed.
	for i := 0; i < 101; i++ {
		add("cards/many"+strconv.Itoa(i)+"/card.json", `{"title":"T","widget":{"name":"text","data":{"markdown":"x"}}}`)
	}
	w = httptest.NewRecorder()
	httpGetGitHubAllCards(options)(w, httptest.NewRequest(http.MethodGet, base, nil))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_project") {
		t.Fatalf("too many cards status=%d body=%s", w.Code, w.Body.String())
	}
	// Firestore projects are not served from GitHub.
	w = httptest.NewRecorder()
	httpGetGitHubAllCards(options)(w, httptest.NewRequest(http.MethodGet, "/?storage=firestore&project=p&branch=main", nil))
	if w.Code != http.StatusNotImplemented {
		t.Fatalf("firestore status=%d", w.Code)
	}
}
