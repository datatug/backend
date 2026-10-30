package api4datatug

import (
	"encoding/json"
	"github.com/datatug/backend/template4datatug"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGitHubCreateRequestRefusesUnknownNestedFields(t *testing.T) {
	valid := `{"title":"Queries","spaceID":"space","operationId":"op","github":{"repositoryID":123,"owner":"owner","name":"repo","folder":"datatug","branch":"work","expectedBranchHead":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"template":{"id":"demo-project-1","commit":"` + template4datatug.DemoProjectCommit + `"}}`
	for _, body := range []string{
		strings.Replace(valid, `"folder":"datatug"`, `"folder":"datatug","accessToken":"secret"`, 1),
		strings.Replace(valid, `"title":"Queries"`, `"title":"Queries","unknownMetadata":{"bounds":[1,2]}`, 1),
		valid + ` {"title":"second"}`,
	} {
		var request CreateGitHubProjectRequest
		if err := json.Unmarshal([]byte(body), &request); err == nil {
			t.Fatalf("accepted unsupported request %s", body)
		}
	}
	var request CreateGitHubProjectRequest
	if err := json.Unmarshal([]byte(valid), &request); err != nil || request.Validate() != nil {
		t.Fatalf("valid request rejected: %v", err)
	}
}

func TestGitHubCreateRequestAcceptsLegacyOperationIdAliasButRejectsAmbiguity(t *testing.T) {
	base := `{"title":"Queries","spaceID":"space","github":{"repositoryID":123,"owner":"owner","name":"repo","folder":"datatug","branch":"work","expectedBranchHead":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"template":{"id":"demo-project-1","commit":"` + template4datatug.DemoProjectCommit + `"}}`
	for key := range map[string]bool{"operationID": true, "operationId": true} {
		body := strings.Replace(base, `"title":"Queries"`, `"title":"Queries","`+key+`":"op"`, 1)
		var req CreateGitHubProjectRequest
		if err := json.Unmarshal([]byte(body), &req); err != nil || req.OperationID != "op" {
			t.Fatalf("accepted field %s not decoded: %+v %v", key, req, err)
		}
	}
	ambiguous := strings.Replace(base, `"title":"Queries"`, `"title":"Queries","operationID":"one","operationId":"two"`, 1)
	var req CreateGitHubProjectRequest
	if err := json.Unmarshal([]byte(ambiguous), &req); err == nil {
		t.Fatal("accepted ambiguous operationID aliases")
	}
}

func TestGitHubCreateRequestValidationRejectsUnsafeOrUnboundFields(t *testing.T) {
	validJSON := `{"title":"Queries","spaceID":"space","operationID":"op","github":{"repositoryID":123,"owner":"owner","name":"repo","folder":"datatug","branch":"work","expectedBranchHead":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"template":{"id":"demo-project-1","commit":"` + template4datatug.DemoProjectCommit + `"}}`
	for name, body := range map[string]string{
		"missing title":         strings.Replace(validJSON, `"title":"Queries",`, "", 1),
		"missing space":         strings.Replace(validJSON, `"spaceID":"space",`, "", 1),
		"missing operation":     strings.Replace(validJSON, `"operationID":"op",`, "", 1),
		"missing repository ID": strings.Replace(validJSON, `"repositoryID":123,`, `"repositoryID":0,`, 1),
		"unsafe folder":         strings.Replace(validJSON, `"folder":"datatug"`, `"folder":"../outside"`, 1),
		"missing branch":        strings.Replace(validJSON, `"branch":"work"`, `"branch":""`, 1),
		"missing expected head": strings.Replace(validJSON, `"expectedBranchHead":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`, `"expectedBranchHead":""`, 1),
		"wrong template ID":     strings.Replace(validJSON, `"demo-project-1"`, `"other-template"`, 1),
		"wrong template commit": strings.Replace(validJSON, ``+template4datatug.DemoProjectCommit+``, strings.Repeat("b", 40), 1),
	} {
		t.Run(name, func(t *testing.T) {
			var request CreateGitHubProjectRequest
			if err := json.Unmarshal([]byte(body), &request); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			if err := request.Validate(); err == nil {
				t.Fatal("invalid project create request accepted")
			}
		})
	}
}

func TestGitHubCreateRouteFailsClosedWithoutHostBindings(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/v0/datatug/projects/create_project?store=github.com", strings.NewReader(`{}`))
	response := httptest.NewRecorder()
	httpPostCreateGitHubProject(GitHubProjectRouteOptions{})(response, request)
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unbound route status=%d headers=%v", response.Code, response.Header())
	}
}
