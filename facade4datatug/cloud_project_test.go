package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

// cloudSpaceFixture stands in for Core's CreateSpaceTxWorker: it reads the
// derived Space first and writes a Space and an owner contact on Apply.
type cloudSpaceFixture struct {
	prepareErr, applyErr error
	spaceID              string // overrides the prepared Space id
	noGraph              bool
}

type cloudSpaceRecord struct {
	Title   string   `json:"title" firestore:"title"`
	Type    string   `json:"type" firestore:"type"`
	UserIDs []string `json:"userIDs,omitempty" firestore:"userIDs,omitempty"`
}

func cloudSpaceKey(id string) *record.Key { return record.NewKeyWithID("spaces", id) }

func (f *cloudSpaceFixture) CloudProjectSpaceID(_, commandID string) string { return "sp" + commandID }

func (f *cloudSpaceFixture) PrepareCloudProjectSpace(ctx context.Context, tx dal.ReadwriteTransaction, request CloudProjectSpaceRequest) (PreparedCloudProjectSpace, error) {
	if f.prepareErr != nil {
		return PreparedCloudProjectSpace{}, f.prepareErr
	}
	spaceID := f.CloudProjectSpaceID(request.ActorID, request.CommandID)
	existing := record.NewRecordWithData(cloudSpaceKey(spaceID), new(cloudSpaceRecord))
	if err := tx.Get(ctx, existing); err == nil {
		return PreparedCloudProjectSpace{}, ErrSharedProjectConflict
	} else if !record.IsNotFound(err) {
		return PreparedCloudProjectSpace{}, err
	}
	ref := contactFixtureRef(spaceID, "owner-contact")
	contact := &projectContactFixture{WithRelatedAndIDs: emptyProjectLinkage(), UserID: request.ActorID, Active: true}
	prepared := PreparedCloudProjectSpace{SpaceID: spaceID, OwnerContact: ref, OwnerGraph: &contact.WithRelatedAndIDs}
	if f.spaceID != "" {
		prepared.SpaceID = f.spaceID
	}
	if f.noGraph {
		prepared.OwnerGraph = nil
	}
	prepared.Apply = func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		cr, _ := models4datatug.NewProjectContactLinkageRecord(ref)
		if err := tx.Insert(ctx, record.NewRecordWithData(cloudSpaceKey(spaceID), &cloudSpaceRecord{Title: request.Title, Type: "group", UserIDs: []string{request.ActorID}})); err != nil {
			return err
		}
		if err := tx.Insert(ctx, record.NewRecordWithData(cr.Key(), contact)); err != nil {
			return err
		}
		return f.applyErr
	}
	return prepared, nil
}

func cloudProjectServiceFixture(t *testing.T) (dal.DB, *SharedProjectService, *cloudSpaceFixture) {
	t.Helper()
	db, service := sharedProjectQueryServiceFixture(t)
	spaces := &cloudSpaceFixture{}
	if err := service.ConfigureCloudProjects(spaces); err != nil {
		t.Fatal(err)
	}
	return db, service, spaces
}

func cloudCommand() CloudProjectCreateCommand {
	return CloudProjectCreateCommand{ActorID: "actor", CommandID: "cmd1", Title: "My first project"}
}

func mustCreateCloudProject(t *testing.T, s *SharedProjectService) CloudProjectRef {
	t.Helper()
	ref, err := s.CreateCloudProject(context.Background(), cloudCommand())
	if err != nil {
		t.Fatalf("create cloud project: %v", err)
	}
	return ref
}

func recordExists(t *testing.T, db dal.DB, key *record.Key) bool {
	t.Helper()
	var data map[string]any
	r := record.NewRecordWithData(key, &data)
	err := db.Get(context.Background(), r)
	if err != nil && !record.IsNotFound(err) {
		t.Fatalf("get %s: %v", key, err)
	}
	return err == nil
}

