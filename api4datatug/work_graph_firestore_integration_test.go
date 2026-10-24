//go:build integration

package api4datatug

import (
	"context"
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"net/http"
	"testing"
)

func TestWorkFirestoreGraphIntegrityAndActivityPagination(t *testing.T) {
	ctx := context.Background()
	f := newWorkFirestoreFixture(t, ctx, false)
	f.installAttestationSeam()
	a := f.action(workCreateCommand("graph-a", "task"), http.StatusOK)
	b := f.action(workCreateCommand("graph-b", "task"), http.StatusOK)
	c := f.action(workCreateCommand("graph-c", "task"), http.StatusOK)
	link := func(op, source, target string, version int64, relation string, want int) m.WorkDetail {
		return f.action(m.WorkAction{Action: "link", OperationID: op, ItemID: source, ExpectedVersion: version, Relation: relation, Target: &m.WorkTarget{Kind: "work", ID: target}}, want)
	}
	a = link("a-blocks-b", a.Item.ID, b.Item.ID, a.Item.Version, "blocks", http.StatusOK)
	b = link("b-blocks-c", b.Item.ID, c.Item.ID, b.Item.Version, "blocks", http.StatusOK)
	link("c-blocks-a", c.Item.ID, a.Item.ID, c.Item.Version, "blocks", http.StatusConflict)
	if f.detail(c.Item.ID).Item.Version != c.Item.Version {
		t.Fatal("cycle rejection committed mutation")
	}
	c = link("c-related-a", c.Item.ID, a.Item.ID, c.Item.Version, "related", http.StatusOK)
	link("a-related-c", a.Item.ID, c.Item.ID, a.Item.Version, "related", http.StatusConflict)
	if len(f.detail(a.Item.ID).Links) != 2 {
		t.Fatal("reverse navigation missing relationship")
	}
	f.action(m.WorkAction{OperationID: "foreign-target", Action: "link", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: b.Item.ID, ProjectID: "other"}}, http.StatusBadRequest)
	f.action(m.WorkAction{OperationID: "irrelevant-fields", Action: "comment", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, Comment: "valid", Outcome: "resolved"}, http.StatusBadRequest)
	f.request("items", nil, "spaceID=space&projectID=project&type=watch", http.StatusBadRequest)
	f.request("items", nil, "spaceID=space&projectID=project&type=task&status=investigating", http.StatusBadRequest)
	// Actual HTTP writes make the history cross a page boundary. Each activity
	// remains accessible and no item-wide/project-wide scan truncates it.
	for i := 0; i < 101; i++ {
		a = f.action(m.WorkAction{OperationID: fmtWorkOperation(i), Action: "comment", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, Comment: "Evidence reviewed"}, http.StatusOK)
	}
	if !a.HasEarlierActivity || len(a.Activity) != 100 {
		t.Fatalf("missing history boundary: %d %v", len(a.Activity), a.HasEarlierActivity)
	}
	var page m.WorkActivityPage
	response := f.request("activity", nil, "spaceID=space&projectID=project&id="+a.Item.ID, http.StatusOK)
	if json.Unmarshal(response.Body.Bytes(), &page) != nil || len(page.Items) != 100 || page.NextCursor == "" {
		t.Fatal("invalid activity page")
	}
	cursor := page.NextCursor
	prior := page.Items[len(page.Items)-1].Version
	response = f.request("activity", nil, "spaceID=space&projectID=project&id="+a.Item.ID+"&cursor="+cursor, http.StatusOK)
	if json.Unmarshal(response.Body.Bytes(), &page) != nil || len(page.Items) != 3 || page.Items[0].Version >= prior || page.Items[len(page.Items)-1].Version != 1 {
		t.Fatalf("history gap or duplicate: %+v", page)
	}
	f.actor = "bob"
	f.request("activity", nil, "spaceID=space&projectID=project&id="+a.Item.ID+"&cursor="+cursor, http.StatusBadRequest)
	f.actor = "outsider"
	f.request("activity", nil, "spaceID=space&projectID=project&id="+a.Item.ID, http.StatusForbidden)
}
func fmtWorkOperation(i int) string { b, _ := json.Marshal(i); return "history-" + string(b) }
