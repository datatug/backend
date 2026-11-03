// Copyright 2026 Sneat.co

// Test-only bridges. These files are compiled only into the package's test
// binary; they export the narrow private contracts external native fixtures
// need without widening production API. They never construct authority or a
// positive snapshot; callers must supply a real service and request, and the
// bridges derive state through the production readers.
package facade4datatug

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/linkage/facade4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contract4contactus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

// GuardCommandSnapshot is the test-only facade over one private command
// snapshot produced by the real reader.
type GuardCommandSnapshot struct {
	snap  *spaceAccessSnapshot
	actor string
}

// GuardReadCommandSnapshot runs the real private snapshot reader inside a
// read-only transaction. A nil service is passed through on purpose so the
// defensive service guard can be exercised.
func GuardReadCommandSnapshot(db dal.DB, service *SharedProjectService, actor string, req m.SpaceAccessRequest) (*GuardCommandSnapshot, error) {
	var out *GuardCommandSnapshot
	err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		snap, e := service.readSpaceAccessSnapshot(ctx, tx, actor, req)
		if e != nil {
			return e
		}
		out = &GuardCommandSnapshot{snap: snap, actor: actor}
		return nil
	})
	return out, err
}

func (g *GuardCommandSnapshot) Ref() contract4linkage.RelationshipEntityRef { return g.snap.Ref }

func (g *GuardCommandSnapshot) Request() m.SpaceAccessRequest { return g.snap.Request }

func (g *GuardCommandSnapshot) Roles() []string { return g.snap.Roles }

func (g *GuardCommandSnapshot) SetRoles(roles []string) { g.snap.Roles = roles }

func (g *GuardCommandSnapshot) Actor() string { return g.actor }

func (g *GuardCommandSnapshot) SetActor(actor string) { g.actor = actor }

func (g *GuardCommandSnapshot) OrphanReduction() bool { return g.snap.OrphanReduction }

func (g *GuardCommandSnapshot) SetOrphanReduction(v bool) { g.snap.OrphanReduction = v }

func (g *GuardCommandSnapshot) Graph() contract4linkage.WithRelatedAndIDs {
	return g.snap.Project.WithRelatedAndIDs
}

func (g *GuardCommandSnapshot) SetGraph(graph contract4linkage.WithRelatedAndIDs) {
	g.snap.Project.WithRelatedAndIDs = graph
}

// AuthorizeRelationshipMutation invokes the production policy with the current
// snapshot and actor. The transaction is unused by that production method.
func (g *GuardCommandSnapshot) AuthorizeRelationshipMutation(batch contract4linkage.RelationshipMutationBatch) error {
	return (authorizedSpaceMutation{Snapshot: g.snap, Actor: g.actor}).AuthorizeRelationshipMutation(context.Background(), nil, batch)
}

// GuardAdmitSpaceAccessEvent exposes the private event admission entry point.
func GuardAdmitSpaceAccessEvent(ctx facade.ContextWithUser, service *SharedProjectService, actor string, project m.TeamProjectRef, space string, event *contract4contactus.ContactAuthorityEvent, generation int64) (string, error) {
	return service.admitSpaceAccessEvent(ctx, actor, project, space, event, generation)
}

// GuardContactCommitPlanConflict derives a real readmit snapshot, prepares the
// real enrollment, then removes exactly one prepared plan before the private
// contact commit runs. It is used only to prove the defensive conflict and that
// no write happened.
func GuardContactCommitPlanConflict(db dal.DB, service *SharedProjectService, actor string, req m.SpaceAccessRequest, key, mode string) (m.SpaceAccessCommit, error) {
	var out m.SpaceAccessCommit
	err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		snap, e := service.readSpaceAccessSnapshot(ctx, tx, actor, req)
		if e != nil {
			return e
		}
		if e = service.prepareSpaceAccessEnrollment(ctx, tx, snap); e != nil {
			return e
		}
		switch mode {
		case "enrollment":
			snap.Enrollment = nil
		case "contact":
			if snap.ReadmitAdmission == nil {
				return errors.New("guard contact plan bridge: no readmit admission")
			}
			delete(snap.Enrollment.contacts.snapshots, contactPlanKey(snap.ReadmitAdmission.ContactSpaceID, snap.ReadmitAdmission.ContactID))
		case "root":
			if snap.ReadmitAdmission == nil {
				return errors.New("guard contact plan bridge: no readmit admission")
			}
			delete(snap.Enrollment.roots.snapshots, snap.ReadmitAdmission.GranteeSpaceID)
		default:
			return errors.New("guard contact plan bridge: unknown mode")
		}
		out, e = service.commitContactAccess(ctx, tx, actor, snap, key)
		return e
	})
	return out, err
}

