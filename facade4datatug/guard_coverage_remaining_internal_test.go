// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
)

type guardRemainingReadErrorTx struct {
	dal.ReadTransaction
	collections map[string]bool
}

func (tx guardRemainingReadErrorTx) Get(ctx context.Context, r record.Record) error {
	if tx.collections == nil || tx.collections[r.Key().Collection()] {
		return errors.New("guard remaining read failure")
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type guardRemainingReadErrorDB struct {
	dal.DB
	collections map[string]bool
}

func (db guardRemainingReadErrorDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return worker(ctx, guardRemainingReadErrorTx{ReadTransaction: tx, collections: db.collections})
	}, options...)
}

func guardRemainingReadonly(t *testing.T, db dal.DB, f func(context.Context, dal.ReadTransaction) error) error {
	t.Helper()
	return db.RunReadonlyTransaction(context.Background(), f)
}

func guardRemainingUser(userID string) *dbo4userus.UserDbo {
	user := dbo4userus.NewUserEntry(userID)
	user.Data.Status = dbmodels.StatusActive
	user.Data.Type = "person"
	user.Data.Gender = "unknown"
	user.Data.AgeGroup = "unknown"
	user.Data.CountryID = "IE"
	user.Data.Names = &person.NameFields{FirstName: "Member"}
	now := time.Now().UTC()
	user.Data.CreatedAt, user.Data.CreatedBy = now, userID
	user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "test", RemoteAddr: "127.0.0.1"}}
	return user.Data
}

func guardRemainingSpace(spaceID string) *dbo4spaceus.SpaceDbo {
	now := time.Now().UTC()
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(spaceID))
	space.Data.Status = dbmodels.StatusActive
	space.Data.Type = "company"
	space.Data.Title = "Guard Space"
	space.Data.CreatedAt, space.Data.UpdatedAt = now, now
	space.Data.CreatedBy, space.Data.UpdatedBy, space.Data.Version = "owner", "owner", 1
	return space.Data
}

