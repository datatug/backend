package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

func shippingSQLDefinition(text string) datatug.QueryDefWithFolderPath {
	q := datatug.QueryDefWithFolderPath{FolderPath: "shipping"}
	q.CreatedAt = "2026-10-01T00:00:00Z"
	q.ID = "receipt"
	q.Title = "Receipt"
	q.Type = datatug.QueryTypeSQL
	q.ConnectionID = models4datatug.ShippingSourceID
	q.Text = text
	q.Parameters = datatug.Parameters{{ID: "order_id", Type: "integer", IsRequired: true}}
	q.Recordsets = []datatug.RecordsetDefinition{{Type: "recordset", Columns: datatug.RecordsetColumnDefs{{Name: "n", Type: "integer"}}}}
	return q
}
func TestShippingSQLParserActualReadOnlyBoundary(t *testing.T) {
	for _, text := range []string{
		"SELECT count(*) AS n FROM requests WHERE order_id=@order_id",
		"WITH x AS (SELECT request_id FROM requests WHERE order_id=@order_id) SELECT count(*) AS n FROM x JOIN receipts USING(request_id)",
		"SELECT count(*) AS n FROM requests WHERE order_id=@order_id; -- final comment",
	} {
		t.Run(text, func(t *testing.T) { assetAssert.NoError(t, admitShippingSQL(shippingSQLDefinition(text).QueryDef)) })
	}
	for _, text := range []string{
		"WITH x(n) AS (SELECT @order_id UNION ALL SELECT n+1 FROM x WHERE n<11050) SELECT count(*) AS n FROM x",
		"WITH x AS (SELECT * FROM y), y AS (SELECT @order_id FROM x) SELECT * FROM x",
		"SELECT 1; DELETE FROM requests", "WITH x AS (SELECT 1) DELETE FROM requests", "PRAGMA user_version", "BEGIN", "ATTACH '/tmp/x' AS x", "DETACH x", "SELECT load_extension(@order_id)", "SELECT readfile(@order_id)", "SELECT * FROM pragma_table_info(@order_id)", "SELECT * FROM sqlite_master WHERE rootpage=@order_id", "SELECT * FROM main.requests WHERE order_id=@order_id", "SELECT random()+@order_id", "SELECT * FROM requests WHERE order_id=?", "SELECT * FROM requests WHERE order_id=:order_id", "SELECT * FROM requests WHERE order_id=@unknown", "WITH RECURSIVE x AS (SELECT @order_id UNION ALL SELECT 1 FROM x) SELECT * FROM x", "SELECT strftime('%s','now')+@order_id", "SELECT @order_id COLLATE nocase", "VALUES(@order_id)", "SELECT * FROM requests WHERE order_id=@order_id garbage", "SELECT 'unterminated", "",
	} {
		t.Run(text, func(t *testing.T) { assetAssert.Error(t, admitShippingSQL(shippingSQLDefinition(text).QueryDef)) })
	}
}
func shippingPublishedFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, models4datatug.ShippingPublication) {
	t.Helper()
	s, a := shippingTestFixture(t)
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	_, err := s.ShippingAction(context.Background(), "actor", a)
	assetAssert.NoError(t, err)
	publication, err := s.PublishShippingSource(context.Background(), "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "publish", Enabled: true})
	assetAssert.NoError(t, err)
	return s, a, publication
}
func TestShippingSQLActualSQLiteSourcePinAndPrecision(t *testing.T) {
	s, a, _ := shippingPublishedFixture(t)
	ctx := context.Background()
	meta, b, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	q := shippingSQLDefinition("WITH chosen AS (SELECT request_id FROM requests WHERE order_id=@order_id) SELECT count(*) AS n FROM chosen JOIN receipts USING(request_id)")
	request := HostedSavedQueryExecution{QueryID: "shipping/receipt", Revision: "rev", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))}}
	result, err := executeShippingSQL(ctx, b, meta, q, request, s.now())
	assetAssert.NoError(t, err)
	var decoded apicontract.Result
	assetAssert.NoError(t, json.Unmarshal(result.ResultJSON, &decoded))
	assetAssert.Equal(t, "1", decoded.Recordset.Rows[0][0].Str)
	assetAssert.Equal(t, apicontract.ExecutionProfileOpaquePrivileged, decoded.Provenance.ExecutionProfile)
	q.Text = "SELECT 9007199254740993 AS n FROM requests WHERE order_id=@order_id"
	result, err = executeShippingSQL(ctx, b, meta, q, request, s.now())
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, json.Unmarshal(result.ResultJSON, &decoded))
	assetAssert.Equal(t, "9007199254740993", decoded.Recordset.Rows[0][0].Str)
	q.Text = "SELECT @order_id AS n"
	request.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("9223372036854775808"))
	_, err = executeShippingSQL(ctx, b, meta, q, request, s.now())
	assetAssert.Error(t, err)
	request.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))
	q.Text = "SELECT count(*) AS n FROM requests WHERE order_id=@order_id"
	_, err = executeShippingSQL(ctx, append([]byte(nil), b[:20]...), meta, q, request, s.now())
	assetAssert.Error(t, err)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = executeShippingSQL(cancelled, b, meta, q, request, s.now())
	assetAssert.Error(t, err)
	q.Text = "SELECT a.order_id AS n FROM requests a CROSS JOIN events b CROSS JOIN events c CROSS JOIN events d WHERE a.order_id=@order_id"
	_, err = executeShippingSQL(ctx, b, meta, q, request, s.now())
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
}
func TestShippingPublicationRetryRevocationAndSharedAdmission(t *testing.T) {
	s, a, p := shippingPublishedFixture(t)
	ctx := context.Background()
	r := models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "publish", Enabled: true}
	retry, err := s.PublishShippingSource(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, p, retry)
	_, err = s.PublishShippingSource(ctx, "stranger", r)
	assetAssert.Error(t, err)
	r.Enabled = false
	_, err = s.PublishShippingSource(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
	q := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
	body, _ := json.Marshal(q)
	var pin *models4datatug.ShippingSourcePin
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := s.detectiveExecutionAccess(ctx, tx, "actor", a.SpaceID, a.ProjectID)
		if e != nil {
			return e
		}
		pin, e = s.admitExecutionSource(ctx, tx, a.SpaceID, a.ProjectID, "demo", body, access, nil)
		return e
	})
	assetAssert.NoError(t, err)
	r.OperationID = "revoke"
	r.ExpectedRevision = p.Revision
	_, err = s.PublishShippingSource(ctx, "actor", r)
	assetAssert.NoError(t, err)
	_, err = s.executeHostedQuery(ctx, HostedSavedQueryExecution{ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryID: "shipping/receipt", Revision: "rev", QueryJSON: body, SourcePin: pin})
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	for _, kind := range []string{"integer", "decimal", "number", "boolean", "string", "date", "datetime", "unsupported"} {
		_, err := shippingSQLCell(struct{}{}, kind)
		assetAssert.Error(t, err)
	}
	q.Text = strings.Repeat(" ", maxHostedQueryBytes+1)
	assetAssert.Error(t, admitShippingSQL(q.QueryDef))
}
func TestShippingOrdinarySavedQueryUsesRealProviderAndReplay(t *testing.T) {
	s, a, _ := shippingPublishedFixture(t)
	ctx := context.Background()
	q := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
	err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, item := models4datatug.NewSharedProjectQueryRecord(a.SpaceID, a.ProjectID, q.FolderPath, q.ID)
		*item = models4datatug.SharedProjectQuery{Version: 1, SpaceID: a.SpaceID, ProjectID: a.ProjectID, FolderPath: q.FolderPath, QueryID: q.ID, Query: q, Revision: models4datatug.SharedProjectQueryRevision(q), UpdatedAt: s.now()}
		if item.Validate() != nil {
			t.Fatal("invalid test saved query")
		}
		return tx.Set(ctx, r)
	})
	assetAssert.NoError(t, err)
	request := HostedQueryRunRequest{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, OperationID: "actual-shipping-query", QueryID: "shipping/receipt", Environment: "demo", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))}}
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, "1", first.Result.Recordset.Rows[0][0].Str)
	if first.SourcePin == nil {
		t.Fatal("missing source pin")
	}
	retry, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, retry)
	_, err = s.RunSavedQuery(ctx, "stranger", request)
	assetAssert.Error(t, err)
	revoke := models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "revoke-ordinary", ExpectedRevision: 1, Enabled: false}
	_, err = s.PublishShippingSource(ctx, "actor", revoke)
	assetAssert.NoError(t, err)
	_, err = s.RunSavedQuery(ctx, "actor", request)
	assetAssert.Error(t, err)
}

