package facade4datatug

import (
	"context"
	"errors"
	"testing"

	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"reflect"
)

func assetFixture(t *testing.T) (*DetectiveService, dto.SaveBoardRequest, string) {
	t.Helper()
	s, incident := incidentMessageFixture(t)
	q := embeddedDemoQueries()[0]
	b := datatug.Board{}
	b.ID = "shipping"
	b.Title = "Shipping"
	b.Rows = datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "query", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: q.FolderPath + "/" + q.ID}}}}}}}
	r := dto.SaveBoardRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: incident.Project}, Environment: "demo", OperationID: "save-board", IfNoneMatch: true}, Board: b}
	return s, r, incident.SpaceID
}
func TestSharedAssetsRoundTripConditionsAndActorRights(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	first, err := s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
	assetAssert.NotEmpty(t, first.Revision)
	retry, err := s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, retry)
	read, err := s.ReadProjectBoard(ctx, "actor", space, r.ProjectID, "demo", r.Board.ID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Board, read.Board)
	list, err := s.ListProjectBoards(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Len(t, list, 1)
	changed := r
	changed.Board.Title = "Changed"
	_, err = s.SaveProjectBoard(ctx, "actor", space, changed)
	assetAssert.ErrorIs(t, err, dto.ErrOperationConflict)
	changed.OperationID = "second-create"
	_, err = s.SaveProjectBoard(ctx, "actor", space, changed)
	assetAssert.ErrorIs(t, err, dto.ErrAssetRevisionConflict)
	changed.IfNoneMatch = false
	changed.IfMatch = first.Revision
	updated, err := s.SaveProjectBoard(ctx, "actor", space, changed)
	assetAssert.NoError(t, err)
	assetAssert.NotEqual(t, first.Revision, updated.Revision)
	changed.OperationID = "stale-update"
	_, err = s.SaveProjectBoard(ctx, "actor", space, changed)
	assetAssert.ErrorIs(t, err, dto.ErrAssetRevisionConflict)
	_, err = s.SaveProjectBoard(ctx, "stranger", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	_, err = s.ReadProjectBoard(ctx, "stranger", space, r.ProjectID, "demo", r.Board.ID)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	_, err = s.ListProjectBoards(ctx, "actor", space, r.ProjectID, "production")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	e := datatug.Entity{}
	e.ID = "order"
	e.Title = "Order"
	e.Tables = datatug.TableKeys{datatug.NewTableKey("Orders", "dbo", "sales", nil)}
	er := dto.SaveEntityRequest{AssetWriteCondition: r.AssetWriteCondition, Entity: e}
	er.OperationID = "save-entity"
	saved, err := s.SaveProjectEntity(ctx, "actor", space, er)
	assetAssert.NoError(t, err)
	again, err := s.SaveProjectEntity(ctx, "actor", space, er)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, saved, again)
	loaded, err := s.ReadProjectEntity(ctx, "actor", space, r.ProjectID, "demo", "order")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, saved.Entity, loaded.Entity)
	entities, err := s.ListProjectEntities(ctx, "actor", space, r.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Len(t, entities, 1)
	er.IfNoneMatch = false
	er.IfMatch = saved.Revision
	er.OperationID = "update-entity"
	er.Entity.Title = "New title"
	_, err = s.SaveProjectEntity(ctx, "actor", space, er)
	assetAssert.NoError(t, err)
	er.OperationID = "stale-entity"
	_, err = s.SaveProjectEntity(ctx, "actor", space, er)
	assetAssert.ErrorIs(t, err, dto.ErrAssetRevisionConflict)
}

