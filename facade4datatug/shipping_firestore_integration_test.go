//go:build integration

package facade4datatug

import (
	"errors"
	"sync"
	"testing"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo2firestore"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"google.golang.org/api/option"
)

// Existing harness only: this test does not start a listener or emulator.
func TestShippingFirestoreDurabilityAndConcurrentActions(t *testing.T) {
	_, _, projectID, ctx, s, ref := detectiveAIFirestoreFixture(t)
	r := models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "initialize-shipping", Action: "initialize"}
	initial, err := s.ShippingAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	second, err := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
	assetAssert.NoError(t, err)
	defer func() { _ = second.Close() }()
	project := *s.project
	project.db = dalgo2firestore.NewDatabase("(default)", second)
	restarted, err := NewDetectiveService(&project, nil)
	assetAssert.NoError(t, err)
	meta, bytes, err := restarted.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, initial.Current.SHA256, shippingHash(bytes))
	assetAssert.Equal(t, initial.Receipt.Revision, meta)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, op := range []string{"correction-a", "correction-b"} {
		wg.Add(1)
		go func(op string) {
			defer wg.Done()
			<-start
			next := r
			next.Action = "correct"
			next.OperationID = op
			next.Expected = &initial.Current
			_, e := restarted.ShippingAction(ctx, "actor", next)
			results <- e
		}(op)
	}
	close(start)
	wg.Wait()
	close(results)
	success, conflict := 0, 0
	for e := range results {
		if e == nil {
			success++
		} else if errors.Is(e, dto.ErrAssetRevisionConflict) {
			conflict++
		} else {
			t.Fatal(e)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("winners=%d conflicts=%d", success, conflict)
	}
	current, _, err := s.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, nil)
	assetAssert.NoError(t, err)
	replay := r
	replay.Action = "replay"
	replay.OperationID = "replay"
	replay.OrderID = 11045
	replay.Expected = &current.ShippingPointer
	accepted, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, accepted.Receipt.Revision.Artifacts, 2)
	reset := r
	reset.Action = "reset"
	reset.OperationID = "reset"
	reset.Expected = &accepted.Current
	restored, err := restarted.ShippingAction(ctx, "actor", reset)
	assetAssert.NoError(t, err)
	retry, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, accepted.Receipt, retry.Receipt)
	assetAssert.Equal(t, restored.Current, retry.Current)
	old, bytes, err := restarted.ReadShippingRevision(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, &accepted.Current)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, accepted.Receipt.Revision, old)
	assetAssert.Equal(t, accepted.Current.SHA256, shippingHash(bytes))
}
