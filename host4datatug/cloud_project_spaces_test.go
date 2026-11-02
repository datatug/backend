// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/const4datatug"
	"github.com/datatug/backend/datatugext"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dto4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/extension"
	"github.com/sneat-co/sneat-go-core/facade"
)

type cloudIDs struct{}

func (cloudIDs) NewID(context.Context) (string, error) { return "unused", nil }

func cloudProjectService(t *testing.T, db dal.DB) *facade4datatug.SharedProjectService {
	t.Helper()
	registerContactusForPlanTests()
	_ = datatugext.Extension(cloudIDs{}) // declares DataTug's Space profile
	contacts := ProjectContacts()
	s, err := facade4datatug.NewDetectiveSharedProjectService(db, cloudIDs{}, time.Now, &facade4datatug.PaidProjectOwnerLinksOptions{
		Roles: facade4datatug.ProjectRoleCatalog{Version: "1", Roles: []string{"viewer", "contributor", "owner"}, OwnerRole: "owner"},
		Owner: contacts, Contacts: contacts,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureCloudProjects(CloudProjectSpaces()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCloudProjectSpacesCreateRealGroupSpaceAtomically(t *testing.T) {
	db, ctx := projectContactFixture(t)
	s := cloudProjectService(t, db)
	command := facade4datatug.CloudProjectCreateCommand{ActorID: projectActorTestID, CommandID: "first-project", Title: "My first project"}
	ref, err := s.CreateCloudProject(ctx, command)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if ref.SpaceID != CloudProjectSpaces().CloudProjectSpaceID(projectActorTestID, "first-project") {
		t.Fatalf("Space id %q differs from the derived id", ref.SpaceID)
	}
	space := dbo4spaceus.NewSpaceEntry(coretypes.SpaceID(ref.SpaceID))
	if err := db.Get(ctx, space.Record); err != nil {
		t.Fatal(err)
	}
	if space.Data.Type != coretypes.SpaceTypeGroup || space.Data.Title != "My first project" || !slices.Contains(space.Data.Modules, const4datatug.ExtensionID) || !space.Data.HasUserID(projectActorTestID) || space.Data.InviteGate != ProjectJoinInviteGate {
		t.Fatalf("Space = %+v", space.Data.SpaceBrief)
	}
	user := dbo4userus.NewUserEntry(projectActorTestID)
	if err := db.Get(ctx, user.Record); err != nil {
		t.Fatal(err)
	}
	brief := user.Data.GetUserSpaceInfoByID(space.ID)
	if brief == nil || !slices.Contains(brief.Roles, "owner") {
		t.Fatalf("user's spaces map lacks the new Space: %+v", brief)
	}
	contact := dal4contactus.NewContactEntry(space.ID, brief.UserContactID)
	if err := db.Get(ctx, contact.Record); err != nil {
		t.Fatal(err)
	}
	if contact.Data.UserID != projectActorTestID || len(contact.Data.RelatedIDs) < 2 {
		t.Fatalf("owner contact = %+v", contact.Data.WithRelatedAndIDs)
	}
	// The real contact port admits the owner to the private project.
	if summary, err := s.ReadSharedProjectSummary(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID); err != nil || len(summary) == 0 {
		t.Fatalf("owner summary = %s, %v", summary, err)
	}
	replay, err := s.CreateCloudProject(ctx, command)
	if err != nil || replay != ref {
		t.Fatalf("replay = %+v, %v", replay, err)
	}
	projectRecord, project := models4datatug.NewSharedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(ctx, projectRecord); err != nil || !project.DedicatedSpace || project.Access != models4datatug.AccessPrivate {
		t.Fatalf("project = %+v, %v", project, err)
	}
}

func TestCloudProjectSpacesRefusals(t *testing.T) {
	db, ctx := projectContactFixture(t)
	registerContactusForPlanTests()
	_ = datatugext.Extension(cloudIDs{})
	port := CloudProjectSpaces()
	request := facade4datatug.CloudProjectSpaceRequest{ActorID: projectActorTestID, CommandID: "cmd", Title: "Project", CreatedAt: time.Now().UTC()}
	prepare := func(ctx context.Context, request facade4datatug.CloudProjectSpaceRequest) (facade4datatug.PreparedCloudProjectSpace, error) {
		var prepared facade4datatug.PreparedCloudProjectSpace
		err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			var err error
			prepared, err = port.PrepareCloudProjectSpace(txCtx, tx, request)
			if err == nil {
				err = prepared.Apply(txCtx, tx)
			}
			return err
		})
		return prepared, err
	}
	if _, err := port.PrepareCloudProjectSpace(ctx, nil, request); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("nil tx = %v", err)
	}
	if _, err := prepare(facade.NewContextWithUserID(ctx, "someone-else"), request); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("foreign actor = %v", err)
	}
	missing := request
	missing.ActorID = "missing-user"
	if _, err := prepare(facade.NewContextWithUserID(ctx, "missing-user"), missing); !errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		t.Fatalf("missing user = %v", err)
	}
	t.Run("no profile", func(t *testing.T) {
		original := lookupSpaceProfile
		t.Cleanup(func() { lookupSpaceProfile = original })
		lookupSpaceProfile = func(coretypes.ExtID) (extension.SpaceRegistrationProfile, bool) {
			return extension.SpaceRegistrationProfile{}, false
		}
		if _, err := prepare(ctx, request); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("no profile = %v", err)
		}
	})
	t.Run("worker outcomes", func(t *testing.T) {
		original := createSpaceTxWorker
		t.Cleanup(func() { createSpaceTxWorker = original })
		failure := errors.New("worker failed")
		createSpaceTxWorker = func(context.Context, dal.ReadwriteTransaction, time.Time, dto4spaceus.CreateSpaceRequest, *facade4spaceus.CreateSpaceParams) error {
			return failure
		}
		if _, err := prepare(ctx, request); !errors.Is(err, failure) {
			t.Fatalf("worker error = %v", err)
		}
		createSpaceTxWorker = func(_ context.Context, _ dal.ReadwriteTransaction, _ time.Time, _ dto4spaceus.CreateSpaceRequest, p *facade4spaceus.CreateSpaceParams) error {
			p.Created = true
			p.Space = dbo4spaceus.NewSpaceEntryWithDbo("nobrief", &dbo4spaceus.SpaceDbo{})
			return nil
		}
		if _, err := prepare(ctx, request); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("no brief = %v", err)
		}
		createSpaceTxWorker = func(_ context.Context, _ dal.ReadwriteTransaction, _ time.Time, _ dto4spaceus.CreateSpaceRequest, p *facade4spaceus.CreateSpaceParams) error {
			p.Created = true
			p.Space = dbo4spaceus.NewSpaceEntryWithDbo(projectSpaceTestID, &dbo4spaceus.SpaceDbo{})
			return nil
		}
		if _, err := prepare(ctx, request); !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
			t.Fatalf("no contact record = %v", err)
		}
	})
	t.Run("existing Space read failure is returned", func(t *testing.T) {
		failure := errors.New("existing Space read failed")
		spaceID := coretypes.SpaceID(port.CloudProjectSpaceID(projectActorTestID, request.CommandID))
		called := false
		original := createSpaceTxWorker
		t.Cleanup(func() { createSpaceTxWorker = original })
		createSpaceTxWorker = func(context.Context, dal.ReadwriteTransaction, time.Time, dto4spaceus.CreateSpaceRequest, *facade4spaceus.CreateSpaceParams) error {
			called = true
			return nil
		}
		recording := &keyRecordingDB{DB: db}
		err := recording.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			_, prepareErr := port.PrepareCloudProjectSpace(txCtx, &failSpaceReadTx{ReadwriteTransaction: tx, spaceID: spaceID, err: failure}, request)
			return prepareErr
		})
		if !errors.Is(err, failure) {
			t.Fatalf("existing Space read failure = %v, want the original error", err)
		}
		if called {
			t.Fatal("worker ran after the existing Space read failed")
		}
		if len(recording.keys) != 0 {
			t.Fatalf("existing Space read failure wrote records: %v", recording.keys)
		}
		space := dbo4spaceus.NewSpaceEntry(spaceID)
		if err := db.Get(ctx, space.Record); !record.IsNotFound(err) {
			t.Fatalf("existing Space read failure left a Space: %v", err)
		}
	})
	t.Run("worker reports no created Space", func(t *testing.T) {
		called := false
		original := createSpaceTxWorker
		t.Cleanup(func() { createSpaceTxWorker = original })
		createSpaceTxWorker = func(_ context.Context, _ dal.ReadwriteTransaction, _ time.Time, _ dto4spaceus.CreateSpaceRequest, p *facade4spaceus.CreateSpaceParams) error {
			called = true
			p.Created = false
			return nil
		}
		command := request
		command.CommandID = "worker-no-space"
		spaceID := coretypes.SpaceID(port.CloudProjectSpaceID(projectActorTestID, command.CommandID))
		recording := &keyRecordingDB{DB: db}
		err := recording.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			_, prepareErr := port.PrepareCloudProjectSpace(txCtx, tx, command)
			return prepareErr
		})
		if !errors.Is(err, facade4datatug.ErrSharedProjectConflict) {
			t.Fatalf("worker without a created Space = %v", err)
		}
		if !called {
			t.Fatal("fake worker did not run")
		}
		if len(recording.keys) != 0 {
			t.Fatalf("Created=false wrote downstream records: %v", recording.keys)
		}
		space := dbo4spaceus.NewSpaceEntry(spaceID)
		if err := db.Get(ctx, space.Record); !record.IsNotFound(err) {
			t.Fatalf("Created=false left a Space: %v", err)
		}
	})
	created, err := prepare(ctx, request)
	if err != nil {
		t.Fatalf("first prepare: %v", err)
	}
	if _, err := prepare(ctx, request); !errors.Is(err, facade4datatug.ErrSharedProjectConflict) {
		t.Fatalf("existing Space = %v", err)
	}
	t.Run("existing Space preflight precedes worker", func(t *testing.T) {
		original := createSpaceTxWorker
		t.Cleanup(func() { createSpaceTxWorker = original })
		called := false
		createSpaceTxWorker = func(context.Context, dal.ReadwriteTransaction, time.Time, dto4spaceus.CreateSpaceRequest, *facade4spaceus.CreateSpaceParams) error {
			called = true
			return errors.New("worker must not run for an existing Space")
		}
		if _, err := prepare(ctx, request); !errors.Is(err, facade4datatug.ErrSharedProjectConflict) {
			t.Fatalf("existing Space preflight = %v", err)
		}
		if called {
			t.Fatal("existing Space reached the worker")
		}
	})
	// A broken owner graph is refused before anything is written.
	broken := request
	broken.CommandID = "broken"
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		prepared, err := port.PrepareCloudProjectSpace(txCtx, tx, broken)
		if err != nil {
			return err
		}
		prepared.OwnerGraph.RelatedIDs = []string{"not-a-marker"}
		return prepared.Apply(txCtx, tx)
	}); err == nil {
		t.Fatal("invalid owner graph applied")
	}
	// A Space record that already exists makes the insert fail.
	clash := request
	clash.CommandID = "clash"
	clashID := coretypes.SpaceID(port.CloudProjectSpaceID(projectActorTestID, "clash"))
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		prepared, err := port.PrepareCloudProjectSpace(txCtx, tx, clash)
		if err != nil {
			return err
		}
		return prepared.Apply(txCtx, &insertFailingTx{ReadwriteTransaction: tx})
	}); err == nil {
		t.Fatal("insert failure swallowed")
	}
	space := dbo4spaceus.NewSpaceEntry(clashID)
	if err := db.Get(ctx, space.Record); !record.IsNotFound(err) {
		t.Fatalf("failed apply left a Space: %v", err)
	}
	// A user read failure is returned as is.
	readFailure := errors.New("user read failed")
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := port.PrepareCloudProjectSpace(txCtx, &getFailingTx{ReadwriteTransaction: tx, err: readFailure}, request)
		return err
	}); !errors.Is(err, readFailure) {
		t.Fatalf("user read failure = %v", err)
	}
	if created.SpaceID == "" || created.OwnerContact.ItemRef.Collection != "contacts" {
		t.Fatalf("prepared = %+v", created)
	}
	func(contract4linkage.RelationshipEntityRef) {}(created.OwnerContact)
}

