//go:build integration

package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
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

	t.Run("exact snapshot SDK roundtrip and atomic generation", func(t *testing.T) {
		// This subtest stays inside the existing CI-selected emulator test. Its
		// native identity port is still a controlled fixture, not source attestation.
		enableHostedExact(t, f)
		enter := exactHostedCommand(f, 1)
		payload := exactHostedJSON(t, f, 1, "C")
		if _, e := f.service.SetExactAccessProtection(ctx, f.owner, enter, 0, payload); e != nil {
			t.Fatalf("exact owner entry: %v", e)
		}
		record, hydrated := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, exactHostedBinding(f).Connection.ID)
		retained := hydrated
		if retained.ExactRead != nil {
			t.Fatal("fresh domain pointer unexpectedly had a capsule")
		}
		if e := db.Get(ctx, record); e != nil {
			t.Fatalf("SDK exact hydration: %v", e)
		}
		capsule := retained.ExactRead
		if capsule == nil || capsule.Version != 1 || capsule.Generation != 1 || capsule.CoarseRevision != 2 || capsule.WriterRevision != 1 || capsule.SnapshotJSON == nil || *capsule.SnapshotJSON != payload || retained.Protection.ReadPosture != dataaccess.ReadExact || retained.Protection.Revision != 2 {
			t.Fatal("SDK did not hydrate the returned domain pointer with the complete exact capsule")
		}
		rawDoc := client.Doc("spaces/" + f.scope.SpaceID + "/ext/datatug/accessProtections/" + exactHostedBinding(f).Connection.ID)
		before, e := rawDoc.Get(ctx)
		if e != nil {
			t.Fatalf("raw SDK exact read: %v", e)
		}
		private, ok := before.Data()["exactRead"].(map[string]any)
		if !ok || private["version"] != int64(1) || private["generation"] != int64(1) || private["coarseRevision"] != int64(2) || private["writerRevision"] != int64(1) || private["snapshotJSON"] != payload {
			t.Fatal("raw SDK private capsule fields/tags differ from the closed record shape")
		}
		resolved, snapshot, generation, e := f.service.ResolveAccessWithExactSnapshot(ctx, f.sam, f.scope)
		if e != nil || snapshot == nil || generation != 1 || resolved.ExactRead == nil || !reflect.DeepEqual(resolved.ExactRead.Baseline, []dataaccess.ObjectRef{{Namespace: "main", Name: "A"}}) {
			t.Fatalf("fresh exact projection failed: %v", e)
		}
		view, e := f.service.ReadAccessProtection(ctx, f.sam, f.scope)
		if e != nil {
			t.Fatalf("public exact view: %v", e)
		}
		for _, public := range []any{retained, view, resolved} {
			body, marshalErr := json.Marshal(public)
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			for _, hidden := range []string{"snapshotJSON", "coarseRevision", "writerRevision", "generation", "denials", `"C"`} {
				if strings.Contains(string(body), hidden) {
					t.Fatal("private exact storage facts escaped public/domain JSON")
				}
			}
		}
		legacy := exactHostedCommand(f, 2)
		legacy.ReadPosture = dataaccess.ReadAll
		if _, e = f.service.SetAccessProtection(ctx, f.owner, legacy); !errors.Is(e, ErrAccessControlDenied) {
			t.Fatalf("generic coarse overwrite was not refused: %v", e)
		}
		after, e := rawDoc.Get(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if !reflect.DeepEqual(before.Data(), after.Data()) || !before.UpdateTime.Equal(after.UpdateTime) {
			t.Fatal("refused coarse overwrite changed the raw SDK record")
		}
		update := exactHostedCommand(f, 2)
		if _, e = f.service.SetExactAccessProtection(ctx, f.owner, update, 1, exactHostedJSON(t, f, 2, "B")); e != nil {
			t.Fatalf("atomic private generation update: %v", e)
		}
		freshRecord, fresh := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, exactHostedBinding(f).Connection.ID)
		if e = db.Get(ctx, freshRecord); e != nil {
			t.Fatal(e)
		}
		if fresh.ExactRead == nil || fresh.ExactRead.Generation != 2 || fresh.ExactRead.CoarseRevision != 2 || fresh.Protection.Revision != 2 {
			t.Fatal("private generation update changed or detached the coarse binding")
		}
		_, _, generation, e = f.service.ResolveAccessWithExactSnapshot(ctx, f.sam, f.scope)
		if e != nil || generation != 2 {
			t.Fatalf("fresh private generation was not resolved: %v", e)
		}
		stable, e := rawDoc.Get(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.service.SetExactAccessProtection(ctx, f.owner, update, 1, exactHostedJSON(t, f, 3, "C")); !errors.Is(e, ErrAccessControlConflict) {
			t.Fatalf("stale private generation CAS was not refused: %v", e)
		}
		unchanged, e := rawDoc.Get(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if !reflect.DeepEqual(stable.Data(), unchanged.Data()) || !stable.UpdateTime.Equal(unchanged.UpdateTime) {
			t.Fatal("stale generation CAS changed the raw SDK record")
		}
		audit, e := client.Collection("spaces/" + f.scope.SpaceID + "/ext/datatug/accessEvents").Documents(ctx).GetAll()
		if e != nil || len(audit) != len(events)+2 {
			t.Fatalf("exact atomic audit count=%d expected=%d err=%v", len(audit), len(events)+2, e)
		}

		// Full tx.Set replacement must remove the omitempty capsule on owner exit,
		// not leave a stale private map merged into an otherwise legacy record.
		exit := exactHostedCommand(f, 2)
		exit.ReadPosture = dataaccess.ReadNone
		if _, e = f.service.SetExactAccessProtection(ctx, f.owner, exit, 2, ""); e != nil {
			t.Fatalf("owner exact exit: %v", e)
		}
		legacyRaw, e := rawDoc.Get(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if _, present := legacyRaw.Data()["exactRead"]; present {
			t.Fatal("SDK full replacement retained the exact capsule after legacy exit")
		}
		legacyRecord, legacyDomain := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, exactHostedBinding(f).Connection.ID)
		if e = db.Get(ctx, legacyRecord); e != nil {
			t.Fatal(e)
		}
		if legacyDomain.ExactRead != nil || legacyDomain.Protection.ReadPosture != dataaccess.ReadNone || legacyDomain.Protection.Revision != 3 {
			t.Fatal("legacy exit left an incoherent SDK protection")
		}
		if _, e = f.service.SetExactAccessProtection(ctx, f.owner, exactHostedCommand(f, 3), 0, exactHostedJSON(t, f, 1, "C")); e != nil {
			t.Fatalf("owner exact reentry: %v", e)
		}
		reentryRecord, reentry := models4datatug.NewAccessProtectionRecord(f.scope.SpaceID, exactHostedBinding(f).Connection.ID)
		if e = db.Get(ctx, reentryRecord); e != nil {
			t.Fatal(e)
		}
		if reentry.ExactRead == nil || reentry.ExactRead.Generation != 1 || reentry.ExactRead.CoarseRevision != 4 || reentry.Protection.Revision != fresh.Protection.Revision+2 {
			t.Fatal("exact reentry reused the old generation/coarse latch identity")
		}
		reentryRaw, e := rawDoc.Get(ctx)
		if e != nil {
			t.Fatal(e)
		}
		reentryPrivate, ok := reentryRaw.Data()["exactRead"].(map[string]any)
		if !ok || reentryPrivate["generation"] != int64(1) || reentryPrivate["coarseRevision"] != int64(4) {
			t.Fatal("raw SDK reentry capsule has the wrong latch identity")
		}
		finalAudit, e := client.Collection("spaces/" + f.scope.SpaceID + "/ext/datatug/accessEvents").Documents(ctx).GetAll()
		if e != nil || len(finalAudit) != len(events)+4 {
			t.Fatalf("owner exit/reentry audit count=%d expected=%d err=%v", len(finalAudit), len(events)+4, e)
		}
	})

}
