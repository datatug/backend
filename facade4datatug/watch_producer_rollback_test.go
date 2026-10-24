package facade4datatug

import (
	"context"
	"reflect"
	"testing"

	"github.com/datatug/backend/models4datatug"
	core "github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestWatchProducerInsertFailureRollsBackCheckAndQuerySave(t *testing.T) {
	for _, kind := range []string{"check", "query"} {
		t.Run(kind, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			eventsClear(t, f.s)
			ctx := context.Background()
			detective := f.s.detective
			before, err := detective.State(ctx, "actor", f.scope.SpaceID, f.scope.ProjectID, "")
			if err != nil {
				t.Fatal(err)
			}
			beforeQueries, err := detective.project.ListSharedProjectQueries(ctx, "actor", f.scope.SpaceID, f.scope.ProjectID)
			if err != nil {
				t.Fatal(err)
			}
			check := before.Checks[0]
			check.ID, check.Title = "producer-check", "Producer rollback"
			query := shippingSQLDefinition("SELECT request_id AS n FROM requests WHERE order_id=@order_id")
			query.ID = "producer-query"
			save := func() error {
				if kind == "check" {
					_, err := detective.Action(ctx, "actor", HostedDetectiveAction{Storage: models4datatug.FirestoreStoreID, SpaceID: f.scope.SpaceID, OperationID: "producer-save", ActionRequest: core.ActionRequest{Project: f.scope.ProjectID, Type: "save-check", Check: &check}})
					return err
				}
				_, err := detective.project.SaveSharedProjectQuery(ctx, "actor", f.scope.SpaceID, dto.SaveQueryRequest{ProjectRef: dto.ProjectRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: f.scope.ProjectID}, OperationID: "producer-save", IfNoneMatch: true, Query: query})
				return err
			}
			raw := detective.project.db
			fault := &watchAuthorityFault{kind: "insert", table: watchChangesCollection, at: 1}
			detective.project.db = watchAuthorityFaultDB{raw, fault}
			saveErr := save()
			detective.project.db = raw
			if !fault.triggered || saveErr == nil {
				t.Fatal("producer failure did not abort", saveErr)
			}
			after, err := detective.State(ctx, "actor", f.scope.SpaceID, f.scope.ProjectID, "")
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("Check/audit changed despite rollback", err)
			}
			afterQueries, err := detective.project.ListSharedProjectQueries(ctx, "actor", f.scope.SpaceID, f.scope.ProjectID)
			if err != nil || !reflect.DeepEqual(beforeQueries, afterQueries) {
				t.Fatal("query changed despite rollback", err)
			}
			report, err := f.s.PublishChanges(ctx, 20)
			if err != nil || report.Examined != 0 {
				t.Fatal("failed save leaked a wakeup", report, err)
			}
			if err = save(); err != nil {
				t.Fatal("same operation could not retry", err)
			}
			report, err = f.s.PublishChanges(ctx, 20)
			if err != nil || report.Examined != 1 {
				t.Fatal("accepted retry must publish once", report, err)
			}
			if err = save(); err != nil {
				t.Fatal("accepted replay failed", err)
			}
			report, err = f.s.PublishChanges(ctx, 20)
			if err != nil || report.Examined != 0 {
				t.Fatal("accepted replay duplicated event", report, err)
			}
		})
	}
}
