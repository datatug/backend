// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	m "github.com/datatug/backend/models4datatug"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"github.com/strongo/strongoapp/person"
)

// otherGuardEpoch mints a canonical 128-bit lowercase epoch for fixtures.
func otherGuardEpoch(parts ...string) string {
	sum := sha256.Sum256([]byte("other-guard/" + strings.Join(parts, "/")))
	return hex.EncodeToString(sum[:16])
}

const (
	otherGuardOwnerSpace   = "owner_space"
	otherGuardGranteeSpace = "sales_team"
	otherGuardMember       = "other_member"
	otherGuardOwner        = "other_owner"
	otherGuardContact      = "member_contact"
	otherGuardOwnerContact = "owner_contact"
	otherGuardProject      = "project"
)

func otherGuardReadonly(t *testing.T, db dal.DB, f func(context.Context, dal.ReadTransaction) error) error {
	t.Helper()
	return db.RunReadonlyTransaction(context.Background(), f)
}

func otherGuardMustReadonly(t *testing.T, db dal.DB, f func(context.Context, dal.ReadTransaction) error) {
	t.Helper()
	if err := otherGuardReadonly(t, db, f); err != nil {
		t.Fatal(err)
	}
}

func otherGuardWrite(t *testing.T, db dal.DB, f func(context.Context, dal.ReadwriteTransaction) error) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), f); err != nil {
		t.Fatal(err)
	}
}

// otherGuardManagedGrantFixture is an ISOLATED stored-state unit fixture. It
// hand-seeds the project graph, recipient/owner Spaces, Contactus members,
// epochs, funding admission and a sealed SpaceGrantAdmission. It is internally
// consistent and exercises the readers, but it is NOT a native producer/grant
// qualification: no Core/Contactus CreateSpace/EnsureMember/epoch producer and
// no typed grant preview/commit ran. Native composition is proven separately by
// TestSpaceAccessGuardCoverageOtherNativeAIAndQueryUse.
type otherGuardManagedGrantFixture struct {
	db            dal.DB
	project       *m.SharedLinkedProject
	projectRecord record.Record
	projectRef    contract4linkage.RelationshipEntityRef
	admission     *m.ProjectAdmission
	projectEpoch  string
	rootEpoch     string
}

func otherGuardNewManagedGrantFixture(t *testing.T) *otherGuardManagedGrantFixture {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	now := time.Now().UTC().Truncate(time.Microsecond)
	f := &otherGuardManagedGrantFixture{db: db}
	f.projectEpoch = otherGuardEpoch("project-epoch")
	f.rootEpoch = otherGuardEpoch("space", otherGuardGranteeSpace)

	// Recipient member Space and identity in the owning Space.
	f.seedSpace(t, otherGuardGranteeSpace, otherGuardMember, otherGuardContact)
	// Owning Space holds the project. The owner itself has no direct role here;
	// the member's only basis is the grant from the recipient Space.
	f.seedSpace(t, otherGuardOwnerSpace, otherGuardOwner, otherGuardOwnerContact)

	projectRecord, project := m.NewSharedLinkedProjectRecord(otherGuardOwnerSpace, otherGuardProject)
	project.Title = "Native grant project"
	project.Access = m.AccessProtected
	project.Storage = m.FirestoreStoreID
	project.LinkageRevision = 3
	project.Created = &m.Created{At: now}
	project.RelatedIDs = []string{contract4linkage.NoRelatedID}
	project.ProjectLifecycleEpoch = f.projectEpoch
	project.Related = contract4linkage.RelatedModules{
		"spaceus": {"spaces": {
			otherGuardGranteeSpace + "@" + otherGuardGranteeSpace: &contract4linkage.RelatedItem{
				Associated:  true,
				RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}},
			},
		}},
	}
	f.projectRecord, f.project = projectRecord, project
	f.projectRef = projectFixtureRef(otherGuardOwnerSpace, otherGuardProject)

	requestDigest := m.PaidSharedProjectCreateDigest(otherGuardOwner, otherGuardOwnerSpace, "native-grant-command", "Native grant project", otherGuardOwnerSpace, "live", BusinessProjectProductID)
	ownerContact := m.ProjectOwnerContactProof{
		Version: 1, Contact: contactFixtureRef(otherGuardOwnerSpace, otherGuardOwnerContact),
		Role: "owner", CatalogVersion: "1",
	}
	f.admission = &m.ProjectAdmission{
		OwnerContact:       ownerContact,
		Version:            2,
		Mode:               "live",
		Product:            BusinessProjectProductID,
		PayerID:            otherGuardOwnerSpace,
		ActorID:            otherGuardOwner,
		SpaceID:            otherGuardOwnerSpace,
		ProjectID:          otherGuardProject,
		CommandID:          "native-grant-command",
		RequestDigest:      requestDigest,
		LimitsVersion:      "native-grant-limits",
		ProfileVersion:     "native-grant-profile",
		SubscriptionID:     "native-grant-subscription",
		OwnerGeneration:    1,
		CreatedAt:          now,
		ServiceID:          BusinessProjectServiceID,
		PlanID:             BusinessMonthlyPlanID,
		PaidServiceProofID: "native-grant-proof",
		OwnerRevision:      1,
		UnlimitedProjects:  true,
		UnlimitedContacts:  true,
	}
	admissionRecord, storedAdmission := m.NewProjectAdmissionRecord(otherGuardOwnerSpace, otherGuardProject)
	*storedAdmission = *f.admission

	receiptRecord, receipt := m.NewSharedProjectCreateReceiptRecord(otherGuardOwnerSpace, f.admission.CommandID)
	*receipt = m.SharedProjectCreateReceipt{
		Version: 1, ActorID: f.admission.ActorID, SpaceID: f.admission.SpaceID, CommandID: f.admission.CommandID,
		Title: project.Title, RequestDigest: requestDigest, ProjectID: f.admission.ProjectID,
		CreatedAt: now, PayerID: f.admission.PayerID, Mode: f.admission.Mode, Product: f.admission.Product,
		OwnerContact: ownerContact,
	}

	// Recipient Space reciprocal linkage points back at the owning project.
	linkageKey := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", otherGuardGranteeSpace), "ext", "linkage")
	linkage := &spaceLinkageEndpoint{Version: 1}
	linkage.RelatedIDs = []string{contract4linkage.NoRelatedID}
	linkage.Related = contract4linkage.RelatedModules{
		"datatug": {"projects": {
			otherGuardProject + "@" + otherGuardOwnerSpace: &contract4linkage.RelatedItem{
				Associated:  true,
				RolesToItem: contract4linkage.RelationshipRoles{"viewer": {}},
			},
		}},
	}

	stateRecord, state := spaceAccessStateRecord(f.projectRef)
	state.Policy = m.SpaceAccessPolicyVersion
	state.Revision = 1
	state.Slots = map[string]spaceGrantSlot{otherGuardGranteeSpace: {Generation: 1}}

	admission := m.SpaceGrantAdmission{
		OwningSpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject, GranteeSpaceID: otherGuardGranteeSpace,
		GrantGeneration: 1, RootLifecycleEpoch: f.rootEpoch, ProjectLifecycleEpoch: f.projectEpoch,
		MembershipGeneration: otherGuardEpoch("membership", otherGuardGranteeSpace, otherGuardContact),
		BindingGeneration:    otherGuardEpoch("binding", otherGuardGranteeSpace, otherGuardContact),
		ContactSpaceID:       otherGuardGranteeSpace, ContactID: otherGuardContact, State: "admitted",
	}
	admission.Seal()
	admissionRecordRaw := m.NewSpaceAccessRecordRaw(otherGuardOwnerSpace, otherGuardProject, "spaceGrantAdmissions", admission.Key(), &admission)

	otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{
			projectRecord, admissionRecord, receiptRecord,
			record.NewRecordWithData(linkageKey, linkage),
			stateRecord, admissionRecordRaw,
		})
	})
	return f
}

func (f *otherGuardManagedGrantFixture) seedSpace(t *testing.T, spaceID, actor, contactID string) {
	t.Helper()
	now := time.Now().UTC()
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(spaceID))
	space.Data.Type = coretypes.SpaceTypeCompany
	space.Data.Status = dbmodels.StatusActive
	space.Data.Title = "Grant Space"
	space.Data.UserIDs = []string{actor}
	space.Data.Version = 1
	space.Data.CreatedAt, space.Data.UpdatedAt = now, now
	space.Data.CreatedBy, space.Data.UpdatedBy = actor, actor
	space.Data.LifecycleEpoch = otherGuardEpoch("space", spaceID)

	user := dbo4userus.NewUserEntry(actor)
	user.Data.Status = dbmodels.StatusActive
	user.Data.Type = "person"
	user.Data.Names = &person.NameFields{FirstName: "Native"}
	user.Data.Gender, user.Data.AgeGroup, user.Data.CountryID = "unknown", "unknown", "IE"
	user.Data.CreatedAt, user.Data.CreatedBy = now, actor
	user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "test", RemoteAddr: "127.0.0.1"}}
	user.Data.SpaceIDs = []string{spaceID}
	user.Data.Spaces = map[string]*dbo4userus.UserSpaceBrief{
		spaceID: {SpaceBrief: space.Data.SpaceBrief, UserContactID: contactID, Roles: []string{"member"}},
	}
	brief := user.Data.ContactBrief
	brief.UserID = actor
	brief.Roles = []string{"member"}

	module := dal4contactus.NewContactusSpaceEntry(coretypes.SpaceID(spaceID))
	module.Data.UserIDs = []string{actor}
	module.Data.AddContact(contactID, &brief)

	contact := dal4contactus.NewContactEntry(coretypes.SpaceID(spaceID), contactID)
	contact.Data.ContactBrief = brief
	contact.Data.Status = dbmodels.StatusActive
	contact.Data.UserID = actor
	contact.Data.Roles = []string{"member"}
	contact.Data.MembershipGeneration = otherGuardEpoch("membership", spaceID, contactID)
	contact.Data.BindingGeneration = otherGuardEpoch("binding", spaceID, contactID)
	contact.Data.CreatedAt, contact.Data.CreatedBy = now, actor
	contact.Data.RelatedIDs = []string{"-"}

	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{space.Record, user.Record, module.Record, contact.Record})
	})
}

func (f *otherGuardManagedGrantFixture) service() *SharedProjectService {
	catalog := projectRoleCatalog{version: "1", owner: "owner", roles: map[string]struct{}{"owner": {}, "viewer": {}, "contributor": {}}}
	return &SharedProjectService{
		db:            f.db,
		now:           func() time.Time { return time.Now().UTC() },
		ownerLinks:    &sharedProjectOwnerLinks{contacts: projectContactFixturePort{}, catalog: catalog},
		rootLifecycle: facade4spaceus.NewRootSpaceLifecycleAuthority(),
		paid:          &PaidSharedProjectOptions{Mode: "live", Product: "datatug"},
		business:      &BusinessProjectAccessVerifier{mode: contract4paymentus.ModeLive},
	}
}

func (f *otherGuardManagedGrantFixture) rewriteProject(t *testing.T, mutate func(*m.SharedLinkedProject)) {
	t.Helper()
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(otherGuardOwnerSpace, otherGuardProject)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		mutate(p)
		return tx.Set(ctx, r)
	})
}