// Exact query definitions and SQL from the pinned Demo fixture commit 38a51dda.
// They exercise application tables; event rows are not original log-file reads.
func TestShippingCanonicalFixtureQueriesExecuteActualSQLite(t *testing.T) {
	s, a, _ := shippingPublishedFixture(t)
	meta, blob, err := s.ReadShippingRevision(context.Background(), "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	for _, id := range []string{"assignment-outcome", "current-route", "events", "historical-route", "partner-enabled", "readiness", "request-receipt", "timings"} {
		t.Run(id, func(t *testing.T) {
			metadata, err := os.ReadFile("testdata/shipping-queries/" + id + ".query.json")
			assetAssert.NoError(t, err)
			sql, err := os.ReadFile("testdata/shipping-queries/" + id + ".query.sql")
			assetAssert.NoError(t, err)
			var q datatug.QueryDefWithFolderPath
			assetAssert.NoError(t, strictAssetDecode(metadata, &q))
			q.FolderPath = "shipping"
			q.Text = string(sql)
			assetAssert.NoError(t, admitShippingSQL(q.QueryDef))
			result, err := executeShippingSQL(context.Background(), blob, meta, q, HostedSavedQueryExecution{QueryID: "shipping/" + id, Revision: "pinned-fixture", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))}}, s.now())
			assetAssert.NoError(t, err)
			var decoded apicontract.Result
			assetAssert.NoError(t, apicontract.DecodeStrict(result.ResultJSON, &decoded))
			// Missing effective route/assignment is legitimate red evidence,
			// not a fabricated nonempty result.
			if (id == "events" || id == "readiness" || id == "request-receipt" || id == "timings") && len(decoded.Recordset.Rows) == 0 {
				t.Fatal("canonical query unexpectedly returned no held rows")
			}
		})
	}
}

