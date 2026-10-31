package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestCloudCopiedCountryPreservesInheritanceAndRejectsLossyEdits(t *testing.T) {
	db, project, _ := cloudProjectServiceFixture(t)
	files := demoCloneFilesFixture(t)
	original := files["entities/Country/Country.entity.json"]
	var source map[string]json.RawMessage
	if json.Unmarshal(original, &source) != nil || len(source["extends"]) == 0 {
		t.Fatal("actual pinned Country fixture missing inheritance")
	}
	command := cloudCommand()
	command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
	ref, err := project.CreateCloudProject(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	service, _ := NewDetectiveService(project, nil)
	ctx := context.Background()
	typed, err := service.ReadProjectEntity(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "Country")
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.ReadProjectEntityDefinition(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "Country")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if json.Unmarshal(result.Entity, &got) != nil || len(got["extends"]) == 0 || string(got["readOnly"]) != "true" || result.Revision == "" {
		t.Fatal("normal copied entity lost source fields", string(result.Entity))
	}
	var expectedExtends, actualExtends bytes.Buffer
	if json.Compact(&expectedExtends, source["extends"]) != nil || json.Compact(&actualExtends, got["extends"]) != nil || !bytes.Equal(expectedExtends.Bytes(), actualExtends.Bytes()) {
		t.Fatal("copied inheritance changed", string(source["extends"]), string(got["extends"]))
	}
	root, _ := m.NewSharedProjectRecord(ref.SpaceID, ref.ProjectID)
	native := new(cloudCloneAssetDocument)
	nativeRecord := record.NewRecordWithData(record.NewKeyWithParentAndID(root.Key(), "entities", "Country"), native)
	if err = db.Get(ctx, nativeRecord); err != nil || !native.CloneReadOnly {
		t.Fatal(err)
	}
	before := append([]byte(nil), native.Content...)
	request := dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: m.FirestoreStoreID, ProjectID: ref.ProjectID}, Environment: "dev", OperationID: "lossy-country-edit", IfMatch: typed.Revision}, Entity: typed.Entity}
	request.Entity.Title = "Changed"
	if _, err = service.SaveProjectEntity(ctx, "actor", ref.SpaceID, request); !errors.Is(err, ErrProjectAssetReadOnly) {
		t.Fatal("typed editor erased copied inheritance", err)
	}
	if err = db.Get(ctx, nativeRecord); err != nil || !bytes.Equal(before, native.Content) {
		t.Fatal("readonly save modified source definition", err)
	}
	visibility, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: project})
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
	target := datatug.ProjectObjectRef{Kind: "entity", ID: "Country"}
	review, err := visibility.ReviewProjectLifecycle(ctx, scope, target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = visibility.ChangeProjectLifecycle(ctx, scope, datatug.ProjectLifecycleWrite{OperationID: "archive-country", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: target, Action: "archive"}}); err != nil {
		t.Fatal(err)
	}
	direct, err := service.ReadProjectEntityDefinition(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "Country")
	if err != nil || !bytes.Equal(direct.Entity, result.Entity) {
		t.Fatal("archive altered owning definition", err)
	}
	current, err := visibility.ReviewProjectLifecycle(ctx, scope, target)
	if err != nil {
		t.Fatal(err)
	}
	native.CloneDefinition = []byte(`null`)
	if err = cloudVisibilitySet(ctx, db, nativeRecord); err != nil {
		t.Fatal(err)
	}
	if _, err = visibility.ReviewProjectLifecycle(ctx, scope, target); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("corrupt retained definition advertised", current, err)
	}
	if _, err = service.ReadProjectEntityDefinition(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "Country"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal("corrupt full definition silently projected", err)
	}
	if _, err = service.ReadProjectEntityDefinition(ctx, "stranger", ref.SpaceID, ref.ProjectID, "dev", "Country"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatal("private raw definition disclosed", err)
	}
	contact, _ := m.NewProjectContactLinkageRecord(contactFixtureRef(ref.SpaceID, "owner-contact"))
	paidUpdate(t, db, contact.Key(), "active", false)
	if _, err = service.ReadProjectEntityDefinition(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "Country"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatal("revoked actor retained raw source access", err)
	}
}
func TestCloudCopiedKnownEntityRemainsEditableWithoutReadOnlyAnnotation(t *testing.T) {
	_, project, _ := cloudProjectServiceFixture(t)
	files := minimalCloudCloneFiles()
	files["entities/e.entity.json"] = []byte(`{"id":"e","title":"Entity"}`)
	command := cloudCommand()
	command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
	ref, err := project.CreateCloudProject(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	service, _ := NewDetectiveService(project, nil)
	ctx := context.Background()
	raw, err := service.ReadProjectEntityDefinition(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "e")
	if err != nil || bytes.Contains(raw.Entity, []byte(`"readOnly"`)) {
		t.Fatal(string(raw.Entity), err)
	}
	typed, err := service.ReadProjectEntity(ctx, "actor", ref.SpaceID, ref.ProjectID, "dev", "e")
	if err != nil {
		t.Fatal(err)
	}
	typed.Entity.Title = "Edited"
	_, err = service.SaveProjectEntity(ctx, "actor", ref.SpaceID, dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: m.FirestoreStoreID, ProjectID: ref.ProjectID}, Environment: "dev", OperationID: "edit-known-entity", IfMatch: raw.Revision}, Entity: typed.Entity})
	if err != nil {
		t.Fatal("lossless known entity became readonly", err)
	}
}
func TestEntityDefinitionProjectionRejectsCurrentReadFailures(t *testing.T) {
	db, project, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, project)
	service, _ := NewDetectiveService(project, nil)
	if _, err := service.ReadProjectEntityDefinition(context.Background(), "", ref.SpaceID, ref.ProjectID, "dev", "e"); err == nil {
		t.Fatal("invalid raw scope accepted")
	}
	if _, err := service.ReadProjectEntityDefinition(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "dev", "missing"); err == nil {
		t.Fatal("missing raw definition projected")
	}
	// A concrete native record supplies the known DTO; the second point read of
	// its full declaration must not be ignored if the adapter fails.
	raw := []byte(`{"id":"e","title":"Entity"}`)
	r, _ := m.NewSharedProjectRecord(ref.SpaceID, ref.ProjectID)
	entity := record.NewRecordWithData(record.NewKeyWithParentAndID(r.Key(), "entities", "e"), &cloudCloneAssetDocument{Content: raw})
	if err := cloudVisibilitySet(context.Background(), db, entity); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"second read", "invalid full JSON"} {
		reads := 0
		project.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return &entityProjectionReadTx{ReadTransaction: tx, mode: mode, reads: &reads}
		}}
		if _, err := service.ReadProjectEntityDefinition(context.Background(), "actor", ref.SpaceID, ref.ProjectID, "dev", "e"); err == nil {
			t.Fatal("partial raw definition projected", mode)
		}
	}
}

type entityProjectionReadTx struct {
	dal.ReadTransaction
	mode  string
	reads *int
}

func (tx *entityProjectionReadTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == "entities" {
		*tx.reads++
		if *tx.reads == 2 {
			if tx.mode == "second read" {
				return errors.New("full definition unavailable")
			}
			if err := tx.ReadTransaction.Get(ctx, r); err != nil {
				return err
			}
			r.Data().(*cloudCloneAssetDocument).Content = []byte(`[]`)
			return nil
		}
	}
	return tx.ReadTransaction.Get(ctx, r)
}