// The helpers below install one private fault port for the duration of run and
// restore it with t.Cleanup. They are not parallel-safe and are only called
// from non-parallel tests.

func GuardRunWithProjectFacadeFault(t *testing.T, sentinel error, run func() error) error {
	t.Helper()
	prev := newProjectSpaceFacade
	newProjectSpaceFacade = func(contract4linkage.ProjectSpaceEndpointAdapter, contract4linkage.RelationshipMutationPolicy) (facade4linkage.ProjectSpaceFacade, error) {
		return facade4linkage.ProjectSpaceFacade{}, sentinel
	}
	defer func() { newProjectSpaceFacade = prev }()
	t.Cleanup(func() { newProjectSpaceFacade = prev })
	return run()
}

func GuardRunWithInitializeFault(t *testing.T, sentinel error, run func() error) error {
	t.Helper()
	prev := initializeProjectLifecycleEpoch
	initializeProjectLifecycleEpoch = func(*m.SharedLinkedProject) error { return sentinel }
	defer func() { initializeProjectLifecycleEpoch = prev }()
	t.Cleanup(func() { initializeProjectLifecycleEpoch = prev })
	return run()
}

func GuardRunWithContactPrepareFault(t *testing.T, sentinel error, run func() error) error {
	t.Helper()
	prev := prepareContactAuthorityEnrollment
	prepareContactAuthorityEnrollment = func(context.Context, dal.ReadwriteTransaction, coretypes.SpaceID, string, string) (*dal4contactus.PreparedContactAuthorityEnrollment, error) {
		return nil, sentinel
	}
	defer func() { prepareContactAuthorityEnrollment = prev }()
	t.Cleanup(func() { prepareContactAuthorityEnrollment = prev })
	return run()
}

// GuardRunWithApplyDirectedFault replaces the canonical directed mutator with a
// real pass-through unless match selects the command; a matched call returns
// the injected sentinel before mutating the graph.
func GuardRunWithApplyDirectedFault(t *testing.T, match func(coretypes.SpaceID, contract4linkage.RelationshipItemRolesCommand) bool, sentinel error, run func() error) error {
	t.Helper()
	prev := applyDirectedRelationshipAndID
	applyDirectedRelationshipAndID = func(v *contract4linkage.WithRelatedAndIDs, now time.Time, userID string, spaceID coretypes.SpaceID, command contract4linkage.RelationshipItemRolesCommand) ([]update.Update, error) {
		if match != nil && match(spaceID, command) {
			return nil, sentinel
		}
		return prev(v, now, userID, spaceID, command)
	}
	defer func() { applyDirectedRelationshipAndID = prev }()
	t.Cleanup(func() { applyDirectedRelationshipAndID = prev })
	return run()
}

func GuardRunWithTeamProjectRecordFault(t *testing.T, sentinel error, run func() error) error {
	t.Helper()
	prev := newTeamProjectRecord
	newTeamProjectRecord = func(string, m.TeamProjectRef) (record.Record, *m.TeamProjectAssociation, error) {
		return nil, nil, sentinel
	}
	defer func() { newTeamProjectRecord = prev }()
	t.Cleanup(func() { newTeamProjectRecord = prev })
	return run()
}

// guardRootLifecycleFault is a typed private port that fails only the prepare
// call used by the admission/commands enrollment path.
type guardRootLifecycleFault struct {
	real     contract4spaceus.RootSpaceLifecycleAuthority
	sentinel error
}

func (f guardRootLifecycleFault) ReadRootSpaceLifecycleInSession(ctx context.Context, read dal.ReadSession, spaceID coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	return f.real.ReadRootSpaceLifecycleInSession(ctx, read, spaceID)
}

func (f guardRootLifecycleFault) TransitionRootSpaceStatus(ctx facade.ContextWithUser, request contract4spaceus.RootSpaceStatusTransitionRequest) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	return f.real.TransitionRootSpaceStatus(ctx, request)
}

func (f guardRootLifecycleFault) PrepareRootSpaceLegacyLifecycleEnrollmentInTransaction(context.Context, dal.ReadwriteTransaction, contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest) (contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment, error) {
	return nil, f.sentinel
}