func TestCloudProjectSpacesRefuseInvalidUser(t *testing.T) {
	db, ctx := projectContactFixture(t)
	registerContactusForPlanTests()
	_ = datatugext.Extension(cloudIDs{})
	err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := CloudProjectSpaces().PrepareCloudProjectSpace(txCtx, corruptingUserTx{ReadwriteTransaction: tx}, facade4datatug.CloudProjectSpaceRequest{ActorID: projectActorTestID, CommandID: "c", Title: "T", CreatedAt: time.Now()})
		return err
	})
	if !errors.Is(err, facade4datatug.ErrSharedProjectUnavailable) {
		t.Fatalf("invalid user = %v", err)
	}
}

// corruptingUserTx returns a user record that fails validation.
type corruptingUserTx struct{ dal.ReadwriteTransaction }

func (t corruptingUserTx) Get(ctx context.Context, r record.Record) error {
	err := t.ReadwriteTransaction.Get(ctx, r)
	if user, ok := r.Data().(*dbo4userus.UserDbo); ok && err == nil {
		user.Status = "bogus"
	}
	return err
}

type insertFailingTx struct{ dal.ReadwriteTransaction }

func (insertFailingTx) InsertMulti(context.Context, []record.Record, ...dal.InsertOption) error {
	return errors.New("insert failed")
}

