package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

type nativeSemanticReadonlyCompletionDB struct {
	dal.DB
	failAt int
	calls  int
}

func (db *nativeSemanticReadonlyCompletionDB) RunReadonlyTransaction(ctx context.Context, worker dal.ROTxWorker, options ...dal.TransactionOption) error {
	db.calls++
	err := db.DB.RunReadonlyTransaction(ctx, worker, options...)
	if err == nil && db.calls == db.failAt {
		return errors.New("native semantic readonly completion")
	}
	return err
}

func nativeSemanticMappingFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, models4datatug.NativeSemanticMappingRequest) {
	t.Helper()
	ctx := context.Background()
	s, a, run, _, _ := shippingEvidenceFixtureWithCase(t, false)
	_, err := s.InstallShippingComponent(ctx, "actor", componentRequest(a))
	assetAssert.NoError(t, err)
	schema, err := s.ReadNativeSemanticSchema(ctx, "actor", a.SpaceID, a.ProjectID, "demo", a.SourceID)
	assetAssert.NoError(t, err)
	scope := models4datatug.NativeSemanticScope{SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", SourceID: a.SourceID, Evidence: *run.Evidence}
	rows, err := s.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: scope, SchemaToken: schema.SchemaToken, Collection: "current_routes"})
	assetAssert.NoError(t, err)
	if len(rows.Rows) != 1 {
		t.Fatal("missing view row")
	}
	entity, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "ShippingRequest")
	assetAssert.NoError(t, err)
	return s, a, models4datatug.NativeSemanticMappingRequest{NativeSemanticSelectionRequest: models4datatug.NativeSemanticSelectionRequest{NativeSemanticScope: scope, Selection: models4datatug.NativeSemanticSelection{SchemaToken: schema.SchemaToken, Collection: "current_routes", Column: "request_id", RowToken: rows.Rows[0].RowToken}}, OperationID: "mapping-operation", EntityID: "ShippingRequest", FieldID: "id", IfMatch: entity.Revision}
}
func TestNativeSemanticMappingAtomicFaultsAndCurrentReplay(t *testing.T) {
	for _, failure := range []string{"asset-write", "receipt-write", "completion", "read-order"} {
		t.Run(failure, func(t *testing.T) {
			ctx := context.Background()
			s, a, r := nativeSemanticMappingFixture(t)
			before, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", r.EntityID)
			assetAssert.NoError(t, err)
			base := s.project.db
			switch failure {
			case "asset-write":
				s.project.db = assetOrderDB{DB: base, failWrite: true, failCollection: "entities"}
			case "receipt-write":
				s.project.db = componentFaultDB{DB: base, failWrite: 1}
			case "completion":
				s.project.db = componentFaultDB{DB: base, completion: errors.New("commit response lost")}
			case "read-order":
				s.project.db = assetOrderDB{DB: base}
			}
			out, err := s.AddNativeSemanticMapping(ctx, "actor", r)
			s.project.db = base
			if failure == "read-order" {
				assetAssert.NoError(t, err)
			} else {
				if err == nil || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
					t.Fatal("fault published partial acknowledgement")
				}
			}
			current, e := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", r.EntityID)
			assetAssert.NoError(t, e)
			if failure == "asset-write" || failure == "receipt-write" {
				assetAssert.Equal(t, before.Entity, current.Entity)
			} else {
				if current.Revision == before.Revision {
					t.Fatal("successful transaction did not persist")
				}
				ack, e := s.AddNativeSemanticMapping(ctx, "actor", r)
				assetAssert.NoError(t, e)
				assetAssert.Equal(t, current.Revision, ack.Revision)
			}
		})
	}
}
func TestNativeSemanticMappingRetryNeverOverwritesNewerEntityAndSourceMovesConflict(t *testing.T) {
	ctx := context.Background()
	s, a, r := nativeSemanticMappingFixture(t)
	ack, err := s.AddNativeSemanticMapping(ctx, "actor", r)
	assetAssert.NoError(t, err)
	edited := ack.Entity
	edited.Title = "Later author edit"
	newer, err := s.SaveProjectEntity(ctx, "actor", a.SpaceID, dto.SaveEntityRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "later-entity-edit", IfMatch: ack.Revision}, Entity: edited})
	assetAssert.NoError(t, err)
	retry, err := s.AddNativeSemanticMapping(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, ack, retry)
	current, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", r.EntityID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, newer.Entity, current.Entity)
	changed := r
	changed.FieldID = "other"
	out, err := s.AddNativeSemanticMapping(ctx, "actor", changed)
	if err == nil || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
		t.Fatal("changed delta reused success")
	}
	meta, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	a.Action = "correct"
	a.OperationID = "correct-after-mapping"
	a.Expected = &meta.ShippingPointer
	_, err = s.ShippingAction(ctx, "actor", a)
	assetAssert.NoError(t, err)
	out, err = s.AddNativeSemanticMapping(ctx, "actor", r)
	if !errors.Is(err, ErrDetectiveConflict) || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
		t.Fatalf("moved source returned old ACK: %+v %v", out, err)
	}
}
func TestNativeSemanticDenialWholeZeroAndClosedPhysicalSelection(t *testing.T) {
	ctx := context.Background()
	s, a, r := nativeSemanticMappingFixture(t)
	for _, kind := range []string{"unknown-table", "forged-row", "unknown-column", "null-cell", "wrong-order", "wrong-type"} {
		t.Run(kind, func(t *testing.T) {
			request := r.NativeSemanticSelectionRequest
			request.Evidence.Context.Bindings = append([]models4datatug.ShippingEvidenceBinding(nil), request.Evidence.Context.Bindings...)
			switch kind {
			case "unknown-table":
				request.Selection.Collection = `requests";DROP TABLE requests;--`
			case "forged-row":
				request.Selection.RowToken = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			case "unknown-column":
				request.Selection.Column = "missing"
			case "null-cell":
				request.Selection.Column = "partner_id"
			case "wrong-order":
				request.Evidence.Context.Bindings[0].RevisionID = "different-revision"
			case "wrong-type":
				request.Selection.Column = "order_id"
			}
			if kind == "wrong-type" {
				mapping := r
				mapping.Selection = request.Selection
				out, e := s.AddNativeSemanticMapping(ctx, "actor", mapping)
				if e == nil || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
					t.Fatal("integer mapped to string")
				}
				return
			}
			out, e := s.ResolveNativeSemantic(ctx, "actor", request)
			if e == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticResolution{}) {
				t.Fatal("invalid physical selection exposed value")
			}
		})
	}
	_, err := s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "deny-semantic", ExpectedRevision: 1, Enabled: false})
	assetAssert.NoError(t, err)
	schema, e := s.ReadNativeSemanticSchema(ctx, "actor", a.SpaceID, a.ProjectID, "demo", a.SourceID)
	if e == nil || !reflect.DeepEqual(schema, models4datatug.NativeSemanticSchema{}) {
		t.Fatal("denied schema leaked")
	}
	resolved, e := s.ResolveNativeSemantic(ctx, "actor", r.NativeSemanticSelectionRequest)
	if e == nil || !reflect.DeepEqual(resolved, models4datatug.NativeSemanticResolution{}) {
		t.Fatal("denied selected cell leaked")
	}
	related, e := s.RelatedNativeSemantic(ctx, "actor", r.NativeSemanticSelectionRequest)
	if e == nil || !reflect.DeepEqual(related, models4datatug.NativeSemanticRelated{}) {
		t.Fatal("denied offers leaked")
	}
	suggestion, e := s.ApplicableNativeSemantic(ctx, "actor", r.NativeSemanticSelectionRequest)
	if e == nil || !reflect.DeepEqual(suggestion, models4datatug.NativeSemanticApplicable{}) {
		t.Fatal("denied suggestions leaked")
	}
}

