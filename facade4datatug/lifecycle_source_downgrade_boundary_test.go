package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestUnsupportedReferenceWriterDowngradesActualHostedCertificate(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	ref := datatug.ProjectObjectRef{Kind: "query", ID: "customers"}
	if before := f.review(t, ref); !before.Complete || !before.CanArchive {
		t.Fatal("owning new project was not initially verified", before)
	}
	if e := f.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		persist, e := PrepareProjectReferenceWrite(ctx, tx, f.scope, datatug.ProjectObjectRef{Kind: "run", ID: "unprojected-execution"}, []datatug.ProjectObjectRef{ref}, sharedTestTime)
		if e != nil {
			return e
		}
		return persist()
	}); e != nil {
		t.Fatal(e)
	}
	if after := f.review(t, ref); after.Complete || after.CanArchive || after.CanDelete {
		t.Fatal("unsupported reference family retained certificate", after)
	}
}
func TestStaleDemoRefreshRefusesMissingProjectFenceBeforeReseeding(t *testing.T) {
	s, request, _ := lifecycleAIWriterFixture(t)
	base := s.project.db
	ref := m.SharedProjectRef{StoreID: m.FirestoreStoreID, SpaceID: request.SpaceID, ProjectID: request.Project}
	mutateAdmission(t, base, ref, func(admission *m.DetectiveDemoAdmission) { admission.TemplateCommit = oldDemoCommit })
	s.project.db = sharedQueryWriteFaultDB{DB: base, collection: projectLifecycleCollection, err: errUsageReader}
	refresh := DetectiveDemoProjectRequest{OperationID: "refresh-fence"}
	if _, e := s.CreateOrResumeDemo(context.Background(), "actor", refresh); e == nil {
		t.Fatal("demo reseed ignored missing lifecycle fence")
	}
	s.project.db = base
	if got := readAdmission(t, base, ref); got.TemplateCommit != oldDemoCommit {
		t.Fatal("failed reseed advanced template pin")
	}
	if _, e := s.CreateOrResumeDemo(context.Background(), "actor", refresh); e != nil {
		t.Fatal("same reseed operation did not recover", e)
	}
}
