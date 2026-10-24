package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"testing"
)

func TestPostmortemProviderEvidenceRechecksRevokedNativeSource(t *testing.T) {
	f, s, d, _ := nativePostmortemFixture(t)
	native := s.nativeDetective()
	order := apicontract.NewIntegerValue("11045")
	executed, e := native.Action(f.ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: f.space, OperationID: "postmortem-source-policy-run", ActionRequest: detective.ActionRequest{Project: f.project, Type: "run-check", CheckID: "watch-authority", Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: &order}}}})
	if e != nil || executed.Run == nil {
		t.Fatalf("native run %v", e)
	}
	source := f.get(d.Work.Item.ParentID).Item
	var c detective.Case
	e = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, f.space, f.project, m.DetectiveCasesCollection, source.Case.LegacyCaseID, &c)
	})
	if e != nil {
		t.Fatal(e)
	}
	c.RunRefs = []string{executed.Run.ID}
	workBoundsPut(t, f, m.DetectiveCasesCollection, c.ID, c)
	before, e := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	available := false
	for _, ev := range before {
		if ev.ID == "run-"+executed.Run.ID && ev.Availability == "available" {
			available = true
		}
	}
	if !available {
		t.Fatal("authorized native execution missing")
	}
	_, e = native.PublishShippingSource(f.ctx, "actor", m.ShippingPublicationRequest{SpaceID: f.space, ProjectID: f.project, SourceID: m.ShippingSourceID, Environment: "demo", OperationID: "postmortem-revoke-source", ExpectedRevision: 1, Enabled: false})
	if e != nil {
		t.Fatal(e)
	}
	after, e := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, ev := range after {
		if ev.ID == "run-"+executed.Run.ID {
			found = true
			if ev.Availability != "unavailable" || ev.Digest != "" || ev.Summary != "Referenced Check run is unavailable under current source policy" {
				t.Fatalf("revoked source leaked provider evidence %+v", ev)
			}
		}
	}
	if !found {
		t.Fatal("revoked source did not retain explicit unavailable citation")
	}
}