func TestCreateCloudProjectWritesSpaceProjectEnvironmentAndBrief(t *testing.T) {
	db, s, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, s)
	if ref.SpaceID != "spcmd1" || ref.ProjectID != CloudProjectID("actor", "cmd1") || ref.EnvironmentID != "dev" {
		t.Fatalf("ref = %+v", ref)
	}
	if !recordExists(t, db, cloudSpaceKey(ref.SpaceID)) {
		t.Fatal("Space was not written")
	}
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(context.Background(), projectRecord); err != nil {
		t.Fatal(err)
	}
	if project.Storage != models4datatug.FirestoreStoreID {
		t.Fatalf("project storage = %q", project.Storage)
	}
	if project.Access != models4datatug.AccessPrivate || len(project.UserIDs) != 0 || project.ConnectionCatalog != "own" || len(project.Connections) != 0 || project.ConnectionsRevision != 1 || !project.DedicatedSpace || project.Title != "My first project" {
		t.Fatalf("project = %+v", project.Project)
	}
	roles, err := readProjectContactRoles(coretypes.SpaceID(ref.SpaceID), project.WithRelatedAndIDs, s.ownerLinks.catalog)
	if err != nil || !slices.Contains(roles[contactFixtureRef(ref.SpaceID, "owner-contact")], "owner") {
		t.Fatalf("owner edge = %+v, %v", roles, err)
	}
	contactRecord, contactGraph := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(ref.SpaceID, "owner-contact"))
	if err := db.Get(context.Background(), contactRecord); err != nil {
		t.Fatal(err)
	}
	if edge, err := graphItem(*contactGraph, coretypes.SpaceID(ref.SpaceID), projectFixtureRef(ref.SpaceID, ref.ProjectID)); err != nil || !slices.Contains(rolesOf(edge, false), "owner") {
		t.Fatalf("contact edge = %+v, %v", edge, err)
	}
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		envs, err := readHostedEnvironments(ctx, tx, dto.EnvironmentScope{StoreID: "firestore", ProjectID: ref.ProjectID, SpaceID: &ref.SpaceID}, nil)
		if err != nil || len(envs) != 1 || envs[0].ID != "dev" {
			t.Fatalf("environments = %+v, %v", envs, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	indexRecord, index := models4datatug.NewUserExtRecord("actor", "datatug")
	if err := db.Get(context.Background(), indexRecord); err != nil {
		t.Fatal(err)
	}
	brief := index.Stores["firestore"].Projects[models4datatug.SpaceProjectBriefKey(ref.SpaceID, ref.ProjectID)]
	if brief != nil && brief.Storage != models4datatug.FirestoreStoreID {
		t.Fatalf("brief storage = %q", brief.Storage)
	}
	if brief == nil || brief.SpaceID != ref.SpaceID || brief.ProjectID != ref.ProjectID || brief.Role != "owner" || brief.Archived || brief.Title != "My first project" || brief.Access != "" {
		t.Fatalf("brief = %+v", brief)
	}
	if recordExists(t, db, func() *record.Key {
		r, _ := models4datatug.NewProjectAdmissionRecord(ref.SpaceID, ref.ProjectID)
		return r.Key()
	}()) {
		t.Fatal("create_cloud_project wrote a project admission")
	}
	quota, _ := models4datatug.NewProtectedProjectQuotaRecord("live", "datatug", "personal-1")
	var q models4datatug.ProtectedProjectQuota
	if err := db.Get(context.Background(), record.NewRecordWithData(quota.Key(), &q)); err != nil || q.Allocated != 0 || q.Revision != 1 {
		t.Fatalf("quota changed: %+v %v", q, err)
	}
	// A second project of the same user lands in the existing index.
	second := cloudCommand()
	second.CommandID = "cmd2"
	if _, err := s.CreateCloudProject(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	if err := db.Get(context.Background(), indexRecord); err != nil || len(index.Stores["firestore"].Projects) != 2 {
		t.Fatalf("index after second create = %+v, %v", index.Stores["firestore"], err)
	}
}

func TestCreateCloudProjectReplayConflictAndAtomicity(t *testing.T) {
	db, s, spaces := cloudProjectServiceFixture(t)
	spaces.applyErr = errors.New("injected failure after the Space write")
	if _, err := s.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, spaces.applyErr) {
		t.Fatalf("injected failure = %v", err)
	}
	projectID := CloudProjectID("actor", "cmd1")
	projectRecord, _ := models4datatug.NewSharedProjectRecord("spcmd1", projectID)
	contactRecord, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef("spcmd1", "owner-contact"))
	indexRecord, _ := models4datatug.NewUserExtRecord("actor", "datatug")
	for _, key := range []*record.Key{cloudSpaceKey("spcmd1"), projectRecord.Key(), contactRecord.Key(), indexRecord.Key()} {
		if recordExists(t, db, key) {
			t.Fatalf("%s survived the failed transaction", key)
		}
	}
	if environments, err := dalgostore.NewProjectItemsStore(db, projectID, projectRecord.Key()); err != nil {
		t.Fatal(err)
	} else if envs, err := environments.LoadEnvironments(context.Background()); err != nil || len(envs) != 0 {
		t.Fatalf("dev environment survived the failed transaction: %d, %v", len(envs), err)
	}
	spaces.applyErr = nil
	first := mustCreateCloudProject(t, s)
	replay := mustCreateCloudProject(t, s)
	if replay != first {
		t.Fatalf("replay = %+v, first %+v", replay, first)
	}
	changed := cloudCommand()
	changed.Title = "Another title"
	if _, err := s.CreateCloudProject(context.Background(), changed); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("changed title = %v", err)
	}
	// A receipt that does not match its command is a conflict, never a replay.
	receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord("spcmd1", "cmd1")
	if err := db.Get(context.Background(), receiptRecord); err != nil {
		t.Fatal(err)
	}
	receipt.ProjectID = "other"
	receipt.RequestDigest = models4datatug.SharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, receiptRecord)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("mismatched receipt = %v", err)
	}
}

func TestCreateCloudProjectRefusals(t *testing.T) {
	var nilService *SharedProjectService
	if _, err := nilService.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("nil service = %v", err)
	}
	if err := nilService.ConfigureCloudProjects(&cloudSpaceFixture{}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("nil configure = %v", err)
	}
	_, unconfigured := sharedProjectQueryServiceFixture(t)
	if _, err := unconfigured.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("unconfigured = %v", err)
	}
	if err := unconfigured.ConfigureCloudProjects(nil); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("nil port = %v", err)
	}
	for _, command := range []CloudProjectCreateCommand{
		{ActorID: "", CommandID: "c", Title: "T"},
		{ActorID: " actor", CommandID: "c", Title: "T"},
		{ActorID: "act\x01or", CommandID: "c", Title: "T"},
		{ActorID: "actor", CommandID: "bad/id", Title: "T"},
		{ActorID: "actor", CommandID: "c", Title: " T"},
	} {
		if err := command.Validate(); !errors.Is(err, ErrSharedProjectInvalid) {
			t.Fatalf("%+v validated: %v", command, err)
		}
	}
	_, s, spaces := cloudProjectServiceFixture(t)
	if _, err := s.CreateCloudProject(context.Background(), CloudProjectCreateCommand{ActorID: "actor", CommandID: "c", Title: ""}); !errors.Is(err, ErrSharedProjectInvalid) {
		t.Fatalf("invalid command = %v", err)
	}
	spaces.prepareErr = ErrSharedProjectUnauthorized
	if _, err := s.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("prepare error = %v", err)
	}
	spaces.prepareErr = nil
	spaces.spaceID = "elsewhere"
	if _, err := s.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("foreign Space = %v", err)
	}
	spaces.spaceID, spaces.noGraph = "", true
	if _, err := s.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("missing graph = %v", err)
	}
	bad := &badSpaceIDFixture{}
	_, other := sharedProjectQueryServiceFixture(t)
	if err := other.ConfigureCloudProjects(bad); err != nil {
		t.Fatal(err)
	}
	if _, err := other.CreateCloudProject(context.Background(), cloudCommand()); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("invalid derived Space id = %v", err)
	}
	zero := *s
	zero.now = func() time.Time { return time.Time{} }
	if _, err := zero.CreateCloudProject(context.Background(), CloudProjectCreateCommand{ActorID: "actor", CommandID: "zero", Title: "T"}); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("zero clock = %v", err)
	}
}

