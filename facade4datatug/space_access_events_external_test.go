package facade4datatug_test

import (
	"context"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/contactus/backend/contactusext"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dto4contactus"
	"github.com/sneat-co/contactus/backend/facade4contactus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	eventdal "github.com/sneat-co/sneat-ext-contracts/contactus/dal4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"strconv"
	"testing"
	"time"
)

func TestNativeSpaceAuthorityEventCrashRetryAndSuppression(t *testing.T) {
	_ = contactusext.Extension()
	f := testsupport4datatug.NewProtectedProject(t)
	teams := testsupport4datatug.CreateNativeBusinessSpaces(t, f.DB, testsupport4datatug.OwnerUID, testsupport4datatug.MemberUID)
	team := teams[0]
	ref := grantProjectRef(f)
	grant := changeSpaceGrant(t, f, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "event_initial_grant")
	ctx := context.Background()
	owner := facade.NewContextWithUserID(facade.WithSneatDB(ctx, f.DB), testsupport4datatug.OwnerUID)
	member := facade.NewContextWithUserID(facade.WithSneatDB(ctx, f.DB), testsupport4datatug.MemberUID)
	target := dto4contactus.ContactRequest{SpaceRequest: dto4spaceus.SpaceRequest{SpaceID: coretypes.SpaceID(team.ID)}, ContactID: team.MemberContactID}
	if err := facade4contactus.ArchiveContact(member, target); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err == nil {
		t.Fatal("native leave retained content")
	}
	if err := facade4contactus.EnsureSpaceMember(owner, dto4contactus.EnsureSpaceMemberRequest{ContactRequest: target, UserID: testsupport4datatug.MemberUID, Authorisation: dto4contactus.SpaceMembershipByManager, RequestID: "event_rejoin"}); err != nil {
		t.Fatal(err)
	}
	contact := dal4contactus.NewContactEntry(coretypes.SpaceID(team.ID), team.MemberContactID)
	if err := f.DB.Get(ctx, contact.Record); err != nil {
		t.Fatal(err)
	}
	event := contract4contactus.ContactAuthorityEvent{V: 1, SpaceID: team.ID, ContactID: team.MemberContactID, UserID: testsupport4datatug.MemberUID, MembershipGeneration: contact.Data.MembershipGeneration, BindingGeneration: contact.Data.BindingGeneration, Status: "active", Member: true, ObservedAt: time.Now().UTC()}
	// The native producer (ArchiveContact/EnsureSpaceMember) must have written
	// this immutable event in the contact mutation's own transaction. The test
	// deliberately does not insert a consumer fixture here.
	er, err := eventdal.NewAuthorityEventRecord(event)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.DB.Get(ctx, er); err != nil {
		t.Fatalf("native producer authority event missing: %v", err)
	}
	produced, ok := er.Data().(*contract4contactus.ContactAuthorityEvent)
	if !ok || produced.ID() != event.ID() || produced.MembershipGeneration != contact.Data.MembershipGeneration || produced.BindingGeneration != contact.Data.BindingGeneration {
		t.Fatalf("native producer event mismatch: %+v", produced)
	}
	// Historical archive events cannot occupy a first page and starve this
	// current join: delivery uses its exact native tuple event ID.
	if err = f.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 0; i < 405; i++ {
			historical := event
			historical.MembershipGeneration = fmt.Sprintf("%032x", i+1)
			historical.Status = "archived"
			historical.Member = false
			r, e := eventdal.NewAuthorityEventRecord(historical)
			if e != nil {
				return e
			}
			if e = tx.Set(ctx, r); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Crash point: idempotent product admission committed, acknowledgement absent.
	if state, e := f.Service.AdmitSpaceAccess(member, testsupport4datatug.MemberUID, ref, team.ID); e != nil || state != "admitted" {
		t.Fatalf("admission %s %v", state, e)
	}
	ackID := m.SpaceAccessIdentity("authority_event", event.ID(), strconv.FormatInt(grant.Generation, 10))
	var ack struct {
		EventID, AdmissionIdentity, State string
		GrantGeneration                   int64
	}
	ar := m.NewSpaceAccessRecord(ref.SpaceID, ref.ProjectID, "spaceGrantCommands", ackID, &ack)
	if f.DB.Get(ctx, ar) == nil {
		t.Fatal("admission prematurely acknowledged event")
	}
	if _, err = f.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err != nil {
		t.Fatal("ordinary read failed to drain event", err)
	}
	if err = f.DB.Get(ctx, ar); err != nil || ack.EventID != event.ID() || ack.State != "admitted" || ack.AdmissionIdentity == "" {
		t.Fatalf("postcommit acknowledgement %+v %v", ack, err)
	}
	req := m.SpaceAccessRequest{ProjectRef: ref, Intent: m.SpaceAccessUnlinkContact, ContactRef: &m.SpaceAccessContactRef{SpaceID: team.ID, ContactID: team.MemberContactID}}
	preview, err := f.Service.PreviewSpaceAccess(owner, testsupport4datatug.OwnerUID, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Service.CommitSpaceAccess(owner, testsupport4datatug.OwnerUID, ref, preview.PreviewID, "event_suppress"); err != nil {
		t.Fatal(err)
	}
	if err = f.Service.DrainSpaceAccessEvents(ctx, testsupport4datatug.MemberUID, ref); err != nil {
		t.Fatal(err)
	}
	if _, err = f.Service.ReadSharedProjectSummary(ctx, testsupport4datatug.MemberUID, ref.SpaceID, ref.ProjectID); err == nil {
		t.Fatal("event replay restored explicit suppression")
	}
}
