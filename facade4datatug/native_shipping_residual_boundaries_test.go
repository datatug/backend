package facade4datatug

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/semantic"
)

func TestNativeResidualOriginalOrderAndAggregateRecordLimit(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	rows, _, err := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, apicontract.NewIntegerValue("11038"))
	if err == nil || rows != nil {
		t.Fatal("different actual order exposed source records")
	}
	// Every physical field stays within its individual bound, while the complete
	// sixteen-route evidence chain exceeds the independent32KiB response budget.
	sql := `CREATE TEMP TABLE route_template AS SELECT * FROM routes WHERE revision=17 AND shipper_id=(SELECT shipper_id FROM requests WHERE order_id=11045) LIMIT 1;
 DELETE FROM routes WHERE revision=17 AND shipper_id=(SELECT shipper_id FROM requests WHERE order_id=11045);
 WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<16)
 INSERT INTO routes SELECT 'bounded-route-'||n.x,r.revision,r.shipper_id,r.partner_id,replace(hex(zeroblob(512)),'00','xx'),replace(hex(zeroblob(512)),'00','xx') FROM route_template r CROSS JOIN n;`
	pin, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, sql)
	rows, _, err = shippingOriginalReadRecords(context.Background(), pin, b, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	assetAssert.ErrorIs(t, err, errOriginalLimit)
	if rows != nil {
		t.Fatal("oversized complete evidence chain exposed partial records")
	}
}

func TestNativeResidualMappingCannotOverflowCanonicalAssetOrReceipt(t *testing.T) {
	for _, slack := range []int{32, 256} {
		t.Run(strings.Repeat("x", slack/32), func(t *testing.T) {
			ctx := context.Background()
			s, a, request := nativeSemanticMappingFixture(t)
			current, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.EntityID)
			assetAssert.NoError(t, err)
			current.Entity.Fields[0].Title = "x"
			body, err := json.Marshal(current.Entity)
			assetAssert.NoError(t, err)
			current.Entity.Fields[0].Title += strings.Repeat("x", (256<<10)-slack-len(body))
			assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				store, err := assetItemsStore(tx, a.SpaceID, a.ProjectID)
				if err != nil {
					return err
				}
				return store.SaveEntity(ctx, &current.Entity)
			}))
			before, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.EntityID)
			assetAssert.NoError(t, err)
			request.IfMatch = before.Revision
			out, err := s.AddNativeSemanticMapping(ctx, "actor", request)
			if slack == 32 {
				assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
			} else {
				assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
			}
			if err == nil || !reflect.DeepEqual(out, dto.SaveEntityResponse{}) {
				t.Fatal("oversize mapping acknowledged")
			}
			after, e := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.EntityID)
			assetAssert.NoError(t, e)
			assetAssert.Equal(t, before, after)
		})
	}
}

func TestNativeResidualOperationListRejectsRevisionReceiptDisagreement(t *testing.T) {
	ctx := context.Background()
	s, a, request := sourceOperationFixture(t)
	out, err := s.OpenShippingSourceOperation(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		key := shippingRevisionKey(a.SpaceID, a.ProjectID, out.Receipt.Revision.Generation, "shippingRevisions", out.Receipt.Revision.Revision)
		var revision models4datatug.ShippingRevision
		r, err := shippingGet(ctx, tx, key, &revision)
		if err != nil {
			return err
		}
		revision.ActorID = "other-author"
		return tx.Set(ctx, r)
	}))
	listed, err := s.ShippingSourceOperations(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	if err == nil || !reflect.DeepEqual(listed, ShippingSourceOperationsResponse{}) {
		t.Fatal("moved revision metadata exposed receipt history")
	}
}

func TestNativeResidualOriginalCancellationAfterSnapshotReadPublishesNothing(t *testing.T) {
	s, _, request, _, _ := shippingOriginalFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.project.db = &nativeCoverageCompletionDB{DB: s.project.db, cancel: cancel, at: 1, readOnly: true}
	out, err := s.OpenShippingEvidence(ctx, "actor", request)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(out, ShippingEvidenceOpenResponse{}) {
		t.Fatal("canceled outside-transaction original read published protected payload", err)
	}
}