type badSpaceIDFixture struct{ cloudSpaceFixture }

func (badSpaceIDFixture) CloudProjectSpaceID(string, string) string { return "bad/space" }

// cloudProjectAccessFixture creates a cloud project and returns its scope.
func cloudProjectAccessFixture(t *testing.T) (dal.DB, *SharedProjectService, CloudProjectRef) {
	t.Helper()
	db, s, _ := cloudProjectServiceFixture(t)
	return db, s, mustCreateCloudProject(t, s)
}

// addProjectMember gives uid a project role on the stored project graph.
func addProjectMember(t *testing.T, db dal.DB, ref CloudProjectRef, contactID, uid, role string) {
	t.Helper()
	contact := contactFixtureRef(ref.SpaceID, contactID)
	seedProjectContact(t, db, contact, uid, true)
	at := sharedTestTime
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
		contactRecord, _ := models4datatug.NewProjectContactLinkageRecord(contact)
		contactData := new(projectContactFixture)
		cr := record.NewRecordWithData(contactRecord.Key(), contactData)
		if err := tx.GetMulti(ctx, []record.Record{projectRecord, cr}); err != nil {
			return err
		}
		_, _ = project.ApplyDirectedRelationshipAndID(at, "actor", coretypes.SpaceID(ref.SpaceID), contract4linkage.RelationshipItemRolesCommand{ItemRef: contact.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{role}}})
		_, _ = contactData.ApplyDirectedRelationshipAndID(at, "actor", contact.SpaceID, contract4linkage.RelationshipItemRolesCommand{ItemRef: projectFixtureRef(ref.SpaceID, ref.ProjectID).ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{role}}})
		if err := tx.Set(ctx, projectRecord); err != nil {
			return err
		}
		return tx.Set(ctx, cr)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPrivateCloudOwnerReadsAndWritesWithoutPaidAdmission(t *testing.T) {
	db, s, ref := cloudProjectAccessFixture(t)
	ctx := context.Background()
	summary, err := s.ReadSharedProjectSummary(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || !bytes.Contains(summary, []byte(`"access":"private"`)) || !bytes.Contains(summary, []byte(`"dedicatedSpace":true`)) || !bytes.Contains(summary, []byte(`"id":"dev"`)) {
		t.Fatalf("summary = %s, %v", summary, err)
	}
	capabilities, err := s.SharedProjectQueryCapabilities(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || !capabilities.QueryRead || !capabilities.QuerySave {
		t.Fatalf("capabilities = %+v, %v", capabilities, err)
	}
	queries, err := s.ListSharedProjectQueries(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || len(queries) != 0 {
		t.Fatalf("queries = %+v, %v", queries, err)
	}
	saved, err := s.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, sharedQuerySaveRequest(ref.ProjectID, "save-1"))
	if err != nil || saved.Revision == "" {
		t.Fatalf("save_query = %+v, %v", saved, err)
	}
	if read, err := s.ReadSharedProjectQuery(ctx, "actor", ref.SpaceID, ref.ProjectID, "~", "customers"); err != nil || read.Revision != saved.Revision {
		t.Fatalf("query_revision = %+v, %v", read, err)
	}
	scope := dto.EnvironmentScope{StoreID: "firestore", ProjectID: ref.ProjectID, SpaceID: &ref.SpaceID}
	state, err := s.ReadEnvironmentState(ctx, "actor", scope)
	if err != nil || len(state.Environments) != 1 || state.Environments[0].ID != "dev" || !state.Capabilities.CanCreateEnvironment {
		t.Fatalf("environment state = %+v, %v", state, err)
	}
	created, err := s.CreateEnvironment(ctx, "actor", dto.CreateEnvironmentRequest{EnvironmentMutation: dto.EnvironmentMutation{Scope: state.Scope, IfRevision: state.Revision, OperationID: state.ScopeBinding + ".0f8fad5b-d9cb-469f-a165-70867728950e"}, Name: "Staging"})
	if err != nil || created.EnvironmentID != "staging" {
		t.Fatalf("create_environment = %+v, %v", created, err)
	}
	if _, err := s.EnvironmentOperationStatus(ctx, "actor", dto.EnvironmentOperationStatusRequest{Scope: state.Scope, OperationID: created.OperationID}); err != nil {
		t.Fatalf("environment status: %v", err)
	}
	for name, read := range map[string]func(string) error{
		"summary": func(a string) error { _, e := s.ReadSharedProjectSummary(ctx, a, ref.SpaceID, ref.ProjectID); return e },
		"capabilities": func(a string) error {
			_, e := s.SharedProjectQueryCapabilities(ctx, a, ref.SpaceID, ref.ProjectID)
			return e
		},
		"all_queries": func(a string) error { _, e := s.ListSharedProjectQueries(ctx, a, ref.SpaceID, ref.ProjectID); return e },
		"catalog": func(a string) error {
			_, e := s.ReadProjectConnectionCatalog(ctx, a, ref.SpaceID, ref.ProjectID)
			return e
		},
		"environments": func(a string) error { _, e := s.ReadEnvironmentState(ctx, a, scope); return e },
		"save_query": func(a string) error {
			_, e := s.SaveSharedProjectQuery(ctx, a, ref.SpaceID, sharedQuerySaveRequest(ref.ProjectID, "save-"+a))
			return e
		},
	} {
		if err := read("stranger"); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("stranger %s = %v", name, err)
		}
	}
	// A viewer edge on a private project skips nothing: only the owner does.
	addProjectMember(t, db, ref, "viewer-contact", "viewer", "viewer")
	if _, err := s.ListSharedProjectQueries(ctx, "viewer", ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("private viewer = %v", err)
	}
	if _, err := s.ListSharedProjectQueries(ctx, "actor", ref.SpaceID, ref.ProjectID); err != nil {
		t.Fatalf("owner after member added: %v", err)
	}
}

func TestPrivateCloudOwnerAccessGuards(t *testing.T) {
	db, s, ref := cloudProjectAccessFixture(t)
	ctx := context.Background()
	read := func(service *SharedProjectService, space, project string, save bool) (sharedProjectQueryAccess, bool, error) {
		var access sharedProjectQueryAccess
		var found bool
		err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
			var err error
			access, found, err = service.readPrivateCloudOwnerAccess(txCtx, tx, "actor", space, project, save)
			return err
		})
		return access, found, err
	}
	if access, found, err := read(s, ref.SpaceID, ref.ProjectID, true); err != nil || !found || !access.PrivateOwner || !access.CanSave || access.Admission != nil {
		t.Fatalf("owner access = %+v, %v, %v", access, found, err)
	}
	if _, found, err := read(s, ref.SpaceID, "missing", false); found || err != nil {
		t.Fatalf("missing project = %v, %v", found, err)
	}
	var unconfigured SharedProjectService
	if _, found, err := read(&unconfigured, ref.SpaceID, ref.ProjectID, false); found || err != nil {
		t.Fatalf("unconfigured service = %v, %v", found, err)
	}
	mutate := func(change func(*models4datatug.SharedLinkedProject)) {
		t.Helper()
		if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			r, p := models4datatug.NewSharedLinkedProjectRecord(ref.SpaceID, ref.ProjectID)
			if err := tx.Get(txCtx, r); err != nil {
				return err
			}
			change(p)
			return tx.Set(txCtx, r)
		}); err != nil {
			t.Fatal(err)
		}
	}
	mutate(func(p *models4datatug.SharedLinkedProject) { p.UserIDs = []string{"actor"} })
	if _, found, err := read(s, ref.SpaceID, ref.ProjectID, false); !found || !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("private project with userIDs = %v, %v", found, err)
	}
	mutate(func(p *models4datatug.SharedLinkedProject) { p.UserIDs = nil })
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, found, err := s.readPrivateCloudOwnerAccess(txCtx, &cloudFailAfterTx{ReadTransaction: tx, allow: 1, err: errors.New("contact down")}, "actor", ref.SpaceID, ref.ProjectID, false)
		if !found || !errors.Is(err, ErrSharedProjectQueryUnavailable) {
			t.Fatalf("contact read failure = %v, %v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	mutate(func(p *models4datatug.SharedLinkedProject) { p.WithRelatedAndIDs = emptyProjectLinkage() })
	if _, found, err := read(s, ref.SpaceID, ref.ProjectID, false); !found || !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("project without owner edge = %v, %v", found, err)
	}
	mutate(func(p *models4datatug.SharedLinkedProject) { p.ConnectionCatalog = "" })
	if _, found, err := read(s, ref.SpaceID, ref.ProjectID, false); found || err != nil {
		t.Fatalf("non-cloud private project = %v, %v", found, err)
	}
	failing := &cloudFailingGetDB{DB: db, err: errors.New("storage down")}
	broken := *s
	broken.db = failing
	if _, err := broken.ListSharedProjectQueries(ctx, "actor", ref.SpaceID, ref.ProjectID); !errors.Is(err, failing.err) {
		t.Fatalf("storage error = %v", err)
	}
	if err := failing.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		return refusePrivateProjectExecution(txCtx, tx, "actor", ref.SpaceID, ref.ProjectID)
	}); !errors.Is(err, failing.err) {
		t.Fatalf("execution refusal storage error = %v", err)
	}
}