// GuardRunWithRootPrepareFault installs a typed root-lifecycle prepare fault and
// restores the real authority immediately after run.
func GuardRunWithRootPrepareFault(t *testing.T, service *SharedProjectService, sentinel error, run func() error) error {
	t.Helper()
	prev := service.rootLifecycle
	service.rootLifecycle = guardRootLifecycleFault{real: prev, sentinel: sentinel}
	defer func() { service.rootLifecycle = prev }()
	t.Cleanup(func() { service.rootLifecycle = prev })
	return run()
}

// GuardReadContactSnapshotDirect bypasses the outer owner-role gate so a test
// can exercise the contact snapshot's own defensive graph/error returns. It
// still uses the real reader and reads the real stored project.
func GuardReadContactSnapshotDirect(db dal.DB, service *SharedProjectService, actor string, req m.SpaceAccessRequest) error {
	return db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		r, project := m.NewSharedLinkedProjectRecord(req.ProjectRef.SpaceID, req.ProjectRef.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		_, err := service.readContactAccessSnapshot(ctx, tx, actor, req, nativeProjectSpaceRef(req.ProjectRef), project)
		return err
	})
}

// GuardApplyDirectedFunc is the canonical directed mutator signature exposed to
// an external hook.
type GuardApplyDirectedFunc func(*contract4linkage.WithRelatedAndIDs, time.Time, string, coretypes.SpaceID, contract4linkage.RelationshipItemRolesCommand) ([]update.Update, error)

// GuardRunWithApplyDirectedHook installs a hook that receives the real mutator
// so tests can pass through then corrupt one planned graph or fail one call.
func GuardRunWithApplyDirectedHook(t *testing.T, hook func(real GuardApplyDirectedFunc, v *contract4linkage.WithRelatedAndIDs, now time.Time, userID string, spaceID coretypes.SpaceID, command contract4linkage.RelationshipItemRolesCommand) ([]update.Update, error), run func() error) error {
	t.Helper()
	prev := applyDirectedRelationshipAndID
	applyDirectedRelationshipAndID = guardApplyDirectedHookFunc(prev, hook)
	defer func() { applyDirectedRelationshipAndID = prev }()
	t.Cleanup(func() { applyDirectedRelationshipAndID = prev })
	return run()
}

func guardApplyDirectedHookFunc(real GuardApplyDirectedFunc, hook func(GuardApplyDirectedFunc, *contract4linkage.WithRelatedAndIDs, time.Time, string, coretypes.SpaceID, contract4linkage.RelationshipItemRolesCommand) ([]update.Update, error)) GuardApplyDirectedFunc {
	if hook == nil {
		return real
	}
	return func(v *contract4linkage.WithRelatedAndIDs, now time.Time, userID string, spaceID coretypes.SpaceID, command contract4linkage.RelationshipItemRolesCommand) ([]update.Update, error) {
		return hook(real, v, now, userID, spaceID, command)
	}
}

type guardRootLifecycleReadFault struct {
	real     contract4spaceus.RootSpaceLifecycleAuthority
	sentinel error
}

func (f guardRootLifecycleReadFault) ReadRootSpaceLifecycleInSession(context.Context, dal.ReadSession, coretypes.SpaceID) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	return contract4spaceus.RootSpaceLifecycleSnapshot{}, f.sentinel
}

func (f guardRootLifecycleReadFault) TransitionRootSpaceStatus(ctx facade.ContextWithUser, request contract4spaceus.RootSpaceStatusTransitionRequest) (contract4spaceus.RootSpaceLifecycleSnapshot, error) {
	return f.real.TransitionRootSpaceStatus(ctx, request)
}

func (f guardRootLifecycleReadFault) PrepareRootSpaceLegacyLifecycleEnrollmentInTransaction(ctx context.Context, tx dal.ReadwriteTransaction, request contract4spaceus.RootSpaceLegacyLifecycleEnrollmentRequest) (contract4spaceus.PreparedRootSpaceLegacyLifecycleEnrollment, error) {
	return f.real.PrepareRootSpaceLegacyLifecycleEnrollmentInTransaction(ctx, tx, request)
}

// GuardRunWithRootReadFault installs a typed root-proof read fault while the
// prepare path still uses the real authority.
func GuardRunWithRootReadFault(t *testing.T, service *SharedProjectService, sentinel error, run func() error) error {
	t.Helper()
	prev := service.rootLifecycle
	service.rootLifecycle = guardRootLifecycleReadFault{real: prev, sentinel: sentinel}
	defer func() { service.rootLifecycle = prev }()
	t.Cleanup(func() { service.rootLifecycle = prev })
	return run()
}

