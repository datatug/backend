// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
)

// stringIDQueries refuses, as Firestore's query reader does, a scan whose row
// prototype leaves its document ID kind undeclared.
type stringIDQueries struct{ dal.DB }

func (q stringIDQueries) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if structured, ok := query.(dal.StructuredQuery); !ok || structured.IntoRecord().Key().IDKind != reflect.String {
		return nil, errors.New("failed to convert firestore document ID: id kind is 0")
	}
	return q.DB.ExecuteQueryToRecordsReader(ctx, query)
}

// AC: join-owner-quota. A brand-new Pro owner has no quota record: the
// read-only paths answer from the complete inventory without writing it, and
// the join seeds it. The inventory's scans used to fail on Firestore, so the
// friend got a 503 and never saw the Join button.
func TestCloudProjectUnseededOwnerQuotaAnswersFromTheInventory(t *testing.T) {
	f := newCloudFixture(t)
	inventory, err := NewDALProtectedProjectInventory(stringIDQueries{f.db})
	if err != nil {
		t.Fatal(err)
	}
	f.service.sharing.inventory = inventory
	f.seedPro(cloudOwner, f.now.Add(24*time.Hour), nil)
	invite := f.invite(cloudOwner, "viewer")
	if got := f.eligibility(cloudFriend, invite, invite.Pin); !got.Allowed || got.Basis != models4datatug.CloudJoinBasisOwnerQuota {
		t.Fatalf("join_eligibility = %+v", got)
	}
	if access := f.access(cloudOwner); len(access.Pending) != 1 || access.Pending[0].WouldJoin != "allowed" {
		t.Fatalf("project_access = %+v", access)
	}
	if f.quota(cloudOwner) != nil {
		t.Fatal("a read-only path wrote the owner's quota")
	}
	if _, err := f.join(cloudFriend, invite); err != nil {
		t.Fatalf("join: %v", err)
	}
	if quota := f.quota(cloudOwner); quota == nil || quota.Allocated != 1 {
		t.Fatalf("owner quota after join = %+v", quota)
	}
}
