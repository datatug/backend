//go:build integration

package facade4datatug

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

// This proves SDK storage serialization, atomic CAS/audit and wall-clock
// expiry against an owned emulator. Identity ports remain unit fixtures; the
// host's separate real SDK/cohort journey supplies decision-auth evidence.
func TestAccessControlFirestoreAtomicDecisionsAndRealExpiry(t *testing.T) {
	db, client, ctx, _ := paidFirestore(t)
	_, _, options := paidCreateFixtureWithDB(t, db)
	options.ContactLinks = sharedProjectQueryOwnerLinks()
	project, err := NewPaidSharedProjectService(db, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return sharedTestTime }, options)
	if err != nil {
		t.Fatal(err)
	}
	f := newAccessUnitFixtureWithProject(t, db, project)
	f.at = time.Now().UTC()
	f.service.options.Project.now = time.Now
	f.owner.ValidUntil, f.sam.ValidUntil = f.at.Add(time.Hour), f.at.Add(time.Hour)
	f.owner.Decision.AuthTime, f.owner.Decision.ValidUntil = f.at, f.at.Add(5*time.Minute)
	f.protect(t, 0)
	first := f.request(t, "")
	refused := f.decide(t, f.owner, first, dataaccess.Refused)
	command := f.requestCommand()
	command.Request.PriorGrant = refused.Grant.ID
	command.Request.ExpiresAt = time.Now().UTC().Add(30 * time.Second)
	again, err := f.service.RequestAccess(ctx, f.sam, command)
	if err != nil {
		t.Fatal(err)
	}
	decision := AccessDecisionCommand{AccessProjectScope: f.scope.AccessProjectScope, GrantID: again.Grant.ID, ExpectedRevision: 1}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() {
			_, e := f.service.DecideAccess(ctx, f.owner, decision, dataaccess.Approved)
			results <- e
		})
	}
	wg.Wait()
	close(results)
	wins, conflicts := 0, 0
	for e := range results {
		if e == nil {
			wins++
		} else if errors.Is(e, ErrAccessControlConflict) {
			conflicts++
		} else {
			t.Fatal(e)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("CAS wins=%d conflicts=%d", wins, conflicts)
	}
	resolved, err := f.service.ResolveAccess(ctx, f.sam, f.scope)
	if err != nil || len(resolved.Grants) != 1 || resolved.ValidUntil.After(again.Grant.ExpiresAt) {
		t.Fatalf("approved: %+v %v", resolved, err)
	}
	f.decide(t, f.sam, AccessGrantView{Grant: resolved.Grants[0]}, dataaccess.Revoked)
	command.Request.PriorGrant = again.Grant.ID
	command.Request.ExpiresAt = time.Now().UTC().Add(2 * time.Second)
	short, err := f.service.RequestAccess(ctx, f.sam, command)
	if err != nil {
		t.Fatal(err)
	}
	approved := f.decide(t, f.owner, short, dataaccess.Approved)
	timer := time.NewTimer(time.Until(approved.Grant.ExpiresAt) + 25*time.Millisecond)
	t.Cleanup(func() { timer.Stop() })
	<-timer.C
	resolved, err = f.service.ResolveAccess(ctx, f.sam, f.scope)
	if err != nil || len(resolved.Grants) != 0 {
		t.Fatalf("wall-clock expiry: %+v %v", resolved, err)
	}
	r, stored := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, approved.Grant.ID)
	if err = db.Get(ctx, r); err != nil || stored.DecodeGrant() != nil || stored.Grant.State != dataaccess.Approved || stored.Grant.Revision != 2 {
		t.Fatalf("stored grant changed on expiry: %+v %v", stored, err)
	}
	// The losing CAS must not leave a phantom revision or event behind.
	events, err := client.Collection("spaces/" + f.scope.SpaceID + "/ext/datatug/accessEvents").Documents(ctx).GetAll()
	if err != nil || len(events) != 8 {
		t.Fatalf("atomic audit rows=%d err=%v", len(events), err)
	}
	if err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := f.service.loadGrant(ctx, tx, f.sam, f.scope.AccessProjectScope, again.Grant.ID)
		return e
	}); err != nil {
		t.Fatalf("Firestore contract roundtrip: %v", err)
	}
}