func TestGuardCoverageRemainingNativeMemberReads(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	if _, err := nativeSpaceMember(context.Background(), nil, "bad/id", "user"); err == nil {
		t.Fatal("invalid native member identity accepted")
	}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := nativeSpaceMember(ctx, tx, "space", "missing-user")
		return err
	}); err == nil {
		t.Fatal("missing native member read did not fail")
	}

	// A valid user brief pointing at a contact that does not exist surfaces the
	// native read error, not fabricated membership.
	spaceData := guardRemainingSpace("space")
	userData := guardRemainingUser("member")
	userData.SpaceIDs = []string{"space"}
	userData.Spaces = map[string]*dbo4userus.UserSpaceBrief{"space": {SpaceBrief: spaceData.SpaceBrief, UserContactID: "missing-contact", Roles: []string{"member"}}}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{record.NewRecordWithData(dbo4userus.NewUserEntry("member").Record.Key(), userData), record.NewRecordWithData(dbo4spaceus.NewSpaceEntry("space").Record.Key(), spaceData)})
	}); err != nil {
		t.Fatal(err)
	}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := nativeSpaceMember(ctx, tx, "space", "member")
		if err == nil {
			t.Fatal("missing member contact did not surface the native read error")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGuardCoverageRemainingNativeDirectoryMember(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	if _, err := nativeDirectoryMember(context.Background(), nil, "bad/id", "user"); err == nil {
		t.Fatal("invalid directory member identity accepted")
	}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := nativeDirectoryMember(ctx, tx, "space", "missing-user")
		return err
	}); err == nil {
		t.Fatal("missing directory member read did not fail")
	}

	spaceData := guardRemainingSpace("space")
	spaceData.UserIDs = []string{"member"}
	userData := guardRemainingUser("member")
	userData.SpaceIDs = []string{"space"}
	userData.Spaces = map[string]*dbo4userus.UserSpaceBrief{"space": {SpaceBrief: spaceData.SpaceBrief, UserContactID: "contact", Roles: []string{"member"}}}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{record.NewRecordWithData(dbo4userus.NewUserEntry("member").Record.Key(), userData), record.NewRecordWithData(dbo4spaceus.NewSpaceEntry("space").Record.Key(), spaceData)})
	}); err != nil {
		t.Fatal(err)
	}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := nativeDirectoryMember(ctx, tx, "space", "member"); !record.IsNotFound(err) {
			t.Fatalf("missing directory contact error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	contact := dal4contactus.NewContactEntry("space", "contact")
	contact.Data.ContactBrief = userData.ContactBrief
	contact.Data.CreatedAt, contact.Data.CreatedBy = time.Now().UTC(), "owner"
	contact.Data.RelatedIDs = []string{"-"}
	contact.Data.Status = dbmodels.StatusArchived
	contact.Data.UserID = "member"
	contact.Data.Roles = []string{"member"}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, contact.Record)
	}); err != nil {
		t.Fatal(err)
	}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := nativeDirectoryMember(ctx, tx, "space", "member")
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "membership_unavailable" {
			t.Fatalf("inactive directory contact error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGuardCoverageRemainingNativeSpaceCohort(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := nativeSpaceCohort(ctx, tx, "missing"); err == nil {
			t.Fatal("missing cohort Space read did not fail")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	spaceData := guardRemainingSpace("space")
	spaceData.UserIDs = make([]string, m.SpaceAccessMaxCohort+1)
	for i := range spaceData.UserIDs {
		spaceData.UserIDs[i] = "user"
	}
	spaceRecord := record.NewRecordWithData(dbo4spaceus.NewSpaceEntry("space").Record.Key(), spaceData)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, spaceRecord)
	}); err != nil {
		t.Fatal(err)
	}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := nativeSpaceCohort(ctx, tx, "space")
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "cohort_too_large" {
			t.Fatalf("oversized cohort error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Invalid members are skipped, not turned into authority.
	spaceData.UserIDs = []string{"bad/id", "missing"}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, spaceRecord)
	}); err != nil {
		t.Fatal(err)
	}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		members, err := nativeSpaceCohort(ctx, tx, "space")
		if err != nil || len(members) != 0 {
			t.Fatalf("invalid cohort members = %+v %v", members, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGuardCoverageRemainingNativeReciprocalAndStateReads(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	ref := contract4linkage.RelationshipEntityRef{SpaceID: "space", ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: "project"}}
	project := &m.SharedLinkedProject{}
	project.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": {"sales@sales": &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}}}}}
	spaceKey := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "sales"), "ext", "linkage")
	fields := map[string]any{"related": map[string]any{}, "relatedIDs": []string{"-"}, "projectSpaceVersion": int64(1)}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(spaceKey, &fields))
	}); err != nil {
		t.Fatal(err)
	}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, err := nativeReciprocalSpaceRoles(ctx, tx, ref, project, "sales")
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "conflict" {
			t.Fatalf("nonreciprocal Space roles error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	fault := guardRemainingReadErrorDB{DB: db}
	if err := guardRemainingReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, _, err := readSpaceAccessState(ctx, tx, ref)
		if err == nil || errors.As(err, new(*SpaceAccessError)) {
			t.Fatalf("state read storage error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGuardCoverageRemainingNativeAdapterReadErrors(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	adapter := nativeProjectSpaceAdapter{spaceFields: map[string]map[string]any{}}
	ref := contract4linkage.RelationshipEntityRef{SpaceID: "space", ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: "missing"}}
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, ref); err == nil {
			t.Fatal("missing datatug project endpoint read did not fail")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	spaceRef := contract4linkage.RelationshipEntityRef{SpaceID: "space", ItemRef: coretypes.ItemRef{ExtID: "spaceus", Collection: "spaces", ItemID: "space"}}
	fault := guardRemainingReadErrorDB{DB: db}
	if err := guardRemainingReadonly(t, fault, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := adapter.LoadProjectSpaceEndpoint(ctx, tx, spaceRef); err == nil {
			t.Fatal("space linkage read error was swallowed")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = time.Now
}

func guardRemainingProjectContactGraph(t *testing.T, db dal.DB, contactRef contract4linkage.RelationshipEntityRef, rolesTo map[string]bool) {
	t.Helper()
	contactRecord, graph := m.NewProjectContactLinkageRecord(contactRef)
	graph.RelatedIDs = []string{"-"}
	graph.Related = contract4linkage.RelatedModules{"datatug": {"projects": {
		"project": &contract4linkage.RelatedItem{Associated: true, RolesToItem: contract4linkage.RelationshipRoles{}, RolesOfItem: contract4linkage.RelationshipRoles{}},
	}}}
	for role := range rolesTo {
		graph.Related["datatug"]["projects"]["project"].RolesToItem[role] = &contract4linkage.RelationshipRole{}
	}
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, contactRecord)
	}); err != nil {
		t.Fatal(err)
	}
}

func guardRemainingLifecycleProject(contactID string) (*m.SharedLinkedProject, contract4linkage.RelationshipEntityRef) {
	ref := contract4linkage.RelationshipEntityRef{SpaceID: "space", ItemRef: coretypes.ItemRef{ExtID: "contactus", Collection: "contacts", ItemID: contactID}}
	project := &m.SharedLinkedProject{}
	project.RelatedIDs = []string{"-"}
	project.Related = contract4linkage.RelatedModules{"contactus": {"contacts": {
		contactID: &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
	}}}
	project.Archived = &m.Created{At: time.Now().UTC()}
	project.ProjectLifecycleEpoch = strings.Repeat("ab", 16)
	return project, ref
}

func guardRemainingLifecycleService(contacts CurrentProjectContactPort) *SharedProjectService {
	catalog := projectRoleCatalog{version: "1", owner: "owner", roles: map[string]struct{}{"owner": {}, "viewer": {}}}
	return &SharedProjectService{ownerLinks: &sharedProjectOwnerLinks{contacts: contacts, catalog: catalog}}
}

func TestGuardCoverageRemainingLifecycleDirectParties(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	project, contactRef := guardRemainingLifecycleProject("contact")
	projectRef := cloudProjectRef("space", "project")
	goodState := ProjectContactState{Ref: contactRef, Exists: true, Active: true, UserID: "user", Title: "Contact"}
	run := func(t *testing.T, port CurrentProjectContactPort, project *m.SharedLinkedProject) error {
		t.Helper()
		return guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := guardRemainingLifecycleService(port).readCloudProjectDirectParties(ctx, tx, projectRef, project)
			return err
		})
	}

	t.Run("foreign contact reference is skipped", func(t *testing.T) {
		foreign := &m.SharedLinkedProject{}
		foreign.RelatedIDs = []string{"-"}
		foreign.Related = contract4linkage.RelatedModules{"contactus": {"contacts": {
			"contact@other": &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
		}}}
		if err := run(t, businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			return goodState, nil
		}), foreign); err != nil {
			t.Fatalf("foreign contact = %v", err)
		}
	})

	t.Run("contact port failure is unavailable", func(t *testing.T) {
		err := run(t, businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			return ProjectContactState{}, errors.New("contacts unavailable")
		}), project)
		if !errors.Is(err, ErrSharedProjectQueryUnavailable) {
			t.Fatalf("contact port error = %v", err)
		}
	})

	t.Run("nonmatching or inactive contact is skipped", func(t *testing.T) {
		err := run(t, businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			return ProjectContactState{Ref: contactRef, Exists: false}, nil
		}), project)
		if err != nil {
			t.Fatalf("inactive contact = %v", err)
		}
	})

	t.Run("missing reciprocal contact graph is unavailable", func(t *testing.T) {
		err := run(t, businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			return goodState, nil
		}), project)
		if !errors.Is(err, ErrSharedProjectQueryUnavailable) {
			t.Fatalf("missing reciprocal graph = %v", err)
		}
	})

	t.Run("role mismatch is a conflict", func(t *testing.T) {
		guardRemainingProjectContactGraph(t, db, contactRef, map[string]bool{"contributor": true})
		err := run(t, businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			return goodState, nil
		}), project)
		if !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("role mismatch = %v", err)
		}
	})

	t.Run("matching reciprocal graph is returned", func(t *testing.T) {
		guardRemainingProjectContactGraph(t, db, contactRef, map[string]bool{"viewer": true})
		err := run(t, businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			return goodState, nil
		}), project)
		if err != nil {
			t.Fatalf("matching graph = %v", err)
		}
	})
}

