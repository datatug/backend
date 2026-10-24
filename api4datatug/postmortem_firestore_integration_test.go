//go:build integration

package api4datatug

import (
	"context"
	"encoding/json"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPostmortemFirestoreHTTPApprovalIsolationAndImmutableShare(t *testing.T) {
	f := newWorkFirestoreFixture(t, context.Background(), false)
	f.installAttestationSeam()
	parent := f.action(workCreateCommand("pm-parent", "case"), http.StatusOK)
	parent = f.action(m.WorkAction{OperationID: "pm-close-parent", Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Completed with unknown cause"}, http.StatusOK)
	created := f.action(m.WorkAction{OperationID: "pm-create", Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Postmortem", Priority: "normal"}}, http.StatusOK)
	options := PostmortemRouteOptions{Service: &facade4datatug.PostmortemService{Work: f.service}}
	command := func(r m.PostmortemAction, status int) m.PostmortemDetail {
		t.Helper()
		r.SpaceID = "space"
		r.ProjectID = "project"
		r.ItemID = created.Item.ID
		raw, _ := json.Marshal(r)
		req := httptest.NewRequest(http.MethodPost, "/v0/datatug/postmortems/actions", strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		postmortemHandler(options, "actions")(res, req)
		if res.Code != status {
			t.Fatalf("%s actor=%s got%d want%d %s", r.Action, f.actor, res.Code, status, res.Body.String())
		}
		var detail m.PostmortemDetail
		if status == http.StatusOK {
			if e := json.Unmarshal(res.Body.Bytes(), &detail); e != nil {
				t.Fatal(e)
			}
		}
		return detail
	}
	saved := command(m.PostmortemAction{OperationID: "pm-save", ExpectedVersion: created.Item.Version, Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}, Recommendations: []m.PostmortemRecommendation{}}}, http.StatusOK)
	command(m.PostmortemAction{OperationID: "pm-stale", ExpectedVersion: created.Item.Version, Action: "submit"}, http.StatusConflict)
	submitted := command(m.PostmortemAction{OperationID: "pm-submit", ExpectedVersion: saved.Work.Item.Version, Action: "submit"}, http.StatusOK)
	f.actor = "bob"
	command(m.PostmortemAction{OperationID: "pm-forbidden-approve", ExpectedVersion: submitted.Work.Item.Version, Action: "approve"}, http.StatusForbidden)
	f.actor = "alice"
	approved := command(m.PostmortemAction{OperationID: "pm-approve", ExpectedVersion: submitted.Work.Item.Version, Action: "approve"}, http.StatusOK)
	published := command(m.PostmortemAction{OperationID: "pm-publish", ExpectedVersion: approved.Work.Item.Version, Action: "publish", ApprovedDigest: approved.Work.Item.Postmortem.ApprovedDigest, PreviewAcknowledged: true, Publication: &m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}, SafeCitationLabels: []string{}, ProposalSummaries: []string{}}}, http.StatusOK)
	linked := command(m.PostmortemAction{OperationID: "pm-link", ExpectedVersion: published.Work.Item.Version, Action: "create-link", PublicationID: published.Publications[0].ID}, http.StatusOK)
	if linked.Token == "" {
		t.Fatal("missing one-time token")
	}
	req := httptest.NewRequest(http.MethodGet, "/v0/datatug/postmortems/shared", nil)
	req.Header.Set("Authorization", "Bearer "+linked.Token)
	res := httptest.NewRecorder()
	f.actor = "outsider"
	postmortemHandler(options, "shared")(res, req)
	if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "alice") {
		t.Fatalf("public isolation %d %s", res.Code, res.Body.String())
	}
	f.actor = "alice"
	command(m.PostmortemAction{OperationID: "pm-revoke", ExpectedVersion: linked.Work.Item.Version, Action: "revoke-link", LinkID: linked.Links[0].ID}, http.StatusOK)
	res = httptest.NewRecorder()
	postmortemHandler(options, "shared")(res, req)
	if res.Code != http.StatusNotFound {
		t.Fatalf("revoked status%d", res.Code)
	}
}
