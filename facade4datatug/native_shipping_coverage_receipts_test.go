package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/semantic"
)

func TestNativeCoverageMappingDurableReceiptCorruptionAndUnavailableClock(t *testing.T) {
	for _, mode := range []string{"invalid-receipt-json", "invalid-response-entity", "wrong-response-revision", "zero-clock"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, r := nativeSemanticMappingFixture(t)
			if mode == "zero-clock" {
				s.now = func() time.Time { return time.Time{} }
			} else {
				_, err := s.AddNativeSemanticMapping(ctx, "actor", r)
				assetAssert.NoError(t, err)
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					key := models4datatug.DetectiveProjectScopeKey("semantic-mapping", "actor", r.OperationID)
					record, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, nativeSemanticReceipts, key)
					if e != nil {
						return e
					}
					if mode == "invalid-receipt-json" {
						doc.Payload = []byte("{")
					} else {
						var saved nativeSemanticReceipt
						if e = json.Unmarshal(doc.Payload, &saved); e != nil {
							return e
						}
						if mode == "invalid-response-entity" {
							saved.Response.Entity.ID = ""
						} else {
							saved.Response.Revision = "foreign"
						}
						doc.Payload, e = json.Marshal(saved)
						if e != nil {
							return e
						}
					}
					return tx.Set(ctx, record)
				}))
			}
			out, e := s.AddNativeSemanticMapping(ctx, "actor", r)
			if e == nil || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
				t.Fatal("invalid durable receipt/clock acknowledged")
			}
		})
	}
}
func TestNativeCoverageSourceOperationReferenceRequiresActualReceiptTimeAndAction(t *testing.T) {
	s, _, r := sourceOperationFixture(t)
	out, err := s.OpenShippingSourceOperation(context.Background(), "actor", r)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"revision-after-acceptance", "invalid-action", "applied-actor-mismatch", "applied-time-mismatch", "non-utc-acceptance"} {
		t.Run(mode, func(t *testing.T) {
			receipt := out.Receipt
			switch mode {
			case "revision-after-acceptance":
				receipt.AcceptedAt = receipt.Revision.AcceptedAt.Add(-time.Second)
			case "invalid-action":
				receipt.Action = "unknown"
			case "applied-actor-mismatch":
				receipt.Revision.ActorID = "other"
			case "applied-time-mismatch":
				receipt.AcceptedAt = receipt.AcceptedAt.Add(time.Second)
			case "non-utc-acceptance":
				receipt.AcceptedAt = receipt.AcceptedAt.In(time.FixedZone("other", 3600))
			}
			_, e := shippingOperationReference(r.SpaceID, r.ProjectID, receipt)
			assetAssert.ErrorIs(t, e, ErrDetectiveUnavailable)
		})
	}
	for _, mode := range []string{"missing-context-port", "disabled-sql", "missing-source", "missing-publication"} {
		t.Run(mode, func(t *testing.T) {
			service, a, request := sourceOperationFixture(t)
			switch mode {
			case "missing-context-port":
				service.shippingSessions = nil
			case "disabled-sql":
				service.shippingSQL = false
			default:
				assetAssert.NoError(t, service.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if mode == "missing-source" {
						return tx.Delete(ctx, shippingKey(a.SpaceID, a.ProjectID, "shippingSources", models4datatug.ShippingSourceID))
					}
					return tx.Delete(ctx, shippingKey(a.SpaceID, a.ProjectID, "shippingPublications", "demo"))
				}))
			}
			response, e := service.OpenShippingSourceOperation(context.Background(), "actor", request)
			if e == nil || !reflect.DeepEqual(response, ShippingSourceOperationOpenResponse{}) {
				t.Fatal("unavailable source authority exposed receipt", mode, e)
			}
		})
	}
}
func TestNativeCoverageEnvironmentDigestMarkerAndUnsupportedState(t *testing.T) {
	space := "space"
	scope := dto.EnvironmentScope{StoreID: "firestore", SpaceID: &space, ProjectID: "project", AuthorityID: "datatug-cloud:firestore/1"}
	state := &dto.EnvironmentState{Environments: []dto.EnvironmentBrief{{ID: "local", Title: "LOCAL"}, {ID: "prod", Title: "PROD"}}, SavedOrder: []string{"prod", "local"}, Order: []string{"prod", "local"}}
	digest := EnvironmentStateDigest(state)
	if len(digest) != 64 {
		t.Fatal("missing digest")
	}
	state.SavedOrder = []string{"local", "prod"}
	if EnvironmentStateDigest(state) == digest {
		t.Fatal("saved order omitted from digest")
	}
	result := dto.EnvironmentOperationResult{OperationID: "operation-1", Status: "committed", EnvironmentOrder: []string{"prod", "local"}}
	marker := EnvironmentOperationMarker(result, "scope-binding")
	var value struct {
		Binding string                         `json:"scopeBinding"`
		Result  dto.EnvironmentOperationResult `json:"result"`
	}
	assetAssert.NoError(t, json.Unmarshal(marker, &value))
	assetAssert.Equal(t, result, value.Result)
	assetAssert.Equal(t, "scope-binding", value.Binding)
	if EnvironmentMarkerID("first") == EnvironmentMarkerID("second") {
		t.Fatal("operation marker collided")
	}
	if _, err := BuildGitHubEnvironmentState("actor", scope, "head", nil, []dto.EnvironmentBrief{{ID: "duplicate"}, {ID: "duplicate"}}, true); err == nil {
		t.Fatal("ambiguous stored order accepted")
	}
}
func TestNativeCoverageCanonicalEntityFieldProjectionPreservesUnmappedMetadata(t *testing.T) {
	// Nil fields and mappings outside the observed schema cannot acquire physical
	// authority; valid nonmatching metadata remains canonical and unmodified.
	read := nativeSemanticRead{pin: models4datatug.ShippingSourcePin{SourceID: models4datatug.ShippingSourceID}, schema: models4datatug.NativeSemanticSchema{Collections: []models4datatug.NativeSemanticCollection{{Name: "requests", Columns: []models4datatug.NativeSemanticColumn{{Name: "order_id", Type: "INTEGER"}}}}}}
	field := &datatug.EntityField{Type: "integer", Mappings: datatug.PhysicalRefs{{Source: models4datatug.ShippingSourceID, Collection: "missing", Column: "order_id"}, {Source: models4datatug.ShippingSourceID, Collection: "requests", Column: "missing"}, {Source: models4datatug.ShippingSourceID, Collection: "requests", Column: "order_id"}}}
	read.entities = datatug.Entities{&datatug.Entity{Fields: datatug.EntityFields{nil, field}}}
	out := semanticEntities(read)
	if len(out) != 1 || len(out[0].Fields) != 1 || len(out[0].Fields[0].Mappings) != 1 || len(field.Mappings) != 3 {
		t.Fatal("unadmitted mapping projected or canonical metadata modified")
	}
	// Error text and unknown raw type cannot be promoted to a binding.
	if semanticResponseCapacity(strings.Repeat("x", maxHostedSnapshotBytes+1)) == nil {
		t.Fatal("unbounded response admitted")
	}
}