// cloudFailingGetDB fails every point read inside its transactions.
type cloudFailingGetDB struct {
	dal.DB
	err error
}

type cloudFailingGetTx struct {
	dal.ReadTransaction
	err error
}

func (t cloudFailingGetTx) Get(context.Context, record.Record) error { return t.err }

func (d *cloudFailingGetDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, options ...dal.TransactionOption) error {
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, cloudFailingGetTx{ReadTransaction: tx, err: d.err})
	}, options...)
}

func cloudDetectiveFixture(t *testing.T) (dal.DB, *DetectiveService, CloudProjectRef) {
	t.Helper()
	db, s, ref := cloudProjectAccessFixture(t)
	detective, err := NewDetectiveService(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	return db, detective, ref
}

func cloudBoardRequest(ref CloudProjectRef, operation string) dto.SaveBoardRequest {
	b := datatug.Board{}
	b.ID, b.Title = "sales", "Sales"
	b.Rows = datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "customers", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "customers"}}}}}}}
	return dto.SaveBoardRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}, Environment: "dev", OperationID: operation, IfNoneMatch: true}, Board: b}
}

func TestPrivateCloudOwnerBoardsInDevAndDetectiveStaysRefused(t *testing.T) {
	db, d, ref := cloudDetectiveFixture(t)
	ctx := context.Background()
	query := sharedQuerySaveRequest(ref.ProjectID, "save-customers")
	query.Query.Type = datatug.QueryTypeTugQL
	if _, err := d.project.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, query); err != nil {
		t.Fatal(err)
	}
	boards, err := d.ListProjectBoards(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev")
	if err != nil || len(boards) != 0 {
		t.Fatalf("all_boards = %+v, %v", boards, err)
	}
	saved, err := d.SaveProjectBoard(ctx, "actor", ref.SpaceID, cloudBoardRequest(ref, "save-board"))
	if err != nil || saved.Revision == "" {
		t.Fatalf("save_board = %+v, %v", saved, err)
	}
	if board, err := d.ReadProjectBoard(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "sales"); err != nil || board.Revision != saved.Revision {
		t.Fatalf("board = %+v, %v", board, err)
	}
	if _, err := d.ListProjectBoards(ctx, "actor", ref.SpaceID, ref.ProjectID, "prod"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unknown environment = %v", err)
	}
	if _, err := d.ListProjectBoards(ctx, "stranger", ref.SpaceID, ref.ProjectID, "dev"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("stranger all_boards = %v", err)
	}
	if _, err := d.SaveProjectBoard(ctx, "stranger", ref.SpaceID, cloudBoardRequest(ref, "stranger-board")); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("stranger save_board = %v", err)
	}
	// A saved query of another type is not admitted to a board.
	other := sharedQuerySaveRequest(ref.ProjectID, "save-http")
	other.Query.ID, other.Query.Type = "http", datatug.QueryTypeHTTP
	other.Query.Text, other.Query.ConnectionID = "GET https://example.com", ""
	if _, err := d.project.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, other); err != nil {
		t.Fatal(err)
	}
	bad := cloudBoardRequest(ref, "http-board")
	bad.Board.ID = "http"
	bad.Board.Rows[0].Cards[0].Widget.Data = &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "http"}}
	if _, err := d.SaveProjectBoard(ctx, "actor", ref.SpaceID, bad); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("http query board = %v", err)
	}
	if err := admitPrivateCloudOwnerQuerySource(datatug.QueryDefWithFolderPath{QueryDef: datatug.QueryDef{Type: datatug.QueryTypeSQL}}); err != nil {
		t.Fatalf("SQL source = %v", err)
	}
	if err := d.admitAssetQuerySource(ctx, nil, ref.SpaceID, ref.ProjectID, "dev", []byte("{"), sharedProjectQueryAccess{PrivateOwner: true}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("invalid query body = %v", err)
	}
	// Detective reads stay refused on the private project.
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if _, err := d.detectiveAccess(txCtx, tx, "actor", ref.SpaceID, ref.ProjectID, false); !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("detective access = %v", err)
		}
		if _, err := d.detectiveExecutionAccess(txCtx, tx, "actor", ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("execution access = %v", err)
		}
		if err := refusePrivateProjectExecution(txCtx, tx, "actor", ref.SpaceID, "missing"); err != nil {
			t.Fatalf("missing project refusal = %v", err)
		}
		if err := refusePrivateProjectExecution(txCtx, tx, "", ref.SpaceID, ref.ProjectID); err != nil {
			t.Fatalf("invalid scope refusal = %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The owner's run_query is refused while save_query succeeds.
	runner, err := NewDetectiveService(d.project, refusingExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.RunSavedQuery(ctx, "actor", HostedQueryRunRequest{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "run-1", QueryID: "customers", Environment: "dev"}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("run_query = %v", err)
	}
}

type refusingExecutor struct{}

func (refusingExecutor) ExecuteSavedQuery(context.Context, HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	return HostedSavedQueryResult{}, errors.New("executor must not run on a private project")
}

func TestPrivateCloudOwnerAssetAccessStorageErrors(t *testing.T) {
	db, d, ref := cloudDetectiveFixture(t)
	failing := &cloudFailingGetDB{DB: db, err: errors.New("storage down")}
	if err := failing.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, found, err := d.privateCloudOwnerAssetAccess(ctx, tx, "actor", ref.SpaceID, ref.ProjectID, "dev", false)
		if !found || !errors.Is(err, failing.err) {
			t.Fatalf("asset access storage error = %v, %v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The project read succeeds but the environment read fails.
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, found, err := d.privateCloudOwnerAssetAccess(ctx, &cloudFailAfterTx{ReadTransaction: tx, allow: 3, err: failing.err}, "actor", ref.SpaceID, ref.ProjectID, "dev", false)
		if !found || !errors.Is(err, failing.err) {
			t.Fatalf("metadata storage error = %v, %v", found, err)
		}
		_, found, err = d.privateCloudOwnerAssetAccess(ctx, &cloudFailQueryTx{ReadTransaction: tx, err: failing.err}, "actor", ref.SpaceID, ref.ProjectID, "dev", false)
		if !found || !errors.Is(err, failing.err) {
			t.Fatalf("environment list error = %v, %v", found, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// cloudFailAfterTx lets the first allow point reads through, then fails.
type cloudFailAfterTx struct {
	dal.ReadTransaction
	allow int
	err   error
}

func (t *cloudFailAfterTx) Get(ctx context.Context, r record.Record) error {
	if t.allow == 0 {
		return t.err
	}
	t.allow--
	return t.ReadTransaction.Get(ctx, r)
}

type cloudFailQueryTx struct {
	dal.ReadTransaction
	err error
}

func (t *cloudFailQueryTx) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return nil, t.err
}

func TestSaveProjectConnectionCopiesPinnedEntryAndCatalogServesIt(t *testing.T) {
	db, s, ref := cloudProjectAccessFixture(t)
	ctx := context.Background()
	empty, err := s.ReadProjectConnectionCatalog(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || !empty.Own || len(empty.Entries) != 0 || empty.Revision != 1 {
		t.Fatalf("empty catalog = %+v, %v", empty, err)
	}
	if encoded, _ := json.Marshal(empty); string(encoded) != `{"format":"datatug-demo-connections/v1","connections":[],"connectionsRevision":1}` {
		t.Fatalf("empty catalog JSON = %s", encoded)
	}
	command := ProjectConnectionSaveCommand{ActorID: "actor", SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "add-chinook", IfMatch: "1", DemoDB: "chinook"}
	first, err := s.SaveProjectConnection(ctx, command)
	if err != nil || first.ConnectionID != "chinook-sqlite" || first.ConnectionsRevision != 2 {
		t.Fatalf("save chinook = %+v, %v", first, err)
	}
	pinned, err := ReadPinnedDemoConnections()
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := s.ReadProjectConnectionCatalog(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || catalog.Revision != 2 || len(catalog.Entries) != 1 || !bytes.Equal(catalog.Entries[0], pinned.Entries["chinook-sqlite"]) {
		t.Fatalf("catalog = %+v, %v", catalog, err)
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(catalog.Entries[0], &entry); err != nil || entry["fixtureSha256"] == nil || entry["browserFixture"] == nil {
		t.Fatalf("entry lacks browser runtime fields: %v", err)
	}
	if replay, err := s.SaveProjectConnection(ctx, command); err != nil || replay != first {
		t.Fatalf("identical retry = %+v, %v", replay, err)
	}
	again := command
	again.OperationID, again.IfMatch = "add-chinook-again", "2"
	if present, err := s.SaveProjectConnection(ctx, again); err != nil || present != first {
		t.Fatalf("present entry = %+v, %v", present, err)
	}
	changed := command
	changed.IfMatch = "2"
	if _, err := s.SaveProjectConnection(ctx, changed); !errors.Is(err, dto.ErrOperationConflict) {
		t.Fatalf("changed retry = %v", err)
	}
	stale := command
	stale.OperationID, stale.DemoDB = "add-northwind", "northwind"
	if _, err := s.SaveProjectConnection(ctx, stale); !errors.Is(err, ErrSharedProjectQueryConflict) {
		t.Fatalf("stale ifMatch = %v", err)
	}
	for _, demo := range []string{"pubs", "mysql", ""} {
		bad := command
		bad.OperationID, bad.DemoDB = "add-"+demo, demo
		if _, err := s.SaveProjectConnection(ctx, bad); !errors.Is(err, ErrUnsupportedDemoDB) {
			t.Fatalf("demoDb %q = %v", demo, err)
		}
	}
	addProjectMember(t, db, ref, "viewer-contact", "viewer", "viewer")
	viewer := stale
	viewer.ActorID, viewer.IfMatch = "viewer", "2"
	if _, err := s.SaveProjectConnection(ctx, viewer); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("viewer save = %v", err)
	}
	stored, _ := models4datatug.NewSharedProjectRecord(ref.SpaceID, ref.ProjectID)
	_, project := models4datatug.NewSharedProjectRecord(ref.SpaceID, ref.ProjectID)
	if err := db.Get(ctx, record.NewRecordWithData(stored.Key(), project)); err != nil || project.ConnectionsRevision != 2 || len(project.Connections) != 1 {
		t.Fatalf("refusals wrote: %+v, %v", project, err)
	}
	northwind := stale
	northwind.IfMatch = "2"
	if saved, err := s.SaveProjectConnection(ctx, northwind); err != nil || saved.ConnectionsRevision != 3 {
		t.Fatalf("save northwind = %+v, %v", saved, err)
	}
	catalog, err = s.ReadProjectConnectionCatalog(ctx, "actor", ref.SpaceID, ref.ProjectID)
	if err != nil || len(catalog.Entries) != 2 || !bytes.Equal(catalog.Entries[1], pinned.Entries["northwind-sqlite"]) {
		t.Fatalf("two-entry catalog = %d, %v", len(catalog.Entries), err)
	}
	encoded, err := json.Marshal(catalog)
	if err != nil || !json.Valid(encoded) {
		t.Fatalf("catalog JSON invalid: %v", err)
	}
}

func TestProjectConnectionsLegacyProjectAndRefusals(t *testing.T) {
	_, s, _ := cloudProjectServiceFixture(t)
	ctx := context.Background()
	legacy, err := s.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := s.ReadProjectConnectionCatalog(ctx, "actor", legacy.SpaceID, legacy.ProjectID)
	if err != nil || catalog.Own {
		t.Fatalf("legacy catalog = %+v, %v", catalog, err)
	}
	command := ProjectConnectionSaveCommand{ActorID: "actor", SpaceID: legacy.SpaceID, ProjectID: legacy.ProjectID, OperationID: "legacy", IfMatch: "1", DemoDB: "chinook"}
	if _, err := s.SaveProjectConnection(ctx, command); !errors.Is(err, ErrProjectConnectionsUnsupported) {
		t.Fatalf("legacy save = %v", err)
	}
	if _, err := s.ReadProjectConnectionCatalog(ctx, "", legacy.SpaceID, legacy.ProjectID); !errors.Is(err, ErrSharedProjectQueryInvalid) {
		t.Fatalf("invalid catalog request = %v", err)
	}
	var nilService *SharedProjectService
	if _, err := nilService.SaveProjectConnection(ctx, command); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("nil service save = %v", err)
	}
	for _, bad := range []ProjectConnectionSaveCommand{
		{ActorID: "", SpaceID: "s", ProjectID: "p", OperationID: "o", IfMatch: "1", DemoDB: "chinook"},
		{ActorID: "a", SpaceID: "bad/s", ProjectID: "p", OperationID: "o", IfMatch: "1", DemoDB: "chinook"},
		{ActorID: "a", SpaceID: "s", ProjectID: "p", OperationID: "o", IfMatch: "", DemoDB: "chinook"},
		{ActorID: "a", SpaceID: "s", ProjectID: "p", OperationID: "o", IfMatch: "01", DemoDB: "chinook"},
		{ActorID: "a", SpaceID: "s", ProjectID: "p", OperationID: "o", IfMatch: "0", DemoDB: "chinook"},
	} {
		if err := bad.Validate(); !errors.Is(err, ErrSharedProjectQueryInvalid) {
			t.Fatalf("%+v validated: %v", bad, err)
		}
	}
	// A stored entry that is not JSON makes the catalog unavailable.
	_, cloud, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, cloud)
	cloudDB := cloud.db
	if err := cloudDB.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewSharedProjectRecord(ref.SpaceID, ref.ProjectID)
		return tx.Update(txCtx, r.Key(), []update.Update{update.ByFieldName("connections", map[string]string{"x": "{"})})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := cloud.ReadProjectConnectionCatalog(ctx, "actor", ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrSharedProjectQueryUnavailable) {
		t.Fatalf("corrupt entry = %v", err)
	}
	if _, err := cloud.ReadProjectConnectionCatalog(ctx, "stranger", ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("stranger catalog = %v", err)
	}
	if _, err := cloud.SaveProjectConnection(ctx, ProjectConnectionSaveCommand{ActorID: "stranger", SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "o", IfMatch: "1", DemoDB: "chinook"}); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("stranger save = %v", err)
	}
	if id, err := CloudProjectDemoConnectionID("northwind"); err != nil || id != "northwind-sqlite" {
		t.Fatalf("northwind id = %q, %v", id, err)
	}
}

func TestPinnedDemoConnectionsParsing(t *testing.T) {
	original := demoProjectTemplateFiles
	t.Cleanup(func() { demoProjectTemplateFiles = original })
	files, err := original("datatug")
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"not JSON":      `{`,
		"no format":     `{"connections":[]}`,
		"entry no id":   `{"format":"f","connections":[{}]}`,
		"duplicate id":  `{"format":"f","connections":[{"id":"a"},{"id":"a"}]}`,
		"no fixture":    `{"format":"f","connections":[{"id":"chinook-sqlite"},{"id":"northwind-sqlite"}]}`,
		"template fail": "",
	} {
		t.Run(name, func(t *testing.T) {
			demoProjectTemplateFiles = func(string) (map[string][]byte, error) {
				if content == "" {
					return nil, errors.New("template unavailable")
				}
				return map[string][]byte{pinnedDemoConnectionsPath: []byte(content)}, nil
			}
			if _, err := parsePinnedDemoConnections(); err == nil {
				t.Fatal("invalid pinned catalog accepted")
			}
		})
	}
	demoProjectTemplateFiles = func(string) (map[string][]byte, error) { return files, nil }
	parsed, err := parsePinnedDemoConnections()
	if err != nil || len(parsed.Entries) != 18 || string(parsed.Format) != `"datatug-demo-connections/v1"` {
		t.Fatalf("pinned catalog = %d entries, %s, %v", len(parsed.Entries), parsed.Format, err)
	}
}

// cloudFaultDB fails the failAt-th storage operation of every transaction it
// runs, so each storage error branch is exercised once.
type cloudFaultDB struct {
	dal.DB
	failAt, seen int
	err          error
}

func (d *cloudFaultDB) op() error {
	d.seen++
	if d.seen == d.failAt {
		return d.err
	}
	return nil
}

type cloudFaultRW struct {
	dal.ReadwriteTransaction
	db *cloudFaultDB
}

func (t cloudFaultRW) Get(ctx context.Context, r record.Record) error {
	if err := t.db.op(); err != nil {
		return err
	}
	return t.ReadwriteTransaction.Get(ctx, r)
}
func (t cloudFaultRW) GetMulti(ctx context.Context, r []record.Record) error {
	if err := t.db.op(); err != nil {
		return err
	}
	return t.ReadwriteTransaction.GetMulti(ctx, r)
}
func (t cloudFaultRW) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if err := t.db.op(); err != nil {
		return nil, err
	}
	return t.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func (t cloudFaultRW) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	if err := t.db.op(); err != nil {
		return err
	}
	return t.ReadwriteTransaction.Insert(ctx, r, o...)
}
func (t cloudFaultRW) InsertMulti(ctx context.Context, r []record.Record, o ...dal.InsertOption) error {
	if err := t.db.op(); err != nil {
		return err
	}
	return t.ReadwriteTransaction.InsertMulti(ctx, r, o...)
}
func (t cloudFaultRW) Set(ctx context.Context, r record.Record) error {
	if err := t.db.op(); err != nil {
		return err
	}
	return t.ReadwriteTransaction.Set(ctx, r)
}
func (t cloudFaultRW) Update(ctx context.Context, k *record.Key, u []update.Update, p ...dal.Precondition) error {
	if err := t.db.op(); err != nil {
		return err
	}
	return t.ReadwriteTransaction.Update(ctx, k, u, p...)
}

type cloudFaultRO struct {
	dal.ReadTransaction
	db *cloudFaultDB
}

func (t cloudFaultRO) Get(ctx context.Context, r record.Record) error {
	if err := t.db.op(); err != nil {
		return err
	}
	return t.ReadTransaction.Get(ctx, r)
}
func (t cloudFaultRO) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if err := t.db.op(); err != nil {
		return nil, err
	}
	return t.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

func (d *cloudFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	d.seen = 0
	return d.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, cloudFaultRW{ReadwriteTransaction: tx, db: d})
	}, options...)
}