func TestNativeSemanticResponseCapacityAndQueryRevisionFence(t *testing.T) {
	if err := semanticResponseCapacity(models4datatug.NativeSemanticResolution{Value: apicontract.TypedValue{Type: "string", Str: "value"}, Rule: strings.Repeat("x", maxHostedSnapshotBytes)}); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("oversized resolution accepted: %v", err)
	}
	if err := semanticResponseCapacity(models4datatug.NativeSemanticRelated{Unsupported: []string{strings.Repeat("x", maxHostedSnapshotBytes)}}); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("oversized related metadata accepted: %v", err)
	}
	if err := semanticResponseCapacity(models4datatug.NativeSemanticApplicable{Checks: []models4datatug.NativeSemanticCheckSuggestion{{DefinitionDigest: strings.Repeat("x", maxHostedSnapshotBytes)}}}); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("oversized applicability metadata accepted: %v", err)
	}

	ctx := context.Background()
	s, a, _ := nativeSemanticMappingFixture(t)
	var queries []datatug.QueryDefWithFolderPath
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		queries, err = semanticListQueries(ctx, tx, a.SpaceID, a.ProjectID)
		return err
	})
	assetAssert.NoError(t, err)
	if len(queries) == 0 {
		t.Fatal("fixture has no canonical queries")
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return semanticFenceQueries(ctx, tx, a.SpaceID, a.ProjectID, queries)
	})
	assetAssert.NoError(t, err)
	queries[0].Title += " changed after suggestion"
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return semanticFenceQueries(ctx, tx, a.SpaceID, a.ProjectID, queries)
	})
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("changed query revision survived final fence: %v", err)
	}
}