func TestGuardCoverageRemainingLifecycleRolesDirectError(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	project, ref := guardRemainingLifecycleProject("contact")
	// A role that the catalog does not allow makes the direct reader fail, and
	// the archived lifecycle read must propagate rather than fall back.
	project.Related["contactus"]["contacts"]["contact"].RolesOfItem = contract4linkage.RelationshipRoles{"not-a-role": {}}
	service := guardRemainingLifecycleService(businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		return ProjectContactState{Ref: ref, Exists: true, Active: true, UserID: "user"}, nil
	}))
	if err := guardRemainingReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := service.readCloudProjectLifecycleRoles(ctx, tx, "user", "space", "project", project)
		if !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("archived direct role error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGuardCoverageRemainingReduce(t *testing.T) {
	service := &SharedProjectService{now: time.Now}
	ref := cloudProjectRef("space", "project")
	base := &m.SharedLinkedProject{}
	base.RelatedIDs = []string{"-"}
	base.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": {
		"sales@sales": &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
	}}}
	snap := &spaceAccessSnapshot{Ref: ref, Project: base, OrphanReduction: false, Request: m.SpaceAccessRequest{GranteeSpaceID: "sales", Intent: m.SpaceAccessClearRoles}}

	if err := service.applyOrphanSpaceReduction(context.Background(), nil, "actor", snap); err == nil {
		t.Fatal("non-orphan reduction accepted")
	}
	snap.OrphanReduction = true
	snap.Project = &m.SharedLinkedProject{}
	if err := service.applyOrphanSpaceReduction(context.Background(), nil, "actor", snap); err == nil {
		t.Fatal("orphan reduction without an edge accepted")
	}
	// A valid orphan reduction then reaches the adapter; a missing project
	// document is surfaced instead of being treated as success.
	snap.Project = base
	db := sneatcoretesting.NewMemoryDB()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return service.applyOrphanSpaceReduction(ctx, tx, "actor", snap)
	}); err == nil {
		t.Fatal("orphan reduction with a missing project document was accepted")
	}
}

type guardRemainingDecodeFail struct{ Value string }

func (guardRemainingDecodeFail) MarshalJSON() ([]byte, error) { return []byte(`{"value":"ok"}`), nil }
func (*guardRemainingDecodeFail) UnmarshalJSON([]byte) error {
	return errors.New("guard remaining decode refused")
}

func TestGuardCoverageRemainingCloneDecodeError(t *testing.T) {
	if _, err := cloneJSONValue(&guardRemainingDecodeFail{}); err == nil {
		t.Fatal("generic clone swallowed a decode error from the concrete type")
	}
}