type getFailingTx struct {
	dal.ReadwriteTransaction
	err error
}

func (t *getFailingTx) Get(context.Context, record.Record) error { return t.err }

// failSpaceReadTx fails only the read of one existing Space, leaving the user
// read and every other record to the real transaction.
type failSpaceReadTx struct {
	dal.ReadwriteTransaction
	spaceID coretypes.SpaceID
	err     error
}

func (t *failSpaceReadTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == "spaces" && r.Key().ID == string(t.spaceID) {
		return t.err
	}
	return t.ReadwriteTransaction.Get(ctx, r)
}

// keyRecordingDB records the key of every write its transactions make.
type keyRecordingDB struct {
	dal.DB
	keys    []*record.Key
	deletes []*record.Key // also in keys
}

type keyRecordingTx struct {
	dal.ReadwriteTransaction
	db *keyRecordingDB
}

func (t keyRecordingTx) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	t.db.keys = append(t.db.keys, r.Key())
	return t.ReadwriteTransaction.Insert(ctx, r, o...)
}
func (t keyRecordingTx) InsertMulti(ctx context.Context, records []record.Record, o ...dal.InsertOption) error {
	for _, r := range records {
		t.db.keys = append(t.db.keys, r.Key())
	}
	return t.ReadwriteTransaction.InsertMulti(ctx, records, o...)
}
func (t keyRecordingTx) Set(ctx context.Context, r record.Record) error {
	t.db.keys = append(t.db.keys, r.Key())
	return t.ReadwriteTransaction.Set(ctx, r)
}
func (t keyRecordingTx) Update(ctx context.Context, k *record.Key, u []update.Update, p ...dal.Precondition) error {
	t.db.keys = append(t.db.keys, k)
	return t.ReadwriteTransaction.Update(ctx, k, u, p...)
}

