package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

func TestSharedAssetBindingTypesAndStrictDecode(t *testing.T) {
	for _, tc := range []struct {
		v     any
		p     datatug.ParameterDef
		valid bool
	}{
		{json.Number("9007199254740993"), datatug.ParameterDef{Type: "integer"}, true},
		{"1", datatug.ParameterDef{Type: "integer"}, false},
		{make(chan int), datatug.ParameterDef{Type: "integer"}, false},
		{[]any{json.Number("1"), json.Number("2")}, datatug.ParameterDef{Type: "integer", IsMultiValue: true}, true},
		{[]any{"bad"}, datatug.ParameterDef{Type: "integer", IsMultiValue: true}, false},
		{"bad", datatug.ParameterDef{Type: "integer", IsMultiValue: true}, false},
	} {
		if got := assetBindingValue(tc.v, tc.p); got != tc.valid {
			t.Fatalf("binding %#v got %v", tc, got)
		}
	}
	for _, body := range []string{`{"unknown":1}`, `{} {}`} {
		assetAssert.Error(t, strictAssetDecode([]byte(body), new(datatug.Board)))
	}
}
func TestSharedAssetQueryBindingAdmission(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	q := embeddedDemoQueries()[0]
	q.Parameters = []datatug.ParameterDef{{ID: "order_id", Type: "integer", IsRequired: true}}
	cached := map[string]*datatug.QueryDefWithFolderPath{"q": &q}
	for _, tc := range []struct {
		bindings datatug.WidgetParameterBindings
		params   map[string]datatug.ParameterDef
		valid    bool
	}{
		{datatug.WidgetParameterBindings{{ID: "order_id", Value: json.Number("9007199254740993")}}, nil, true},
		{datatug.WidgetParameterBindings{{ID: "order_id", BoardParameterID: "order"}}, map[string]datatug.ParameterDef{"order": {ID: "order", Type: "integer"}}, true},
		{datatug.WidgetParameterBindings{{ID: "order_id", BoardParameterID: "missing"}}, nil, false},
		{datatug.WidgetParameterBindings{{ID: "unknown", Value: 1}}, nil, false},
		{datatug.WidgetParameterBindings{{ID: "order_id", Value: "wrong"}}, nil, false},
		{datatug.WidgetParameterBindings{{ID: "order_id"}}, nil, false},
		{nil, nil, false},
		{datatug.WidgetParameterBindings{{ID: "order_id", Value: 1}, {ID: "order_id", Value: 2}}, nil, false},
	} {
		err := s.admitBoardQuery(ctx, nil, "actor", space, r.ProjectID, "demo", "q", tc.bindings, tc.params, cached, sharedProjectQueryAccess{})
		if (err == nil) != tc.valid {
			t.Fatalf("bindings %#v: %v", tc, err)
		}
	}
	q.Parameters = append(q.Parameters, q.Parameters[0])
	assetAssert.Error(t, s.admitBoardQuery(ctx, nil, "actor", space, r.ProjectID, "demo", "q", nil, nil, cached, sharedProjectQueryAccess{}))
	assetAssert.Error(t, s.admitBoardQuery(ctx, nil, "actor", space, r.ProjectID, "demo", "../q", nil, nil, nil, sharedProjectQueryAccess{}))
}
func TestSharedBoardNestedChartAndTabAdmission(t *testing.T) {
	s, r, space := assetFixture(t)
	q := embeddedDemoQueries()[0]
	id := q.FolderPath + "/" + q.ID
	wires := []struct {
		widget string
		valid  bool
	}{
		{`{"name":"tabs","data":{"tabs":[{"id":"empty","title":"Placeholder"},{"id":"query","widget":{"name":"SQL","data":{"sql":{"queryId":"` + id + `"}}}}]}}`, true},
		{`{"name":"chart","data":{"sources":[{"id":"source","queryId":"` + id + `"}],"chart":{"type":"bar","categoryColumn":"CustomerId","valueColumn":"value"}}}`, true},
		{`{"name":"tabs","data":{"unknown":1,"tabs":[]}}`, false},
		{`{"name":"SQL","data":{"sql":{"queryId":"` + id + `","text":"secret inline SQL"}}}`, false},
		{`{"name":"SQL","data":{"sql":{"queryId":"missing"}}}`, false},
		{`{"name":"HTTP","data":{"method":"GET","url":"https://example.com"}}`, false},
	}
	for _, tc := range wires {
		var w datatug.BoardWidget
		err := json.Unmarshal([]byte(tc.widget), &w)
		if err != nil {
			if tc.valid {
				t.Fatal(err)
			}
			continue
		}
		b := r.Board
		b.Rows[0].Cards[0].Widget = &w
		err = s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			a, e := s.assetAccess(ctx, tx, "actor", space, r.ProjectID, "demo", false)
			if e != nil {
				return e
			}
			return s.admitBoard(ctx, tx, "actor", space, r.ProjectID, "demo", &b, a)
		})
		if (err == nil) != tc.valid {
			t.Fatalf("widget %s: %v", tc.widget, err)
		}
	}
}
func TestSharedAssetSourceAdmissionNeverFallsBack(t *testing.T) {
	s, r, space := assetFixture(t)
	ctx := context.Background()
	q := embeddedDemoQueries()[0]
	body, _ := json.Marshal(q)
	a := sharedProjectQueryAccess{Demo: true, TemplateCommit: "untrusted"}
	assetAssert.Error(t, s.admitAssetQuerySource(ctx, nil, space, r.ProjectID, "demo", body, a))
	a.TemplateCommit = template4datatug.DemoProjectCommit
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: "other", ProjectID: r.ProjectID, Name: "demo", Sources: immutableDemoAssetSources()}}}
	assetAssert.Error(t, s.admitAssetQuerySource(ctx, nil, space, r.ProjectID, "demo", body, a))
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: r.ProjectID, Name: "demo", Sources: []HostedProjectSourceBinding{{Origin: "http://insecure", Database: "x", Collection: "x"}}}}}
	assetAssert.Error(t, s.admitAssetQuerySource(ctx, nil, space, r.ProjectID, "demo", body, a))
	a.Demo = false
	assetAssert.Error(t, s.admitAssetQuerySource(ctx, nil, space, r.ProjectID, "demo", body, a))
}