func TestSharedBoardCurrentReferenceAdmissionOnReadListAndReplay(t *testing.T) {
	for _, mode := range []string{"deleted-query", "revoked-source", "missing-source", "provider-denial", "environment-change"} {
		t.Run(mode, func(t *testing.T) {
			s, r, space := assetFixture(t)
			ctx := context.Background()
			sources := immutableDemoAssetSources()
			s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: sources}}}
			_, err := s.SaveProjectBoard(ctx, "actor", space, r)
			assetAssert.NoError(t, err)
			switch mode {
			case "deleted-query":
				q := embeddedDemoQueries()[0]
				rec, _ := models4datatug.NewSharedProjectQueryRecord(space, r.ProjectID, q.FolderPath, q.ID)
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, rec.Key()) }))
			case "revoked-source":
				s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "https://revoked.invalid", Database: "other", Collection: "other"}}}}}
			case "missing-source":
				s.paidEnvironments = paidEnvironmentFixture{}
			case "provider-denial":
				s.paidEnvironments = mockHostedProjectEnvironmentProvider{fn: func(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error) {
					return nil, ErrDetectiveUnauthorized
				}}
			case "environment-change":
				s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "other", Sources: sources}}}
			}
			read, err := s.ReadProjectBoard(ctx, "actor", space, r.ProjectID, "demo", r.Board.ID)
			assetAssert.Error(t, err)
			assetAssert.Empty(t, read.Board.ID)
			list, err := s.ListProjectBoards(ctx, "actor", space, r.ProjectID, "demo")
			assetAssert.Error(t, err)
			assetAssert.Nil(t, list)
			retry, err := s.SaveProjectBoard(ctx, "actor", space, r)
			assetAssert.Error(t, err)
			assetAssert.Empty(t, retry.Board.ID)
		})
	}
}
func TestSharedAssetInvalidScopeAndMissingItemsFailClosed(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	var absent *DetectiveService
	_, err := absent.ReadProjectBoard(ctx, "actor", space, r.ProjectID, "demo", "x")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	_, err = s.ReadProjectBoard(ctx, "actor", space, r.ProjectID, "demo", "missing")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	_, err = s.ReadProjectEntity(ctx, "actor", space, r.ProjectID, "demo", "missing")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	_, err = s.ListProjectEntities(ctx, "stranger", space, r.ProjectID, "demo")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	r.StoreID = "github"
	_, err = s.SaveProjectBoard(ctx, "actor", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	assetAssert.True(t, errors.Is(assetFailure(ErrDetectiveUnauthorized), ErrDetectiveUnauthorized))
}

var assetAssert assetAssertions

type assetAssertions struct{}

func (assetAssertions) NoError(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func (assetAssertions) Error(t *testing.T, e error) {
	t.Helper()
	if e == nil {
		t.Fatal("expected error")
	}
}
func (assetAssertions) ErrorIs(t *testing.T, e, target error) {
	t.Helper()
	if !errors.Is(e, target) {
		t.Fatalf("got %v want %v", e, target)
	}
}
func (assetAssertions) Equal(t *testing.T, a, b any) {
	t.Helper()
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("got %#v want %#v", b, a)
	}
}
func (assetAssertions) NotEqual(t *testing.T, a, b any) {
	t.Helper()
	if reflect.DeepEqual(a, b) {
		t.Fatal("expected different values")
	}
}
func (assetAssertions) Empty(t *testing.T, a any) {
	t.Helper()
	if !reflect.ValueOf(a).IsZero() {
		t.Fatalf("expected empty: %#v", a)
	}
}
func (assetAssertions) NotEmpty(t *testing.T, a any) {
	t.Helper()
	if reflect.ValueOf(a).IsZero() {
		t.Fatal("expected nonempty")
	}
}
func (assetAssertions) Len(t *testing.T, a any, n int) {
	t.Helper()
	if reflect.ValueOf(a).Len() != n {
		t.Fatalf("length %d want %d", reflect.ValueOf(a).Len(), n)
	}
}
func (assetAssertions) Nil(t *testing.T, a any) {
	t.Helper()
	if a != nil && !reflect.ValueOf(a).IsNil() {
		t.Fatal("expected nil")
	}
}
func (assetAssertions) True(t *testing.T, a bool) {
	t.Helper()
	if !a {
		t.Fatal("expected true")
	}
}
func TestSharedAssetReplayPreservesLargeIntegerAndRevision(t *testing.T) {
	s, r, space := assetFixture(t)
	r.Board.Parameters = []datatug.ParameterDef{{ID: "order_id", Type: "integer", DefaultValue: json.Number("9007199254740993")}}
	first, err := s.SaveProjectBoard(context.Background(), "actor", space, r)
	assetAssert.NoError(t, err)
	replay, err := s.SaveProjectBoard(context.Background(), "actor", space, r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, replay)
	revision, err := dto.ProjectAssetRevision("board", &replay.Board)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first.Revision, revision)
	assetAssert.Equal(t, json.Number("9007199254740993"), replay.Board.Parameters[0].DefaultValue)
}