func TestShippingBoardUsesCommonCurrentSourceAdmission(t *testing.T) {
	for _, revoke := range []string{"publication", "query"} {
		t.Run(revoke, func(t *testing.T) {
			s, a, _ := shippingPublishedFixture(t)
			ctx := context.Background()
			query := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
			shippingSaveTestQuery(t, s, a, query)
			board := datatug.Board{}
			board.ID = "shipping-board"
			board.Title = "Shipping order"
			board.Parameters = datatug.Parameters{{ID: "order_id", Type: "integer", IsRequired: true}}
			board.Rows = datatug.BoardRows{{Cards: datatug.BoardCards{{ID: "receipt", Widget: &datatug.BoardWidget{Name: "SQL", Data: &datatug.SQLWidgetDef{SQL: datatug.SQLWidgetSettings{QueryID: "shipping/receipt", Parameters: datatug.WidgetParameterBindings{{ID: "order_id", BoardParameterID: "order_id"}}}}}}}}}
			request := dto.SaveBoardRequest{AssetWriteCondition: dto.AssetWriteCondition{ProjectRef: dto.ProjectRef{StoreID: "firestore", ProjectID: a.ProjectID}, Environment: "demo", OperationID: "shipping-board-save", IfNoneMatch: true}, Board: board}
			saved, err := s.SaveProjectBoard(ctx, "actor", a.SpaceID, request)
			assetAssert.NoError(t, err)
			opened, err := s.ReadProjectBoard(ctx, "actor", a.SpaceID, a.ProjectID, "demo", board.ID)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, saved.Revision, opened.Revision)
			if revoke == "publication" {
				_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "revoke-board-source", ExpectedRevision: 1, Enabled: false})
				assetAssert.NoError(t, err)
			} else {
				record, _ := models4datatug.NewSharedProjectQueryRecord(a.SpaceID, a.ProjectID, "shipping", "receipt")
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, record.Key()) }))
			}
			_, err = s.ReadProjectBoard(ctx, "actor", a.SpaceID, a.ProjectID, "demo", board.ID)
			assetAssert.Error(t, err)
			_, err = s.ListProjectBoards(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
			assetAssert.Error(t, err)
			_, err = s.SaveProjectBoard(ctx, "actor", a.SpaceID, request)
			assetAssert.Error(t, err)
		})
	}
}

