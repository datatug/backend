//go:build integration

package facade4datatug

import (
	"context"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/dalgo2firestore"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"google.golang.org/api/option"
)

// Consume the test-owned emulator only; never create a listener or use ADC.
func TestCheckSummaryFirestoreAtomicReplayQuotaAndExpiry(t *testing.T) {
	_, _, projectID, ctx, s, ref := detectiveAIFirestoreFixture(t)
	now := s.now().UTC()
	r := models4datatug.CheckSummaryRequest{SchemaVersion: models4datatug.CheckSummarySchema, SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: summaryOperation(now, 1), ExecutedAt: now, Checks: []models4datatug.ReportedCheckResult{{CheckID: "validate-invoice-list", CheckVersion: 1, ExecutionStatus: "completed", Outcome: "pass"}}}
	base := s.project.db
	// A final quota write failure must roll back the summary and receipt too.
	s.project.db = summaryFaultDB{DB: base, failWrite: 3}
	out, e := s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.Error(t, e)
	assetAssert.Equal(t, models4datatug.CheckSummary{}, out)
	s.project.db = base
	start := make(chan struct{})
	results := make(chan models4datatug.CheckSummary, 2)
	failures := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := s.ReportCheckSummary(ctx, "actor", r)
			results <- got
			failures <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(failures)
	for err := range failures {
		assetAssert.NoError(t, err)
	}
	var first models4datatug.CheckSummary
	for got := range results {
		if first.SummaryID == "" {
			first = got
		} else {
			assetAssert.Equal(t, first, got)
		}
	}
	var quota checkSummaryQuota
	qr := record.NewRecordWithData(models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.CheckSummaryQuotaCollection, now.Format("2006-01-02")), &quota)
	assetAssert.NoError(t, base.Get(ctx, qr))
	assetAssert.Equal(t, 1, quota.Count)
	second, e := firestore.NewClient(ctx, projectID, option.WithoutAuthentication())
	assetAssert.NoError(t, e)
	defer func() { _ = second.Close() }()
	project := *s.project
	project.db = dalgo2firestore.NewDatabase("(default)", second)
	reopened, e := NewDetectiveService(&project, nil)
	assetAssert.NoError(t, e)
	got, e := summaryRead(ctx, reopened, r, first.SummaryID)
	assetAssert.NoError(t, e)
	assetAssert.Equal(t, first, got)
	// Native Firestore checks current existence while retaining reported history.
	assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rec, doc, err := readDetectiveDocument(ctx, tx, r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, r.Checks[0].CheckID)
		if err != nil {
			return err
		}
		var check detective.Check
		if err = readDetectiveTyped(ctx, tx, r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, r.Checks[0].CheckID, &check); err != nil {
			return err
		}
		check.Version++
		return writeDetectiveDocument(ctx, tx, rec, doc, r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, check.ID, int64(check.Version), check, now)
	}))
	_, e = summaryRead(ctx, reopened, r, first.SummaryID)
	assetAssert.NoError(t, e)
	reopened.now = func() time.Time { return first.ExpiresAt }
	_, e = summaryRead(ctx, reopened, r, first.SummaryID)
	assetAssert.ErrorIs(t, e, ErrDetectiveUnauthorized)
	n, e := reopened.DeleteExpiredCheckSummaries(ctx, "actor", r.SpaceID, r.Project, 100)
	assetAssert.NoError(t, e)
	assetAssert.Equal(t, 3, n)
	// The physical records are absent, not merely hidden by read-time expiry.
	for _, key := range []*record.Key{models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.CheckSummariesCollection, first.SummaryID), models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.CheckSummaryReceiptsCollection, checkSummaryReceiptID("actor", r.OperationID))} {
		err := base.Get(ctx, record.NewRecordWithData(key, new(checkSummaryQuota)))
		if !record.IsNotFound(err) {
			t.Fatalf("expired record survived cleanup: %v", err)
		}
	}
	r.ExecutedAt = first.ExpiresAt
	r.Checks[0].CheckVersion++
	_, e = reopened.ReportCheckSummary(ctx, "actor", r)
	assetAssert.ErrorIs(t, e, ErrDetectiveInvalid)
}