func TestGuardCoverageOtherAIEligibilityIsolatedStoredState(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	service := f.service()
	ctx := context.Background()

	// The member has no direct project contact in this isolated fixture. Only
	// the stored Space grant and root lifecycle authority can authorize the
	// read. The project is a Business admission, so eligibility itself stays
	// commercially unsupported rather than becoming Pro AI.
	elig, err := service.ReadSharedProjectAIEligibility(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject)
	if !errors.Is(err, ErrProjectAIEligibilityUnavailable) {
		t.Fatalf("managed Business admission error = %v, want %v", err, ErrProjectAIEligibilityUnavailable)
	}
	if elig.AIAllowed {
		t.Fatalf("Business admission granted Pro AI: %+v", elig)
	}
	if errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("native Space-only role was not accepted as current membership")
	}

	// A member without the grant is refused on the same service.
	if _, err = service.ReadSharedProjectAIEligibility(ctx, "stranger", otherGuardOwnerSpace, otherGuardProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("stranger error = %v", err)
	}

	// Revoking the grant generation removes only the derived basis.
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, state := spaceAccessStateRecord(f.projectRef)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		slot := state.Slots[otherGuardGranteeSpace]
		slot.Revoked = true
		state.Slots[otherGuardGranteeSpace] = slot
		return tx.Set(ctx, r)
	})
	if _, err = service.ReadSharedProjectAIEligibility(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("revoked grant error = %v", err)
	}
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, state := spaceAccessStateRecord(f.projectRef)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		slot := state.Slots[otherGuardGranteeSpace]
		slot.Revoked = false
		state.Slots[otherGuardGranteeSpace] = slot
		return tx.Set(ctx, r)
	})

	// Revoking the root lifecycle evidence is fail-closed too.
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(otherGuardGranteeSpace))
		if err := tx.Get(ctx, space.Record); err != nil {
			return err
		}
		space.Data.LifecycleEpoch = ""
		return tx.Set(ctx, space.Record)
	})
	if _, err = service.ReadSharedProjectAIEligibility(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("revoked root error = %v", err)
	}
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(otherGuardGranteeSpace))
		if err := tx.Get(ctx, space.Record); err != nil {
			return err
		}
		space.Data.LifecycleEpoch = f.rootEpoch
		return tx.Set(ctx, space.Record)
	})

	// Revoking current membership is fail-closed as well.
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		contact := dal4contactus.NewContactEntry(coretypes.SpaceID(otherGuardGranteeSpace), otherGuardContact)
		if err := tx.Get(ctx, contact.Record); err != nil {
			return err
		}
		contact.Data.Status = dbmodels.StatusArchived
		return tx.Set(ctx, contact.Record)
	})
	if _, err = service.ReadSharedProjectAIEligibility(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("revoked member error = %v", err)
	}
}

func TestGuardCoverageOtherBusinessActivityIsolatedQueryUse(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	reader := &NativeBusinessActivityBindingReader{
		contacts:      projectContactFixturePort{},
		rootLifecycle: facade4spaceus.NewRootSpaceLifecycleAuthority(),
	}
	run := func(actor string) (string, error) {
		var proof string
		err := otherGuardReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
			var e error
			proof, e = reader.readCurrentProjectQueryUse(ctx, tx, f.projectRef, f.project, f.admission, actor)
			return e
		})
		return proof, err
	}

	proof, err := run(otherGuardMember)
	if err != nil || len(proof) != sha256.Size*2 {
		t.Fatalf("native grant query-use proof = %q, %v", proof, err)
	}
	if _, err = run("stranger"); !errors.Is(err, ErrQueryActivityUnauthorized) {
		t.Fatalf("stranger query-use error = %v", err)
	}

	// Missing root authority stays fail-closed even with a valid grant.
	reader.rootLifecycle = nil
	if _, err = run(otherGuardMember); !errors.Is(err, ErrQueryActivityUnauthorized) {
		t.Fatalf("missing root authority error = %v", err)
	}
	reader.rootLifecycle = facade4spaceus.NewRootSpaceLifecycleAuthority()

	// Cleared grant generation drops the derived basis.
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, state := spaceAccessStateRecord(f.projectRef)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		slot := state.Slots[otherGuardGranteeSpace]
		slot.Generation = 0
		state.Slots[otherGuardGranteeSpace] = slot
		return tx.Set(ctx, r)
	})
	if _, err = run(otherGuardMember); !errors.Is(err, ErrQueryActivityUnauthorized) {
		t.Fatalf("cleared grant query-use error = %v", err)
	}
}

func TestGuardCoverageOtherManagedGrantFixtureIsValid(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	if err := f.project.Validate(); err != nil {
		t.Fatalf("fixture project = %v", err)
	}
	if err := f.admission.Validate(); err != nil {
		t.Fatalf("fixture admission = %v", err)
	}
	_ = otherGuardReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		roles, bases := f.service().readSpaceDerivedRoles(ctx, tx, otherGuardMember, f.projectRef, f.project)
		if len(roles) != 1 || roles[0] != "viewer" || len(bases) != 1 || bases[0].Kind != "space" {
			t.Fatalf("derived roles=%v bases=%v", roles, bases)
		}
		return nil
	})
}

// ---------------------------------------------------------------------------
// Exact-key fault injection used by the residual guard cases below.

type otherGuardFaultTx struct {
	dal.ReadTransaction
	onGet   func(*record.Key) error
	onQuery func() (dal.RecordsReader, error)
	onNext  func(int, dal.RecordsReader) (record.Record, error)
}

func (tx otherGuardFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.onGet != nil {
		if err := tx.onGet(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadTransaction.Get(ctx, r)
}

func (tx otherGuardFaultTx) GetMulti(ctx context.Context, records []record.Record) error {
	if tx.onGet != nil {
		for _, r := range records {
			if err := tx.onGet(r.Key()); err != nil {
				return err
			}
		}
	}
	return tx.ReadTransaction.GetMulti(ctx, records)
}

func (tx otherGuardFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if tx.onQuery != nil {
		return tx.onQuery()
	}
	reader, err := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil || tx.onNext == nil {
		return reader, err
	}
	return &otherGuardNextReader{RecordsReader: reader, onNext: tx.onNext}, nil
}

type otherGuardNextReader struct {
	dal.RecordsReader
	onNext func(int, dal.RecordsReader) (record.Record, error)
	calls  int
}

func (r *otherGuardNextReader) Next() (record.Record, error) {
	r.calls++
	return r.onNext(r.calls, r.RecordsReader)
}

type otherGuardFaultWriteTx struct {
	dal.ReadwriteTransaction
	onGet    func(*record.Key) error
	onQuery  func() (dal.RecordsReader, error)
	onSet    func(*record.Key) error
	onUpdate func(*record.Key) error
	onDelete func(*record.Key) error
}

func (tx otherGuardFaultWriteTx) Get(ctx context.Context, r record.Record) error {
	if tx.onGet != nil {
		if err := tx.onGet(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx otherGuardFaultWriteTx) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if tx.onQuery != nil {
		return tx.onQuery()
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, query)
}

func (tx otherGuardFaultWriteTx) Set(ctx context.Context, r record.Record) error {
	if tx.onSet != nil {
		if err := tx.onSet(r.Key()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx otherGuardFaultWriteTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	if tx.onUpdate != nil {
		if err := tx.onUpdate(key); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func (tx otherGuardFaultWriteTx) Delete(ctx context.Context, key *record.Key) error {
	if tx.onDelete != nil {
		if err := tx.onDelete(key); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.Delete(ctx, key)
}

type otherGuardFaultDB struct {
	dal.DB
	read  func(dal.ReadTransaction) dal.ReadTransaction
	write func(dal.ReadwriteTransaction) dal.ReadwriteTransaction
}

func (db otherGuardFaultDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if db.read != nil {
			tx = db.read(tx)
		}
		return worker(ctx, tx)
	}, options...)
}

func (db otherGuardFaultDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if db.write != nil {
			tx = db.write(tx)
		}
		return worker(ctx, tx)
	}, options...)
}

func otherGuardKeyIs(key *record.Key, want keyString) bool { return key.String() == string(want) }

type keyString string

func otherGuardKey(t *testing.T, r record.Record) keyString {
	t.Helper()
	return keyString(r.Key().String())
}

// otherGuardTeamFault returns a DB whose read transaction fails the exact key.
func otherGuardTeamFault(db dal.DB, key keyString, err error) otherGuardFaultDB {
	return otherGuardFaultDB{DB: db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onGet: func(got *record.Key) error {
			if otherGuardKeyIs(got, key) {
				return err
			}
			return nil
		}}
	}}
}

func otherGuardSeedUser(t *testing.T, db dal.DB, userID string, mutate func(*dbo4userus.UserDbo)) record.Record {
	t.Helper()
	user := dbo4userus.NewUserEntry(userID)
	user.Data.Status = dbmodels.StatusActive
	user.Data.Type = "person"
	user.Data.Names = &person.NameFields{FirstName: "Team"}
	user.Data.Gender, user.Data.AgeGroup, user.Data.CountryID = "unknown", "unknown", "IE"
	user.Data.CreatedAt, user.Data.CreatedBy = time.Now().UTC(), userID
	user.Data.Created = dbmodels.CreatedInfo{Client: dbmodels.RemoteClientInfo{HostOrApp: "test", RemoteAddr: "127.0.0.1"}}
	if mutate != nil {
		mutate(user.Data)
	}
	otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, user.Record) })
	return user.Record
}

func otherGuardSeedTeamSpace(t *testing.T, db dal.DB, team string, mutate func(*dbo4spaceus.SpaceDbo)) record.Record {
	t.Helper()
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(team))
	space.Data.Type = "company"
	space.Data.Status = dbmodels.StatusActive
	space.Data.Title = "Team"
	space.Data.UserIDs = []string{"actor"}
	space.Data.Version = 1
	space.Data.CreatedAt, space.Data.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	space.Data.CreatedBy, space.Data.UpdatedBy = "actor", "actor"
	if mutate != nil {
		mutate(space.Data)
	}
	otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, space.Record) })
	return space.Record
}

func otherGuardSeedTeamContact(t *testing.T, db dal.DB, team string) record.Record {
	t.Helper()
	contact := dal4contactus.NewContactEntry(coretypes.SpaceID(team), "team_contact")
	contact.Data.Type = "person"
	contact.Data.Names = &person.NameFields{FirstName: "Team"}
	contact.Data.Gender, contact.Data.AgeGroup, contact.Data.CountryID = "unknown", "unknown", "IE"
	contact.Data.UserID = "actor"
	contact.Data.Status = dbmodels.StatusActive
	contact.Data.Roles = []string{"owner", "member"}
	contact.Data.RelatedIDs = []string{"-"}
	contact.Data.CreatedAt, contact.Data.CreatedBy = time.Now().UTC(), "actor"
	otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, contact.Record) })
	return contact.Record
}

func otherGuardTeamFixture(t *testing.T) (TeamProjectsService, string, *otherGuardFaultDB) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	team := "guard_team"
	otherGuardSeedUser(t, db, "actor", func(user *dbo4userus.UserDbo) {
		user.SpaceIDs = []string{team}
		user.Spaces = map[string]*dbo4userus.UserSpaceBrief{team: {UserContactID: "team_contact", Roles: []string{"owner"}, Type: "company", Title: "Team"}}
	})
	otherGuardSeedTeamSpace(t, db, team, nil)
	otherGuardSeedTeamContact(t, db, team)
	project, p := m.NewProjectRecord("project")
	p.Title = "Team project"
	p.UserIDs = []string{"actor"}
	otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, project) })
	fault := &otherGuardFaultDB{DB: db}
	service := TeamProjectsService{DB: fault, ReadProject: (*SharedProjectService)(nil).ReadCloudTeamProject}
	return service, team, fault
}