func TestShippingSQLDriverTypedBindingAndCellBoundary(t *testing.T) {
	s, a, _ := shippingPublishedFixture(t)
	pin, blob, err := s.ReadShippingRevision(context.Background(), "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	for _, value := range []apicontract.TypedValue{apicontract.NewStringValue("literal; ATTACH is data"), apicontract.NewIntegerValue("9007199254740993"), apicontract.NewDecimalValue("9007199254740993.125"), apicontract.NewBooleanValue(true), apicontract.NewNumberValue(1.25), apicontract.NewDateValue("2026-10-21"), apicontract.NewDatetimeValue("2018-05-20T09:00:00Z"), apicontract.NewNullValue()} {
		t.Run(string(value.Type), func(t *testing.T) {
			kind := string(value.Type)
			if value.Type == apicontract.ValueTypeNull {
				kind = "integer"
			}
			q := shippingSQLDefinition("SELECT @order_id AS n")
			q.Parameters[0].Type = kind
			q.Parameters[0].IsRequired = value.Type != apicontract.ValueTypeNull
			q.Recordsets[0].Columns[0].Type = kind
			result, err := executeShippingSQL(context.Background(), blob, pin, q, HostedSavedQueryExecution{QueryID: "shipping/typed", Revision: "rev", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(value)}}, s.now())
			assetAssert.NoError(t, err)
			var decoded apicontract.Result
			assetAssert.NoError(t, apicontract.DecodeStrict(result.ResultJSON, &decoded))
			assetAssert.Equal(t, value, decoded.Recordset.Rows[0][0])
		})
	}
	for _, tc := range []struct {
		raw  any
		kind string
	}{
		{float64(1), "integer"}, {float64(0.1), "decimal"}, {struct{}{}, "number"}, {int64(9007199254740992), "number"}, {int64(-9007199254740992), "number"}, {math.Inf(1), "number"}, {"1", "boolean"}, {int64(2), "boolean"}, {[]byte("x"), "string"}, {"bad", "date"}, {"bad", "datetime"}, {"x", "unsupported"},
	} {
		if _, err := shippingSQLCell(tc.raw, tc.kind); err == nil {
			t.Fatalf("coercive cell admitted: %T/%s", tc.raw, tc.kind)
		}
	}
	for _, tc := range []struct {
		raw  any
		kind string
	}{{int64(1), "decimal"}, {int64(1), "number"}, {"exact", "string"}} {
		if _, err := shippingSQLCell(tc.raw, tc.kind); err != nil {
			t.Fatal(err)
		}
	}
	q := shippingSQLDefinition("SELECT @order_id AS n")
	for _, inputs := range []map[string]apicontract.TypedValueOrSet{nil, {"order_id": {}}, {"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("+1"))}, {"order_id": apicontract.ScalarValue(apicontract.NewStringValue("1"))}} {
		if _, err := shippingSQLArguments(q.QueryDef, inputs); err == nil {
			t.Fatal("missing/noncanonical/mistyped input admitted")
		}
	}
	q.Parameters[0].Type = "unsupported"
	if admitShippingSQL(q.QueryDef) == nil {
		t.Fatal("unsupported parameter type admitted")
	}
	q.Parameters[0].IsRequired = false
	_, err = shippingSQLArguments(q.QueryDef, map[string]apicontract.TypedValueOrSet{"order_id": {Scalar: &apicontract.TypedValue{Type: "unsupported"}}})
	assetAssert.Error(t, err)
}