func TestNativeResidualComparisonExecutionRequiresCurrentAccountAtEachAdmission(t *testing.T) {
	ctx := context.Background()
	s, a, request, q := comparisonFixture(t)
	run, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	r, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	assetAssert.NoError(t, s.project.db.Get(ctx, r))
	raw, err := json.Marshal(q)
	assetAssert.NoError(t, err)
	execution := HostedSavedQueryExecution{comparison: run.Comparison, shippingEvidence: request.Evidence, shippingManifest: accepted.Manifest, ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, QueryID: request.QueryID, Revision: run.QueryRevision, Environment: request.Environment, SourcePin: run.SourcePin, QueryJSON: raw, Inputs: request.Inputs}
	calls := 0
	s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { calls++; return nil }
	_, err = s.executeHostedQuery(ctx, execution)
	assetAssert.NoError(t, err)
	if calls < 2 {
		t.Fatal("fixture did not reach separate context/execution account admission")
	}
	count := calls
	for n := 1; n <= count; n++ {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			calls = 0
			s.shippingSessions.options.ActiveAccount = func(context.Context, string) error {
				calls++
				if calls == n {
					return ErrDetectiveUnauthorized
				}
				return nil
			}
			out, err := s.executeHostedQuery(ctx, execution)
			if err == nil || !reflect.DeepEqual(out, HostedSavedQueryResult{}) {
				t.Fatal("revoked account reached source execution", n, err)
			}
		})
	}
}

func TestNativeResidualApplicableRejectsCorruptStoredCheck(t *testing.T) {
	ctx := context.Background()
	s, a, request := nativeSemanticMappingFixture(t)
	check := shippingSaveTestCheck(t, s, a, "corrupt-native-check", "shipping/events")
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc, err := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveChecksCollection, check.ID)
		if err != nil {
			return err
		}
		doc.Payload = []byte(`{"id":"corrupt-native-check","unknownAuthority":true}`)
		return tx.Set(ctx, r)
	}))
	out, err := s.ApplicableNativeSemantic(ctx, "actor", request.NativeSemanticSelectionRequest)
	if err == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticApplicable{}) {
		t.Fatal("corrupt Check produced applicable catalogue")
	}
}

// Fault the existing real SQLite rows' Close, without changing row data or
// replacing the actual reader/parser/provider contract.
type nativeResidualCloseErrorRows struct{ driver.Rows }

func (rows nativeResidualCloseErrorRows) Close() error {
	return errors.Join(rows.Rows.Close(), errors.New("native SQLite close failure"))
}

func TestNativeResidualConnectionReadersRefuseActualDriverFailures(t *testing.T) {
	ctx := context.Background()
	s, _, request := nativeSemanticMappingFixture(t)
	read, err := s.prepareNativeSemantic(ctx, "actor", request.NativeSemanticScope, request.Selection.SchemaToken)
	assetAssert.NoError(t, err)
	collection, ok := semanticCollection(read.schema, "requests")
	if !ok {
		t.Fatal("actual requests schema missing")
	}
	query := `SELECT request_id,order_id,shipper_id,message_id,correlation_id,created_at FROM requests WHERE order_id=11045`
	for _, mode := range []string{"query", "scan", "next", "close"} {
		t.Run("rows-"+mode, func(t *testing.T) {
			conn := nativeCoverageSQLiteConnection(t, "FROM requests", mode)
			out, err := readNativeSemanticRows(ctx, conn, "actor", request.NativeSemanticScope, read, collection, query, nil)
			if err == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
				t.Fatal("driver failure exposed typed rows", mode, err)
			}
		})
	}
	for _, match := range []string{"sqlite_master", "table_xinfo", "foreign_key_list"} {
		for _, mode := range []string{"query", "scan", "next", "close"} {
			t.Run("schema-"+match+"-"+mode, func(t *testing.T) {
				conn := nativeCoverageSQLiteConnection(t, match, mode)
				out, err := inspectNativeSemanticCollections(ctx, conn)
				if err == nil || out != nil {
					t.Fatal("driver failure exposed partial schema", match, mode, err)
				}
			})
		}
	}
}

