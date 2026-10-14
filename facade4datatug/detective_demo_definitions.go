package facade4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/investigation"
)

// The seeded graph runs real saved queries against the two admitted SQLite
// snapshots. The set-bound entry explicitly selects the Case's invoice cohort;
// the standalone entry intentionally inspects all ten invoices.
func embeddedDemoDefinitions(actor string, at time.Time) ([]detective.Check, []detective.Scenario, error) {
	integer := func(value string) *detective.Value { v := apicontract.NewIntegerValue(value); return &v }
	scalar := func(name string) detective.Input {
		return detective.Input{Name: name, Type: investigation.ValueTypeInteger, Cardinality: "scalar", Required: true}
	}
	invoice := scalar("invoice_id")
	set := detective.Input{Name: "invoice_ids", Type: investigation.ValueTypeInteger, Cardinality: "set", Required: true}
	checks := []detective.Check{
		{ID: "validate-crm-customer", Title: "Validate CRM customer", Inputs: []detective.Input{scalar("customer_id")}, Steps: []detective.Step{{ID: "customer", Kind: "query", QueryID: "detective/crm-customer", Bindings: []detective.Binding{{Input: "customer_id", FromInput: "customer_id"}}, Validators: []detective.Validator{{ID: "customer-exists", Scope: "set", Kind: "row-count", Severity: "error", Expected: integer("1")}}}}},
		{ID: "validate-invoice-lines", Title: "Validate invoice lines", Inputs: []detective.Input{invoice}, Steps: []detective.Step{{ID: "lines", Kind: "query", QueryID: "detective/invoice-lines", Bindings: []detective.Binding{{Input: "invoice_id", FromInput: "invoice_id"}}, Validators: []detective.Validator{{ID: "two-lines", Scope: "set", Kind: "row-count", Severity: "error", Expected: integer("2")}, {ID: "line-amount-present", Scope: "row", Kind: "non-null", Severity: "error", Field: "amount"}}}}},
		{ID: "validate-invoice", Title: "Validate invoice", Description: "Totals, line amounts, and CRM evidence from two physical sources", Inputs: []detective.Input{invoice}, Steps: []detective.Step{{ID: "invoice", Kind: "query", QueryID: "detective/invoice-detail", Bindings: []detective.Binding{{Input: "invoice_id", FromInput: "invoice_id"}}, Validators: []detective.Validator{{ID: "invoice-exists", Scope: "set", Kind: "row-count", Severity: "error", Expected: integer("1")}, {ID: "total-present", Scope: "row", Kind: "non-null", Severity: "error", Field: "invoice_total"}, {ID: "total-equals-lines", Scope: "row", Kind: "equals-fields", Severity: "error", Field: "invoice_total", OtherField: "line_total"}, {ID: "crm-customer", Scope: "row", Kind: "check", Severity: "error", CheckID: "validate-crm-customer", Bindings: []detective.Binding{{Input: "customer_id", FromColumn: "customer_id"}}}, {ID: "invoice-lines", Scope: "row", Kind: "check", Severity: "error", CheckID: "validate-invoice-lines", Bindings: []detective.Binding{{Input: "invoice_id", FromColumn: "invoice_id"}}}}}}},
		{ID: "validate-invoice-list", Title: "Validate all ten invoices", Steps: []detective.Step{{ID: "invoices", Kind: "query", QueryID: "detective/invoice-list", Validators: demoInvoiceListValidators("ten-invoices", integer("10"))}}},
		{ID: "validate-invoice-case-set", Title: "Validate invoices selected in the Case", Inputs: []detective.Input{set}, Steps: []detective.Step{{ID: "invoices", Kind: "query", QueryID: "detective/invoice-list-set", Bindings: []detective.Binding{{Input: "invoice_ids", FromInput: "invoice_ids"}}, Validators: demoInvoiceListValidators("seven-invoices", integer("7"))}}},
	}
	for i := range checks {
		checks[i].Version, checks[i].UpdatedAt, checks[i].UpdatedBy = 1, at, actor
		if err := detective.ValidateCheck(checks[i]); err != nil {
			return nil, nil, err
		}
	}
	scenarios := []detective.Scenario{{ID: "invoice-reconciliation", Title: "Invoice reconciliation", Description: "Run the saved selected-invoice query, then review its nested Check evidence", Version: 1, Inputs: []detective.Input{set}, Steps: []detective.ScenarioStep{{ID: "inspect-invoices", Kind: "query", Ref: "detective/invoice-list-set"}, {ID: "validate-invoices", Kind: "check", Ref: "validate-invoice-case-set"}}}}
	for _, scenario := range scenarios {
		if err := detective.ValidateScenario(scenario); err != nil {
			return nil, nil, err
		}
	}
	return checks, scenarios, nil
}

func demoInvoiceListValidators(countID string, count *detective.Value) []detective.Validator {
	return []detective.Validator{{ID: countID, Scope: "set", Kind: "row-count", Severity: "error", Expected: count}, {ID: "unique-invoice", Scope: "set", Kind: "unique", Severity: "error", Field: "invoice_id"}, {ID: "each-invoice", Scope: "row", Kind: "check", Severity: "error", CheckID: "validate-invoice", Bindings: []detective.Binding{{Input: "invoice_id", FromColumn: "invoice_id"}}}}
}

func writeDemoDetectiveDefinitions(ctx context.Context, tx dal.ReadwriteTransaction, space, project, actor string, at time.Time) error {
	checks, scenarios, err := embeddedDemoDefinitions(actor, at)
	if err != nil {
		return err
	}
	for _, check := range checks {
		r, doc := models4datatug.NewDetectiveDocumentRecord(space, project, models4datatug.DetectiveChecksCollection, check.ID)
		if err := writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveChecksCollection, check.ID, 1, check, at); err != nil {
			return err
		}
	}
	for _, scenario := range scenarios {
		r, doc := models4datatug.NewDetectiveDocumentRecord(space, project, models4datatug.DetectiveScenariosCollection, scenario.ID)
		if err := writeDetectiveDocument(ctx, tx, r, doc, space, project, models4datatug.DetectiveScenariosCollection, scenario.ID, 1, scenario, at); err != nil {
			return err
		}
	}
	return nil
}
