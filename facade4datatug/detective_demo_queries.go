package facade4datatug

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/datatug/datatug-core/pkg/datatug"
)

// The template's first hosted Detective journey is a deterministic invoice
// reconciliation against two separately mounted synthetic physical databases.
// Each saved definition names exactly one admitted collection. A nested Check
// joins evidence by invoking these saved queries, not by federating URLs.
func embeddedDemoQueries() ([]datatug.QueryDefWithFolderPath, error) {
	type column struct{ name, kind string }
	definitions := []struct {
		id, title, database, collection, text string
		parameters                            []string
		columns                               []column
	}{
		{"invoice-list", "Invoices to investigate", "invoices-db", "Invoice", "from: {database: invoices-db, name: Invoice}\ncolumns: [{field: invoice_id}, {field: customer_id}, {field: total}]\norderBy: [{field: invoice_id}]\nlimit: 20\n", nil, []column{{"invoice_id", "integer"}, {"customer_id", "integer"}, {"total", "integer"}}},
		{"invoice-list-set", "Invoices selected in the Case", "invoices-db", "Invoice", "from: {database: invoices-db, name: Invoice}\ncolumns: [{field: invoice_id}, {field: customer_id}, {field: total}]\nwhere: {op: In, left: {field: invoice_id}, right: {param: invoice_ids}}\norderBy: [{field: invoice_id}]\nlimit: 20\n", []string{"invoice_ids"}, []column{{"invoice_id", "integer"}, {"customer_id", "integer"}, {"total", "integer"}}},
		{"invoice-detail", "Invoice detail", "invoices-db", "InvoiceDetail", "from: {database: invoices-db, name: InvoiceDetail}\ncolumns: [{field: invoice_id}, {field: customer_id}, {field: invoice_total}, {field: line_total}]\nwhere: {op: '==', left: {field: invoice_id}, right: {param: invoice_id}}\nlimit: 2\n", []string{"invoice_id"}, []column{{"invoice_id", "integer"}, {"customer_id", "integer"}, {"invoice_total", "integer"}, {"line_total", "integer"}}},
		{"invoice-lines", "Invoice line amounts", "invoices-db", "InvoiceLine", "from: {database: invoices-db, name: InvoiceLine}\ncolumns: [{field: line_id}, {field: invoice_id}, {field: amount}]\nwhere: {op: '==', left: {field: invoice_id}, right: {param: invoice_id}}\norderBy: [{field: line_id}]\nlimit: 10\n", []string{"invoice_id"}, []column{{"line_id", "integer"}, {"invoice_id", "integer"}, {"amount", "integer"}}},
		{"crm-customer", "CRM customer", "crm", "Customer", "from: {database: crm, name: Customer}\ncolumns: [{field: customer_id}]\nwhere: {op: '==', left: {field: customer_id}, right: {param: customer_id}}\nlimit: 2\n", []string{"customer_id"}, []column{{"customer_id", "integer"}}},
	}
	queries := make([]datatug.QueryDefWithFolderPath, 0, len(definitions))
	for _, definition := range definitions {
		query := datatug.QueryDefWithFolderPath{FolderPath: "detective"}
		query.ID, query.Title = definition.id, definition.title
		query.Type, query.Text = datatug.QueryTypeDTQL, definition.text
		query.Federation = &datatug.QueryFederation{OVDBBaseURL: HostedEmbeddedDemoOrigin, Tables: []datatug.QueryFederationTable{{Database: definition.database, Name: definition.collection}}}
		result := &datatug.RecordsetDefinition{Type: "recordset"}
		result.ID, result.Title = "result", "Result"
		for _, c := range definition.columns {
			query.Federation.Tables[0].Fields = append(query.Federation.Tables[0].Fields, c.name)
			result.Columns = append(result.Columns, datatug.RecordsetColumnDef{Name: c.name, Type: c.kind})
		}
		query.Recordsets = []datatug.RecordsetDefinition{*result}
		for _, parameter := range definition.parameters {
			query.Parameters = append(query.Parameters, datatug.ParameterDef{ID: parameter, Type: "integer", IsRequired: true, IsMultiValue: parameter == "invoice_ids"})
		}
		if err := query.Validate(); err != nil {
			return nil, fmt.Errorf("embedded query %s: %w", definition.id, err)
		}
		queries = append(queries, query)
	}
	return queries, nil
}

// HostedDemoExecutor dispatches only the two operator-owned origins. The
// saved query's own federation URL can select a pinned adapter but cannot
// create a new network destination.
type HostedDemoExecutor struct {
	Embedded *HostedEmbeddedDemoExecutor
	Public   *HostedOVDBExecutor
}

func (e *HostedDemoExecutor) ExecuteSavedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	var query datatug.QueryDefWithFolderPath
	if json.Unmarshal(request.QueryJSON, &query) != nil || query.Federation == nil {
		return HostedSavedQueryResult{}, ErrDetectiveInvalid
	}
	switch query.Federation.OVDBBaseURL {
	case HostedEmbeddedDemoOrigin:
		if e == nil || e.Embedded == nil {
			return HostedSavedQueryResult{}, ErrDetectiveUnavailable
		}
		return e.Embedded.ExecuteSavedQuery(ctx, request)
	case "https://demodb.dev/ovdb":
		if e == nil || e.Public == nil || e.Public.Origin != "https://demodb.dev/ovdb" {
			return HostedSavedQueryResult{}, ErrDetectiveUnavailable
		}
		return e.Public.ExecuteSavedQuery(ctx, request)
	default:
		return HostedSavedQueryResult{}, ErrDetectiveInvalid
	}
}