func TestNativeResidualSelectedHeadersAndObservedCellsStayStrict(t *testing.T) {
	ctx := context.Background()
	s, _, request := nativeSemanticMappingFixture(t)
	read, err := s.prepareNativeSemantic(ctx, "actor", request.NativeSemanticScope, request.Selection.SchemaToken)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"wrong-schema", "short-token"} {
		t.Run(mode, func(t *testing.T) {
			selected := request.Selection
			if mode == "wrong-schema" {
				selected.SchemaToken = strings.Repeat("0", 64)
			} else {
				selected.RowToken = "short"
			}
			_, _, err := semanticSelect(ctx, "actor", request.NativeSemanticScope, read, selected)
			assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
		})
	}
	// A SQLite INTEGER affinity column can contain text in a valid schema. The
	// selected-cell reader must refuse that value rather than assigning its type.
	changed := read
	changed.pin, changed.blob = originalMutatedSQLite(t, read.pin, read.blob, `UPDATE requests SET shipper_id='not-integer' WHERE order_id=11045`)
	out, err := semanticReadRows(ctx, "actor", request.NativeSemanticScope, changed, "requests", "", nil)
	if err == nil || !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
		t.Fatal("incompatible observed cell acquired typed identity")
	}
}

func TestNativeResidualApplicableCatalogueHasIndependentPayloadBound(t *testing.T) {
	ctx := context.Background()
	s, a, request := nativeSemanticMappingFixture(t)
	q := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
	q.FolderPath = strings.Repeat("long", 12000)
	// This is real persisted query metadata under the existing canonical codec
	// and hashed document key; it must not bypass the smaller suggestion budget.
	q.ID = "wide-location"
	assetAssert.NoError(t, validSharedQueryLocation(q.FolderPath, q.ID))
	for i := 0; i < 4; i++ {
		q.ID = fmt.Sprintf("wide-location-%d", i)
		shippingSaveTestQuery(t, s, a, q)
	}
	out, err := s.ApplicableNativeSemantic(ctx, "actor", request.NativeSemanticSelectionRequest)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	if !reflect.DeepEqual(out, models4datatug.NativeSemanticApplicable{}) {
		t.Fatal("oversized catalogue exposed partial suggestions")
	}
}

func TestNativeResidualResolutionAndRelatedBoundOrdinaryCanonicalFieldMetadata(t *testing.T) {
	ctx := context.Background()
	s, a, request := nativeSemanticMappingFixture(t)
	current, err := s.ReadProjectEntity(ctx, "actor", a.SpaceID, a.ProjectID, "demo", "ShippingRequest")
	assetAssert.NoError(t, err)
	for _, field := range current.Entity.Fields {
		if field.ID == "id" {
			field.ID = strings.Repeat("field", 32000)
			field.Mappings = append(field.Mappings, datatug.PhysicalRef{Source: a.SourceID, Collection: "current_routes", Column: "request_id"})
		}
	}
	_, err = s.SaveProjectEntity(ctx, "actor", a.SpaceID, dto.SaveEntityRequest{
		AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "save-large-canonical-field", IfMatch: current.Revision}, Entity: current.Entity,
	})
	assetAssert.NoError(t, err)
	out, err := s.ResolveNativeSemantic(ctx, "actor", request.NativeSemanticSelectionRequest)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	if !reflect.DeepEqual(out, models4datatug.NativeSemanticResolution{}) {
		t.Fatal("large canonical field escaped resolution response budget")
	}
	related, err := s.RelatedNativeSemantic(ctx, "actor", request.NativeSemanticSelectionRequest)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	if !reflect.DeepEqual(related, models4datatug.NativeSemanticRelated{}) {
		t.Fatal("large canonical field escaped Related response budget")
	}
}

func TestNativeResidualPatternErrorsCannotWinUniqueMeaningAdmission(t *testing.T) {
	invalid := &datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "invalid"}, Fields: datatug.EntityFields{{ID: "id", Type: "string", NamePatterns: datatug.StringPatterns{{Type: "regexp", Value: "["}}}}}
	col := semantic.Column{Name: "request_id", Type: "string"}
	_, err := semanticUniqueResolution([]*datatug.Entity{invalid}, "source", "requests", col)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	declared := &datatug.Entity{ProjectItem: datatug.ProjectItem{ID: "declared"}, Fields: datatug.EntityFields{{ID: "id", Type: "string", Mappings: datatug.PhysicalRefs{{Source: "source", Collection: "requests", Column: "request_id"}}}}}
	out, err := semanticUniqueResolution([]*datatug.Entity{invalid, declared}, "source", "requests", col)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "declared", out.Entity)
	assetAssert.Equal(t, semantic.Declared, out.Provenance)
}