func (d *cloudFaultDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, options ...dal.TransactionOption) error {
	d.seen = 0
	return d.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, cloudFaultRO{ReadTransaction: tx, db: d})
	}, options...)
}

// failEachOperation runs call with the 1st, 2nd, ... storage operation failing
// until a run completes, and requires every faulted run to fail.
func failEachOperation(t *testing.T, fault *cloudFaultDB, call func() error) {
	t.Helper()
	for fault.failAt = 1; ; fault.failAt++ {
		err := call()
		if fault.seen < fault.failAt {
			if err != nil {
				t.Fatalf("run without a fault failed: %v", err)
			}
			return
		}
		if err == nil {
			t.Fatalf("fault at operation %d was swallowed", fault.failAt)
		}
		if fault.failAt > 200 {
			t.Fatal("too many operations")
		}
	}
}

func TestCloudProjectStorageFaultsLeaveNoPartialWrites(t *testing.T) {
	db, s, _ := cloudProjectServiceFixture(t)
	fault := &cloudFaultDB{DB: db, err: errors.New("injected storage fault")}
	faulty := *s
	faulty.db = fault
	ctx := context.Background()
	var ref CloudProjectRef
	failEachOperation(t, fault, func() error {
		var err error
		ref, err = faulty.CreateCloudProject(ctx, cloudCommand())
		return err
	})
	failEachOperation(t, fault, func() error {
		_, err := faulty.SaveProjectConnection(ctx, ProjectConnectionSaveCommand{ActorID: "actor", SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "add", IfMatch: "1", DemoDB: "chinook"})
		return err
	})
	failEachOperation(t, fault, func() error {
		_, err := faulty.ReadProjectConnectionCatalog(ctx, "actor", ref.SpaceID, ref.ProjectID)
		return err
	})
	detective, err := NewDetectiveService(&faulty, nil)
	if err != nil {
		t.Fatal(err)
	}
	failEachOperation(t, fault, func() error {
		_, err := detective.ListProjectBoards(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev")
		return err
	})
	// A legacy protected project is not refused before execution.
	legacy, err := s.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		return refusePrivateProjectExecution(txCtx, tx, "actor", legacy.SpaceID, legacy.ProjectID)
	}); err != nil {
		t.Fatalf("protected project refused: %v", err)
	}
}

