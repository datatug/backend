package api4datatug_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-go-core/apicore"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatauth"
	"github.com/strongo/aichat/ai"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type securityRouteIDs struct{ sequence int }

func (s *securityRouteIDs) NewID(context.Context) (string, error) {
	s.sequence++
	return fmt.Sprintf("security-item-%d", s.sequence), nil
}

type securityRouteMount struct{ db dal.DB }

func (m securityRouteMount) ID() string { return "security-http" }
func (m securityRouteMount) DB() dal.DB { return m.db }

type securityRouteProvider struct{ calls int }

func (p *securityRouteProvider) Name() string { return "explicit-test-provider" }
func (p *securityRouteProvider) Stream(context.Context, ai.ChatRequest) iter.Seq2[ai.Event, error] {
	return func(yield func(ai.Event, error) bool) {
		p.calls++
		yield(ai.Event{Type: ai.EventTextDelta, Text: `{"sections":[{"name":"root-cause","text":"Unknown","classification":"unknown","evidenceIds":[]}],"recommendations":[]}`}, nil)
	}
}
func TestSecurityPostmortemProductionHTTPRoutesWithRealWorkAuthority(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	ids := &securityRouteIDs{}
	project, e := facade4datatug.NewBusinessSharedProjectService(fixture.DB, ids, environmentUnusedAuthority{}, time.Now, fixture.Business)
	if e != nil {
		t.Fatal(e)
	}
	work, e := facade4datatug.NewWorkService(project, securityRouteMount{fixture.DB}, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "security-demo"}}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	ctx := facade.WithSneatDB(context.Background(), fixture.DB)
	operation := 0
	action := func(r m.WorkAction) m.WorkDetail {
		t.Helper()
		operation++
		r.SpaceID = testsupport4datatug.SpaceID
		r.ProjectID = fixture.ProjectID
		r.OperationID = fmt.Sprintf("work-%d", operation)
		d, e := work.Action(ctx, testsupport4datatug.OwnerUID, r)
		if e != nil {
			t.Fatal(e)
		}
		return d
	}
	parent := action(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "case", Title: "Recorded investigation", Priority: "normal"}})
	parent = action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Cause remains unknown"})
	child := action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Report", Priority: "normal"}})
	service := &facade4datatug.PostmortemService{Work: work}
	provider := &securityRouteProvider{}
	handlers := map[string]http.HandlerFunc{}
	api4datatug.RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, ids, api4datatug.RouteOptions{Postmortems: api4datatug.PostmortemRouteOptions{Service: service, AIProvider: func(context.Context, *http.Request) (ai.LLMProvider, error) { return provider, nil }}})
	before := apicore.GetAuthTokenFromHttpRequest
	t.Cleanup(func() { apicore.GetAuthTokenFromHttpRequest = before })
	apicore.GetAuthTokenFromHttpRequest = func(*http.Request, bool) (*sneatauth.Token, error) {
		return &sneatauth.Token{UID: testsupport4datatug.OwnerUID}, nil
	}
	call := func(mode, method, body string) *httptest.ResponseRecorder {
		t.Helper()
		uri := "/v0/datatug/postmortems/" + mode
		if method == http.MethodGet {
			uri += "?spaceID=" + testsupport4datatug.SpaceID + "&projectID=" + fixture.ProjectID + "&id=" + child.Item.ID
		}
		r := httptest.NewRequest(method, uri, strings.NewReader(body))
		r = r.WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handlers[method+" /v0/datatug/postmortems/"+mode](w, r)
		return w
	}
	for _, mode := range []string{"item", "evidence", "revisions"} {
		w := call(mode, http.MethodGet, "")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", mode, w.Code, w.Body.String())
		}
	}
	r := m.PostmortemAction{SpaceID: testsupport4datatug.SpaceID, ProjectID: fixture.ProjectID, ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, OperationID: "http-save", Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Manual draft", Classification: "unknown"}}}}
	raw, _ := json.Marshal(r)
	w := call("actions", http.MethodPost, string(raw))
	if w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	var detail m.PostmortemDetail
	if e = json.Unmarshal(w.Body.Bytes(), &detail); e != nil {
		t.Fatal(e)
	}
	r.ExpectedVersion = detail.Work.Item.Version
	r.OperationID = "http-generate"
	r.Action = "generate"
	r.Draft = nil
	raw, _ = json.Marshal(r)
	w = call("generate", http.MethodPost, string(raw))
	if w.Code != 200 || provider.calls != 1 || !strings.Contains(w.Body.String(), "candidate") {
		t.Fatalf("generate: %d calls=%d %s", w.Code, provider.calls, w.Body.String())
	}
	current, e := service.Get(ctx, testsupport4datatug.OwnerUID, r.SpaceID, r.ProjectID, r.ItemID)
	if e != nil || current.Report.Draft.Sections[0].Text != "Manual draft" {
		t.Fatalf("preview changed report: %v", e)
	}
	for _, action := range []string{"submit", "approve", "publish", "create-link"} {
		next := m.PostmortemAction{SpaceID: r.SpaceID, ProjectID: r.ProjectID, ItemID: r.ItemID, ExpectedVersion: current.Work.Item.Version, OperationID: "http-" + action, Action: action}
		if action == "publish" {
			next.Publication = &m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Reviewed safe text", Classification: "unknown"}}}
			next.PreviewAcknowledged = true
			next.ApprovedDigest = current.Work.Item.Postmortem.ApprovedDigest
		}
		if action == "create-link" {
			next.PublicationID = current.Publications[0].ID
		}
		raw, _ = json.Marshal(next)
		w = call("actions", http.MethodPost, string(raw))
		if w.Code != 200 {
			t.Fatalf("%s status%d body%s", action, w.Code, w.Body.String())
		}
		if e = json.Unmarshal(w.Body.Bytes(), &current); e != nil {
			t.Fatal(e)
		}
	}
	apicore.GetAuthTokenFromHttpRequest = func(*http.Request, bool) (*sneatauth.Token, error) {
		t.Fatal("public share attempted Firebase authentication")
		return nil, nil
	}
	shareRequest := httptest.NewRequest(http.MethodGet, "/v0/datatug/postmortems/shared", nil).WithContext(ctx)
	shareRequest.Header.Set("Authorization", "Bearer "+current.Token)
	shareResponse := httptest.NewRecorder()
	handlers["GET /v0/datatug/postmortems/shared"](shareResponse, shareRequest)
	if shareResponse.Code != 200 || !strings.Contains(shareResponse.Body.String(), "Reviewed safe text") || strings.Contains(shareResponse.Body.String(), testsupport4datatug.OwnerUID) {
		t.Fatalf("public projection status%d body%s", shareResponse.Code, shareResponse.Body.String())
	}
	if shareResponse.Header().Get("Cache-Control") != "no-store, private" {
		t.Fatal("public response can be cached")
	}

}
