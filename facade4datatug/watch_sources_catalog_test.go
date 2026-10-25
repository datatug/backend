package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchDemoSourceCatalogRequiresCurrentShippingPublication(t *testing.T) {
	service, action, publication := shippingPublishedFixture(t)
	cloud := &CloudWatchService{detective: service, now: service.now, identity: func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
		return watch.RecipientAuthority{AccountID: "personal"}, nil
	}}
	scope := WatchCloudScope{SpaceID: action.SpaceID, ProjectID: action.ProjectID, Environment: "demo"}
	includes := func() bool {
		t.Helper()
		var sources []WatchSource
		err := service.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			var err error
			sources, err = cloud.sourcesInTx(ctx, tx, "actor", scope)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range sources {
			if source.Kind == "native" && source.SourceID == models4datatug.ShippingSourceID {
				return true
			}
		}
		return false
	}
	if !includes() {
		t.Fatal("published/admitted native source absent from enrollment catalog")
	}
	_, err := service.PublishShippingSource(context.Background(), "actor", models4datatug.ShippingPublicationRequest{SpaceID: action.SpaceID, ProjectID: action.ProjectID, SourceID: action.SourceID, Environment: "demo", OperationID: "watch-unpublish", ExpectedRevision: publication.Revision, Enabled: false})
	if err != nil {
		t.Fatal(err)
	}
	if includes() {
		t.Fatal("unpublished demo source remains an enrollment grant")
	}
}