type cloudMountedDB struct{ db dal.DB }

func (m cloudMountedDB) ID() string { return "cloud-sessions" }
func (m cloudMountedDB) DB() dal.DB { return m.db }

func TestCreateCloudProjectRecordsHostedLifecycleBirth(t *testing.T) {
	db, s, _ := cloudProjectServiceFixture(t)
	fault := &cloudFaultDB{DB: db, err: errors.New("injected storage fault")}
	hosted := *s
	hosted.db = fault
	hosted.hostedLifecycle = &hostedProjectLifecycleInventory{project: &hosted, mounted: cloudMountedDB{db: db}, registry: hostedLifecycleRegistryDigest()}
	var ref CloudProjectRef
	failEachOperation(t, fault, func() error {
		var err error
		ref, err = hosted.CreateCloudProject(context.Background(), cloudCommand())
		return err
	})
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		state, err := readProjectLifecycleState(ctx, tx, datatug.ProjectLifecycleScope{ActorID: "check", Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID}, nil)
		if err != nil || state.generation != 1 || state.coverage == nil {
			t.Fatalf("lifecycle birth = %+v, %v", state, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestProjectConnectionsPinnedCatalogAndPaidServiceFailures(t *testing.T) {
	_, s, _ := cloudProjectServiceFixture(t)
	ctx := context.Background()
	ref := mustCreateCloudProject(t, s)
	original := loadPinnedDemoConnections
	t.Cleanup(func() { loadPinnedDemoConnections = original })
	unavailable := errors.New("pinned catalog unavailable")
	loadPinnedDemoConnections = func() (PinnedDemoConnections, error) { return PinnedDemoConnections{}, unavailable }
	if _, err := s.SaveProjectConnection(ctx, ProjectConnectionSaveCommand{ActorID: "actor", SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, OperationID: "o", IfMatch: "1", DemoDB: "chinook"}); !errors.Is(err, unavailable) {
		t.Fatalf("save without pinned catalog = %v", err)
	}
	if _, err := s.ReadProjectConnectionCatalog(ctx, "actor", ref.SpaceID, ref.ProjectID); !errors.Is(err, unavailable) {
		t.Fatalf("catalog without pinned catalog = %v", err)
	}
	loadPinnedDemoConnections = original
	legacy, err := s.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	ended := *s
	ended.now = func() time.Time { return sharedTestTime.Add(72 * time.Hour) }
	if _, err := ended.SaveProjectConnection(ctx, ProjectConnectionSaveCommand{ActorID: "actor", SpaceID: legacy.SpaceID, ProjectID: legacy.ProjectID, OperationID: "o", IfMatch: "1", DemoDB: "chinook"}); err == nil || errors.Is(err, ErrProjectConnectionsUnsupported) {
		t.Fatalf("ended paid service = %v", err)
	}
	// Legacy boards fall through to the unchanged paid gate.
	detective, err := NewDetectiveService(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := detective.ListProjectBoards(ctx, "actor", legacy.SpaceID, legacy.ProjectID, "dev"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("legacy boards outside its environments = %v", err)
	}
}

// A second owner edge on a private cloud project (only a bypass could write
// one) admits nobody to the private-owner gate.
func TestPrivateCloudOwnerGateRequiresASingleOwner(t *testing.T) {
	db, s, ref := cloudProjectAccessFixture(t)
	ctx := context.Background()
	addProjectMember(t, db, ref, "member-contact", "member", "owner")
	for _, actor := range []string{"member", "actor"} {
		if _, err := s.ListSharedProjectQueries(ctx, actor, ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("%s with two owners = %v", actor, err)
		}
	}
}

// A second member of the dedicated Space cannot mint an owner edge on a
// private cloud project through the generic Linkage endpoint.
func TestLinkageRefusesRoleChangesOnPrivateCloudProject(t *testing.T) {
	// Every cloud project, private or protected, refuses generic role edits.
	for _, c := range []struct {
		access        string
		contactSource bool
	}{{models4datatug.AccessPrivate, false}, {models4datatug.AccessPrivate, true}, {models4datatug.AccessProtected, false}, {models4datatug.AccessProtected, true}} {
		contactSource := c.contactSource
		f := newLinkagePolicyFixture(t)
		r, _ := models4datatug.NewSharedLinkedProjectRecord(string(f.project.SpaceID), f.project.ItemRef.ItemID)
		paidUpdate(t, f.db, r.Key(), "access", c.access)
		paidUpdate(t, f.db, r.Key(), "connectionCatalog", models4datatug.ConnectionCatalogOwn)
		f.addContact("member-contact", "member", true)
		if err := f.change("member-contact", []string{"role-a"}, nil, contactSource, true, nil); !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("%s, contact source %v: cloud project role change = %v", c.access, contactSource, err)
		}
		if f.authority.managerCalls != 0 {
			t.Fatal("refused mutation reached the role manager")
		}
		_, project := models4datatug.NewSharedLinkedProjectRecord(string(f.project.SpaceID), f.project.ItemRef.ItemID)
		if err := f.db.Get(context.Background(), record.NewRecordWithData(r.Key(), project)); err != nil {
			t.Fatal(err)
		}
		roles, err := readProjectContactRoles(f.project.SpaceID, project.WithRelatedAndIDs, f.service.ownerLinks.catalog)
		if err != nil || len(roles[contactFixtureRef(string(f.project.SpaceID), "member-contact")]) != 0 {
			t.Fatalf("member gained roles: %+v, %v", roles, err)
		}
		if err := f.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, found, err := f.service.readPrivateCloudOwnerAccess(ctx, tx, "member", string(f.project.SpaceID), f.project.ItemRef.ItemID, false)
			if !found || !errors.Is(err, ErrSharedProjectUnauthorized) && !errors.Is(err, ErrSharedProjectConflict) {
				t.Fatalf("%s cloud gate admitted the member: %v, %v", c.access, found, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrivateCloudOwnerGateRefusesUnknownRoles(t *testing.T) {
	db, s, ref := cloudProjectAccessFixture(t)
	addProjectMember(t, db, ref, "admin-contact", "admin", "admin")
	if _, err := s.ListSharedProjectQueries(context.Background(), "actor", ref.SpaceID, ref.ProjectID); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("role outside the catalog = %v", err)
	}
}
