package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"testing/fstest"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
)

// Refusal observer only: entering a final transaction is an error. It cannot
// supply source/account authority or fabricate a successful retained read.
type criterionOriginalCompletionNoReadDB struct {
	dal.DB
	calls *int
}

func (d criterionOriginalCompletionNoReadDB) RunReadonlyTransaction(context.Context, dal.ROTxWorker, ...dal.TransactionOption) error {
	*d.calls++
	return errors.New("completion failure entered final read")
}

func TestCriterionOriginalCompletionReadFailureAndParentPrecedence(t *testing.T) {
	s, _, request, before, _ := shippingOriginalFixture(t)
	prepared, err := s.OpenShippingEvidence(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	if prepared.OriginalEvidence == nil || prepared.OriginalEvidence.Status != "available" {
		t.Fatal("actual original unavailable")
	}
	readFailure := errors.New("completed original read failed")
	calls := 0
	s.project.db = criterionOriginalCompletionNoReadDB{DB: s.project.db, calls: &calls}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	deadline, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		name          string
		ctx           context.Context
		readErr, want error
	}{
		{"read-error", context.Background(), readFailure, readFailure},
		{"parent-cancel-beats-read-error", canceled, readFailure, context.Canceled},
		{"parent-deadline-beats-read-error", deadline, readFailure, context.DeadlineExceeded},
		{"parent-cancel-after-success", canceled, nil, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, e := s.completeShippingOriginalOpen(tc.ctx, "actor", request, before, prepared, tc.readErr)
			if e != tc.want || !reflect.DeepEqual(out, ShippingEvidenceOpenResponse{}) || calls != 0 {
				t.Fatal("failure identity/zero/no-read policy changed", e, calls)
			}
		})
	}
}

func TestCriterionOriginalCompletionAvailableAndUnavailableStillFence(t *testing.T) {
	for _, status := range []string{"available", "unavailable"} {
		for _, movement := range []string{"unchanged", "publication", "receipt"} {
			t.Run(status+"/"+movement, func(t *testing.T) {
				ctx := context.Background()
				s, a, request, before, blob := shippingOriginalFixture(t)
				prepared, e := s.OpenShippingEvidence(ctx, "actor", request)
				assetAssert.NoError(t, e)
				// Read actual immutable evidence. The unavailable case uses the real
				// reader's missing-file policy; it grants no original records or bytes.
				if status == "available" {
					prepared.OriginalEvidence, e = shippingReadOriginalEvidence(ctx, testOriginalLogOpener, before.Snapshot, blob, request.Selector)
				} else {
					prepared.OriginalEvidence, e = shippingReadOriginalEvidenceFrom(ctx, testOriginalLogOpener, fstest.MapFS{}, before.Snapshot, blob, request.Selector)
				}
				assetAssert.NoError(t, e)
				if prepared.OriginalEvidence == nil || prepared.OriginalEvidence.Status != status {
					t.Fatal("actual completed-read status differs", prepared.OriginalEvidence)
				}
				if status == "unavailable" && (prepared.OriginalEvidence.Records != nil || prepared.OriginalEvidence.Log != nil) {
					t.Fatal("missing source exposed original bytes")
				}
				switch movement {
				case "publication":
					_, e = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "completion-revoke", ExpectedRevision: 1, Enabled: false})
					assetAssert.NoError(t, e)
				case "receipt":
					assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						rec, receipt := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, before.Snapshot.ActorID, before.Snapshot.Pinned.OperationID)
						if err := tx.Get(ctx, rec); err != nil {
							return err
						}
						receipt.CreatedAt = receipt.CreatedAt.Add(time.Second)
						return tx.Set(ctx, rec)
					}))
				}
				out, e := s.completeShippingOriginalOpen(ctx, "actor", request, before, prepared, nil)
				if movement == "unchanged" {
					assetAssert.NoError(t, e)
					if !reflect.DeepEqual(out, prepared) {
						t.Fatal("completed response changed")
					}
				} else {
					want := ErrDetectiveConflict
					if movement == "publication" {
						want = ErrDetectiveUnauthorized
					}
					if !errors.Is(e, want) || !reflect.DeepEqual(out, ShippingEvidenceOpenResponse{}) {
						t.Fatal("completion bypassed final admission", e)
					}
				}
			})
		}
	}
}