func TestGuardCoverageOtherTeamActorAndTeamReads(t *testing.T) {
	service, team, _ := otherGuardTeamFixture(t)
	ctx := context.Background()
	db := service.DB.(*otherGuardFaultDB)
	userKey := otherGuardKey(t, dbo4userus.NewUserEntry("actor").Record)
	spaceKey := otherGuardKey(t, dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(team)).Record)
	contactKey := otherGuardKey(t, dal4contactus.NewContactEntry(coretypes.SpaceID(team), "team_contact").Record)

	if _, err := readTeamActor(ctx, nil, ""); !errors.Is(err, ErrTeamDenied) {
		t.Fatalf("empty actor = %v", err)
	}
	otherGuardMustReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeamActor(ctx, tx, "missing"); !errors.Is(err, ErrTeamDenied) {
			t.Fatalf("missing actor = %v", err)
		}
		return nil
	})
	injected := errors.New("user read sentinel")
	otherGuardMustReadonly(t, otherGuardTeamFault(db.DB, userKey, injected), func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeamActor(ctx, tx, "actor"); !errors.Is(err, injected) {
			t.Fatalf("user read sentinel = %v", err)
		}
		return nil
	})
	// Inactive and merged actors are denied, not permission.
	for name, mutate := range map[string]func(*dbo4userus.UserDbo){
		"inactive": func(u *dbo4userus.UserDbo) { u.Status = dbmodels.StatusArchived },
		"merged":   func(u *dbo4userus.UserDbo) { u.MergedIntoUserID = "other" },
	} {
		otherGuardWrite(t, db.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			u := dbo4userus.NewUserEntry("actor")
			if err := tx.Get(ctx, u.Record); err != nil {
				return err
			}
			mutate(u.Data)
			return tx.Set(ctx, u.Record)
		})
		otherGuardMustReadonly(t, db.DB, func(ctx context.Context, tx dal.ReadTransaction) error {
			if _, err := readTeamActor(ctx, tx, "actor"); !errors.Is(err, ErrTeamDenied) {
				t.Errorf("%s actor = %v", name, err)
			}
			return nil
		})
		otherGuardWrite(t, db.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			u := dbo4userus.NewUserEntry("actor")
			if err := tx.Get(ctx, u.Record); err != nil {
				return err
			}
			u.Data.Status, u.Data.MergedIntoUserID = dbmodels.StatusActive, ""
			return tx.Set(ctx, u.Record)
		})
	}

	if _, err := readTeam(ctx, nil, "actor", ""); !errors.Is(err, ErrTeamDenied) {
		t.Fatalf("invalid team = %v", err)
	}
	otherGuardMustReadonly(t, db.DB, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeam(ctx, tx, "actor", "missing"); !errors.Is(err, ErrTeamDenied) {
			t.Fatalf("missing team = %v", err)
		}
		return nil
	})
	otherGuardMustReadonly(t, otherGuardTeamFault(db.DB, spaceKey, injected), func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeam(ctx, tx, "actor", team); !errors.Is(err, injected) {
			t.Fatalf("space read sentinel = %v", err)
		}
		return nil
	})
	otherGuardMustReadonly(t, otherGuardTeamFault(db.DB, contactKey, injected), func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeam(ctx, tx, "actor", team); !errors.Is(err, injected) {
			t.Fatalf("contact read sentinel = %v", err)
		}
		return nil
	})
	// Missing contact and revoked reciprocal evidence are denials, not grants.
	otherGuardWrite(t, db.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, dal4contactus.NewContactEntry(coretypes.SpaceID(team), "team_contact").Record.Key())
	})
	otherGuardMustReadonly(t, db.DB, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeam(ctx, tx, "actor", team); !errors.Is(err, ErrTeamDenied) {
			t.Fatalf("missing contact = %v", err)
		}
		return nil
	})
	otherGuardSeedTeamContact(t, db.DB, team)
	otherGuardSeedTeamSpace(t, db.DB, team, func(space *dbo4spaceus.SpaceDbo) { space.UserIDs = nil })
	otherGuardMustReadonly(t, db.DB, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := readTeam(ctx, tx, "actor", team); !errors.Is(err, ErrTeamDenied) {
			t.Fatalf("revoked membership = %v", err)
		}
		return nil
	})
	otherGuardSeedTeamSpace(t, db.DB, team, nil)
}

func TestGuardCoverageOtherTeamRowsFaults(t *testing.T) {
	_, team, fault := otherGuardTeamFixture(t)
	injected := errors.New("team rows sentinel")
	readFault := otherGuardFaultDB{DB: fault.DB, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onQuery: func() (dal.RecordsReader, error) { return nil, injected }}
	}}
	otherGuardMustReadonly(t, readFault, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := teamRows(ctx, tx, team); !errors.Is(err, injected) {
			t.Fatalf("query error = %v", err)
		}
		return nil
	})
	r, a, err := m.NewTeamProjectRecord(team, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "project"})
	if err != nil {
		t.Fatal(err)
	}
	a.Title = "Team project"
	otherGuardWrite(t, fault.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) })
	nextFault := otherGuardFaultDB{DB: fault.DB, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onNext: func(call int, inner dal.RecordsReader) (record.Record, error) {
			if call == 2 {
				return nil, injected
			}
			return inner.Next()
		}}
	}}
	otherGuardMustReadonly(t, nextFault, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := teamRows(ctx, tx, team); !errors.Is(err, injected) {
			t.Fatalf("reader next error = %v", err)
		}
		return nil
	})
}

func otherGuardAssociation(t *testing.T, team string, ref m.TeamProjectRef) record.Record {
	t.Helper()
	r, a, err := m.NewTeamProjectRecord(team, ref)
	if err != nil {
		t.Fatal(err)
	}
	a.Title = "stored"
	return r
}

func otherGuardSetUserSpaces(t *testing.T, db dal.DB, userID string, spaces map[string]*dbo4userus.UserSpaceBrief) {
	t.Helper()
	otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := dbo4userus.NewUserEntry(userID)
		if err := tx.Get(ctx, u.Record); err != nil {
			return err
		}
		u.Data.SpaceIDs = u.Data.SpaceIDs[:0]
		u.Data.Spaces = map[string]*dbo4userus.UserSpaceBrief{}
		for id, brief := range spaces {
			u.Data.SpaceIDs = append(u.Data.SpaceIDs, id)
			u.Data.Spaces[id] = brief
		}
		return tx.Set(ctx, u.Record)
	})
}

func TestGuardCoverageOtherTeamProjectsListAndProjectTeams(t *testing.T) {
	service, team, fault := otherGuardTeamFixture(t)
	ctx := context.Background()
	ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "", ProjectID: "project"}

	for _, id := range []string{"p1", "p2", "p3"} {
		otherGuardWrite(t, fault.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Set(ctx, otherGuardAssociation(t, team, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: id}))
		})
	}
	titles := map[string]string{"p1": "Same", "p2": "Same", "p3": "Zeta"}
	reader := TeamProjectReader(func(_ context.Context, _ dal.ReadTransaction, _ string, ref m.TeamProjectRef) (string, error) {
		return titles[ref.ProjectID], nil
	})
	service.ReadProject = reader
	rows, err := service.TeamProjects(ctx, "actor", team)
	if err != nil || len(rows) != 3 {
		t.Fatalf("list rows = %+v %v", rows, err)
	}
	var sameKeys []string
	for _, row := range rows {
		if row.Title == "Same" {
			sameKeys = append(sameKeys, row.Ref.Key())
		}
	}
	if len(sameKeys) != 2 || sameKeys[0] > sameKeys[1] {
		t.Fatalf("equal-title rows not key sorted: %v", sameKeys)
	}
	// Overlong/malformed title is skipped, not disclosed.
	titles["p1"] = strings.Repeat("x", 300)
	rows, err = service.TeamProjects(ctx, "actor", team)
	if err != nil || len(rows) != 2 {
		t.Fatalf("malformed title rows = %+v %v", rows, err)
	}

	// ProjectTeams: unreadable team is skipped only for ErrTeamDenied, while a
	// storage error propagates.
	denied := "denied_team"
	errorTeam := "error_team"
	otherGuardSetUserSpaces(t, fault.DB, "actor", map[string]*dbo4userus.UserSpaceBrief{
		team:      {UserContactID: "team_contact", Roles: []string{"owner"}, Type: "company", Title: "Team"},
		denied:    {UserContactID: "denied_contact", Roles: []string{"owner"}, Type: "company", Title: "Denied"},
		errorTeam: {UserContactID: "error_contact", Roles: []string{"owner"}, Type: "company", Title: "Error"},
	})
	otherGuardWrite(t, fault.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, otherGuardAssociation(t, team, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "project"}))
	})
	base := fault.DB
	errorSpaceKey := otherGuardKey(t, dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(errorTeam)).Record)
	injected := errors.New("team space sentinel")
	failing := TeamProjectsService{DB: otherGuardTeamFault(base, errorSpaceKey, injected), ReadProject: reader}
	if _, err = failing.ProjectTeams(ctx, "actor", ref); !errors.Is(err, injected) {
		t.Fatalf("project teams space error = %v", err)
	}
	// Corrupt association is a denial, not a grant.
	corrupt := otherGuardAssociation(t, team, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "project"})
	otherGuardWrite(t, fault.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Get(ctx, corrupt); err != nil {
			return err
		}
		corrupt.Data().(*m.TeamProjectAssociation).Ref = m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "other"}
		return tx.Set(ctx, corrupt)
	})
	if _, err = service.ProjectTeams(ctx, "actor", ref); !errors.Is(err, ErrTeamDenied) {
		t.Fatalf("corrupt association = %v", err)
	}
	// Restore a valid association and check the reverse index.
	otherGuardWrite(t, fault.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r := otherGuardAssociation(t, team, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "project"})
		return tx.Set(ctx, r)
	})
	otherGuardSetUserSpaces(t, fault.DB, "actor", map[string]*dbo4userus.UserSpaceBrief{
		team: {UserContactID: "team_contact", Roles: []string{"owner"}, Type: "company", Title: "Team"},
	})
	got, err := service.ProjectTeams(ctx, "actor", ref)
	if err != nil || len(got.TeamIDs) != 1 || got.TeamIDs[0] != team {
		t.Fatalf("project teams = %+v %v", got, err)
	}
	// Association Get storage failure.
	assocKey := otherGuardKey(t, otherGuardAssociation(t, team, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "project"}))
	assocFault := TeamProjectsService{DB: otherGuardTeamFault(base, assocKey, injected), ReadProject: reader}
	if _, err = assocFault.ProjectTeams(ctx, "actor", ref); !errors.Is(err, injected) {
		t.Fatalf("association read sentinel = %v", err)
	}
}

