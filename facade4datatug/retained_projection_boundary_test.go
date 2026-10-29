package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"

	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestRetainedTypedProjectionBoundariesRejectUnknownAmbiguousAndOversizedSources(t *testing.T) {
	ctx := context.Background()
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: "space", Project: "project"}
	out, err := projectRetainedWorkDocuments(ctx, scope, []retainedWorkDocument{{doc: m.DetectiveDocument{Kind: "future-reference-family"}}})
	if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || !reflect.DeepEqual(out, retainedWorkInventory{}) {
		t.Fatal("unknown typed Work family returned coverage", out, err)
	}
	for _, mode := range []string{"missing typed definition", "duplicate typed definition"} {
		t.Run(mode, func(t *testing.T) {
			source := watch.CloudRetainedSource{Collection: watch.CloudDefinitionCollection, Scope: watch.Scope{Namespace: "space", Project: "project", Environment: "demo"}, WatchID: "watch"}
			sources := []watch.CloudRetainedSource{source}
			if mode == "duplicate typed definition" {
				sources[0].Definition = &watch.Definition{}
				sources = append(sources, sources[0])
			}
			out, err := joinRetainedWatchSources(ctx, sources, retainedWatchManifestInventory{})
			if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || !reflect.DeepEqual(out, retainedWatchSources{}) {
				t.Fatal("ambiguous future typed source accepted", out, err)
			}
		})
	}
	budget := projectUsageReadBudget{Documents: 1, Bytes: 1}
	if err := chargeRetainedWatchDocuments([]watch.CloudRetainedDocument{{Collection: "dt_watch_runs", ID: "id", Payload: []byte(`{}`)}}, &budget); !errors.Is(err, datatug.ErrProjectUsageIncomplete) || budget.Bytes != 1 {
		t.Fatal("source exceeded remaining shared byte capacity", budget, err)
	}
}

func TestDefinitionFailureBoundaryPreservesUnknownAndArbitraryExtractorErrors(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	if refs, complete, err := resolveHostedDefinitionReferences(f.ctx, nil, f.scope, []datatug.ProjectDefinitionDependency{{Kind: "card", ID: "card"}}); err == nil || complete || refs != nil {
		t.Fatal("missing owning asset session accepted", refs, complete, err)
	}
	if persist, err := prepareFailedDefinitionWrite(f.ctx, nil, f.scope, sharedTestTime, errUsageReader); !errors.Is(err, errUsageReader) || persist != nil {
		t.Fatal("arbitrary extractor failure downgraded to allowed unknown", persist != nil, err)
	}
}

func TestRetainedWatchRawBoundaryReturnsZeroWhenAccountingFails(t *testing.T) {
	raw := watch.CloudRetainedInventory{Documents: []watch.CloudRetainedDocument{{Collection: "dt_watch_runs", ID: "id", Payload: []byte(`{}`)}}}
	out, err := projectRetainedWatchInventory(context.Background(), raw, retainedWatchManifestInventory{}, &projectUsageReadBudget{Documents: 1, Bytes: 1})
	if !errors.Is(err, datatug.ErrProjectUsageIncomplete) || !reflect.DeepEqual(out, retainedWatchSources{}) {
		t.Fatal("raw accounting failure returned partial inventory", out, err)
	}
}
func TestLifecycleWritePermissionBoundaryPreservesRefusalAndProviderFailure(t *testing.T) {
	if err := requireProjectLifecycleWritePermission(false, nil); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("successful read was treated as write authority", err)
	}
	if err := requireProjectLifecycleWritePermission(true, errUsageReader); !errors.Is(err, errUsageReader) {
		t.Fatal("owning access failure changed", err)
	}
	if err := requireProjectLifecycleWritePermission(true, nil); err != nil {
		t.Fatal("verified write authority refused", err)
	}
}

func TestLifecycleReviewReadOnlyPermissionHidesAllMutations(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	f.inventory.access[f.query] = ProjectLifecyclePermissions{CanRead: true, CanManage: false}
	review, err := f.store.ReviewProjectLifecycle(f.ctx, f.scope, f.query)
	if err != nil || !review.Complete || review.CanArchive || review.CanRestore || review.CanDelete {
		t.Fatal("read-only object permission acquired mutation capability", review, err)
	}
}
