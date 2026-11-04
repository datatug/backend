package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"reflect"
	"sync"
	"testing"
	"time"
)

func componentRequest(a models4datatug.ShippingAction) models4datatug.ShippingComponentInstallRequest {
	return models4datatug.ShippingComponentInstallRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "install-shipping", ComponentID: template4datatug.ShippingComponentID, Version: template4datatug.ShippingComponentVersion, ComponentDigest: template4datatug.ShippingComponentDigest}
}
func assertComponentNotInstalled(t *testing.T, s *DetectiveService, r models4datatug.ShippingComponentInstallRequest) {
	t.Helper()
	ctx := context.Background()
	state, err := s.ReadShippingComponent(ctx, "actor", r.SpaceID, r.ProjectID, r.SourceID, r.Environment)
	assetAssert.NoError(t, err)
	if state.Exists || state.Installation != nil {
		t.Fatal("partial installation metadata")
	}
	bundle, err := loadShippingComponent()
	assetAssert.NoError(t, err)
	for _, q := range bundle.queries {
		rec, _ := models4datatug.NewSharedProjectQueryRecord(r.SpaceID, r.ProjectID, q.FolderPath, q.ID)
		err = s.project.db.Get(ctx, rec)
		if !record.IsNotFound(err) {
			t.Fatalf("partial query %s: %v", q.ID, err)
		}
	}
	items, err := assetItemsStore(s.project.db, r.SpaceID, r.ProjectID)
	assetAssert.NoError(t, err)
	_, err = items.LoadBoard(ctx, "shipping")
	if !record.IsNotFound(err) {
		t.Fatalf("partial Board: %v", err)
	}
	for _, id := range []string{"Order", "ShippingRequest"} {
		_, err = items.LoadEntity(ctx, id)
		if !record.IsNotFound(err) {
			t.Fatalf("partial entity: %v", err)
		}
	}
	check, _ := models4datatug.NewDetectiveDocumentRecord(r.SpaceID, r.ProjectID, models4datatug.DetectiveChecksCollection, "shipping-request-received")
	if err = s.project.db.Get(ctx, check); !record.IsNotFound(err) {
		t.Fatalf("partial Check: %v", err)
	}
}
func TestShippingComponentActualCanonicalInstallReopenRetryAndBaselineBeforeCase(t *testing.T) {
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	request := componentRequest(a)
	admission, beforeAdmission := models4datatug.NewDetectiveDemoAdmissionRecord(a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, s.project.db.Get(ctx, admission))
	originalAdmission := *beforeAdmission
	before, err := s.project.ListSharedProjectQueries(ctx, "actor", a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, err)
	absent, err := s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, false, absent.Exists)
	assetAssert.Equal(t, shippingComponentDescriptor(), absent.Available)
	s.project.db = componentFaultDB{DB: s.project.db}
	// A clock with sub-microsecond digits, which Firestore drops on write.
	clock := s.now().UTC().Add(789 * time.Nanosecond)
	s.now = func() time.Time { return clock }
	first, err := s.InstallShippingComponent(ctx, "actor", request)
	assetAssert.NoError(t, err)
	if len(first.QueryIDs) != 9 || len(first.CheckIDs) != 1 || len(first.EntityIDs) != 2 || len(first.BoardIDs) != 1 || first.ActorID != "actor" || first.OperationID != request.OperationID {
		t.Fatal("incomplete install receipt")
	}
	// The returned and stored install time is the normalised clock, so a
	// receipt reopened from Firestore still equals what the install returned.
	if !first.InstalledAt.Equal(dal.NormalizeTime(clock)) || first.InstalledAt.Equal(clock) {
		t.Fatalf("installedAt = %v, want the normalised clock %v", first.InstalledAt, dal.NormalizeTime(clock))
	}
	current, err := s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, true, current.Exists)
	assetAssert.Equal(t, first, *current.Installation)
	// Reconstruct service over the same native DB and reopen via ordinary APIs.
	second, err := NewDetectiveService(s.project, nil)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, second.ConfigureShippingSQL())
	second.now = s.now
	board, err := second.ReadProjectBoard(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "shipping")
	assetAssert.NoError(t, err)
	cards := 0
	for _, row := range board.Board.Rows {
		cards += len(row.Cards)
	}
	if cards != 3 {
		t.Fatal("three-chart Board lost")
	}

	if len(board.Board.Parameters) != 2 || board.Board.Parameters[0].ID != "order_id" || board.Board.Parameters[1].ID != "comparison_order_id" || !board.Board.Parameters[1].IsRequired {
		t.Fatal("installed board lost explicit control input")
	}
	milestoneBytes, err := json.Marshal(board.Board.Rows[0].Cards[0].Widget.Data)
	assetAssert.NoError(t, err)
	var milestone datatug.ChartWidgetDef
	assetAssert.NoError(t, strictAssetDecode(milestoneBytes, &milestone))
	if len(milestone.Sources) != 1 || milestone.Sources[0].QueryID != "shipping/events-comparison" || len(milestone.Sources[0].Parameters) != 2 || milestone.Chart.Timeline == nil || milestone.Chart.Timeline.TimeMode != "elapsed" || milestone.Chart.Timeline.AnchorColumn != "elapsed_anchor" || milestone.Chart.Timeline.EvidenceRefColumn != "evidence_ref" {
		t.Fatal("installed milestone chart lost comparison/elapsed/Inspect mapping")
	}
	for _, binding := range milestone.Sources[0].Parameters {
		if binding.ID != binding.BoardParameterID {
			t.Fatal("comparison board input substituted")
		}
	}
	for _, id := range first.EntityIDs {
		entity, err := second.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", id)
		assetAssert.NoError(t, err)
		if len(entity.Entity.Fields) != 1 {
			t.Fatal("semantic seed missing")
		}
		for _, field := range entity.Entity.Fields {
			for _, mapping := range field.Mappings {
				if mapping.Collection == "current_routes" {
					t.Fatal("learned mapping installed prematurely")
				}
			}
		}
	}
	for _, id := range first.QueryIDs {
		folder, leaf, err := splitDetectiveQueryID(id)
		assetAssert.NoError(t, err)
		query, err := s.project.ReadSharedProjectQuery(ctx, "actor", a.SpaceID, a.ProjectID, folder, leaf)
		assetAssert.NoError(t, err)
		var def datatug.QueryDefWithFolderPath
		assetAssert.NoError(t, json.Unmarshal(query.Query, &def))
		assetAssert.Equal(t, models4datatug.ShippingSourceID, def.ConnectionID)
	}
	after, err := s.project.ListSharedProjectQueries(ctx, "actor", a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, len(before)+9, len(after))
	for _, existing := range before {
		found := false
		for _, now := range after {
			if reflect.DeepEqual(now, existing) {
				found = true
			}
		}
		if !found {
			t.Fatal("original user/invoice query changed")
		}
	}
	state, err := second.State(ctx, "actor", a.SpaceID, a.ProjectID, "")
	assetAssert.NoError(t, err)
	if len(state.Cases) != 0 {
		t.Fatal("installer created Case")
	}
	found := false
	for _, check := range state.Checks {
		if check.ID == "shipping-carrier-assignment" {
			t.Fatal("later authored Check installed")
		}
		if check.ID == "shipping-request-received" {
			found = true
		}
	}
	if !found {
		t.Fatal("Request received Check missing")
	}
	// Actual selected native context and installed Check, not a synthetic result.
	_, _, run, _, _ := shippingEvidenceContextFor(t, s, a, false)
	result, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "installed-baseline-check", Evidence: run.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: "shipping-request-received", Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: run.Inputs["order_id"].Scalar}}}})
	assetAssert.NoError(t, err)
	if result.Run == nil || result.Run.Outcome != "pass" || result.Run.CaseID != "" {
		t.Fatalf("actual baseline before Case %+v", result.Run)
	}
	// Execute the actual installed comparison definition, not a separately authored test query.
	comparison, err := s.project.ReadSharedProjectQuery(ctx, "actor", a.SpaceID, a.ProjectID, "shipping", "events-comparison")
	assetAssert.NoError(t, err)
	var comparisonDef datatug.QueryDefWithFolderPath
	assetAssert.NoError(t, json.Unmarshal(comparison.Query, &comparisonDef))
	if comparisonDef.Comparison == nil || comparisonDef.Comparison.Projection.ObservationColumn != "event_id" || len(comparisonDef.Parameters) != 2 {
		t.Fatal("installed query lost comparison declaration or typed inputs")
	}
	compareRequest := run
	compareRequest.OperationID = "installed-comparison"
	compareRequest.QueryID = "shipping/events-comparison"
	compareRequest.Comparison = comparisonDef.Comparison
	compareRequest.Inputs["comparison_order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11038"))
	compared, err := s.RunSavedQuery(ctx, "actor", compareRequest)
	assetAssert.NoError(t, err)
	if compared.Comparison == nil || compared.Result.RowEvidence == nil || compared.Result.RowEvidence.RowKeyColumn != "event_id" || len(compared.Result.Recordset.Rows) != 9 {
		t.Fatal("installed comparison did not retain actual pair with declared row identity")
	}
	// A user edit is not overwritten by an exact lost-response retry.
	board.Board.Title = "User edited dashboard"
	_, err = s.SaveProjectBoard(ctx, "actor", a.SpaceID, dto.SaveBoardRequest{AssetWriteCondition: dto.AssetWriteCondition{StoreID: "firestore", ProjectID: a.ProjectID, Environment: "demo", OperationID: "edit-installed-board", IfMatch: board.Revision}, Board: board.Board})
	assetAssert.NoError(t, err)
	retry, err := s.InstallShippingComponent(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, retry)
	edited, err := s.ReadProjectBoard(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "shipping")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "User edited dashboard", edited.Board.Title)
	assetAssert.NoError(t, s.project.db.Get(ctx, admission))
	assetAssert.Equal(t, originalAdmission, *beforeAdmission)
	fresh := request
	fresh.OperationID = "another-install"
	out, err := s.InstallShippingComponent(ctx, "actor", fresh)
	assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
}