func TestGuardCoverageOtherSetProjectTeamRollback(t *testing.T) {
	service, team, fault := otherGuardTeamFixture(t)
	ctx := context.Background()
	ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "project"}
	base := fault.DB
	injected := errors.New("set sentinel")
	assocKey := otherGuardKey(t, otherGuardAssociation(t, team, ref))

	// non-admin is refused before any read/write of the association.
	if err := service.SetProjectTeam(ctx, "stranger", team, ref, true); !errors.Is(err, ErrTeamDenied) {
		t.Fatalf("stranger set = %v", err)
	}
	// Association Get sentinel is propagated and writes nothing.
	setDB := otherGuardFaultDB{DB: base, write: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return otherGuardFaultWriteTx{ReadwriteTransaction: tx, onGet: func(got *record.Key) error {
			if got.String() == string(assocKey) {
				return injected
			}
			return nil
		}}
	}}
	failing := TeamProjectsService{DB: setDB, ReadProject: service.ReadProject}
	if err := failing.SetProjectTeam(ctx, "actor", team, ref, true); !errors.Is(err, injected) {
		t.Fatalf("association get sentinel = %v", err)
	}
	if err := service.SetProjectTeam(ctx, "actor", team, ref, true); err != nil {
		t.Fatal(err)
	}
	// Corrupt persisted association refuses mutation and keeps the old value.
	otherGuardWrite(t, base, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r := otherGuardAssociation(t, team, ref)
		a := r.Data().(*m.TeamProjectAssociation)
		a.Ref = m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "other"}
		return tx.Set(ctx, r)
	})
	if err := service.SetProjectTeam(ctx, "actor", team, ref, true); !errors.Is(err, ErrTeamDenied) {
		t.Fatalf("corrupt set = %v", err)
	}
	otherGuardWrite(t, base, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, otherGuardAssociation(t, team, ref))
	})
	// Invalid target title is refused without writing.
	invalid := TeamProjectsService{DB: base, ReadProject: TeamProjectReader(func(context.Context, dal.ReadTransaction, string, m.TeamProjectRef) (string, error) {
		return "", nil
	})}
	if err := invalid.SetProjectTeam(ctx, "actor", team, ref, true); !errors.Is(err, ErrTeamDenied) {
		t.Fatalf("invalid title set = %v", err)
	}
	// Query failure refuses and keeps the original association.
	queryFault := otherGuardFaultDB{DB: base, write: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return otherGuardFaultWriteTx{ReadwriteTransaction: tx, onQuery: func() (dal.RecordsReader, error) { return nil, injected }}
	}}
	if err := (TeamProjectsService{DB: queryFault, ReadProject: service.ReadProject}).SetProjectTeam(ctx, "actor", team, ref, true); !errors.Is(err, injected) {
		t.Fatalf("query failure set = %v", err)
	}
	// Set failure rolls back the association write.
	writeFault := otherGuardFaultDB{DB: base, write: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return otherGuardFaultWriteTx{ReadwriteTransaction: tx, onSet: func(key *record.Key) error {
			if key.String() == string(assocKey) {
				return injected
			}
			return nil
		}}
	}}
	renamed := TeamProjectsService{DB: writeFault, ReadProject: TeamProjectReader(func(context.Context, dal.ReadTransaction, string, m.TeamProjectRef) (string, error) {
		return "Renamed", nil
	})}
	if err := renamed.SetProjectTeam(ctx, "actor", team, ref, true); !errors.Is(err, injected) {
		t.Fatalf("set failure = %v", err)
	}
	stored := otherGuardAssociation(t, team, ref)
	otherGuardMustReadonly(t, base, func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := tx.Get(ctx, stored); err != nil {
			return err
		}
		if stored.Data().(*m.TeamProjectAssociation).Title != "stored" {
			t.Fatalf("failed set changed title: %+v", stored.Data())
		}
		return nil
	})
	// Repeated unlink of a missing association is a no-op.
	missing := m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "missing"}
	for range 2 {
		if err := service.SetProjectTeam(ctx, "actor", team, missing, false); err != nil {
			t.Fatalf("repeated unlink = %v", err)
		}
	}
}

func TestGuardCoverageOtherReadCloudTeamProjectResiduals(t *testing.T) {
	ctx := context.Background()
	var nilService *SharedProjectService
	if _, err := nilService.ReadCloudTeamProject(ctx, nil, "actor", m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "project"}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("nil service = %v", err)
	}
	// Missing managed authority is refused before any project read.
	if _, err := (&SharedProjectService{db: sneatcoretesting.NewMemoryDB()}).ReadCloudTeamProject(ctx, nil, "actor", m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "missing"}); err == nil {
		t.Fatal("missing managed authority accepted")
	}

	f := otherGuardNewManagedGrantFixture(t)
	service := f.service()
	readTeamProject := func(db dal.DB) (string, error) {
		var title string
		err := otherGuardReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
			var e error
			title, e = service.ReadCloudTeamProject(ctx, tx, otherGuardMember, m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject})
			return e
		})
		return title, err
	}
	title, err := readTeamProject(f.db)
	if err != nil || title != f.project.Title {
		t.Fatalf("managed title = %q %v", title, err)
	}
	// The authority read consumes the first project Get; the current-title Get
	// is the second and must surface a storage failure, never the stale title.
	key := otherGuardKey(t, f.projectRecord)
	injected := errors.New("project read sentinel")
	reads := 0
	readFault := otherGuardFaultDB{DB: f.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onGet: func(got *record.Key) error {
			if got.String() == string(key) {
				reads++
				if reads == 2 {
					return injected
				}
			}
			return nil
		}}
	}}
	if _, err := readTeamProject(readFault); !errors.Is(err, injected) {
		t.Fatalf("project get sentinel = %v", err)
	}
}

func TestGuardCoverageOtherFundingResiduals(t *testing.T) {
	ctx := context.Background()
	// Project read failure is a denial, never a silent no-op.
	missing := &SharedProjectService{db: sneatcoretesting.NewMemoryDB(), paid: &PaidSharedProjectOptions{}, sharing: &cloudProjectSharing{}, now: time.Now}
	if err := missing.ensureCloudSpaceQuota(ctx, "actor", m.SpaceAccessRequest{ProjectRef: m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "space", ProjectID: "missing"}, Roles: []string{"viewer"}}); err == nil {
		t.Fatal("missing quota project accepted")
	}

	// Owner admission read failure is propagated at the funding phase.
	f := otherGuardNewManagedGrantFixture(t)
	f.rewriteProject(t, func(p *m.SharedLinkedProject) {
		p.ConnectionCatalog = m.ConnectionCatalogOwn
		p.Related["spaceus"]["spaces"][otherGuardGranteeSpace+"@"+otherGuardGranteeSpace].RolesOfItem = contract4linkage.RelationshipRoles{"owner": {}}
	})
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		linkageKey := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", otherGuardGranteeSpace), "ext", "linkage")
		linkage := new(spaceLinkageEndpoint)
		if err := tx.Get(ctx, record.NewRecordWithData(linkageKey, linkage)); err != nil {
			return err
		}
		linkage.Related["datatug"]["projects"][otherGuardProject+"@"+otherGuardOwnerSpace].RolesToItem = contract4linkage.RelationshipRoles{"owner": {}}
		return tx.Set(ctx, record.NewRecordWithData(linkageKey, linkage))
	})
	service := f.service()
	service.sharing = &cloudProjectSharing{}
	admissionKey := otherGuardKey(t, func() record.Record {
		r, _ := m.NewProjectAdmissionRecord(otherGuardOwnerSpace, otherGuardProject)
		return r
	}())
	injected := errors.New("admission read sentinel")
	fault := otherGuardFaultDB{DB: f.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onGet: func(got *record.Key) error {
			if got.String() == string(admissionKey) {
				return injected
			}
			return nil
		}}
	}}
	service.db = fault
	if err := service.ensureCloudSpaceQuota(ctx, otherGuardMember, m.SpaceAccessRequest{ProjectRef: m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject}, Roles: []string{"viewer"}}); !errors.Is(err, injected) {
		t.Fatalf("admission read = %v", err)
	}

	// Pending funding party read failure is an entitlement denial.
	party := &m.SharedLinkedProject{}
	party.Access = m.AccessProtected
	party.RelatedIDs = []string{"-"}
	party.Related = contract4linkage.RelatedModules{"contactus": {"contacts": contract4linkage.RelatedItems{"member_contact": {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}}}}}
	partyRef := cloudProjectRef("space", "project")
	partyService := &SharedProjectService{
		paid: &PaidSharedProjectOptions{}, sharing: &cloudProjectSharing{}, now: time.Now,
		ownerLinks: &sharedProjectOwnerLinks{contacts: businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			return ProjectContactState{}, injected
		})},
	}
	var err error
	if err = otherGuardReadonly(t, sneatcoretesting.NewMemoryDB(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := partyService.pendingCloudSpaceFunding(ctx, tx, partyRef, party)
		if e == nil || !strings.Contains(e.Error(), "entitlement_unavailable") {
			t.Fatalf("party read = %v", e)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Pending admission without quota/record and write failures.
	bad := spaceAccessFunding{PendingAdmission: f.admission, ChargeQuota: true}
	if err := otherGuardReadwrite(t, sneatcoretesting.NewMemoryDB(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return applyPendingSpaceFunding(ctx, tx, partyRef, bad)
	}); err == nil || !strings.Contains(err.Error(), "entitlement_unavailable") {
		t.Fatalf("quota-less charge = %v", err)
	}
	quotaRecord, quotaValue := m.NewProtectedProjectQuotaRecord("live", "datatug", "payer")
	quotaValue.Allocated, quotaValue.Revision = 1, 1
	charge := spaceAccessFunding{PendingAdmission: f.admission, ChargeQuota: true, Quota: quotaValue, QuotaRecord: quotaRecord}
	writeFault := otherGuardFaultDB{DB: sneatcoretesting.NewMemoryDB(), write: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return otherGuardFaultWriteTx{ReadwriteTransaction: tx, onUpdate: func(*record.Key) error { return injected }}
	}}
	if err := otherGuardReadwrite(t, writeFault, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return applyPendingSpaceFunding(ctx, tx, partyRef, charge)
	}); !errors.Is(err, injected) {
		t.Fatalf("quota update = %v", err)
	}
	clear := spaceAccessFunding{PendingAdmission: f.admission, ClearSlot: true}
	clearFault := otherGuardFaultDB{DB: sneatcoretesting.NewMemoryDB(), write: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return otherGuardFaultWriteTx{ReadwriteTransaction: tx, onUpdate: func(*record.Key) error { return injected }}
	}}
	if err := otherGuardReadwrite(t, clearFault, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return applyPendingSpaceFunding(ctx, tx, partyRef, clear)
	}); !errors.Is(err, injected) {
		t.Fatalf("clear slot = %v", err)
	}
}

func otherGuardReadwrite(t *testing.T, db dal.DB, f func(context.Context, dal.ReadwriteTransaction) error) error {
	t.Helper()
	return db.RunReadwriteTransaction(context.Background(), f)
}

