package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

func TestNativeAdmittedMappingAssetOwnerPreservesStricterCoreProjectRefusal(t *testing.T) {
	ctx := context.Background()
	s, a, _ := nativeSemanticMappingFixture(t)
	for _, project := range []string{"_p", "-p"} {
		t.Run(project, func(t *testing.T) {
			// Backend path-segment validity alone cannot certify Core's stricter
			// item-store project predicate or authorize its continuation.
			assetAssert.NoError(t, models4datatug.ValidateSharedProjectIdentifier(project))
			called := false
			err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return withAssetItemsStore(tx, a.SpaceID, project, func(*dalgostore.ProjectStore) error {
					called = true
					return nil
				})
			})
			if !errors.Is(err, dalgostore.ErrAssetInvalid) || called {
				t.Fatalf("stricter store scope refusal bypassed: called=%v err=%v", called, err)
			}
		})
	}
}
