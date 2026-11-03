package facade4datatug_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

func dispatchOp(actor string, ref m.TeamProjectRef, operation string, write bool) m.SpaceAccessOperation {
	return m.SpaceAccessOperation{ActorID: actor, ProjectRef: ref, SourceID: "dispatch_residual_source", OperationID: operation, RequestDigest: strings.Repeat("a", 64), RequiresWrite: write}
}

func dispatchUnmanagedFixture(t *testing.T) (*testsupport4datatug.ProtectedProject, m.TeamProjectRef) {
	t.Helper()
	fixture := cmdGuardNewFixture(t)
	ref := grantProjectRef(fixture)
	evalGuardMutateProject(t, fixture.DB, ref, func(p *m.SharedLinkedProject) { p.ConnectionCatalog = "" })
	return fixture, ref
}

func TestSpaceAccessGuardCoverageDispatchResidual(t *testing.T) {
	ctx := context.Background()

	t.Run("unmanaged_write_verification_success_and_fault", func(t *testing.T) {
		fixture, ref := dispatchUnmanagedFixture(t)
		op := dispatchOp(testsupport4datatug.OwnerUID, ref, "unmanaged_write_success", true)
		ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || ticket.Fenced {
			t.Fatalf("unmanaged write issue = %+v %v, want unfenced success", ticket, err)
		}
		sentinel := errors.New("query write verification sentinel")
		err = facade4datatug.GuardRunWithQueryWriteVerifyFault(t, sentinel, func() error {
			op := dispatchOp(testsupport4datatug.OwnerUID, ref, "unmanaged_write_fault", true)
			_, e := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
			return e
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("unmanaged write verify fault = %v, want sentinel", err)
		}
	})

	t.Run("managed_state_read_fault", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_state_fault_grant")
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "spaceGrantCommands", "authority", 2
		op := dispatchOp(testsupport4datatug.OwnerUID, ref, "dispatch_state_read_fault", false)
		if _, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op); !errors.Is(err, db.fault) {
			t.Fatalf("dispatch state read fault = %T %v, want injected", err, err)
		}
	})

	t.Run("managed_root_proof_fault", func(t *testing.T) {
		fixture, team := cmdGuardNativeTeam(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_root_fault_grant")
		if err := fixture.Service.DrainSpaceAccessEvents(ctx, testsupport4datatug.OwnerUID, ref); err != nil {
			t.Fatal(err)
		}
		authority := &eventGuardRootAuthority{delegate: eventGuardHostRootAuthority()}
		sentinel := errors.New("dispatch root proof sentinel")
		authority.read = func(ctx context.Context, tx dal.ReadSession, spaceID coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
			if authority.reads > 1 {
				return contract4spaceus.RootSpaceLifecycleSnapshot{}, sentinel
			}
			return authority.delegate.ReadRootSpaceLifecycleInSession(ctx, tx, spaceID)
		}
		if err := fixture.Service.ConfigureRootSpaceLifecycle(authority); err != nil {
			t.Fatal(err)
		}
		op := dispatchOp(testsupport4datatug.OwnerUID, ref, "dispatch_root_proof_fault", false)
		if _, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op); !errors.Is(err, sentinel) {
			t.Fatalf("dispatch root proof fault = %v, want sentinel", err)
		}
	})

	t.Run("managed_funding_fault", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_funding_fault_grant")
		if err := fixture.Service.DrainSpaceAccessEvents(ctx, testsupport4datatug.OwnerUID, ref); err != nil {
			t.Fatal(err)
		}
		// Make the managed project non-cloud so funding (not the cloud write
		// verifier) is the branch that re-reads the linked admission.
		evalGuardMutateProject(t, fixture.DB, ref, func(p *m.SharedLinkedProject) { p.ConnectionCatalog = "" })
		admissionRecord, _ := m.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "projectAdmissions", ref.ProjectID, 0
		_ = admissionRecord
		op := dispatchOp(testsupport4datatug.OwnerUID, ref, "dispatch_funding_fault", false)
		if _, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op); err == nil {
			t.Fatal("dispatch funding read fault was ignored")
		} else {
			cmdGuardRequireCode(t, err, "entitlement_unavailable")
		}
	})

	t.Run("ticket_read_and_write_faults", func(t *testing.T) {
		db := &cmdGuardFaultDB{DB: sneatcoretesting.NewMemoryDB()}
		fixture, team := cmdGuardNativeTeamWithDB(t, db)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_ticket_fault_grant")
		op := dispatchOp(testsupport4datatug.OwnerUID, ref, "dispatch_ticket_read_fault", false)
		first, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || !first.Fenced {
			t.Fatalf("ticket seed = %+v %v", first, err)
		}
		db.failDispatchRead = true
		if _, err = fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op); err == nil {
			t.Fatal("dispatch ticket read fault was ignored")
		}
		db.failDispatchRead = false
		db.failDispatchWrite = true
		op2 := dispatchOp(testsupport4datatug.OwnerUID, ref, "dispatch_ticket_write_fault", false)
		if _, err = fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op2); err == nil {
			t.Fatal("dispatch ticket write fault was ignored")
		}
		db.failDispatchWrite = false
		if evalGuardRecordExists(t, fixture.DB, ref, "spaceGrantCommands", "dispatch_"+m.SpaceAccessIdentity("dispatch", op2.ActorID, ref.SpaceID, ref.ProjectID, op2.SourceID, op2.OperationID)) {
			t.Fatal("failed ticket write persisted a ticket")
		}
	})

	t.Run("unfenced_operation_with_fenced_ticket_is_conflict", func(t *testing.T) {
		fixture, ref := dispatchUnmanagedFixture(t)
		op := dispatchOp(testsupport4datatug.OwnerUID, ref, "dispatch_unfenced_consume", false)
		ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || ticket.Fenced {
			t.Fatalf("unmanaged issue = %+v %v", ticket, err)
		}
		err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, m.SpaceAccessDispatchTicket{Fenced: true, ID: "some_ticket"})
		cmdGuardRequireCode(t, err, "conflict")
	})

	t.Run("consume_state_read_and_set_faults", func(t *testing.T) {
		fixture, team, db := cmdGuardNativeTeamWithFault(t)
		ref := grantProjectRef(fixture)
		changeSpaceGrant(t, fixture, testsupport4datatug.OwnerUID, team.ID, []string{"viewer"}, m.SpaceAccessSetRoles, "dispatch_consume_fault_grant")
		op := dispatchOp(testsupport4datatug.OwnerUID, ref, "dispatch_consume_fault", false)
		ticket, err := fixture.Service.IssueSpaceAccessDispatchTicket(ctx, op)
		if err != nil || !ticket.Fenced {
			t.Fatalf("consume ticket seed = %+v %v", ticket, err)
		}
		beforeRevision, _ := grantAuthorityRevision(t, fixture.DB, ref)
		db.readArmed, db.readCollect, db.readID, db.readAfter = true, "spaceGrantCommands", "authority", 2
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); !errors.Is(err, db.fault) {
			t.Fatalf("consume state read fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if stored := cmdGuardReadDispatch(t, fixture.DB, ref, ticket.ID); stored.Consumed {
			t.Fatal("failed state-read consume marked the ticket consumed")
		}
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != beforeRevision {
			t.Fatalf("failed state-read consume changed revision %d -> %d", beforeRevision, after)
		}
		db.writeArmed, db.writeCollect, db.writeID = true, "spaceGrantCommands", "authority"
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); !errors.Is(err, db.fault) {
			t.Fatalf("consume state set fault = %T %v, want injected", err, err)
		}
		db.evalGuardClear()
		if stored := cmdGuardReadDispatch(t, fixture.DB, ref, ticket.ID); stored.Consumed {
			t.Fatal("failed state-set consume marked the ticket consumed")
		}
		if after, _ := grantAuthorityRevision(t, fixture.DB, ref); after != beforeRevision {
			t.Fatalf("failed state-set consume changed revision %d -> %d", beforeRevision, after)
		}
		if err = fixture.Service.ConsumeSpaceAccessDispatchTicket(ctx, op, ticket); err != nil {
			t.Fatalf("consume retry: %v", err)
		}
		if stored := cmdGuardReadDispatch(t, fixture.DB, ref, ticket.ID); !stored.Consumed {
			t.Fatal("consume retry did not persist the consumed flag")
		}
	})
	_ = time.Now
	_ = dbmodels.StatusActive
}