func TestNativeResidualApplicableNeverOffersUnadmittedQueryValidators(t *testing.T) {
	ctx := context.Background()
	s, a, request := nativeSemanticMappingFixture(t)
	q := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
	q.ID = "foreign-source"
	q.ConnectionID = "other-source"
	shippingSaveTestQuery(t, s, a, q)
	check := shippingSaveTestCheck(t, s, a, "foreign-source-check", "shipping/foreign-source")
	one := apicontract.NewIntegerValue("1")
	_, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-foreign-validators", ActionRequest: detective.ActionRequest{Type: "save-query-validators", Project: a.ProjectID, QueryValidators: &detective.QueryValidators{QueryID: "shipping/foreign-source", Validators: []detective.Validator{{ID: "one", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}}})
	assetAssert.NoError(t, err)
	out, err := s.ApplicableNativeSemantic(ctx, "actor", request.NativeSemanticSelectionRequest)
	assetAssert.NoError(t, err)
	for _, offered := range out.Checks {
		if offered.ID == check.ID {
			t.Fatal("foreign-source validators made Check applicable")
		}
	}
}

func TestNativeResidualApplicableRefusesCheckOutsideRetainedDefinitionContract(t *testing.T) {
	ctx := context.Background()
	s, a, request := nativeSemanticMappingFixture(t)
	check := shippingSaveTestCheck(t, s, a, "large-title-base", "shipping/events")
	check.ID = "large-native-title"
	check.Title = strings.Repeat("x", 4097)
	check.Version = 0
	_, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-large-native-title", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
	assetAssert.NoError(t, err)
	out, err := s.ApplicableNativeSemantic(ctx, "actor", request.NativeSemanticSelectionRequest)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	if !reflect.DeepEqual(out, models4datatug.NativeSemanticApplicable{}) {
		t.Fatal("Check outside retained definition contract exposed partial catalogue")
	}
}

func TestNativeResidualOriginalReaderRefusesFilesystemAndPhysicalTypeFailures(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	order := *fence.Snapshot.Inputs["order_id"].Scalar
	for _, tc := range []struct{ name, sql string }{
		{"event-type", `UPDATE events SET sequence='not-integer' WHERE event_id='attempt-11045-1-e1'`},
		{"attempt-type", `UPDATE attempts SET attempt_no='not-integer' WHERE attempt_id='attempt-11045-1'`},
		{"schema-drift", `DROP TABLE assignments`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pin, b := originalMutatedSQLite(t, fence.Snapshot.Pinned.SourcePin, blob, tc.sql)
			rows, _, err := shippingOriginalReadRecords(context.Background(), pin, b, selected, order)
			if err == nil || rows != nil {
				t.Fatal("malformed physical source exposed partial original evidence", tc.name)
			}
		})
	}
	t.Run("private-temp-unavailable", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir()+"/missing")
		rows, _, err := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, order)
		if err == nil || rows != nil {
			t.Fatal("unavailable private read workspace exposed evidence")
		}
	})
}

func TestNativeResidualOriginalConnectionChainRefusesActualDriverFailures(t *testing.T) {
	_, _, request, fence, _ := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	order := *fence.Snapshot.Inputs["order_id"].Scalar
	for _, table := range []string{"events", "attempts", "requests", "configurations", "routes", "partners"} {
		for _, mode := range []string{"query", "scan", "next", "close"} {
			t.Run(table+"-"+mode, func(t *testing.T) {
				conn := nativeCoverageSQLiteConnection(t, "FROM "+table, mode)
				out, lookup, err := readShippingOriginalRecords(context.Background(), conn, selected, order)
				if err == nil || out != nil || !reflect.DeepEqual(lookup, shippingOriginalLookup{}) {
					t.Fatal("driver failure exposed incomplete physical original proof", table, mode, err)
				}
			})
		}
	}
}

// A real resource transport can refuse Sub independently of reads; this is
// negative-only and never substituted into a production global.
type nativeResidualSubFailureFS struct{ fs.FS }

func (nativeResidualSubFailureFS) Sub(string) (fs.FS, error) { return nil, fs.ErrPermission }

