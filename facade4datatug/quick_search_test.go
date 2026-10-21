package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"testing"
	"time"
)

func TestQuickSearchCurrentAuthorityAndExpiredCleanup(t *testing.T) {
	f, until := paidSharedProjectWithReader(t)
	ctx := context.Background()
	space, project := string(f.project.SpaceID), f.project.ItemRef.ItemID
	manage, eligible, e := f.service.ReadQuickSearchAccess(ctx, "reader", space, project, false)
	if e != nil || manage || !eligible {
		t.Fatal(manage, eligible, e)
	}
	manage, eligible, e = f.service.ReadQuickSearchAccess(ctx, "actor", space, project, false)
	if e != nil || !manage || !eligible {
		t.Fatal("owner", manage, eligible, e)
	}
	f.service.now = func() time.Time { return until }
	manage, eligible, e = f.service.ReadQuickSearchAccess(ctx, "actor", space, project, false)
	if e != nil || !manage || eligible {
		t.Fatal("expired manager cannot clean", manage, eligible, e)
	}
	if _, _, e = f.service.ReadQuickSearchAccess(ctx, "outsider", space, project, false); e == nil {
		t.Fatal("outsider admitted")
	}
	if e = f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rec, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(space, "reader-contact"))
		return tx.Delete(ctx, rec.Key())
	}); e != nil {
		t.Fatal(e)
	}
	if _, _, e = f.service.ReadQuickSearchAccess(ctx, "reader", space, project, false); e == nil {
		t.Fatal("removed reciprocal membership admitted")
	}
}
func TestQuickSearchTypedAdmissionRejectsUnavailableCategory(t *testing.T) {
	var s *DetectiveService
	if e := s.AdmitQuickSearchItem(context.Background(), "actor", "space", "project", qs.Document{}); e == nil {
		t.Fatal("nil admitted")
	}
}
func TestQuickSearchBusinessAuthority(t *testing.T) {
	f := newBusinessTestLinkagePolicyFixture(t)
	manage, eligible, e := f.service.ReadQuickSearchAccess(context.Background(), "actor", string(f.project.SpaceID), f.project.ItemRef.ItemID, false)
	if e != nil || !manage || !eligible {
		t.Fatal(manage, eligible, e)
	}
}
func TestQuickSearchCurrentObjectEnvironmentAdmission(t *testing.T) {
	s, request, space := assetFixture(t)
	ctx := context.Background()
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: request.ProjectID, Name: "demo", Sources: immutableDemoAssetSources()}}}
	if _, e := s.SaveProjectBoard(ctx, "actor", space, request); e != nil {
		t.Fatal(e)
	}
	d := qs.Document{Kind: "dashboard", ID: request.Board.ID, Name: "Shipping", Reference: qs.Reference{ObjectID: request.Board.ID, EnvironmentID: "demo"}}
	if e := s.AdmitQuickSearchItem(ctx, "actor", space, request.ProjectID, d); e != nil {
		t.Fatal(e)
	}
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: request.ProjectID, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "other", Collection: "different"}}}}}
	if e := s.AdmitQuickSearchItem(ctx, "actor", space, request.ProjectID, d); e == nil {
		t.Fatal("revoked binding admitted dashboard metadata")
	}
}
