package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
)

func assetParameterWidget(t *testing.T, kind, query string) *datatug.BoardWidget {
	t.Helper()
	sql := `{"name":"SQL","data":{"sql":{"queryId":"` + query + `"}}}`
	var wire string
	switch kind {
	case "SQL":
		wire = sql
	case "chart":
		wire = `{"name":"chart","data":{"sources":[{"id":"s","queryId":"` + query + `"}],"chart":{"type":"bar","categoryColumn":"id","valueColumn":"value"}}}`
	case "tabs":
		wire = `{"name":"tabs","data":{"tabs":[{"id":"q","widget":` + sql + `}]}}`
	case "nested":
		wire = `{"name":"tabs","data":{"tabs":[{"id":"nested","widget":{"name":"tabs","data":{"tabs":[{"id":"q","widget":` + sql + `}]}}}]}}`
	}
	var w datatug.BoardWidget
	assetAssert.NoError(t, json.Unmarshal([]byte(wire), &w))
	return &w
}
func assetWidgetParameterScope(w *datatug.BoardWidget, kind string) map[string]any {
	data := w.Data.(map[string]any)
	if kind == "nested" {
		return data["tabs"].([]any)[0].(map[string]any)["widget"].(map[string]any)["data"].(map[string]any)
	}
	return data
}
func TestSharedWidgetParametersRefuseInlineLookupOnSaveReadListAndReplay(t *testing.T) {
	for _, kind := range []string{"SQL", "chart", "tabs", "nested"} {
		t.Run(kind, func(t *testing.T) {
			s, r, space := assetFixture(t)
			ctx := context.Background()
			q := embeddedDemoQueries()[0]
			widget := assetParameterWidget(t, kind, q.FolderPath+"/"+q.ID)
			r.Board.Rows[0].Cards[0].Widget = widget
			_, err := s.SaveProjectBoard(ctx, "actor", space, r)
			assetAssert.NoError(t, err)
			// Simulate an existing definition admitted by the former policy, using the
			// actual Core store rather than replacing the serving facade with a fake.
			scope := assetWidgetParameterScope(widget, kind)
			scope["parameters"] = []any{map[string]any{"id": "p", "type": "integer", "lookup": map[string]any{"db": "private", "sql": "select secret"}}}
			assetAssert.NoError(t, r.Board.Validate())
			store, err := assetItemsStore(s.project.db, space, r.ProjectID)
			assetAssert.NoError(t, err)
			assetAssert.NoError(t, store.SaveBoard(ctx, &r.Board))
			detail, err := s.ReadProjectBoard(ctx, "actor", space, r.ProjectID, "demo", r.Board.ID)
			assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
			assetAssert.Empty(t, detail.Board.ID)
			list, err := s.ListProjectBoards(ctx, "actor", space, r.ProjectID, "demo")
			assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
			assetAssert.Nil(t, list)
			retry, err := s.SaveProjectBoard(ctx, "actor", space, r)
			assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
			assetAssert.Empty(t, retry.Board.ID)
		})
	}
}
func TestSharedWidgetParameterDefinitionsUseSameClosedPolicy(t *testing.T) {
	for _, kind := range []string{"SQL", "chart", "tabs", "nested"} {
		for _, definitions := range []datatug.Parameters{
			{{ID: "p", Type: "integer"}, {ID: "p", Type: "integer"}},
			{{ID: "p", Type: "unsupported"}},
			{{ID: "p", Type: "date", DefaultValue: "not-a-date"}},
		} {
			t.Run(kind+"/"+definitions[0].Type, func(t *testing.T) {
				s, r, space := assetFixture(t)
				q := embeddedDemoQueries()[0]
				widget := assetParameterWidget(t, kind, q.FolderPath+"/"+q.ID)
				assetWidgetParameterScope(widget, kind)["parameters"] = definitions
				r.Board.Rows[0].Cards[0].Widget = widget
				_, err := s.SaveProjectBoard(context.Background(), "actor", space, r)
				assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
			})
		}
	}
	for _, definitions := range []datatug.Parameters{
		{{ID: "p", Type: "string"}}, {{ID: "p", Type: "integer", DefaultValue: json.Number("9007199254740993")}}, {{ID: "p", Type: "decimal", DefaultValue: json.Number("1.1234567890123456789")}}, {{ID: "p", Type: "date", DefaultValue: "2026-10-21"}}, {{ID: "p", Type: "datetime", DefaultValue: "2026-10-21T00:00:00Z"}}, {{ID: "p", Type: "number", DefaultValue: 1.5}}, {{ID: "p", Type: "boolean", DefaultValue: true}},
	} {
		_, err := assetParameterDefinitions(definitions)
		assetAssert.NoError(t, err)
	}
	_, err := assetParameterDefinitions(datatug.Parameters{{Type: "integer"}})
	assetAssert.Error(t, err)
	s, r, space := assetFixture(t)
	a := assetBoardAdmission{service: s, ctx: context.Background(), space: space, project: r.ProjectID}
	assetAssert.Error(t, a.visit(datatug.BoardWidget{Name: "SQL", Data: []any{}}, 0))
}