// GuardCommandCohortAdmissionConflict derives a real command snapshot, prepares
// the real enrollment, removes one prepared cohort plan, then invokes the
// production cohort-admission builder.
func GuardCommandCohortAdmissionConflict(db dal.DB, service *SharedProjectService, actor string, req m.SpaceAccessRequest, mode string) error {
	return db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		snap, e := service.readSpaceAccessSnapshot(ctx, tx, actor, req)
		if e != nil {
			return e
		}
		if e = service.prepareSpaceAccessEnrollment(ctx, tx, snap); e != nil {
			return e
		}
		if len(snap.Cohort) == 0 {
			return errors.New("guard command cohort bridge: empty cohort")
		}
		member := snap.Cohort[0]
		switch mode {
		case "contact":
			delete(snap.Enrollment.contacts.snapshots, contactPlanKey(member.SpaceID, member.ContactID))
		case "root":
			delete(snap.Enrollment.roots.snapshots, member.SpaceID)
		default:
			return errors.New("guard command cohort bridge: unknown mode")
		}
		_, e = buildSpaceAccessAdmissions(snap, m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: string(snap.Ref.SpaceID), ProjectID: snap.Ref.ItemRef.ItemID}, snap.State.Slots[snap.Request.GranteeSpaceID])
		return e
	})
}

// GuardRunWithEnrollmentApplyFault installs a native-enrollment apply fault and
// restores the real method immediately after run.
func GuardRunWithEnrollmentApplyFault(t *testing.T, sentinel error, run func() error) error {
	t.Helper()
	prev := applySpaceAccessEnrollment
	applySpaceAccessEnrollment = func(*spaceAccessEnrollment, context.Context) error { return sentinel }
	defer func() { applySpaceAccessEnrollment = prev }()
	t.Cleanup(func() { applySpaceAccessEnrollment = prev })
	return run()
}

// GuardRunWithIncompletePreparedEnrollment wraps preparation so the real plan is
// kept but one cohort snapshot is removed before the commit continues.
func GuardRunWithIncompletePreparedEnrollment(t *testing.T, run func() error) error {
	t.Helper()
	prev := prepareSpaceAccessEnrollmentFn
	prepareSpaceAccessEnrollmentFn = func(s *SharedProjectService, ctx context.Context, tx dal.ReadwriteTransaction, snap *spaceAccessSnapshot) error {
		if err := prev(s, ctx, tx, snap); err != nil {
			return err
		}
		if snap.Enrollment != nil && len(snap.Cohort) > 0 {
			member := snap.Cohort[0]
			delete(snap.Enrollment.contacts.snapshots, contactPlanKey(member.SpaceID, member.ContactID))
		}
		return nil
	}
	defer func() { prepareSpaceAccessEnrollmentFn = prev }()
	t.Cleanup(func() { prepareSpaceAccessEnrollmentFn = prev })
	return run()
}

// GuardNewQueryUseReader builds the production query-use reader with only the
// two ports that path actually consumes. It is test-only and never widens the
// production constructor's all-port requirement.
func GuardNewQueryUseReader(contacts CurrentProjectContactPort, rootLifecycle contract4spaceus.RootSpaceLifecycleAuthority) *NativeBusinessActivityBindingReader {
	return &NativeBusinessActivityBindingReader{contacts: contacts, rootLifecycle: rootLifecycle}
}

// GuardReadCurrentProjectQueryUse runs the real private query-use reader in the
// caller's read transaction after reading the real project and Business
// admission.
func GuardReadCurrentProjectQueryUse(db dal.DB, reader *NativeBusinessActivityBindingReader, spaceID, projectID, actor string) (string, error) {
	var out string
	err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		ref := nativeProjectSpaceRef(m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: spaceID, ProjectID: projectID})
		record, project := m.NewSharedLinkedProjectRecord(spaceID, projectID)
		if e := tx.Get(ctx, record); e != nil {
			return e
		}
		mode := "live"
		if reader.access != nil {
			mode = string(reader.access.Mode())
		}
		admission, e := readLinkedProjectAdmissionForMode(ctx, tx, ref, project, mode)
		if e != nil {
			return e
		}
		out, e = reader.readCurrentProjectQueryUse(ctx, tx, ref, project, admission, actor)
		return e
	})
	return out, err
}