// otherGuardAddGrantedProject writes one more real native grant target. The
// caller supplies the exact linkage key so the same helper can seed a
// qualified (project@owner) or unqualified (project) graph edge.
func otherGuardAddGrantedProject(t *testing.T, f *otherGuardManagedGrantFixture, ownerSpace, grantee, projectID, title, commandID, linkageKey string, roles []string) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	roleSet := contract4linkage.RelationshipRoles{}
	for _, role := range roles {
		roleSet[role] = &contract4linkage.RelationshipRole{}
	}
	projectRecord, project := m.NewSharedLinkedProjectRecord(ownerSpace, projectID)
	project.Title = title
	project.Access = m.AccessProtected
	project.Storage = m.FirestoreStoreID
	project.LinkageRevision = 3
	project.Created = &m.Created{At: now}
	project.RelatedIDs = []string{contract4linkage.NoRelatedID}
	project.ProjectLifecycleEpoch = f.projectEpoch
	project.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": {
		grantee + "@" + grantee: {Associated: true, RolesOfItem: roleSet},
	}}}

	linkageRec := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", grantee), "ext", "linkage")
	linkage := new(spaceLinkageEndpoint)
	if err := f.db.Get(context.Background(), record.NewRecordWithData(linkageRec, linkage)); err != nil {
		t.Fatal(err)
	}
	linkage.Related["datatug"]["projects"][linkageKey] = &contract4linkage.RelatedItem{Associated: true, RolesToItem: roleSet}

	requestDigest := m.PaidSharedProjectCreateDigest(otherGuardOwner, ownerSpace, commandID, title, ownerSpace, "live", BusinessProjectProductID)
	ownerContact := m.ProjectOwnerContactProof{Version: 1, Contact: contactFixtureRef(ownerSpace, otherGuardOwnerContact), Role: "owner", CatalogVersion: "1"}
	admission := &m.ProjectAdmission{
		OwnerContact: ownerContact, Version: 2, Mode: "live", Product: BusinessProjectProductID,
		PayerID: ownerSpace, ActorID: otherGuardOwner, SpaceID: ownerSpace, ProjectID: projectID, CommandID: commandID,
		RequestDigest: requestDigest, ProfileVersion: "native-grant-profile", LimitsVersion: "native-grant-limits",
		SubscriptionID: "native-grant-subscription", OwnerGeneration: 1, CreatedAt: now,
		ServiceID: BusinessProjectServiceID, PlanID: BusinessMonthlyPlanID, PaidServiceProofID: "native-grant-proof",
		OwnerRevision: 1, UnlimitedProjects: true, UnlimitedContacts: true,
	}
	admissionRecord, storedAdmission := m.NewProjectAdmissionRecord(ownerSpace, projectID)
	*storedAdmission = *admission
	receiptRecord, receipt := m.NewSharedProjectCreateReceiptRecord(ownerSpace, commandID)
	*receipt = m.SharedProjectCreateReceipt{
		Version: 1, ActorID: ownerSpace, SpaceID: ownerSpace, CommandID: commandID, Title: title,
		RequestDigest: requestDigest, ProjectID: projectID, CreatedAt: now,
		PayerID: ownerSpace, Mode: "live", Product: BusinessProjectProductID, OwnerContact: ownerContact,
	}
	receipt.ActorID = otherGuardOwner
	admission.ActorID = otherGuardOwner
	*storedAdmission = *admission
	granteeRoot := f.rootEpoch
	if grantee != otherGuardGranteeSpace {
		granteeRoot = otherGuardEpoch("space", grantee)
	}
	contactID := otherGuardContact
	if grantee != otherGuardGranteeSpace {
		contactID = otherGuardContact
	}
	sealed := m.SpaceGrantAdmission{
		OwningSpaceID: ownerSpace, ProjectID: projectID, GranteeSpaceID: grantee, GrantGeneration: 1,
		RootLifecycleEpoch: granteeRoot, ProjectLifecycleEpoch: f.projectEpoch,
		MembershipGeneration: otherGuardEpoch("membership", grantee, contactID),
		BindingGeneration:    otherGuardEpoch("binding", grantee, contactID),
		ContactSpaceID:       grantee, ContactID: contactID, State: "admitted",
	}
	sealed.Seal()
	stateRec, state := spaceAccessStateRecord(contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(ownerSpace), ItemRef: coretypes.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: projectID}})
	if err := f.db.Get(context.Background(), stateRec); err != nil {
		state.Policy = m.SpaceAccessPolicyVersion
		state.Revision = 1
		state.Slots = map[string]spaceGrantSlot{grantee: {Generation: 1}}
	} else {
		state.Slots[grantee] = spaceGrantSlot{Generation: 1}
	}
	admissionRaw := m.NewSpaceAccessRecordRaw(ownerSpace, projectID, "spaceGrantAdmissions", sealed.Key(), &sealed)
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{projectRecord, admissionRecord, receiptRecord, record.NewRecordWithData(linkageRec, linkage), stateRec, admissionRaw})
	})
}

func TestGuardCoverageOtherListingResiduals(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	ctx := context.Background()
	// A second granted project with the same title exercises the key tie-break.
	otherGuardAddGrantedProject(t, f, otherGuardOwnerSpace, otherGuardGranteeSpace, "project2", f.project.Title, "native-grant-command-2", "project2@"+otherGuardOwnerSpace, []string{"viewer"})
	// An unqualified graph key belongs to the listing Space itself.
	otherGuardAddGrantedProject(t, f, otherGuardGranteeSpace, otherGuardGranteeSpace, "local", "Local project", "local-command", "local", []string{"viewer"})
	// An edge without a reciprocal grant is skipped, not disclosed.
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		linkageKey := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", otherGuardGranteeSpace), "ext", "linkage")
		linkage := new(spaceLinkageEndpoint)
		if err := tx.Get(ctx, record.NewRecordWithData(linkageKey, linkage)); err != nil {
			return err
		}
		linkage.Related["datatug"]["projects"]["orphan@"+otherGuardOwnerSpace] = &contract4linkage.RelatedItem{Associated: true}
		orphan, p := m.NewSharedLinkedProjectRecord(otherGuardOwnerSpace, "orphan")
		p.Title = "Orphan"
		p.Access = m.AccessProtected
		p.Storage = m.FirestoreStoreID
		p.LinkageRevision = 1
		p.RelatedIDs = []string{contract4linkage.NoRelatedID}
		p.ProjectLifecycleEpoch = f.projectEpoch
		return tx.SetMulti(ctx, []record.Record{record.NewRecordWithData(linkageKey, linkage), orphan})
	})

	service := &SharedProjectService{db: f.db}
	listing, err := service.ListSpaceProjects(ctx, otherGuardMember, otherGuardGranteeSpace)
	if err != nil {
		t.Fatal(err)
	}
	if len(listing) != 3 {
		t.Fatalf("listing = %+v", listing)
	}
	for i := 1; i < len(listing); i++ {
		if listing[i-1].Title > listing[i].Title {
			t.Fatalf("listing not sorted: %+v", listing)
		}
	}
	same := 0
	for _, row := range listing {
		if row.Title == f.project.Title {
			same++
		}
	}
	if same != 2 {
		t.Fatalf("expected both same-title grants, got %+v", listing)
	}

	// Linkage read failure is surfaced, not an empty directory.
	linkageKey := otherGuardKey(t, record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", otherGuardGranteeSpace), "ext", "linkage"), new(spaceLinkageEndpoint)))
	injected := errors.New("linkage read sentinel")
	if _, err = (&SharedProjectService{db: otherGuardTeamFault(f.db, linkageKey, injected)}).ListSpaceProjects(ctx, otherGuardMember, otherGuardGranteeSpace); !errors.Is(err, injected) {
		t.Fatalf("linkage fault = %v", err)
	}
	// A storage failure on the target project surfaces through the guard.
	projectKey := otherGuardKey(t, f.projectRecord)
	if err = (&SharedProjectService{db: otherGuardTeamFault(f.db, projectKey, injected)}).GuardLegacySpaceAssociation(ctx, otherGuardMember, otherGuardGranteeSpace, m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject}); !errors.Is(err, injected) {
		t.Fatalf("guard project fault = %v", err)
	}
}

func TestGuardCoverageOtherCloudRolesFailureAfterNativeAccess(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	ctx := context.Background()
	f.rewriteProject(t, func(p *m.SharedLinkedProject) { p.ConnectionCatalog = m.ConnectionCatalogOwn })
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := m.NewProjectAdmissionRecord(otherGuardOwnerSpace, otherGuardProject)
		return tx.Delete(ctx, r.Key())
	})
	// Add a genuine direct contact edge for the actor in the owning Space so the
	// second spaceAccessRoles call reads it after native access already passed.
	actorContact := contactFixtureRef(otherGuardOwnerSpace, "direct_contact")
	projectContact, contactGraph := m.NewProjectContactLinkageRecord(actorContact)
	contactGraph.RelatedIDs = []string{"-"}
	contactGraph.Related = contract4linkage.RelatedModules{"datatug": {"projects": contract4linkage.RelatedItems{
		"project": {Associated: true, RolesToItem: contract4linkage.RelationshipRoles{"viewer": {}}},
	}}}
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		pr, p := m.NewSharedLinkedProjectRecord(otherGuardOwnerSpace, otherGuardProject)
		if err := tx.Get(ctx, pr); err != nil {
			return err
		}
		if p.Related["contactus"] == nil {
			p.Related["contactus"] = contract4linkage.RelatedCollections{}
		}
		if p.Related["contactus"]["contacts"] == nil {
			p.Related["contactus"]["contacts"] = contract4linkage.RelatedItems{}
		}
		p.Related["contactus"]["contacts"]["direct_contact"] = &contract4linkage.RelatedItem{Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}}
		// The actor is also a current member of the owning Space for this direct
		// edge; the independent grant remains the content basis.
		space := dbo4spaceus.NewSpaceEntry(otherGuardOwnerSpace)
		if err := tx.Get(ctx, space.Record); err != nil {
			return err
		}
		space.Data.UserIDs = append(space.Data.UserIDs, otherGuardMember)
		user := dbo4userus.NewUserEntry(otherGuardMember)
		if err := tx.Get(ctx, user.Record); err != nil {
			return err
		}
		user.Data.SpaceIDs = append(user.Data.SpaceIDs, otherGuardOwnerSpace)
		user.Data.Spaces[otherGuardOwnerSpace] = &dbo4userus.UserSpaceBrief{SpaceBrief: space.Data.SpaceBrief, UserContactID: "direct_contact", Roles: []string{"member"}}
		module := dal4contactus.NewContactusSpaceEntry(otherGuardOwnerSpace)
		if err := tx.Get(ctx, module.Record); err != nil {
			// The owning Space had no contactus module yet in this fixture.
			module.Data.UserIDs = []string{otherGuardOwner}
		}
		module.Data.UserIDs = append(module.Data.UserIDs, otherGuardMember)
		brief := user.Data.ContactBrief
		brief.UserID = otherGuardMember
		brief.Roles = []string{"member"}
		module.Data.AddContact("direct_contact", &brief)
		contact := dal4contactus.NewContactEntry(otherGuardOwnerSpace, "direct_contact")
		contact.Data.ContactBrief = brief
		contact.Data.Status = dbmodels.StatusActive
		contact.Data.UserID = otherGuardMember
		contact.Data.Roles = []string{"member"}
		contact.Data.MembershipGeneration = otherGuardEpoch("membership", otherGuardOwnerSpace, "direct_contact")
		contact.Data.BindingGeneration = otherGuardEpoch("binding", otherGuardOwnerSpace, "direct_contact")
		contact.Data.RelatedIDs = []string{"-"}
		contact.Data.CreatedAt, contact.Data.CreatedBy = time.Now().UTC(), otherGuardMember
		return tx.SetMulti(ctx, []record.Record{pr, space.Record, user.Record, module.Record, contact.Record, projectContact})
	})
	calls := 0
	port := businessActivityContactReaderFunc(func(_ context.Context, _ dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		if ref != actorContact {
			return ProjectContactState{Ref: ref}, nil
		}
		calls++
		if calls >= 2 {
			return ProjectContactState{}, errInjectedSentinel
		}
		return ProjectContactState{Ref: ref, Exists: true, Active: true, UserID: otherGuardMember}, nil
	})
	service := f.service()
	service.ownerLinks.contacts = port
	if _, _, err := service.readManagedCloudAccess(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject); !errors.Is(err, errInjectedSentinel) {
		t.Fatalf("spaceAccessRoles failure = %v", err)
	}
	if calls < 2 {
		t.Fatalf("expected native access then roles call, got %d contact reads", calls)
	}
}

