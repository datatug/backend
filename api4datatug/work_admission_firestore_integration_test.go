//go:build integration

package api4datatug

import (
	"cloud.google.com/go/firestore"
	"context"
	m "github.com/datatug/backend/models4datatug"
	"net/http"
	"testing"
)

func TestWorkFirestoreExpiredServicePreservesReadsAndRejectsWritesAfterRestart(t *testing.T) {
	f := newWorkFirestoreFixture(t, context.Background(), false)
	f.installAttestationSeam()
	item := f.action(workCreateCommand("admitted", "task"), http.StatusOK)
	// Expire the actual public projection while preserving private ownership and
	// accepted plan source evidence; display grace cannot authorize a mutation.
	_, e := f.client.Doc(m.NewCurrentPlanKey("personal").String()).Update(f.ctx, []firestore.Update{{Path: "paidUntil", Value: f.now}})
	if e != nil {
		t.Fatal(e)
	}
	f.configure()
	detail := f.detail(item.Item.ID)
	if detail.Capabilities.CanEdit || detail.Capabilities.CanCreate || detail.Capabilities.CanAssign {
		t.Fatal("expired service advertised write capability")
	}
	f.action(m.WorkAction{OperationID: "expired-comment", Action: "comment", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Comment: "must not persist"}, http.StatusForbidden)
	if got := f.detail(item.Item.ID); got.Item.Version != item.Item.Version || len(got.Activity) != 1 {
		t.Fatal("expired service mutation committed")
	}
}