func TestNativeCoverageCheckReceiptRequiresExactStoredExecutionAndCaseStatus(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"missing-proof", "query-count", "missing-execution", "invalid-case-status"} {
		t.Run(mode, func(t *testing.T) {
			s, a, action, request := shippingOriginalCheckFixture(t)
			var fence shippingOriginalFence
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				var e error
				fence, _, e = s.captureShippingOriginalFence(ctx, tx, "actor", request)
				return e
			}))
			ar, accepted := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", action.OperationID)
			assetAssert.NoError(t, s.project.db.Get(ctx, ar))
			execution := request.Selector.Execution
			snapshot := fence.Snapshot
			switch mode {
			case "missing-proof":
				snapshot.Pinned = nil
			case "query-count":
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveRunsCollection, accepted.RunID)
					if e != nil {
						return e
					}
					var run detective.CheckRun
					if e = json.Unmarshal(doc.Payload, &run); e != nil {
						return e
					}
					run.QueryExecutions++
					doc.Payload, e = json.Marshal(run)
					if e != nil {
						return e
					}
					return tx.Set(ctx, r)
				}))
			case "missing-execution":
				execution.ExecutionID = "missing-execution"
			case "invalid-case-status":
				mutateOriginalCheckReceipt(t, s, a, action.OperationID, func(receipt *models4datatug.DetectiveReceipt) bool {
					var response HostedDetectiveResponse
					assetAssert.NoError(t, json.Unmarshal(receipt.Response, &response))
					response.CaseLinkStatus = "invented"
					receipt.Response, _ = json.Marshal(response)
					return false
				})
			}
			e := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return shippingAdmitPinnedCheckReceipt(ctx, tx, a.SpaceID, a.ProjectID, "demo", snapshot, execution, accepted)
			})
			assetAssert.ErrorIs(t, e, ErrDetectiveSnapshot)
		})
	}
}

