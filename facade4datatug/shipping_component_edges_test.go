package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"strings"
	"testing"
)

func TestShippingComponentTargetCollisionsPreserveUserDefinitions(t *testing.T) {
	for _, kind := range []string{"query", "check", "board", "entity"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s, a, _ := shippingPublishedFixture(t)
			r := componentRequest(a)
			switch kind {
			case "query":
				q := shippingSQLDefinition("SELECT @order_id AS n")
				q.ID = "events"
				shippingSaveTestQuery(t, s, a, q)
			case "check":
				_, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "user-check", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &detective.Check{ID: "shipping-request-received", Title: "User definition", Steps: []detective.Step{{ID: "nested", Kind: "check", CheckID: "validate-invoice-list"}}}}})
				assetAssert.NoError(t, err)
			case "board":
				_, err := s.SaveProjectBoard(ctx, "actor", a.SpaceID, dto.SaveBoardRequest{AssetWriteCondition: dto.AssetWriteCondition{StoreID: "firestore", ProjectID: a.ProjectID, Environment: "demo", OperationID: "user-board", IfNoneMatch: true}, Board: datatug.Board{ProjectItem: datatug.ProjectItem{ID: "shipping", Title: "User definition"}}})
				assetAssert.NoError(t, err)
			case "entity":
				_, err := s.SaveProjectEntity(ctx, "actor", a.SpaceID, dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{StoreID: "firestore", ProjectID: a.ProjectID, Environment: "demo", OperationID: "user-entity", IfNoneMatch: true}, Entity: datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "Order", Title: "User definition"}}})
				assetAssert.NoError(t, err)
			}
			out, err := s.InstallShippingComponent(ctx, "actor", r)
			assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
			assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
			state, err := s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, false, state.Exists)
			// A sibling query and semantic definition were not partially installed.
			q, _ := models4datatug.NewSharedProjectQueryRecord(a.SpaceID, a.ProjectID, "shipping", "timings")
			err = s.project.db.Get(ctx, q)
			if !record.IsNotFound(err) {
				t.Fatal("partial query after collision")
			}
			entity, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "ShippingRequest")
			if err == nil || entity.Revision != "" {
				t.Fatal("partial semantic seed")
			}
		})
	}
}
func TestShippingComponentRejectsBadScopeAndUnavailableCurrentAuthority(t *testing.T) {
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	r := componentRequest(a)
	for _, mutate := range []func(*models4datatug.ShippingComponentInstallRequest){func(r *models4datatug.ShippingComponentInstallRequest) { r.SourceID = "shipping-other" }, func(r *models4datatug.ShippingComponentInstallRequest) { r.Environment = "" }, func(r *models4datatug.ShippingComponentInstallRequest) { r.OperationID = "" }, func(r *models4datatug.ShippingComponentInstallRequest) { r.ComponentID = "foreign" }, func(r *models4datatug.ShippingComponentInstallRequest) { r.Version++ }, func(r *models4datatug.ShippingComponentInstallRequest) { r.ComponentDigest = strings.Repeat("0", 64) }} {
		request := r
		mutate(&request)
		out, err := s.InstallShippingComponent(ctx, "actor", request)
		assetAssert.Error(t, err)
		assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
	}
	for _, actor := range []string{"", "foreign"} {
		out, err := s.InstallShippingComponent(ctx, actor, r)
		assetAssert.Error(t, err)
		assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
	}
	for _, scope := range [][4]string{{a.SpaceID, a.ProjectID, "foreign", "demo"}, {a.SpaceID, a.ProjectID, a.SourceID, ""}, {a.SpaceID, a.ProjectID, a.SourceID, "foreign"}} {
		out, err := s.ReadShippingComponent(ctx, "actor", scope[0], scope[1], scope[2], scope[3])
		assetAssert.Error(t, err)
		assetAssert.Equal(t, models4datatug.ShippingComponentState{}, out)
	}
	var absent *DetectiveService
	_, err := absent.InstallShippingComponent(ctx, "actor", r)
	assetAssert.Error(t, err)
	_, err = absent.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.Error(t, err)
	base := s.project.db
	s.project.db = componentFaultDB{DB: base, readCollection: shippingComponentInstallations}
	out, err := s.InstallShippingComponent(ctx, "actor", r)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
	s.project.db = base
	assertComponentNotInstalled(t, s, r)
	// No name-prefix or edited template pin can manufacture Demo authority.
	admission, value := models4datatug.NewDetectiveDemoAdmissionRecord(a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, base.Get(ctx, admission))
	value.TemplateCommit = strings.Repeat("a", 40)
	assetAssert.NoError(t, base.(dal.ReadwriteSession).Set(ctx, admission))
	out, err = s.InstallShippingComponent(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
}
func TestShippingComponentMetadataReceiptAndQueryCapacityFailClosed(t *testing.T) {
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	r := componentRequest(a)
	installed, err := s.InstallShippingComponent(ctx, "actor", r)
	assetAssert.NoError(t, err)
	ir := shippingKey(a.SpaceID, a.ProjectID, shippingComponentInstallations, "demo")
	var current shippingComponentRecord
	rec := record.NewRecordWithData(ir, &current)
	assetAssert.NoError(t, s.project.db.Get(ctx, rec))
	current.Installation.QueryIDs = []string{"forged"}
	assetAssert.NoError(t, s.project.db.(dal.ReadwriteSession).Set(ctx, rec))
	state, err := s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	assetAssert.Equal(t, models4datatug.ShippingComponentState{}, state)
	out, err := s.InstallShippingComponent(ctx, "actor", r)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
	newOp := r
	newOp.OperationID = "other"
	_, err = s.InstallShippingComponent(ctx, "actor", newOp)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	current.Installation = installed
	assetAssert.NoError(t, s.project.db.(dal.ReadwriteSession).Set(ctx, rec))
	receiptID := models4datatug.DetectiveProjectScopeKey("shipping-component", "actor", r.OperationID)
	var receipt shippingComponentReceipt
	rr := record.NewRecordWithData(shippingKey(a.SpaceID, a.ProjectID, shippingComponentReceipts, receiptID), &receipt)
	assetAssert.NoError(t, s.project.db.Get(ctx, rr))
	receipt.Digest = "forged"
	assetAssert.NoError(t, s.project.db.(dal.ReadwriteSession).Set(ctx, rr))
	_, err = s.InstallShippingComponent(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
	// Count admission uses current ordinary query records, never a fake capacity counter.
	fresh, b, _ := shippingPublishedFixture(t)
	request := componentRequest(b)
	existing, err := fresh.project.ListSharedProjectQueries(ctx, "actor", b.SpaceID, b.ProjectID)
	assetAssert.NoError(t, err)
	for i := len(existing); i < maxSharedProjectQueryList-7; i++ {
		q := shippingSQLDefinition("SELECT @order_id AS n")
		q.ID = fmt.Sprintf("existing-%03d", i)
		shippingSaveTestQuery(t, fresh, b, q)
	}
	_, err = fresh.InstallShippingComponent(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	assertComponentNotInstalled(t, fresh, request)
}
func TestShippingComponentBundleFailuresAndProjectedCatalogNoGrant(t *testing.T) {
	saved := shippingComponentFiles
	t.Cleanup(func() { shippingComponentFiles = saved })
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	r := componentRequest(a)
	shippingComponentFiles = func() (map[string][]byte, error) { return nil, errors.New("bundle unavailable") }
	_, err := s.InstallShippingComponent(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	_, err = s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	shippingComponentFiles = saved
	for _, path := range []string{"queries/shipping/events.query.json", "queries/shipping/events-comparison.query.json", "checks/shipping-request-received.json", "entities/Order/Order.entity.json", "boards/shipping/board.json"} {
		files, err := saved()
		assetAssert.NoError(t, err)
		files[path] = []byte(`{"id":"foreign"}`)
		shippingComponentFiles = func() (map[string][]byte, error) { return files, nil }
		_, err = loadShippingComponent()
		assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	}
	files, err := saved()
	assetAssert.NoError(t, err)
	files["queries/shipping/events.query.sql"] = []byte("DELETE FROM requests")
	shippingComponentFiles = func() (map[string][]byte, error) { return files, nil }
	_, err = loadShippingComponent()
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	shippingComponentFiles = saved
	bundle, err := loadShippingComponent()
	assetAssert.NoError(t, err)
	// Altering an otherwise valid staged query to an unadmitted source must not
	// bypass admission by prepopulating the board query cache.
	q := bundle.queries[2]
	q.ConnectionID = "foreign-source"
	body, err := json.Marshal(q)
	assetAssert.NoError(t, err)
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveExecutionAccess(ctx, tx, "actor", a.SpaceID, a.ProjectID)
		if err != nil {
			return err
		}
		return s.admitAssetQuerySource(ctx, tx, a.SpaceID, a.ProjectID, "demo", body, access)
	})
	assetAssert.Error(t, err)
}