func TestGuardCoverageOtherManagedCloudResiduals(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	ctx := context.Background()
	// Promote the fixture project to a managed cloud project and remove the
	// owner admission so the native cloud access falls back to the current grant
	// generation instead of an unproved owner admission.
	f.rewriteProject(t, func(p *m.SharedLinkedProject) { p.ConnectionCatalog = m.ConnectionCatalogOwn })
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := m.NewProjectAdmissionRecord(otherGuardOwnerSpace, otherGuardProject)
		return tx.Delete(ctx, r.Key())
	})
	service := f.service()
	service.paid = &PaidSharedProjectOptions{}
	service.now = func() time.Time { return time.Now().UTC() }

	// spaceAccessRoles failure after native access success.
	stateKey := otherGuardKey(t, func() record.Record { r, _ := spaceAccessStateRecord(f.projectRef); return r }())
	stateReads := 0
	failSecondState := otherGuardFaultDB{DB: f.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onGet: func(got *record.Key) error {
			if got.String() == string(stateKey) {
				stateReads++
				if stateReads == 2 {
					return errInjectedSentinel
				}
			}
			return nil
		}}
	}}
	if _, _, err := (&SharedProjectService{db: failSecondState, ownerLinks: service.ownerLinks, now: service.now, rootLifecycle: service.rootLifecycle}).readManagedCloudAccess(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject); !errors.Is(err, errInjectedSentinel) {
		t.Fatalf("spaceAccessRoles failure = %v", err)
	}

	// Explicit state read failure after successful access+roles.
	stateReads = 0
	failThirdState := otherGuardFaultDB{DB: f.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onGet: func(got *record.Key) error {
			if got.String() == string(stateKey) {
				stateReads++
				if stateReads == 4 {
					return errInjectedSentinel
				}
			}
			return nil
		}}
	}}
	if _, _, err := (&SharedProjectService{db: failThirdState, ownerLinks: service.ownerLinks, now: service.now, rootLifecycle: service.rootLifecycle}).readManagedCloudAccess(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject); !errors.Is(err, errInjectedSentinel) {
		t.Fatalf("state read failure = %v", err)
	}

	// Unconfigured clock fails closed without touching the store.
	if _, found, err := (&SharedProjectService{db: f.db}).readManagedCloudAI(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject); found || err != nil {
		t.Fatalf("nil clock = %v/%v", found, err)
	}

	// The second owner-admission read (after native access) is surfaced.
	admissionKey := otherGuardKey(t, func() record.Record {
		r, _ := m.NewProjectAdmissionRecord(otherGuardOwnerSpace, otherGuardProject)
		return r
	}())
	admissionReads := 0
	failSecondAdmission := otherGuardFaultDB{DB: f.db, read: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return otherGuardFaultTx{ReadTransaction: tx, onGet: func(got *record.Key) error {
			if got.String() == string(admissionKey) {
				admissionReads++
				if admissionReads == 2 {
					return errInjectedSentinel
				}
			}
			return nil
		}}
	}}
	if _, _, err := (&SharedProjectService{db: failSecondAdmission, ownerLinks: service.ownerLinks, now: service.now, rootLifecycle: service.rootLifecycle, paid: service.paid}).readManagedCloudAI(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject); !errors.Is(err, errInjectedSentinel) {
		t.Fatalf("admission read failure = %v", err)
	}
}

var errInjectedSentinel = errors.New("guard other injected sentinel")

func otherGuardLifecycleServiceOn(db dal.DB, contacts CurrentProjectContactPort) *SharedProjectService {
	catalog := projectRoleCatalog{version: "1", owner: "owner", roles: map[string]struct{}{"owner": {}, "viewer": {}}}
	return &SharedProjectService{db: db, now: time.Now, ownerLinks: &sharedProjectOwnerLinks{contacts: contacts, catalog: catalog}}
}

func otherGuardContactStateFunc(f func(contract4linkage.RelationshipEntityRef) ProjectContactState) CurrentProjectContactPort {
	return businessActivityContactReaderFunc(func(_ context.Context, _ dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		return f(ref), nil
	})
}

func TestGuardCoverageOtherLifecyclePartiesAndOwned(t *testing.T) {
	ctx := context.Background()
	ref := cloudProjectRef("space", "project")
	contactRef := contactFixtureRef("space", "c")

	// 236: malformed direct party roles are an unauthorized read, not a party.
	service := otherGuardLifecycleServiceOn(sneatcoretesting.NewMemoryDB(), projectContactFixturePort{})
	project := &m.SharedLinkedProject{}
	project.RelatedIDs = []string{"-"}
	project.Related = contract4linkage.RelatedModules{"contactus": {"contacts": contract4linkage.RelatedItems{
		"c": {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"bogus": {}}},
	}}}
	if err := otherGuardReadonly(t, service.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := service.readCloudProjectDirectParties(ctx, tx, ref, project); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("party role error = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	owned := func(db dal.DB, actor string) error {
		return db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := otherGuardLifecycleServiceOn(db, projectContactFixturePort{}).readOwnedCloudProject(ctx, tx, actor, "space", "project")
			return err
		})
	}
	// 274: an unavailable project is not found.
	if err := owned(sneatcoretesting.NewMemoryDB(), "actor"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("missing owned project = %v", err)
	}
	// 277: a storage read error is preserved.
	projectRecord, _ := m.NewSharedLinkedProjectRecord("space", "project")
	projectKey := otherGuardKey(t, projectRecord)
	if err := owned(otherGuardTeamFault(sneatcoretesting.NewMemoryDB(), projectKey, errInjectedSentinel), "actor"); !errors.Is(err, errInjectedSentinel) {
		t.Fatalf("owned project read error = %v", err)
	}
	// 283: a managed project's unauthorized lifecycle role read is not found.
	managedDB := sneatcoretesting.NewMemoryDB()
	managedRecord, managed := m.NewSharedLinkedProjectRecord("space", "project")
	managed.Access = m.AccessProtected
	managed.Storage = m.FirestoreStoreID
	managed.ConnectionCatalog = m.ConnectionCatalogOwn
	managed.LinkageRevision = 3
	managed.ProjectLifecycleEpoch = otherGuardEpoch("managed")
	managed.RelatedIDs = []string{"-"}
	managed.Related = contract4linkage.RelatedModules{"contactus": {"contacts": contract4linkage.RelatedItems{
		"c": {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"bogus": {}}},
	}}}
	otherGuardWrite(t, managedDB, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, managedRecord) })
	managedService := otherGuardLifecycleServiceOn(managedDB, otherGuardContactStateFunc(func(contract4linkage.RelationshipEntityRef) ProjectContactState {
		return ProjectContactState{Ref: contactRef, Exists: true, Active: true, UserID: "actor"}
	}))
	if err := managedDB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := managedService.readOwnedCloudProject(ctx, tx, "actor", "space", "project")
		return err
	}); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("managed role error = %v", err)
	}

	// Non-managed private project with a valid party graph.
	privateDB := sneatcoretesting.NewMemoryDB()
	privateRecord, private := m.NewSharedLinkedProjectRecord("space", "project")
	private.Access = m.AccessPrivate
	private.ConnectionCatalog = m.ConnectionCatalogOwn
	private.RelatedIDs = []string{"-"}
	private.Related = contract4linkage.RelatedModules{"contactus": {"contacts": contract4linkage.RelatedItems{
		"c": {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"owner": {}}},
	}}}
	spaceRecord := dbo4spaceus.NewSpaceEntry("space")
	spaceRecord.Data.Type = "company"
	spaceRecord.Data.Status = dbmodels.StatusActive
	spaceRecord.Data.Title = "Space"
	spaceRecord.Data.Version = 1
	spaceRecord.Data.CreatedAt, spaceRecord.Data.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	spaceRecord.Data.CreatedBy, spaceRecord.Data.UpdatedBy = "other", "other"
	spaceRecord.Data.UserIDs = []string{"other"}
	privateContactRef := contactFixtureRef("space", "c")
	privateContactRecord, privateContactGraph := m.NewProjectContactLinkageRecord(privateContactRef)
	privateContactGraph.RelatedIDs = []string{"-"}
	privateContactGraph.Related = contract4linkage.RelatedModules{"datatug": {"projects": contract4linkage.RelatedItems{
		"project": {Associated: true, RolesToItem: contract4linkage.RelationshipRoles{"owner": {}}},
	}}}
	otherGuardWrite(t, privateDB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{privateRecord, spaceRecord.Record, privateContactRecord})
	})
	// 301: duplicate parties are an unauthorized read.
	duplicateDB := sneatcoretesting.NewMemoryDB()
	duplicateRecord, duplicate := m.NewSharedLinkedProjectRecord("space", "project")
	duplicate.Access = m.AccessPrivate
	duplicate.ConnectionCatalog = m.ConnectionCatalogOwn
	duplicate.RelatedIDs = []string{"-"}
	duplicate.Related = contract4linkage.RelatedModules{"contactus": {"contacts": contract4linkage.RelatedItems{
		"c":  {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
		"c2": {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
	}}}
	duplicateRef := cloudProjectRef("space", "project")
	contacts := make([]record.Record, 0, 2)
	for _, id := range []string{"c", "c2"} {
		contactRef := contactFixtureRef("space", id)
		contactRecord, graph := m.NewProjectContactLinkageRecord(contactRef)
		graph.RelatedIDs = []string{"-"}
		graph.Related = contract4linkage.RelatedModules{"datatug": {"projects": contract4linkage.RelatedItems{
			"project": {Associated: true, RolesToItem: contract4linkage.RelationshipRoles{"viewer": {}}},
		}}}
		_ = duplicateRef
		contacts = append(contacts, contactRecord)
	}
	otherGuardWrite(t, duplicateDB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, append(contacts, duplicateRecord, spaceRecord.Record))
	})
	duplicateService := otherGuardLifecycleServiceOn(duplicateDB, otherGuardContactStateFunc(func(ref contract4linkage.RelationshipEntityRef) ProjectContactState {
		return ProjectContactState{Ref: ref, Exists: true, Active: true, UserID: "other"}
	}))
	if err := duplicateDB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := duplicateService.readOwnedCloudProject(ctx, tx, "actor", "space", "project")
		return err
	}); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("duplicate party error = %v", err)
	}
	// 304: a party read error is preserved.
	errorService := otherGuardLifecycleServiceOn(privateDB, businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		return ProjectContactState{}, errInjectedSentinel
	}))
	if err := privateDB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := errorService.readOwnedCloudProject(ctx, tx, "actor", "space", "project")
		return err
	}); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("party read error = %v", err)
	}
	// 308: an actor with no party is not found.
	validService := otherGuardLifecycleServiceOn(privateDB, otherGuardContactStateFunc(func(contract4linkage.RelationshipEntityRef) ProjectContactState {
		return ProjectContactState{Ref: contactRef, Exists: true, Active: true, UserID: "other"}
	}))
	if err := privateDB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := validService.readOwnedCloudProject(ctx, tx, "actor", "space", "project")
		return err
	}); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("missing party = %v", err)
	}
}