func TestNativeResidualImmutableResourceFailuresCannotPublishOriginalEvidence(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	_, lookup, err := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"missing-manifest", "corrupt-manifest"} {
		t.Run(mode, func(t *testing.T) {
			files := shippingPackage(t)
			path := shippingFixturePath + "manifest.json"
			if mode == "missing-manifest" {
				delete(files, path)
			} else {
				files[path].Data = []byte("corrupt")
			}
			out, err := shippingOriginalArtifactFrom(files, fence.Snapshot.Pinned.SourcePin, lookup)
			if err == nil || !reflect.DeepEqual(out, models4datatug.ShippingArtifact{}) {
				t.Fatal("invalid resource manifest granted artifact")
			}
		})
	}
	for _, mode := range []string{"missing-schema", "corrupt-schema"} {
		t.Run(mode, func(t *testing.T) {
			files := shippingPackage(t)
			path := shippingFixturePath + "schema.sql"
			if mode == "missing-schema" {
				delete(files, path)
			} else {
				files[path].Data = []byte("corrupt")
			}
			conn := nativeCoverageSQLiteConnection(t, "never", "none")
			out, got, err := readShippingOriginalRecordsFrom(context.Background(), conn, files, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
			if err == nil || out != nil || !reflect.DeepEqual(got, shippingOriginalLookup{}) {
				t.Fatal("invalid resource schema granted physical proof")
			}
		})
	}
	artifact, err := shippingOriginalArtifact(fence.Snapshot.Pinned.SourcePin, lookup)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"missing-log", "corrupt-log", "sub-refused"} {
		t.Run(mode, func(t *testing.T) {
			files := shippingPackage(t)
			var source fs.FS = files
			path := shippingFixturePath + artifact.ID
			switch mode {
			case "missing-log":
				delete(files, path)
			case "corrupt-log":
				files[path].Data = []byte(strings.Repeat("x", len(files[path].Data)))
			case "sub-refused":
				source = nativeResidualSubFailureFS{FS: files}
			}
			out, err := shippingReadOriginalEvidenceFrom(context.Background(), testOriginalLogOpener, source, fence.Snapshot, blob, request.Selector)
			assetAssert.NoError(t, err)
			if out == nil || out.Status != "unavailable" || out.Log != nil || len(out.Records) != 0 {
				t.Fatal("invalid immutable resource exposed partial original evidence", mode)
			}
		})
	}
}

func TestNativeResidualOriginalIdentityRefusesTruncatedNestedClosures(t *testing.T) {
	raw := `{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045,"nested":{"a":[1,2]}}`
	for _, cut := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			err := shippingOriginalIdentity([]byte(raw[:len(raw)-cut]), shippingOriginalLookup{event: "e", attempt: "a", kind: "k", order: "11045"})
			assetAssert.ErrorIs(t, err, errOriginalInvalid)
		})
	}
}

func TestNativeResidualOriginalLogBoundsConfiguredLocalPathAndEncodedOutput(t *testing.T) {
	raw := []byte(`{"event_id":"e","attempt_id":"a","kind":"k","order_id":11045}` + "\n")
	for _, mode := range []string{"constructor-path", "encoded-output"} {
		t.Run(mode, func(t *testing.T) {
			path := `logs\not-local.jsonl`
			if mode == "encoded-output" {
				path = strings.Repeat("long", 7000) + ".jsonl"
			}
			files := fstest.MapFS{path: &fstest.MapFile{Data: raw}}
			artifact := models4datatug.ShippingArtifact{ID: path, SHA256: shippingHash(raw), Bytes: int64(len(raw))}
			out, err := readShippingOriginalLog(context.Background(), testOriginalLogOpener, files, artifact, shippingOriginalLookup{start: 0, end: int64(len(raw)), event: "e", attempt: "a", kind: "k", order: "11045"})
			if err == nil || out != nil {
				t.Fatal("invalid configured path or unbounded encoded log exposed content", mode)
			}
			if mode == "encoded-output" {
				assetAssert.ErrorIs(t, err, errOriginalLimit)
			}
		})
	}
}

func TestNativeResidualCoreIntegerMustFitSQLiteBeforeOrderOrSelectedRead(t *testing.T) {
	ctx := context.Background()
	s, _, request := nativeSemanticMappingFixture(t)
	read, err := s.prepareNativeSemantic(ctx, "actor", request.NativeSemanticScope, request.Selection.SchemaToken)
	assetAssert.NoError(t, err)
	huge := apicontract.NewIntegerValue("9223372036854775808")
	assetAssert.NoError(t, huge.Validate()) // Core preserves exact arbitrary-size integer text.
	for _, mode := range []string{"order", "selected"} {
		t.Run(mode, func(t *testing.T) {
			current := read
			var value *apicontract.TypedValue
			if mode == "order" {
				current.inputs = map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(huge)}
			} else {
				value = &huge
			}
			out, err := semanticReadRows(ctx, "actor", request.NativeSemanticScope, current, "requests", "order_id", value)
			assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
			if !reflect.DeepEqual(out, models4datatug.NativeSemanticRows{}) {
				t.Fatal("out-of-range exact integer exposed partial physical rows")
			}
		})
	}
}