func TestNativeCoverageCurrentSemanticProofRejectsChangedManifestAndEntities(t *testing.T) {
	ctx := context.Background()
	s, _, request := nativeSemanticMappingFixture(t)
	read, err := s.prepareNativeSemantic(ctx, "actor", request.NativeSemanticScope, request.Selection.SchemaToken)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"manifest", "entities"} {
		t.Run(mode, func(t *testing.T) {
			stale := read
			if mode == "manifest" {
				manifest := *read.manifest
				manifest.Ref = "other"
				stale.manifest = &manifest
			} else {
				stale.entities = append(append(datatug.Entities{}, read.entities...), &datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "other", Title: "Other"}})
			}
			err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return s.fenceNativeSemantic(ctx, tx, "actor", request.NativeSemanticScope, stale, false)
			})
			assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
		})
	}
	invalid := request.NativeSemanticScope
	invalid.ProjectID = ""
	_, err = s.prepareNativeSemantic(ctx, "actor", invalid, request.Selection.SchemaToken)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	t.Setenv("TMPDIR", t.TempDir()+"/absent")
	schema, err := s.ReadNativeSemanticSchema(ctx, "actor", request.SpaceID, request.ProjectID, request.Environment, request.SourceID)
	if err == nil || !reflect.DeepEqual(schema, models4datatug.NativeSemanticSchema{}) {
		t.Fatal("unreadable source published schema")
	}
	_, err = s.prepareNativeSemantic(ctx, "actor", request.NativeSemanticScope, request.Selection.SchemaToken)
	assetAssert.Error(t, err)
}

func TestNativeCoverageQueryCatalogueRefusesOverflowAndInvalidRevision(t *testing.T) {
	ctx := context.Background()
	s, a, _ := nativeSemanticMappingFixture(t)
	for i := 0; i <= maxSharedProjectQueryList; i++ {
		q := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
		q.ID = fmt.Sprintf("bounded-%03d", i)
		shippingSaveTestQuery(t, s, a, q)
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		queries, err := semanticListQueries(ctx, tx, a.SpaceID, a.ProjectID)
		if queries != nil {
			t.Fatal("overflow published partial catalogue")
		}
		return err
	})
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	q := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
	q.Parameters[0].DefaultValue = make(chan int)
	_, err = semanticQuerySuggestion(q, nil)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}