func TestGuardCoverageOtherLifecycleSpaceEdgesAndRefunds(t *testing.T) {
	now := time.Now().UTC()
	project := &m.SharedLinkedProject{}
	project.Title = "Project"
	project.RelatedIDs = []string{"-"}
	project.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": contract4linkage.RelatedItems{
		"space@space": {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
	}}}
	// 607: malformed project Space map.
	bad := *project
	bad.Related = contract4linkage.RelatedModules{"spaceus": {"spaces": contract4linkage.RelatedItems{"not-qualified": {}}}}
	if err := otherGuardReadwrite(t, sneatcoretesting.NewMemoryDB(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if _, err := readCloudProjectSpaceEdgeRemovals(ctx, tx, "space", "project", &bad, "actor", now); err == nil {
			t.Fatal("malformed space map accepted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 615: linkage read failure.
	linkageKey := otherGuardKey(t, record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "space"), "ext", "linkage"), new(spaceLinkageEndpoint)))
	linkageFault := otherGuardFaultDB{DB: sneatcoretesting.NewMemoryDB(), write: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return otherGuardFaultWriteTx{ReadwriteTransaction: tx, onGet: func(got *record.Key) error {
			if got.String() == string(linkageKey) {
				return errInjectedSentinel
			}
			return nil
		}}
	}}
	if err := otherGuardReadwrite(t, linkageFault, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if _, err := readCloudProjectSpaceEdgeRemovals(ctx, tx, "space", "project", project, "actor", now); !errors.Is(err, errInjectedSentinel) {
			t.Fatalf("linkage read = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 619: a sub-pathed edge cannot be removed safely.
	conflictDB := sneatcoretesting.NewMemoryDB()
	conflict := &spaceLinkageEndpoint{Version: 1}
	conflict.RelatedIDs = []string{"-"}
	conflict.Related = contract4linkage.RelatedModules{"datatug": {"projects": contract4linkage.RelatedItems{
		"project@space": {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
		"project":       {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
	}}}
	otherGuardWrite(t, conflictDB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "space"), "ext", "linkage"), conflict))
	})
	if err := otherGuardReadwrite(t, conflictDB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if _, err := readCloudProjectSpaceEdgeRemovals(ctx, tx, "space", "project", project, "actor", now); !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("sub-path edge = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 622: a linkage without the project edge is a no-op.
	emptyDB := sneatcoretesting.NewMemoryDB()
	empty := &spaceLinkageEndpoint{Version: 1}
	empty.RelatedIDs = []string{"-"}
	otherGuardWrite(t, emptyDB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", "space"), "ext", "linkage"), empty))
	})
	if err := otherGuardReadwrite(t, emptyDB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		removals, err := readCloudProjectSpaceEdgeRemovals(ctx, tx, "space", "project", project, "actor", now)
		if err != nil || len(removals) != 0 {
			t.Fatalf("empty edge removals = %+v %v", removals, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 721/727/736: immutable refund provenance is the only release authority.
	held := *project
	held.QuotaSlot = &m.CloudProjectQuotaSlot{}
	release := func(receipt *m.SharedProjectCreateReceipt, payer cloudOwnerPayer) error {
		return otherGuardReadwrite(t, sneatcoretesting.NewMemoryDB(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			mode := ""
			if receipt != nil && receipt.PayerID != "" {
				_ = mode
			}
			_, _, _, err := (&SharedProjectService{paid: &PaidSharedProjectOptions{}, now: time.Now}).readCloudProjectQuotaRelease(ctx, tx, "space", "project", &held, receipt, payer)
			return err
		})
	}
	if err := release(&m.SharedProjectCreateReceipt{PayerID: "bad/id", Mode: "live", Product: "datatug"}, cloudOwnerPayer{}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("invalid payer = %v", err)
	}
	if err := release(&m.SharedProjectCreateReceipt{OwnerContact: m.ProjectOwnerContactProof{Version: 1, Role: "owner", CatalogVersion: "1", Contact: contactFixtureRef("space", "c")}}, cloudOwnerPayer{id: "payer"}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("owner contact refund = %v", err)
	}
	if err := release(nil, cloudOwnerPayer{id: "payer"}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("acting payer refund = %v", err)
	}
}

func TestGuardCoverageOtherLifecycleRotationSeam(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	ctx := context.Background()
	f.rewriteProject(t, func(p *m.SharedLinkedProject) {
		p.ConnectionCatalog = m.ConnectionCatalogOwn
		p.Related["spaceus"]["spaces"][otherGuardGranteeSpace+"@"+otherGuardGranteeSpace].RolesOfItem = contract4linkage.RelationshipRoles{"owner": {}}
	})
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		linkageKey := record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", otherGuardGranteeSpace), "ext", "linkage")
		linkage := new(spaceLinkageEndpoint)
		if err := tx.Get(ctx, record.NewRecordWithData(linkageKey, linkage)); err != nil {
			return err
		}
		linkage.Related["datatug"]["projects"][otherGuardProject+"@"+otherGuardOwnerSpace].RolesToItem = contract4linkage.RelationshipRoles{"owner": {}}
		return tx.Set(ctx, record.NewRecordWithData(linkageKey, linkage))
	})
	service := f.service()
	original := rotateProjectLifecycleEpoch
	t.Cleanup(func() { rotateProjectLifecycleEpoch = original })
	rotateProjectLifecycleEpoch = func(*m.SharedLinkedProject) error { return errInjectedSentinel }
	if err := service.SetCloudProjectArchived(ctx, otherGuardMember, CloudProjectArchiveCommand{SpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject, Archived: true}); !errors.Is(err, errInjectedSentinel) {
		t.Fatalf("rotation seam = %v", err)
	}
	// The failed transition left no archive stamp.
	otherGuardMustReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(otherGuardOwnerSpace, otherGuardProject)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if p.Archived != nil || p.ProjectLifecycleEpoch != f.projectEpoch {
			t.Fatalf("failed rotation mutated project: %+v", p)
		}
		return nil
	})
}

func TestGuardCoverageOtherSourceDispatchCloningResiduals(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)

	// A real SourcePin marshal error (year 10000) is preserved.
	badPin := dispatchTestExecution()
	badPin.SourcePin.Revision.AcceptedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, _, err := (&DetectiveService{project: project}).newSpaceSourceDispatch(badPin); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("source pin marshal = %v", err)
	}

	// The closed typed-input decode branch is a labelled serializer-port
	// failure; production keeps the real json.Unmarshal default.
	originalUnmarshal := sourceDispatchUnmarshalJSON
	t.Cleanup(func() { sourceDispatchUnmarshalJSON = originalUnmarshal })
	sourceDispatchUnmarshalJSON = func([]byte, any) error { return errInjectedSentinel }
	if _, _, err := (&DetectiveService{project: project}).newSpaceSourceDispatch(dispatchTestExecution()); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("typed input decode = %v", err)
	}
	sourceDispatchUnmarshalJSON = originalUnmarshal

	// Commitment marshal failure after a marshal-free capture is propagated.
	originalMarshal := sourceDispatchMarshalJSON
	t.Cleanup(func() { sourceDispatchMarshalJSON = originalMarshal })
	sourceDispatchMarshalJSON = func(any) ([]byte, error) { return nil, errInjectedSentinel }
	plain := HostedSavedQueryExecution{ActorID: "actor", SpaceID: "space", ProjectID: "project", QueryID: "query", QueryJSON: []byte(`{"q":1}`)}
	if _, _, err := (&DetectiveService{project: project}).newSpaceSourceDispatch(plain); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("commitment marshal = %v", err)
	}

	// The outgoing second clone failure is propagated too. The first clone and
	// the commitment use the real serializer; the third marshal call is the
	// independent outgoing copy.
	calls := 0
	sourceDispatchMarshalJSON = func(value any) ([]byte, error) {
		calls++
		if calls == 3 {
			return nil, errInjectedSentinel
		}
		return json.Marshal(value)
	}
	withInputs := HostedSavedQueryExecution{ActorID: "actor", SpaceID: "space", ProjectID: "project", QueryID: "query", QueryJSON: []byte(`{"q":1}`), Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("1"))}}
	if _, _, err := (&DetectiveService{project: project}).newSpaceSourceDispatch(withInputs); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("outgoing clone = %v", err)
	}
	sourceDispatchMarshalJSON = originalMarshal
}