func TestNativeResidualResourceManifestRejectsIncoherentArtifactAndSpanBounds(t *testing.T) {
	_, _, request, fence, blob := shippingOriginalFixture(t)
	selected, _, err := shippingOriginalProfile(fence.Snapshot, request.Selector)
	assetAssert.NoError(t, err)
	_, lookup, err := shippingOriginalReadRecords(context.Background(), fence.Snapshot.Pinned.SourcePin, blob, selected, *fence.Snapshot.Inputs["order_id"].Scalar)
	assetAssert.NoError(t, err)
	_, _, manifest, err := loadShippingFixture(shippingFixture)
	assetAssert.NoError(t, err)
	for _, mode := range []string{"long-id", "zero-size", "oversize-artifact", "negative-start", "empty-span", "past-artifact", "oversize-entry", "duplicate-artifact"} {
		t.Run(mode, func(t *testing.T) {
			// Only negative decoded resource states are tested here. Production reaches
			// this selector solely after its immutable resource hash and decode checks.
			m := nativeCoverageCopy(t, manifest)
			l := lookup
			index := -1
			for i, log := range m.Logs {
				if log.Path == "logs/"+lookup.artifact.ID {
					index = i
				}
			}
			if index < 0 {
				t.Fatal("actual resource artifact missing")
			}
			log := &m.Logs[index]
			entry := log.Entries[lookup.event]
			switch mode {
			case "long-id":
				l.artifact.ID = strings.Repeat("x", 130) + ".jsonl"
				log.Path = "logs/" + l.artifact.ID
				entry.Artifact = l.artifact.ID
			case "zero-size":
				log.Bytes = 0
			case "oversize-artifact":
				log.Bytes = (8 << 20) + 1
			case "negative-start":
				l.start = -1
				entry.ByteStart = l.start
			case "empty-span":
				l.end = l.start
				entry.ByteEnd = l.end
			case "past-artifact":
				l.end = log.Bytes + 1
				entry.ByteEnd = l.end
			case "oversize-entry":
				l.start = 0
				l.end = (16 << 10) + 1
				entry.ByteStart = l.start
				entry.ByteEnd = l.end
				log.Bytes = l.end + 1
			case "duplicate-artifact":
				m.Logs[(index+1)%len(m.Logs)] = *log
			}
			log.Entries[lookup.event] = entry
			out, err := selectShippingOriginalArtifact(m, fence.Snapshot.Pinned.SourcePin, l)
			expected := errOriginalInvalid
			switch mode {
			case "oversize-entry":
				expected = errOriginalLimit
			case "duplicate-artifact":
				expected = errOriginalMissing
			}
			assetAssert.ErrorIs(t, err, expected)
			if !reflect.DeepEqual(out, models4datatug.ShippingArtifact{}) {
				t.Fatal("incoherent manifest granted an artifact", mode)
			}
		})
	}
}

func TestNativeResidualComparisonObservationChainRefusesActualDriverFailures(t *testing.T) {
	ctx := context.Background()
	s, a, request, q := comparisonFixture(t)
	run, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	r, accepted := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	assetAssert.NoError(t, s.project.db.Get(ctx, r))
	execution := HostedSavedQueryExecution{QueryID: request.QueryID, Revision: run.QueryRevision, comparison: run.Comparison, shippingManifest: accepted.Manifest}
	for _, table := range []string{"events", "attempts", "requests"} {
		for _, mode := range []string{"query", "scan", "next", "close"} {
			t.Run(table+"-"+mode, func(t *testing.T) {
				conn := nativeCoverageSQLiteConnection(t, "FROM "+table, mode)
				if err := verifyShippingComparisonRows(ctx, conn, q, execution, run.Result); err == nil {
					t.Fatal("failed physical observation chain granted pair proof", table, mode)
				}
			})
		}
	}
}
