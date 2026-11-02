package facade4datatug

import (
	"bytes"
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestOrdinaryHostedCanonicalServerArchivePreservesDirectSource(t *testing.T) {
	db, service := sharedProjectQueryServiceFixture(t)
	created, err := service.Create(t.Context(), sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	const name = "dbs/mysql/mysql:archive-host:3306/.datatug-dbserver.json"
	const body = `{"id":"mysql:archive-host:3306","server":{"driver":"mysql","host":"archive-host","port":3306},"catalogs":[]}`
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"demo","title":"Demo","access":"public"}`), name: []byte(body)}
	prepared, err := prepareCloudClone(t.Context(), &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.RunReadwriteTransaction(t.Context(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		project.CloneSource, project.CloneFiles = prepared.source, prepared.archive
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
	ref := datatug.ProjectObjectRef{Kind: "server", ID: "mysql/mysql:archive-host:3306"}
	rows, err := service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(rows) != 1 || rows[0] != ref {
		t.Fatal("canonical source was not discoverable", rows, err)
	}
	store, err := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: service})
	if err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: models4datatug.FirestoreStoreID, SpaceID: created.SpaceID, Project: created.ProjectID}
	review, err := store.ReviewProjectLifecycle(t.Context(), scope, ref)
	if err != nil || !review.CanArchive {
		t.Fatalf("discovered canonical server lacks normal lifecycle target: %+v %v", review, err)
	}
	ack, err := store.ChangeProjectLifecycle(t.Context(), scope, datatug.ProjectLifecycleWrite{OperationID: "archive-canonical-server", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "archive"}})
	if err != nil {
		t.Fatal(err)
	}
	rows, err = service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(rows) != 0 {
		t.Fatal("canonical archive did not affect active discovery", rows, err)
	}
	r, retained := models4datatug.NewSharedLinkedProjectRecord(created.SpaceID, created.ProjectID)
	if err = db.Get(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	reopened, err := copiedProjectFiles(retained.CloneFiles)
	if err != nil || !bytes.Equal(reopened[name], []byte(body)) {
		t.Fatal("display archive changed directly addressed source bytes", err)
	}
	if _, err = store.ChangeProjectLifecycle(t.Context(), scope, datatug.ProjectLifecycleWrite{OperationID: "restore-canonical-server", ExpectedRevision: ack.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "restore"}}); err != nil {
		t.Fatal(err)
	}
	rows, err = service.ReadProjectServerDiscoveryRefs(t.Context(), "actor", created.SpaceID, created.ProjectID)
	if err != nil || len(rows) != 1 || rows[0] != ref {
		t.Fatal("canonical server did not reappear after restore", rows, err)
	}
}
