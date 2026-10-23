package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func TestBuiltinDemoAndPaidCompositionActualStoreRoundtrip(t *testing.T) {
	for _, providerError := range []error{nil, ErrDetectiveUnauthorized, errors.New("paid provider unavailable")} {
		s, r, space := assetFixture(t)
		calls := 0
		provider := mockHostedProjectEnvironmentProvider{fn: func(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error) {
			calls++
			return nil, providerError
		}}
		assetAssert.NoError(t, s.ConfigureBuiltinDemoAndPaidEnvironments(provider))
		first, err := s.SaveProjectBoard(context.Background(), "actor", space, r)
		assetAssert.NoError(t, err)
		detail, err := s.ReadProjectBoard(context.Background(), "actor", space, r.ProjectID, "demo", r.Board.ID)
		assetAssert.NoError(t, err)
		assetAssert.Equal(t, first.Revision, detail.Revision)
		list, err := s.ListProjectBoards(context.Background(), "actor", space, r.ProjectID, "demo")
		assetAssert.NoError(t, err)
		assetAssert.Len(t, list, 1)
		retry, err := s.SaveProjectBoard(context.Background(), "actor", space, r)
		assetAssert.NoError(t, err)
		assetAssert.Equal(t, first, retry)
		assetAssert.Equal(t, 0, calls) // A positive proven route, never provider-error fallback.
		assetAssert.NoError(t, s.ConfigurePaidEnvironments(provider))
		_, err = s.ReadProjectBoard(context.Background(), "actor", space, r.ProjectID, "demo", r.Board.ID)
		assetAssert.Error(t, err)
	}
	var missing *DetectiveService
	assetAssert.Error(t, missing.ConfigureBuiltinDemoAndPaidEnvironments(paidEnvironmentFixture{}))
	s, _, _ := assetFixture(t)
	assetAssert.Error(t, s.ConfigureBuiltinDemoAndPaidEnvironments(nil))
}
func TestBuiltinDemoCompositionRechecksActorScopePinAndLinkage(t *testing.T) {
	for _, mode := range []string{"foreign-actor", "revoked-actor", "wrong-space", "wrong-project", "wrong-environment", "unpinned-template", "broken-linkage"} {
		t.Run(mode, func(t *testing.T) {
			s, r, space := assetFixture(t)
			ctx := context.Background()
			assetAssert.NoError(t, s.ConfigureBuiltinDemoAndPaidEnvironments(paidEnvironmentFixture{}))
			_, err := s.SaveProjectBoard(ctx, "actor", space, r)
			assetAssert.NoError(t, err)
			actor, readSpace, project, env := "actor", space, r.ProjectID, "demo"
			switch mode {
			case "foreign-actor":
				actor = "foreign"
			case "wrong-space":
				readSpace = "other-space"
			case "wrong-project":
				project = "other-project"
			case "wrong-environment":
				env = "other"
			case "revoked-actor":
				contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(space, "owner-contact"))
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Update(ctx, contact.Key(), []update.Update{update.ByFieldName("active", false)})
				}))
			case "unpinned-template":
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					rec, admission := models4datatug.NewDetectiveDemoAdmissionRecord(space, project)
					if err := tx.Get(ctx, rec); err != nil {
						return err
					}
					admission.TemplateCommit = strings.Repeat("a", 40)
					return tx.Set(ctx, rec)
				}))
			case "broken-linkage":
				contact, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(space, "owner-contact"))
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					value := new(projectContactFixture)
					rec := record.NewRecordWithData(contact.Key(), value)
					if err := tx.Get(ctx, rec); err != nil {
						return err
					}
					value.WithRelatedAndIDs = emptyProjectLinkage()
					return tx.Set(ctx, rec)
				}))
			}
			detail, err := s.ReadProjectBoard(ctx, actor, readSpace, project, env, r.Board.ID)
			assetAssert.Error(t, err)
			assetAssert.Empty(t, detail.Board.ID)
			list, err := s.ListProjectBoards(ctx, actor, readSpace, project, env)
			assetAssert.Error(t, err)
			assetAssert.Nil(t, list)
			r.ProjectID = project
			r.Environment = env
			retry, err := s.SaveProjectBoard(ctx, actor, readSpace, r)
			assetAssert.Error(t, err)
			assetAssert.Empty(t, retry.Board.ID)
		})
	}
}
func TestBuiltinDemoCompositionRefusesUnknownAliasesAndForeignSources(t *testing.T) {
	for _, mode := range []string{"shipping-sql", "shipping-tugql-alias", "foreign-origin"} {
		t.Run(mode, func(t *testing.T) {
			s, r, space := assetFixture(t)
			assetAssert.NoError(t, s.ConfigureBuiltinDemoAndPaidEnvironments(paidEnvironmentFixture{}))
			q := embeddedDemoQueries()[0]
			q.ID = "unadmitted"
			q.FolderPath = "~"
			switch mode {
			case "shipping-sql":
				q.Type = datatug.QueryTypeSQL
				q.StructuredBody = false
				q.Text = "SELECT * FROM requests"
				q.Federation = nil
				q.ConnectionID = "shipping-working-copy"
			case "shipping-tugql-alias":
				q.ConnectionID = "shipping-working-copy"
			case "foreign-origin":
				q.Federation.OVDBBaseURL = "https://foreign.invalid"
			}
			req := sharedQuerySaveRequest(r.ProjectID, "unadmitted-query")
			req.Query = q
			_, err := s.project.SaveSharedProjectQuery(context.Background(), "actor", space, req)
			assetAssert.NoError(t, err)
			r.Board.Rows[0].Cards[0].Widget = &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: q.ID}}}
			_, err = s.SaveProjectBoard(context.Background(), "actor", space, r)
			assetAssert.Error(t, err)
		})
	}
	// The private marker also fails closed if called with the wrong environment.
	s, r, space := assetFixture(t)
	q := embeddedDemoQueries()[0]
	body, _ := json.Marshal(q)
	a := sharedProjectQueryAccess{Demo: true, TemplateCommit: template4datatug.DemoProjectCommit, builtinDemoCatalogue: true}
	assetAssert.Error(t, s.admitAssetQuerySource(context.Background(), nil, space, r.ProjectID, "other", body, a))
}
func TestBuiltinDemoAndPaidCompositionLeavesPaidDelegationCurrent(t *testing.T) {
	for _, mode := range []string{"bound", "missing", "denied", "error"} {
		t.Run(mode, func(t *testing.T) {
			_, project := sharedProjectQueryServiceFixture(t)
			ref, err := project.Create(context.Background(), sharedCommand())
			assetAssert.NoError(t, err)
			s, err := NewDetectiveService(project, nil)
			assetAssert.NoError(t, err)
			calls := 0
			provider := mockHostedProjectEnvironmentProvider{fn: func(_ context.Context, _ dal.ReadTransaction, space, id string) ([]HostedProjectEnvironmentBinding, error) {
				calls++
				assetAssert.Equal(t, ref.SpaceID, space)
				assetAssert.Equal(t, ref.ProjectID, id)
				switch mode {
				case "missing":
					return nil, nil
				case "denied":
					return nil, ErrDetectiveUnauthorized
				case "error":
					return nil, errors.New("provider error")
				}
				return []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: id, Name: "prod", Sources: immutableDemoAssetSources()}}, nil
			}}
			assetAssert.NoError(t, s.ConfigureBuiltinDemoAndPaidEnvironments(provider))
			b := datatug.Board{}
			b.ID = "paid"
			b.Title = "Paid"
			r := dto.SaveBoardRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: ref.ProjectID}, Environment: "prod", OperationID: "save-paid", IfNoneMatch: true}, Board: b}
			_, err = s.SaveProjectBoard(context.Background(), "actor", ref.SpaceID, r)
			if mode == "bound" {
				assetAssert.NoError(t, err)
			} else {
				assetAssert.Error(t, err)
			}
			assetAssert.Equal(t, 1, calls)
		})
	}
}