func TestGuardCoverageOtherOVDBFenceRefusesBeforeTransport(t *testing.T) {
	files, err := template4datatug.DemoProjectFiles("datatug")
	if err != nil {
		t.Fatal(err)
	}
	var definition datatug.QueryDefWithFolderPath
	if err := json.Unmarshal(files["datatug/queries/hosted/chinook-customer-preview.query.json"], &definition.QueryDef); err != nil {
		t.Fatal(err)
	}
	definition.FolderPath = "hosted"
	definition.Text = string(files["datatug/queries/hosted/chinook-customer-preview.query.tugql.yaml"])
	definition.StructuredBody = true
	encoded, err := json.Marshal(definition)
	if err != nil {
		t.Fatal(err)
	}
	called := 0
	executor := &HostedOVDBExecutor{
		Origin:         "https://demodb.dev/ovdb",
		AllowedSources: map[string]map[string]bool{"chinook": {"Customer": true}},
		Now:            func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC) },
		Client: &http.Client{Transport: detectiveRoundTrip(func(*http.Request) (*http.Response, error) {
			called++
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"records":[],"complete":true}`)), Header: make(http.Header)}, nil
		})},
	}
	request := HostedSavedQueryExecution{ProjectID: "demo", QueryID: "hosted/chinook-customer-preview", Revision: "r1", QueryJSON: encoded, Inputs: map[string]apicontract.TypedValueOrSet{"customer": apicontract.ScalarValue(apicontract.NewIntegerValue("7"))}}
	// An already consumed native fence and a source-unbound fence both refuse
	// with their exact error before the transport is touched.
	request.dispatch = &spaceSourceDispatch{used: true}
	if _, err := executor.ExecuteSavedQuery(context.Background(), request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("used fence = %v", err)
	}
	if called != 0 {
		t.Fatalf("used fence reached transport: %d", called)
	}
	request.dispatch = &spaceSourceDispatch{}
	if _, err := executor.ExecuteSavedQuery(context.Background(), request); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unbound fence = %v", err)
	}
	if called != 0 {
		t.Fatalf("unbound fence reached transport: %d", called)
	}
}

func TestGuardCoverageOtherFreshEpochSeams(t *testing.T) {
	original := initializeProjectLifecycleEpoch
	t.Cleanup(func() { initializeProjectLifecycleEpoch = original })

	assertAbsent := func(t *testing.T, db dal.DB, key *record.Key) {
		t.Helper()
		var data map[string]any
		if err := db.Get(context.Background(), record.NewRecordWithData(key, &data)); !record.IsNotFound(err) {
			t.Fatalf("record %s exists or is unreadable: %v", key, err)
		}
	}
	readOwnerLink := func(t *testing.T, db dal.DB, ref contract4linkage.RelationshipEntityRef) *contract4linkage.WithRelatedAndIDs {
		t.Helper()
		r, graph := m.NewProjectContactLinkageRecord(ref)
		if err := db.Get(context.Background(), r); err != nil {
			t.Fatalf("read owner link %s: %v", r.Key(), err)
		}
		return graph
	}

	// Both create entry points install a counting sentinel over the real default
	// initializer. Each must hit it exactly once; the baseline fixtures are
	// otherwise valid, so no earlier error can preempt the initializer.
	t.Run("paid shared create", func(t *testing.T) {
		prev := initializeProjectLifecycleEpoch
		t.Cleanup(func() { initializeProjectLifecycleEpoch = prev })
		db, paidService, _ := paidCreateFixture(t)
		ownerRef := contactFixtureRef("space", "owner-contact")
		projectRecord, _ := m.NewSharedLinkedProjectRecord("space", "project-1")
		receiptRecord, _ := m.NewSharedProjectCreateReceiptRecord("space", "command")
		assertAbsent(t, db, projectRecord.Key())
		assertAbsent(t, db, receiptRecord.Key())
		quotaBefore := paidQuota(t, db)
		ownerBefore := readOwnerLink(t, db, ownerRef)

		hits := 0
		initializeProjectLifecycleEpoch = func(*m.SharedLinkedProject) error {
			hits++
			return errInjectedSentinel
		}
		if _, err := paidService.Create(context.Background(), sharedCommand()); !errors.Is(err, errInjectedSentinel) {
			t.Fatalf("shared create init = %v", err)
		}
		if hits != 1 {
			t.Fatalf("shared create initializer hits = %d, want 1", hits)
		}
		// The initializer failure precedes every write in this transaction. These
		// exact keys are asserted; this is not a whole-database rollback claim.
		assertAbsent(t, db, projectRecord.Key())
		assertAbsent(t, db, receiptRecord.Key())
		if after := paidQuota(t, db); !reflect.DeepEqual(quotaBefore, after) {
			t.Fatalf("paid quota changed: before=%+v after=%+v", quotaBefore, after)
		}
		if after := readOwnerLink(t, db, ownerRef); !reflect.DeepEqual(ownerBefore, after) {
			t.Fatalf("paid owner link changed: before=%+v after=%+v", ownerBefore, after)
		}
	})

	t.Run("cloud create", func(t *testing.T) {
		prev := initializeProjectLifecycleEpoch
		t.Cleanup(func() { initializeProjectLifecycleEpoch = prev })
		db, cloudService, _ := cloudProjectServiceFixture(t)
		spaceID := "spcmd1"
		projectID := CloudProjectID("actor", "cmd1")
		ownerRef := contactFixtureRef(spaceID, "owner-contact")
		ownerRecord, _ := m.NewProjectContactLinkageRecord(ownerRef)
		projectRecord, _ := m.NewSharedLinkedProjectRecord(spaceID, projectID)
		receiptRecord, _ := m.NewSharedProjectCreateReceiptRecord(spaceID, "cmd1")
		assertAbsent(t, db, cloudSpaceKey(spaceID))
		assertAbsent(t, db, projectRecord.Key())
		assertAbsent(t, db, receiptRecord.Key())
		assertAbsent(t, db, ownerRecord.Key())
		quotaBefore := paidQuota(t, db)

		hits := 0
		initializeProjectLifecycleEpoch = func(*m.SharedLinkedProject) error {
			hits++
			return errInjectedSentinel
		}
		if _, err := cloudService.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, errInjectedSentinel) {
			t.Fatalf("cloud create init = %v", err)
		}
		if hits != 1 {
			t.Fatalf("cloud create initializer hits = %d, want 1", hits)
		}
		// The cloud initializer failure precedes the Space Apply, project insert,
		// owner graph and receipt writes, so those exact keys stay absent.
		assertAbsent(t, db, cloudSpaceKey(spaceID))
		assertAbsent(t, db, projectRecord.Key())
		assertAbsent(t, db, receiptRecord.Key())
		assertAbsent(t, db, ownerRecord.Key())
		if after := paidQuota(t, db); !reflect.DeepEqual(quotaBefore, after) {
			t.Fatalf("cloud fixture quota changed: before=%+v after=%+v", quotaBefore, after)
		}
	})

	// The real initializer still mints a canonical epoch in production.
	initializeProjectLifecycleEpoch = original
	project := new(m.SharedLinkedProject)
	if err := initializeProjectLifecycleEpoch(project); err != nil || len(project.ProjectLifecycleEpoch) != 32 {
		t.Fatalf("default initializer = %q %v", project.ProjectLifecycleEpoch, err)
	}
}

func TestGuardCoverageOtherQuickSearchManagedBranches(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	service := f.service()
	ctx := context.Background()
	manage, eligible, err := service.ReadQuickSearchAccess(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject, false)
	if err != nil || manage || eligible {
		t.Fatalf("managed quick search = %v/%v/%v", manage, eligible, err)
	}
	// Revoked grant is a denial through the native managed branch.
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, state := spaceAccessStateRecord(f.projectRef)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		slot := state.Slots[otherGuardGranteeSpace]
		slot.Revoked = true
		state.Slots[otherGuardGranteeSpace] = slot
		return tx.Set(ctx, r)
	})
	if _, _, err = service.ReadQuickSearchAccess(ctx, otherGuardMember, otherGuardOwnerSpace, otherGuardProject, false); !errors.Is(err, qs.ErrDenied) {
		t.Fatalf("revoked quick search = %v", err)
	}
}

func TestGuardCoverageOtherManagedCutoverEntrypoints(t *testing.T) {
	f := otherGuardNewManagedGrantFixture(t)
	service := f.service()
	projectRef := f.projectRef

	// access_control.go: the managed (non-cloud) project returns the native
	// roles and management flag instead of re-deriving a legacy singleton owner.
	accessControl := &AccessControlService{options: AccessControlOptions{Project: service}}
	actor := AccessActor{Subject: dataaccess.Subject{Kind: dataaccess.User, ID: otherGuardMember}}
	if err := otherGuardReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		roles, manage, err := accessControl.projectRoles(ctx, tx, actor, AccessProjectScope{SpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject})
		if err != nil || manage || len(roles) != 1 || roles[0] != "viewer" {
			t.Fatalf("access control roles = %v/%v/%v", roles, manage, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// share_access.go: the managed query access is the native grant, not the
	// legacy party reader.
	if err := otherGuardReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(otherGuardOwnerSpace, otherGuardProject)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		access, err := service.readCloudProjectQueryAccess(ctx, tx, otherGuardMember, projectRef, p, false)
		if err != nil || !access.CanRun || access.CanSave {
			t.Fatalf("managed query access = %+v %v", access, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Promote to cloud and drop the unproved owner admission so the native
	// generation is the only funding basis.
	f.rewriteProject(t, func(p *m.SharedLinkedProject) { p.ConnectionCatalog = m.ConnectionCatalogOwn })
	otherGuardWrite(t, f.db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := m.NewProjectAdmissionRecord(otherGuardOwnerSpace, otherGuardProject)
		return tx.Delete(ctx, r.Key())
	})

	// invite/join managed cutover refuses typed assignment through the ordinary
	// legacy entrypoints.
	if err := otherGuardReadonly(t, f.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := service.readCloudInviteAuthority(ctx, tx, otherGuardOwner, CloudProjectInviteCommand{SpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject})
		var access *SpaceAccessError
		if !errors.As(err, &access) || access.Code != "typed_assignment_required" {
			t.Fatalf("invite managed = %v", err)
		}
		_, _, err = service.readCloudJoinTarget(ctx, tx, otherGuardOwner, CloudProjectJoinCommand{SpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject})
		if !errors.As(err, &access) || access.Code != "typed_assignment_required" {
			t.Fatalf("join managed = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// shared_project_query.go: a project read failure during the write-service
	// check is preserved, not treated as a successful grant.
	projectKey := otherGuardKey(t, f.projectRecord)
	writeService := &SharedProjectService{db: otherGuardTeamFault(f.db, projectKey, errInjectedSentinel), now: time.Now, ownerLinks: service.ownerLinks, rootLifecycle: service.rootLifecycle, paid: service.paid}
	if err := otherGuardReadonly(t, writeService.db, func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := writeService.verifyQueryProjectWriteService(ctx, tx, sharedProjectQueryAccess{spaceGrantProject: &m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: otherGuardOwnerSpace, ProjectID: otherGuardProject}}, time.Now()); !errors.Is(err, errInjectedSentinel) {
			t.Fatalf("write service project read = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGuardCoverageOtherProjectTeamsSkipAndSetLimit(t *testing.T) {
	service, team, fault := otherGuardTeamFixture(t)
	ctx := context.Background()
	ref := m.TeamProjectRef{StoreID: m.FirestoreStoreID, SpaceID: "", ProjectID: "project"}
	otherGuardWrite(t, fault.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, otherGuardAssociation(t, team, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "project"}))
	})
	// A second valid team with no association is skipped, not an error.
	emptyTeam := "empty_team"
	otherGuardSeedTeamSpace(t, fault.DB, emptyTeam, func(space *dbo4spaceus.SpaceDbo) { space.UserIDs = []string{"actor"} })
	otherGuardSeedTeamContact(t, fault.DB, emptyTeam)
	otherGuardSetUserSpaces(t, fault.DB, "actor", map[string]*dbo4userus.UserSpaceBrief{
		team:      {UserContactID: "team_contact", Roles: []string{"owner"}, Type: "company", Title: "Team"},
		emptyTeam: {UserContactID: "team_contact", Roles: []string{"owner"}, Type: "company", Title: "Empty"},
	})
	got, err := service.ProjectTeams(ctx, "actor", ref)
	if err != nil || len(got.TeamIDs) != 1 || got.TeamIDs[0] != team {
		t.Fatalf("skip empty team = %+v %v", got, err)
	}

	// Linking a new association when the team already holds the maximum fails
	// without writing the new row.
	otherGuardSetUserSpaces(t, fault.DB, "actor", map[string]*dbo4userus.UserSpaceBrief{
		team: {UserContactID: "team_contact", Roles: []string{"owner"}, Type: "company", Title: "Team"},
	})
	records := make([]record.Record, 0, MaxTeamProjects)
	for i := 0; i < MaxTeamProjects-1; i++ {
		records = append(records, otherGuardAssociation(t, team, m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "limit" + string(rune('A'+i/26)) + string(rune('a'+i%26))}))
	}
	otherGuardWrite(t, fault.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.SetMulti(ctx, records) })
	newProject, np := m.NewProjectRecord("overflow")
	np.Title = "Overflow"
	np.UserIDs = []string{"actor"}
	otherGuardWrite(t, fault.DB, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, newProject) })
	newRef := m.TeamProjectRef{StoreID: m.FirestoreStoreID, ProjectID: "overflow"}
	if err = service.SetProjectTeam(ctx, "actor", team, newRef, true); !errors.Is(err, ErrTeamLimit) {
		t.Fatalf("set limit = %v", err)
	}
}

func TestGuardCoverageOtherDeleteSpaceEdgeReadFailure(t *testing.T) {
	db, service, _ := cloudProjectServiceFixture(t)
	ctx := context.Background()
	ref := mustCreateCloudProject(t, service)
	projectRecord, project := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(ctx, projectRecord); err != nil {
		t.Fatal(err)
	}
	// Add a reciprocal grantee Space edge so the delete has a Space edge to read.
	grantee := "grantee_space"
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(grantee))
	space.Data.Type = "company"
	space.Data.Status = dbmodels.StatusActive
	space.Data.Title = "Grantee"
	space.Data.Version = 1
	space.Data.CreatedAt, space.Data.UpdatedAt = time.Now().UTC(), time.Now().UTC()
	space.Data.CreatedBy, space.Data.UpdatedBy = "actor", "actor"
	project.Related["spaceus"] = contract4linkage.RelatedCollections{"spaces": contract4linkage.RelatedItems{
		string(grantee) + "@" + string(grantee): {Associated: true, RolesOfItem: contract4linkage.RelationshipRoles{"viewer": {}}},
	}}
	otherGuardWrite(t, db, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.SetMulti(ctx, []record.Record{projectRecord, space.Record})
	})
	linkageKey := otherGuardKey(t, record.NewRecordWithData(record.NewKeyWithParentAndID(record.NewKeyWithID("spaces", string(grantee)), "ext", "linkage"), new(spaceLinkageEndpoint)))
	fault := otherGuardFaultDB{DB: db, write: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return otherGuardFaultWriteTx{ReadwriteTransaction: tx, onGet: func(got *record.Key) error {
			if got.String() == string(linkageKey) {
				return errInjectedSentinel
			}
			return nil
		}}
	}}
	err := fault.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		_, _, err := service.deleteCloudProjectCore(ctx, tx, "actor", cloudOwnerPayer{}, CloudProjectDeleteCommand{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, ConfirmTitle: project.Title}, time.Now().UTC())
		return err
	})
	if !errors.Is(err, errInjectedSentinel) {
		t.Fatalf("space edge read failure = %v", err)
	}
	// The live project record survived the aborted delete transaction.
	otherGuardMustReadonly(t, db, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, _ := m.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			t.Fatalf("project removed by failed delete: %v", err)
		}
		return nil
	})
}
