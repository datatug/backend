package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

// The actual Core DALGO store persists the canonical Card JSON in Content.
// Reading its real document catches receipt-versus-storage drift independently
// of the facade's normal read/normalization path.
func storedSharedCard(t *testing.T, service *DetectiveService, space, project, id string) (record.Record, []byte, datatug.Card) {
	t.Helper()
	parent, _ := models4datatug.NewSharedProjectRecord(space, project)
	doc := new(struct {
		Content []byte `firestore:"content"`
	})
	r := record.NewRecordWithData(record.NewKeyWithParentAndID(parent.Key(), "cards", id), doc)
	if err := service.project.db.Get(context.Background(), r); err != nil || !r.Exists() {
		t.Fatalf("stored card missing: %v", err)
	}
	var card datatug.Card
	if err := json.Unmarshal(doc.Content, &card); err != nil {
		t.Fatal(err)
	}
	return r, append([]byte(nil), doc.Content...), card
}

func TestSharedCardCreatedAtSealedBeforeReceiptAndConditionalWrites(t *testing.T) {
	for _, explicit := range []string{"", "2025-03-04T09:08:07.123456789+02:00"} {
		name := "server-stamped"
		if explicit != "" {
			name = "explicit-core-create-date"
		}
		t.Run(name, func(t *testing.T) {
			service, request, space := cardFixture(t)
			service.project.db = assetOrderDB{DB: service.project.db}
			now := time.Date(2026, 10, 25, 20, 0, 0, 123456789, time.FixedZone("test", 3600))
			service.now = func() time.Time { return now }
			request.Card.CreatedAt = explicit
			expected := explicit
			if expected == "" {
				expected = datatug.NewCreatedAt(now)
			}
			first, err := service.SaveProjectCard(context.Background(), "actor", space, request)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, expected, first.Card.CreatedAt)
			assetAssert.Equal(t, explicit, request.Card.CreatedAt)
			assertStored := func(result dto.SaveCardResponse) {
				t.Helper()
				_, _, stored := storedSharedCard(t, service, space, request.ProjectID, request.Card.ID)
				revision, e := dto.ProjectAssetRevision("card", &stored)
				assetAssert.NoError(t, e)
				assetAssert.Equal(t, result.Card, stored)
				assetAssert.Equal(t, result.Revision, revision)
				read, e := service.ReadProjectCard(context.Background(), "actor", space, request.ProjectID, "demo", request.Card.ID)
				assetAssert.NoError(t, e)
				assetAssert.Equal(t, result.Card, read.Card)
				assetAssert.Equal(t, result.Revision, read.Revision)
				list, e := service.ListProjectCards(context.Background(), "actor", space, request.ProjectID, "demo")
				assetAssert.NoError(t, e)
				assetAssert.Equal(t, []datatug.CardBrief{stored.Brief()}, list)
			}
			assertStored(first)
			now = now.Add(24 * time.Hour)
			retry, err := service.SaveProjectCard(context.Background(), "actor", space, request)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, first, retry)
			assertStored(retry)
			update := request
			update.OperationID = "card-date-update"
			update.IfNoneMatch, update.IfMatch = false, first.Revision
			update.Card.Title = "Updated after creation"
			update.Card.CreatedAt = ""
			updated, err := service.SaveProjectCard(context.Background(), "actor", space, update)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, expected, updated.Card.CreatedAt)
			assetAssert.NotEqual(t, first.Revision, updated.Revision)
			assertStored(updated)
			// Core's existing contract makes the stored date win even when a new
			// conditional update explicitly supplies a different valid creation date.
			same := update
			same.OperationID, same.IfMatch = "card-date-preserved", updated.Revision
			same.Card.CreatedAt = "2000-01-01T00:00:00Z"
			unchanged, err := service.SaveProjectCard(context.Background(), "actor", space, same)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, expected, unchanged.Card.CreatedAt)
			assetAssert.Equal(t, updated.Revision, unchanged.Revision)
			assertStored(unchanged)
			same.Card.CreatedAt = "2001-01-01T00:00:00Z"
			_, err = service.SaveProjectCard(context.Background(), "actor", space, same)
			assetAssert.ErrorIs(t, err, dto.ErrOperationConflict)
			update.OperationID = "card-date-stale-cas"
			_, err = service.SaveProjectCard(context.Background(), "actor", space, update)
			assetAssert.ErrorIs(t, err, dto.ErrAssetRevisionConflict)
			same.OperationID = "card-date-invalid"
			same.Card.CreatedAt = "invalid-date"
			_, err = service.SaveProjectCard(context.Background(), "actor", space, same)
			assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
			assertStored(unchanged)
		})
	}
}