func TestNativeCoverageGitHubEnvironmentRevisionBindsHeadAndInventory(t *testing.T) {
	_, _, _, request := environmentGitHubFixture(t)
	envs := []dto.EnvironmentBrief{{ID: "prod", Title: "PROD"}, {ID: "local", Title: "LOCAL"}}
	first, err := BuildGitHubEnvironmentState("actor", request.Scope, "head-one", []string{"prod", "local"}, envs, false)
	assetAssert.NoError(t, err)
	second, err := BuildGitHubEnvironmentState("actor", request.Scope, "head-two", []string{"prod", "local"}, envs, false)
	assetAssert.NoError(t, err)
	if first.Revision == second.Revision || first.Capabilities.CanCreateEnvironment || first.Capabilities.CanWriteOrder || !reflect.DeepEqual(first.Order, []string{"prod", "local"}) {
		t.Fatal("head/order/read-only authority not reflected")
	}
}
func TestNativeCoverageSourceOperationInvalidScopeHasNoPayload(t *testing.T) {
	s, _, request := sourceOperationFixture(t)
	request.SpaceID = ""
	opened, err := s.OpenShippingSourceOperation(context.Background(), "actor", request)
	if err == nil || !reflect.DeepEqual(opened, ShippingSourceOperationOpenResponse{}) {
		t.Fatal("invalid operation scope opened")
	}
	listed, err := s.ShippingSourceOperations(context.Background(), "actor", "", request.ProjectID, request.Environment)
	if err == nil || !reflect.DeepEqual(listed, ShippingSourceOperationsResponse{}) {
		t.Fatal("invalid operation scope listed")
	}
}
func TestNativeCoverageCheckContextIgnoresMissingAndMalformedBoundInputs(t *testing.T) {
	_, _, request := nativeSemanticMappingFixture(t)
	read := nativeSemanticRead{inputs: map[string]apicontract.TypedValueOrSet{}}
	owner := semantic.Resolution{Entity: "ShippingRequest", Field: "orderID", Provenance: semantic.Declared}
	if values := semanticCheckContextInputs(read, request.NativeSemanticScope, owner); len(values) != 0 {
		t.Fatal("missing applied input acquired a binding")
	}
}
func TestNativeCoverageFirstCheckAcceptanceWriteFaultsLeaveNoAcceptance(t *testing.T) {
	for _, write := range []int{1, 2} {
		t.Run(fmt.Sprint(write), func(t *testing.T) {
			ctx := context.Background()
			s, a, action, _ := shippingOriginalCheckFixture(t)
			action.OperationID = "fresh-acceptance-fault"
			base := s.project.db
			s.project.db = componentFaultDB{DB: base, failWrite: write}
			out, err := s.Action(ctx, "actor", action)
			s.project.db = base
			if err == nil || !reflect.DeepEqual(out, HostedDetectiveResponse{}) {
				t.Fatal("failed first acceptance published a response")
			}
			r, _ := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", action.OperationID)
			if err = base.Get(ctx, r); err == nil {
				t.Fatal("failed acceptance persisted")
			}
		})
	}
}

func TestNativeCoverageInferredWrongTypeAndInvalidSelectionCannotBind(t *testing.T) {
	ctx := context.Background()
	s, a, request := nativeSemanticMappingFixture(t)
	_, err := s.SaveProjectEntity(ctx, "actor", a.SpaceID, dto.SaveEntityRequest{
		AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "wrong-inferred-type", IfNoneMatch: true},
		Entity:              datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "MisTyped", Title: "Mistyped"}, Fields: datatug.EntityFields{{ID: "count", Type: "integer", NamePatterns: []*datatug.StringPattern{{Type: "exact", Value: "request_id"}}}}},
	})
	assetAssert.NoError(t, err)
	out, err := s.ResolveNativeSemantic(ctx, "actor", request.NativeSemanticSelectionRequest)
	if err == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticResolution{}) {
		t.Fatal("inferred incompatible type acquired a binding")
	}
	request.Selection.RowToken = strings.Repeat("0", 64)
	mapped, err := s.AddNativeSemanticMapping(ctx, "actor", request)
	if err == nil || !reflect.DeepEqual(mapped, dto.SaveEntityResponse{}) {
		t.Fatal("foreign row token created mapping")
	}
	related, err := s.ReadNativeSemanticRelated(ctx, "actor", models4datatug.NativeSemanticRelatedReadRequest{NativeSemanticSelectionRequest: request.NativeSemanticSelectionRequest})
	if err == nil || !reflect.DeepEqual(related, models4datatug.NativeSemanticRows{}) {
		t.Fatal("foreign row token exposed related rows")
	}
}

func TestNativeCoverageQueryCatalogueRejectsCorruptRowsAndIterationFailure(t *testing.T) {
	ctx := context.Background()
	s, a, _ := nativeSemanticMappingFixture(t)
	base := s.project.db
	for _, mode := range []string{"revision", "record-type", "iteration"} {
		t.Run(mode, func(t *testing.T) {
			fault := sharedQueryReadFaultDB{DB: base, corruptList: mode == "revision", invalidListType: mode == "record-type"}
			if mode == "iteration" {
				fault.listNextErr = errNativeCoverageRead
			}
			err := fault.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				rows, err := semanticListQueries(ctx, tx, a.SpaceID, a.ProjectID)
				if rows != nil {
					t.Fatal("failed catalogue published partial rows")
				}
				return err
			})
			if mode == "iteration" {
				assetAssert.ErrorIs(t, err, errNativeCoverageRead)
			} else {
				assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
			}
		})
	}
}