func TestShippingSQLActualResourceAndResultBounds(t *testing.T) {
	s, a, _ := shippingPublishedFixture(t)
	pin, blob, err := s.ReadShippingRevision(context.Background(), "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	request := HostedSavedQueryExecution{QueryID: "shipping/bounded", Revision: "rev", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("11045"))}}
	for _, tc := range []struct {
		name, sql string
	}{
		{"undefined-column", "SELECT r.no_such_column+@order_id AS n FROM requests r"},
		{"schema-count", "SELECT @order_id AS n,@order_id AS extra"},
		{"schema-name", "SELECT @order_id AS unexpected"},
		{"row-budget", "SELECT @order_id AS n FROM requests a CROSS JOIN requests b CROSS JOIN requests c CROSS JOIN requests d CROSS JOIN requests e CROSS JOIN requests f CROSS JOIN requests g CROSS JOIN requests h CROSS JOIN requests i CROSS JOIN requests j CROSS JOIN requests k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := shippingSQLDefinition(tc.sql)
			_, err := executeShippingSQL(context.Background(), blob, pin, q, request, s.now())
			assetAssert.Error(t, err)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = executeShippingSQL(ctx, blob, pin, shippingSQLDefinition("SELECT @order_id AS n"), request, s.now())
	assetAssert.Error(t, err)
	t.Run("unavailable-private-temp-root", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir()+"/missing")
		_, err := executeShippingSQL(context.Background(), blob, pin, shippingSQLDefinition("SELECT @order_id AS n"), request, s.now())
		assetAssert.Error(t, err)
	})
}

func TestShippingSQLParserRejectsBoundedComplexityAndHiddenClockSources(t *testing.T) {
	for _, text := range []string{
		"SELECT " + strings.Repeat("(", 65) + "@order_id" + strings.Repeat(")", 65),
		"SELECT @order_id" + strings.Repeat("+1", 4200),
		"SELECT julianday('now')+@order_id",
		"WITH events AS (SELECT 'now' AS occurred_at) SELECT julianday(events.occurred_at)+@order_id FROM events",
		"SELECT julianday(r.created_at)+@order_id FROM requests r",
		"SELECT @order_id FROM requests a JOIN receipts a ON 1=1",
		"SELECT @order_id OVER ()",
	} {
		_, _, err := shippingQuery(mustShippingQueryJSON(t, shippingSQLDefinition(text)))
		assetAssert.Error(t, err)
	}
	ctes := make([]string, 33)
	for i := range ctes {
		ctes[i] = fmt.Sprintf("c%d AS (SELECT @order_id AS n)", i)
	}
	assetAssert.Error(t, admitShippingSQL(shippingSQLDefinition("WITH "+strings.Join(ctes, ",")+" SELECT n FROM c0").QueryDef))
}
func mustShippingQueryJSON(t *testing.T, q datatug.QueryDefWithFolderPath) []byte {
	t.Helper()
	body, err := json.Marshal(q)
	assetAssert.NoError(t, err)
	return body
}

func TestShippingSQLActualResultByteBudgetAndIntegerRange(t *testing.T) {
	s, a, _ := shippingPublishedFixture(t)
	pin, blob, err := s.ReadShippingRevision(context.Background(), "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	q := shippingSQLDefinition("SELECT @order_id AS n")
	_, err = shippingSQLArguments(q.QueryDef, map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("9223372036854775808"))})
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	q.Parameters[0].Type = "string"
	q.Recordsets[0].Columns[0].Type = "string"
	_, err = executeShippingSQL(context.Background(), blob, pin, q, HostedSavedQueryExecution{QueryID: "shipping/bounded", Revision: "rev", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewStringValue(strings.Repeat(`"`, 100000)))}}, s.now())
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	// The held recordset can fit while the complete result/provenance envelope does not.
	value := strings.Repeat("x", maxHostedSnapshotBytes-250)
	_, err = executeShippingSQL(context.Background(), blob, pin, q, HostedSavedQueryExecution{QueryID: "shipping/bounded", Revision: "rev", Inputs: map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewStringValue(value))}}, s.now())
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
}

func TestShippingSQLASTBudgetAliasesAndDeclaredSchemaBoundary(t *testing.T) {
	for _, text := range []string{
		"SELECT @order_id AS n" + strings.Repeat(",1 AS x", 1500),
		"SELECT @order_id" + strings.Repeat("+1", 100),
		"SELECT julianday(e.occurred_at,e.occurred_at)+@order_id FROM events e",
		"SELECT 'utc' AS n WHERE @order_id=11045",
		"SELECT @order_id AS n FROM requests a JOIN receipts a ON 1=1 JOIN routes c ON 1=1",
	} {
		assetAssert.Error(t, admitShippingSQL(shippingSQLDefinition(text).QueryDef))
	}
	for _, text := range []string{
		"SELECT count(*) AS n FROM (requests) r WHERE r.order_id=@order_id",
		"SELECT count(*) AS n FROM (requests r JOIN receipts rc USING(request_id)) WHERE r.order_id=@order_id",
		"SELECT n FROM (SELECT @order_id AS n)",
		"SELECT n FROM (SELECT @order_id AS n) selected",
	} {
		assetAssert.NoError(t, admitShippingSQL(shippingSQLDefinition(text).QueryDef))
	}
	unused := shippingSQLDefinition("SELECT 1 AS n")
	assetAssert.Error(t, admitShippingSQL(unused.QueryDef))
	duplicate := shippingSQLDefinition("SELECT @order_id AS n,@order_id AS n")
	duplicate.Recordsets[0].Columns = append(duplicate.Recordsets[0].Columns, duplicate.Recordsets[0].Columns[0])
	assetAssert.Error(t, admitShippingSQL(duplicate.QueryDef))
}