func TestSharedCardLegacyUndatedReadsDoNotStampOrChangeRevision(t *testing.T) {
	service, request, space := cardFixture(t)
	now := time.Date(2026, 10, 25, 20, 0, 0, 123, time.UTC)
	service.now = func() time.Time { return now }
	ctx := context.Background()
	// Seed the legacy on-disk JSON shape directly. Core v0.80's real SaveCard
	// correctly stamps writes, so it cannot manufacture an undated legacy row.
	raw, err := json.Marshal(request.Card)
	assetAssert.NoError(t, err)
	parent, _ := models4datatug.NewSharedProjectRecord(space, request.ProjectID)
	legacy := record.NewRecordWithData(record.NewKeyWithParentAndID(parent.Key(), "cards", request.Card.ID), &struct {
		Content []byte `firestore:"content"`
	}{Content: raw})
	assetAssert.NoError(t, service.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, legacy) }))
	expectedRevision, err := dto.ProjectAssetRevision("card", &request.Card)
	assetAssert.NoError(t, err)
	for i := 0; i < 2; i++ {
		now = now.Add(time.Hour)
		read, e := service.ReadProjectCard(ctx, "actor", space, request.ProjectID, "demo", request.Card.ID)
		assetAssert.NoError(t, e)
		assetAssert.Equal(t, "", read.Card.CreatedAt)
		assetAssert.Equal(t, expectedRevision, read.Revision)
		list, e := service.ListProjectCards(ctx, "actor", space, request.ProjectID, "demo")
		assetAssert.NoError(t, e)
		assetAssert.Equal(t, []datatug.CardBrief{request.Card.Brief()}, list)
		_, after, _ := storedSharedCard(t, service, space, request.ProjectID, request.Card.ID)
		if !bytes.Equal(raw, after) {
			t.Fatal("reading a legacy Card rewrote its creation metadata")
		}
	}
	request.OperationID = "legacy-card-update"
	request.IfNoneMatch, request.IfMatch = false, expectedRevision
	updated, err := service.SaveProjectCard(ctx, "actor", space, request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, datatug.NewCreatedAt(now), updated.Card.CreatedAt)
	assetAssert.NotEqual(t, expectedRevision, updated.Revision)
	_, _, stored := storedSharedCard(t, service, space, request.ProjectID, request.Card.ID)
	assetAssert.Equal(t, updated.Card, stored)
	now = now.Add(time.Hour)
	retry, err := service.SaveProjectCard(ctx, "actor", space, request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, updated, retry)
}

func TestSharedCardCreationMetadataCannotExceedAssetCapacity(t *testing.T) {
	service, request, space := cardFixture(t)
	service.now = func() time.Time { return time.Date(2026, 10, 25, 20, 0, 0, 123456789, time.UTC) }
	request.Card.Parameters[0].DefaultValue = ""
	base, err := json.Marshal(request.Card)
	assetAssert.NoError(t, err)
	request.Card.Parameters[0].DefaultValue = strings.Repeat("x", dalgostore.MaxProjectAssetBytes-len(base)-1)
	body, err := json.Marshal(request.Card)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, dalgostore.MaxProjectAssetBytes-1, len(body))
	assetAssert.NoError(t, request.Validate())
	result, err := service.SaveProjectCard(context.Background(), "actor", space, request)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	assetAssert.Equal(t, dto.SaveCardResponse{}, result)
	_, err = service.ReadProjectCard(context.Background(), "actor", space, request.ProjectID, "demo", request.Card.ID)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	assetAssert.NoError(t, service.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		id := models4datatug.DetectiveProjectScopeKey("asset-operation", "actor", request.OperationID)
		r, _, e := readDetectiveDocument(ctx, tx, space, request.ProjectID, projectAssetReceipts, id)
		if e != nil {
			return e
		}
		if r.Exists() {
			t.Fatal("oversized stamped Card retained a successful receipt")
		}
		return nil
	}))
}

func TestSharedCardCreatedAtTransactionRollbackAndRetryIntent(t *testing.T) {
	for _, mode := range []string{"receipt-rollback", "transaction-retry"} {
		t.Run(mode, func(t *testing.T) {
			service, request, space := cardFixture(t)
			now := time.Date(2026, 10, 25, 20, 0, 0, 123456789, time.UTC)
			service.now = func() time.Time { return now }
			originalDB := service.project.db
			expected := datatug.NewCreatedAt(now)
			if mode == "receipt-rollback" {
				service.project.db = assetOrderDB{DB: originalDB, failReceipt: true}
				failed, err := service.SaveProjectCard(context.Background(), "actor", space, request)
				assetAssert.Error(t, err)
				assetAssert.Equal(t, dto.SaveCardResponse{}, failed)
				now = now.Add(time.Hour)
				expected = datatug.NewCreatedAt(now)
				service.project.db = assetOrderDB{DB: originalDB}
			} else {
				// Reuse the real memory DAL transaction harness: the first attempt stages
				// both writes and is rolled back; the second attempt reruns all authority
				// and CAS reads with the same original client request fingerprint.
				service.project.db = retryPlanDB{DB: originalDB, between: func() { now = now.Add(time.Hour) }}
			}
			saved, err := service.SaveProjectCard(context.Background(), "actor", space, request)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, expected, saved.Card.CreatedAt)
			_, _, stored := storedSharedCard(t, service, space, request.ProjectID, request.Card.ID)
			assetAssert.Equal(t, saved.Card, stored)
			service.project.db = originalDB
			now = now.Add(time.Hour)
			replay, err := service.SaveProjectCard(context.Background(), "actor", space, request)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, saved, replay)
		})
	}
}