func (d *keyRecordingDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, keyRecordingTx{ReadwriteTransaction: tx, db: d})
	}, options...)
}

// failingApplySpaces applies the real Space writes, then fails, so the whole
// create transaction must roll back.
type failingApplySpaces struct {
	cloudProjectSpaces
	err error
}

func (p failingApplySpaces) PrepareCloudProjectSpace(ctx context.Context, tx dal.ReadwriteTransaction, request facade4datatug.CloudProjectSpaceRequest) (facade4datatug.PreparedCloudProjectSpace, error) {
	prepared, err := p.cloudProjectSpaces.PrepareCloudProjectSpace(ctx, tx, request)
	if err != nil {
		return prepared, err
	}
	apply := prepared.Apply
	prepared.Apply = func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := apply(ctx, tx); err != nil {
			return err
		}
		return p.err
	}
	return prepared, nil
}

// AC create-idempotent: a failure after the Space write leaves no Space, no
// spaces-map entry, no contact, no project and no dev environment; the replay
// then creates them all.
func TestCloudProjectCreateRollsBackRealSpaceWrites(t *testing.T) {
	db, ctx := projectContactFixture(t)
	s := cloudProjectService(t, db)
	injected := errors.New("injected failure after the Space write")
	if err := s.ConfigureCloudProjects(failingApplySpaces{err: injected}); err != nil {
		t.Fatal(err)
	}
	command := facade4datatug.CloudProjectCreateCommand{ActorID: projectActorTestID, CommandID: "atomic", Title: "Atomic"}
	if _, err := s.CreateCloudProject(ctx, command); !errors.Is(err, injected) {
		t.Fatalf("injected failure = %v", err)
	}
	spaceID := coretypes.SpaceID(CloudProjectSpaces().CloudProjectSpaceID(projectActorTestID, "atomic"))
	projectID := facade4datatug.CloudProjectID(projectActorTestID, "atomic")
	assertCreated := func(want bool) {
		t.Helper()
		space := dbo4spaceus.NewSpaceEntry(spaceID)
		spaceErr := db.Get(ctx, space.Record)
		user := dbo4userus.NewUserEntry(projectActorTestID)
		if err := db.Get(ctx, user.Record); err != nil {
			t.Fatal(err)
		}
		projectRecord, _ := models4datatug.NewSharedProjectRecord(string(spaceID), projectID)
		_, project := models4datatug.NewSharedProjectRecord(string(spaceID), projectID)
		projectErr := db.Get(ctx, record.NewRecordWithData(projectRecord.Key(), project))
		store, err := dalgostore.NewProjectItemsStore(db, projectID, projectRecord.Key())
		if err != nil {
			t.Fatal(err)
		}
		envs, err := store.LoadEnvironments(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := []bool{spaceErr == nil, user.Data.GetUserSpaceInfoByID(spaceID) != nil, projectErr == nil, len(envs) == 1}
		for i, exists := range got {
			if exists != want {
				t.Fatalf("existence %v, want all %v (Space, spaces map, project, dev env); check %d", got, want, i)
			}
		}
	}
	assertCreated(false)
	if err := s.ConfigureCloudProjects(CloudProjectSpaces()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCloudProject(ctx, command); err != nil {
		t.Fatal(err)
	}
	assertCreated(true)
}