func TestNativeSemanticMappingRejectsInvalidCASFieldAndDuplicateOwnership(t *testing.T) {
	ctx := context.Background()
	s, _, request := nativeSemanticMappingFixture(t)
	for _, mutate := range []func(*models4datatug.NativeSemanticMappingRequest){
		func(r *models4datatug.NativeSemanticMappingRequest) { r.OperationID = "" },
		func(r *models4datatug.NativeSemanticMappingRequest) { r.EntityID = "" },
		func(r *models4datatug.NativeSemanticMappingRequest) { r.FieldID = "" },
		func(r *models4datatug.NativeSemanticMappingRequest) { r.IfMatch = "bad" },
	} {
		candidate := request
		mutate(&candidate)
		if out, err := s.AddNativeSemanticMapping(ctx, "actor", candidate); !errors.Is(err, ErrDetectiveInvalid) || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
			t.Fatalf("invalid mapping request accepted: %+v %v", out, err)
		}
	}
	stale := request
	stale.IfMatch = "entity1-" + strings.Repeat("a", 64)
	if out, err := s.AddNativeSemanticMapping(ctx, "actor", stale); err == nil || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
		t.Fatalf("stale entity CAS accepted: %+v %v", out, err)
	}
	unknown := request
	unknown.FieldID = "missing-field"
	if out, err := s.AddNativeSemanticMapping(ctx, "actor", unknown); !errors.Is(err, ErrDetectiveInvalid) || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
		t.Fatalf("unknown field accepted: %+v %v", out, err)
	}

	rows, err := s.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: request.NativeSemanticScope, SchemaToken: request.Selection.SchemaToken, Collection: "requests"})
	assetAssert.NoError(t, err)
	duplicate := request
	duplicate.OperationID = "duplicate-existing-owner"
	duplicate.Selection.Collection = "requests"
	duplicate.Selection.RowToken = rows.Rows[0].RowToken
	if out, e := s.AddNativeSemanticMapping(ctx, "actor", duplicate); e == nil || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
		t.Fatalf("duplicate physical ownership accepted: %+v %v", out, e)
	}
}

func TestNativeSemanticReadOperationsPublishZeroOnEveryTransactionCompletionFailure(t *testing.T) {
	ctx := context.Background()
	s, _, mapping := nativeSemanticMappingFixture(t)
	base := s.project.db
	operations := []struct {
		name string
		run  func() (any, error)
	}{
		{"browse", func() (any, error) {
			return s.BrowseNativeSemantic(ctx, "actor", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: mapping.NativeSemanticScope, SchemaToken: mapping.Selection.SchemaToken, Collection: "requests"})
		}},
		{"resolve", func() (any, error) {
			return s.ResolveNativeSemantic(ctx, "actor", mapping.NativeSemanticSelectionRequest)
		}},
		{"related", func() (any, error) {
			return s.RelatedNativeSemantic(ctx, "actor", mapping.NativeSemanticSelectionRequest)
		}},
		{"applicable", func() (any, error) {
			return s.ApplicableNativeSemantic(ctx, "actor", mapping.NativeSemanticSelectionRequest)
		}},
	}
	for _, operation := range operations {
		t.Run(operation.name, func(t *testing.T) {
			counter := &nativeSemanticReadonlyCompletionDB{DB: base}
			s.project.db = counter
			_, err := operation.run()
			assetAssert.NoError(t, err)
			calls := counter.calls
			for failAt := 1; failAt <= calls; failAt++ {
				fault := &nativeSemanticReadonlyCompletionDB{DB: base, failAt: failAt}
				s.project.db = fault
				out, e := operation.run()
				if e == nil || !reflect.ValueOf(out).IsZero() {
					t.Fatalf("transaction %d/%d published output: %#v %v", failAt, calls, out, e)
				}
			}
			s.project.db = base
		})
	}
}