type componentFaultDB struct {
	dal.DB
	failWrite      int
	readCollection string
	completion     error
}
type componentFaultTx struct {
	dal.ReadwriteTransaction
	writes int
	fault  componentFaultDB
}

func (db componentFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	err := db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, &componentFaultTx{ReadwriteTransaction: tx, fault: db})
	}, opts...)
	if err != nil {
		return err
	}
	return db.completion
}
func (tx *componentFaultTx) Get(ctx context.Context, r record.Record) error {
	if tx.writes > 0 {
		return errors.New("component read after write")
	}
	if r.Key().Collection() == tx.fault.readCollection {
		return errors.New("component read fault")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx *componentFaultTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	if tx.writes > 0 {
		return nil, errors.New("component query after write")
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func (tx *componentFaultTx) Insert(ctx context.Context, r record.Record, opts ...dal.InsertOption) error {
	tx.writes++
	if tx.writes == tx.fault.failWrite {
		return errors.New("component insert fault")
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, opts...)
}
func TestShippingComponentEveryWriteFailureRollsBackAllDefinitions(t *testing.T) {
	for fail := 1; fail <= 14; fail++ {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			s, a, _ := shippingPublishedFixture(t)
			request := componentRequest(a)
			base := s.project.db
			s.project.db = componentFaultDB{DB: base, failWrite: fail}
			out, err := s.InstallShippingComponent(context.Background(), "actor", request)
			assetAssert.Error(t, err)
			assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
			s.project.db = base
			assertComponentNotInstalled(t, s, request)
		})
	}
}
func TestShippingComponentLostSuccessCurrentRevocationAndCompletionZero(t *testing.T) {
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	request := componentRequest(a)
	base := s.project.db
	failure := errors.New("response lost after commit")
	s.project.db = componentFaultDB{DB: base, completion: failure}
	out, err := s.InstallShippingComponent(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
	s.project.db = base
	ack, err := s.InstallShippingComponent(ctx, "actor", request)
	assetAssert.NoError(t, err)
	s.project.db = shippingCompletionFailureDB{DB: base, failure: failure}
	state, err := s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, models4datatug.ShippingComponentState{}, state)
	s.project.db = base
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "disable-install-source", ExpectedRevision: 1, Enabled: false})
	assetAssert.NoError(t, err)
	out, err = s.InstallShippingComponent(ctx, "actor", request)
	assetAssert.Error(t, err)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
	state, err = s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Equal(t, models4datatug.ShippingComponentState{}, state)
	if ack.OperationID != request.OperationID {
		t.Fatal("lost success changed operation")
	}
}
func TestShippingComponentConcurrentInstallCreatesOnlyOneReceipt(t *testing.T) {
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	request := componentRequest(a)
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := request
			r.OperationID = fmt.Sprintf("concurrent-install-%d", i)
			<-start
			_, err := s.InstallShippingComponent(ctx, "actor", r)
			results <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else {
			assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
			conflict++
		}
	}
	assetAssert.Equal(t, 1, success)
	assetAssert.Equal(t, 1, conflict)
	state, err := s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.NoError(t, err)
	if !state.Exists {
		t.Fatal("concurrent winner absent")
	}
}
