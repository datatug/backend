package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestDefinitionWriterAllowsUnrelatedArchiveAndBlocksArchivedSource(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	current, err := f.project.ReadSharedProjectQuery(f.ctx, "actor", f.scope.SpaceID, f.scope.Project, "~", f.query.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.change(f.query, "archive", "archive-old-query")
	request := sharedQuerySaveRequest(f.scope.Project, "new-unrelated-query")
	request.Query.ConnectionID, request.Query.ID = "", "unrelated"
	if _, err := f.project.SaveSharedProjectQuery(f.ctx, "actor", f.scope.SpaceID, request); err != nil {
		t.Fatalf("independent query blocked by unrelated archive: %v", err)
	}
	request = sharedQuerySaveRequest(f.scope.Project, "edit-archived-query")
	request.Query.ConnectionID = ""
	request.IfNoneMatch, request.IfMatch = false, current.Revision
	request.Query.Title = "Changed archived query"
	before := f.review(f.query).Revision
	_, err = f.project.SaveSharedProjectQuery(f.ctx, "actor", f.scope.SpaceID, request)
	if !errors.Is(err, datatug.ErrProjectObjectReferenced) || f.review(f.query).Revision != before {
		t.Fatalf("archived source edit changed reference fence: %v", err)
	}
}

func TestDefinitionBoardWriterChecksExactTargetsAtomically(t *testing.T) {
	for _, target := range []string{"query", "unrelated", "board"} {
		t.Run(target, func(t *testing.T) {
			s, request, space := assetFixture(t)
			ctx := context.Background()
			q := embeddedDemoQueries()[0]
			query := datatug.ProjectObjectRef{Kind: "query", ID: q.FolderPath + "/" + q.ID}
			board := datatug.ProjectObjectRef{Kind: "board", ID: request.Board.ID}
			entity := datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "unrelated", Title: "Unrelated"}}
			er := dto.SaveEntityRequest{AssetWriteCondition: request.AssetWriteCondition, Entity: entity}
			er.OperationID = "create-unrelated"
			if _, err := s.SaveProjectEntity(ctx, "actor", space, er); err != nil {
				t.Fatal(err)
			}
			unrelated := datatug.ProjectObjectRef{Kind: "entity", ID: entity.ID}
			if target == "board" {
				saved, err := s.SaveProjectBoard(ctx, "actor", space, request)
				if err != nil {
					t.Fatal(err)
				}
				request.IfNoneMatch, request.IfMatch = false, saved.Revision
				request.OperationID, request.Board.Title = "edit-archived-board", "Changed"
			}
			inventory := &lifecycleInventoryFixture{complete: true, access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{}}
			for _, ref := range []datatug.ProjectObjectRef{query, board, unrelated} {
				inventory.objects = append(inventory.objects, datatug.ProjectObjectUsage{Ref: ref, Title: ref.Kind, ContentRevision: "test-source"})
				inventory.access[ref] = ProjectLifecyclePermissions{CanRead: true, CanManage: true}
			}
			store, err := NewSharedProjectLifecycleStore(s.project, inventory)
			if err != nil {
				t.Fatal(err)
			}
			ref := map[string]datatug.ProjectObjectRef{"query": query, "board": board, "unrelated": unrelated}[target]
			f := &lifecyclePersistenceFixture{t: t, ctx: ctx, db: s.project.db, project: s.project, store: store, scope: datatug.ProjectLifecycleScope{Storage: models4datatug.FirestoreStoreID, ActorID: "actor", SpaceID: space, Project: request.ProjectID, Environment: "demo"}, inventory: inventory, query: ref}
			// The asset fixture is a readonly demo for lifecycle operations. Seed
			// persisted archive state as a test precondition; this tests the real
			// save path, not production lifecycle eligibility or completeness.
			err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				state, err := readProjectLifecycleState(ctx, tx, f.scope, nil)
				if err != nil {
					return err
				}
				persist, err := state.prepareArchive(ctx, tx, f.scope, ref, true, projectLifecycleHash("test-history"), s.now().UTC())
				if err != nil {
					return err
				}
				return persist()
			})
			if err != nil {
				t.Fatal(err)
			}
			before := f.review(ref).Revision
			_, err = s.SaveProjectBoard(ctx, "actor", space, request)
			if target == "unrelated" {
				if err != nil || f.review(ref).Revision == before {
					t.Fatalf("independent board save failed to commit fence: %v", err)
				}
			} else if !errors.Is(err, datatug.ErrProjectObjectReferenced) || f.review(ref).Revision != before {
				t.Fatalf("archived %s not protected atomically: %v", target, err)
			}
		})
	}
}

func TestDefinitionResolverUnknownContractsRemainUnverified(t *testing.T) {
	f := newLifecyclePersistenceFixture(t)
	for _, request := range []datatug.ProjectDefinitionDependency{
		{Kind: "connection", ID: "some-connection"}, {Kind: "source", ID: "looks-like-a-database"}, {Kind: "future-source", ID: "unknown"},
		{Kind: "query", ID: "not-saved"}, {Kind: "entity-field", EntityField: datatug.EntityFieldRef{Entity: "not-saved", Field: "id"}},
	} {
		err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			refs, complete, err := resolveHostedDefinitionReferences(ctx, tx, f.scope, []datatug.ProjectDefinitionDependency{request})
			if err != nil || complete || len(refs) != 0 {
				t.Fatalf("unknown request became verified: %+v %v %v", request, complete, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	f.change(f.query, "archive", "archive-query")
	request := sharedQuerySaveRequest(f.scope.Project, "unknown-connection")
	request.Query.ID = "other"
	_, err := f.project.SaveSharedProjectQuery(f.ctx, "actor", f.scope.SpaceID, request)
	if !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatalf("unknown contract bypassed archive protection: %v", err)
	}
}