func TestSharedWidgetAdmissionRejectsUnsupportedAndMalformedDefinitions(t *testing.T) {
	s, r, space := assetFixture(t)
	a := assetBoardAdmission{service: s, ctx: context.Background(), actor: "actor", space: space, project: r.ProjectID, environment: "demo", queries: map[string]*datatug.QueryDefWithFolderPath{}}
	for _, widget := range []datatug.BoardWidget{
		{Name: "unknown"},
		{Name: "SQL", Data: make(chan int)},
		{Name: "SQL", Data: map[string]any{"unknown": true}},
		{Name: "chart", Data: map[string]any{"unknown": true}},
		{Name: "chart", Data: map[string]any{"sources": []any{map[string]any{"id": "x", "queryId": "../invalid"}}}},
		{Name: "tabs", Data: map[string]any{"tabs": []any{map[string]any{"widget": map[string]any{"name": "unknown"}}}}},
	} {
		assetAssert.Error(t, a.visit(widget, 0))
	}
	assetAssert.Error(t, a.visit(datatug.BoardWidget{}, 33))
	assetAssert.Error(t, s.admitBoard(context.Background(), nil, "actor", space, r.ProjectID, "demo", &datatug.Board{}, sharedProjectQueryAccess{}))
	r.Board.Parameters = []datatug.ParameterDef{{ID: "p", Type: "integer"}, {ID: "p", Type: "integer"}}
	assetAssert.Error(t, s.admitBoard(context.Background(), nil, "actor", space, r.ProjectID, "demo", &r.Board, sharedProjectQueryAccess{}))
	assetAssert.Error(t, withAssetItemsStore(nil, space, r.ProjectID, func(*dalgostore.ProjectStore) error { t.Fatal("invalid scope invoked worker"); return nil }))
}

func TestSharedAssetCanonicalBoundaryErrors(t *testing.T) {
	_, _, err := projectAssetJSON("board", make(chan int))
	assetAssert.Error(t, err)
	_, _, err = projectAssetJSON("unsupported", datatug.Board{})
	assetAssert.Error(t, err)
	_, err = loadProjectAsset(context.Background(), nil, "unsupported", "id")
	assetAssert.Error(t, err)
}

func TestSharedAssetNormalizationRejectsMalformedContent(t *testing.T) {
	assetAssert.Error(t, normalizeProjectAsset([]byte(`{"unknown":true}`), new(datatug.Board)))
	assetAssert.Error(t, normalizeProjectAsset([]byte(`{"unknown":true}`), new(datatug.Entity)))
	assetAssert.Error(t, normalizeProjectAsset([]byte(`{}`), "unsupported"))
	s, r, space := assetFixture(t)
	r.Board.Rows[0].Cards[0].Widget = nil
	assetAssert.Error(t, s.admitBoard(context.Background(), nil, "actor", space, r.ProjectID, "demo", &r.Board, sharedProjectQueryAccess{}))
}

func TestSharedBoardLegacyInlineParameterLookupRefused(t *testing.T) {
	s, r, space := assetFixture(t)
	r.Board.Parameters = []datatug.ParameterDef{{ID: "order", Type: "integer", Lookup: &datatug.ParameterLookup{DB: "private", SQL: "select secret"}}}
	_, err := s.SaveProjectBoard(context.Background(), "actor", space, r)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
}
