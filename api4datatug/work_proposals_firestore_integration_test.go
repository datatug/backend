//go:build integration

package api4datatug

import (
	"context"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"net/http"
	"testing"
)

func TestWorkFirestoreStaleProposalDismissalSurvivesSourceRevocation(t *testing.T) {
	f := newWorkFirestoreFixture(t, context.Background(), false)
	f.installAttestationSeam()
	parent := f.action(workCreateCommand("parent", "incident"), http.StatusOK)
	f.actor = "bob"
	child := f.action(workCreateCommand("source", "case"), http.StatusOK)
	child = f.put(child.Item, "discovered-order", "order", "orderId", "Order", "11045")
	snapshot, targetSnapshot := f.context(child.Item.ID), f.context(parent.Item.ID)
	selection := []sessioncontext.EntryRef{{EntryID: snapshot.Entries[0].ID, RevisionID: snapshot.Entries[0].CurrentRevisionID}}
	child = f.action(m.WorkAction{OperationID: "propose", Action: "propose-context", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, TargetItemID: parent.Item.ID, TargetVersion: parent.Item.Version, SourceSessionVersion: snapshot.Session.Version, TargetSessionVersion: targetSnapshot.Session.Version, Selection: selection}, http.StatusOK)
	proposal := child.Proposals[0]
	child = f.action(m.WorkAction{OperationID: "new-evidence", Action: "comment", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, Comment: "New evidence makes the proposal stale"}, http.StatusOK)
	f.actor = "alice"
	f.action(m.WorkAction{OperationID: "accept-stale", Action: "accept-context", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, ProposalID: proposal.ID}, http.StatusConflict)
	// Source catalog loss must block values, but not metadata/accountability or
	// removal of stale proposals. No child participation is required to dismiss.
	f.environments = nil
	f.request("context", nil, "spaceID=space&projectID=project&id="+parent.Item.ID, http.StatusForbidden)
	if f.detail(parent.Item.ID).Item.ID != parent.Item.ID {
		t.Fatal("source revocation hid accountability")
	}
	parent = f.action(m.WorkAction{OperationID: "dismiss-stale", Action: "reject-context", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, ProposalID: proposal.ID}, http.StatusOK)
	if len(parent.Proposals) != 0 || len(f.detail(child.Item.ID).Proposals) != 0 {
		t.Fatal("dismissal did not reclaim both proposal indexes")
	}
	f.actor = "bob"
	f.action(m.WorkAction{OperationID: "reject-foreign", Action: "reject-context", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, ProposalID: proposal.ID}, http.StatusConflict)
}
