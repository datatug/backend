package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

type watchPaidReadFault struct {
	dal.ReadTransaction
	key     string
	failure error
}

func (tx watchPaidReadFault) Get(ctx context.Context, row record.Record) error {
	if row.Key().String() == tx.key {
		return tx.failure
	}
	return tx.ReadTransaction.Get(ctx, row)
}
func TestCloudWatchPaidEvidencePreservesTransientFailureAndConfirmedFree(t *testing.T) {
	for _, scenario := range []string{"paid", "expired", "missing-owner", "missing-plan", "transient"} {
		t.Run(scenario, func(t *testing.T) {
			db, project, _ := paidCreateFixture(t)
			at := sharedTestTime
			service := &CloudWatchService{detective: &DetectiveService{project: project}, now: func() time.Time { return at }}
			if scenario == "expired" {
				at = at.Add(48 * time.Hour)
			}
			if scenario == "missing-owner" || scenario == "missing-plan" {
				key := planOwnerTestKey()
				if scenario == "missing-plan" {
					key = models4datatug.NewCurrentPlanKey("personal-1")
				}
				if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, key) }); err != nil {
					t.Fatal(err)
				}
			}
			failure := errors.New("paid evidence storage unavailable")
			err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				if scenario == "transient" {
					tx = watchPaidReadFault{tx, models4datatug.NewCurrentPlanKey("personal-1").String(), failure}
				}
				paid, e := service.watchPaidAccount(ctx, tx, "personal-1")
				if scenario == "transient" {
					if !errors.Is(e, failure) {
						t.Fatalf("operational error was converted to free: %v", e)
					}
					return nil
				}
				if e != nil || paid != (scenario == "paid") {
					t.Fatalf("scenario%s paid%v error%v", scenario, paid, e)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
