// Package infrastructureroots runs the operator-owned DataTug root check.
package infrastructureroots

import (
	"context"
	"encoding/json/v2"
	"errors"

	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/investigation"
)

const checkID = "firestore-approved-roots"
const queryID = "unexpected-firestore-roots"

type catalogReader struct{ check detective.Check }

func DefaultCatalogArtifact() []byte {
	c, _ := (catalogReader{}).defaultCheck()
	b, _ := json.Marshal(c, json.FormatNilSliceAsNull(true))
	return b
}
func (r catalogReader) GetCheck(context.Context, string) (detective.Check, error) {
	return r.check, nil
}
func (catalogReader) defaultCheck() (detective.Check, error) {
	zero := investigation.NewIntegerValue("0")
	return detective.Check{ID: checkID, Title: "Firestore roots match approved placement", Version: 1, Steps: []detective.Step{{ID: "roots", Kind: "query", QueryID: queryID, Validators: []detective.Validator{{ID: "no-unexpected-roots", Kind: "row-count", Scope: "set", Severity: "critical", Expected: &zero}}}}}, nil
}
func (catalogReader) GetPublishedValidator(context.Context, string) (detective.PublishedValidator, error) {
	return detective.PublishedValidator{}, detective.ErrNotFound
}
func (catalogReader) GetQueryValidators(context.Context, string) (detective.QueryValidators, bool, error) {
	return detective.QueryValidators{}, false, nil
}
func (catalogReader) QueryExists(_ context.Context, id string) (bool, error) {
	return id == queryID, nil
}

func evaluate(ctx context.Context, check detective.Check, id string, names []string) (detective.CheckRun, error) {
	catalog, err := detective.LoadCatalog(ctx, checkID, "", catalogReader{check: check})
	if err != nil {
		return detective.CheckRun{}, err
	}
	return evaluateCatalog(ctx, catalog, id, names)
}
func evaluateCatalog(ctx context.Context, catalog detective.Catalog, id string, names []string) (detective.CheckRun, error) {
	run, err := detective.EvaluateCheck(ctx, detective.RunRequest{ID: id, CheckID: checkID, Environment: "sneat-eur3-1", Actor: "infrastructure-root-monitor"}, catalog, func(context.Context, string, string, map[string]apicontract.TypedValueOrSet) (apicontract.Result, error) {
		rows := make([][]apicontract.TypedValue, len(names))
		for i, name := range names {
			rows[i] = []apicontract.TypedValue{apicontract.NewStringValue(name)}
		}
		return apicontract.Result{Recordset: apicontract.Recordset{Columns: []apicontract.Column{{Name: "root", Type: "string"}}, Rows: rows}}, nil
	}, nil)
	if err == nil && (run.ExecutionStatus != "completed" || (run.Outcome != "pass" && run.Outcome != "fail")) {
		return run, errors.New("root check execution incomplete")
	}
	return run, err
}
