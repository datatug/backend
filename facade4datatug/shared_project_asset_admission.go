package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func strictAssetDecode(body []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return ErrDetectiveInvalid
	}
	if decoder.Decode(new(any)) != io.EOF {
		return ErrDetectiveInvalid
	}
	return nil
}

// admitBoard checks definitions only; it never runs a query or persists rows.
// It is invoked on every read and write/replay in the current transaction.
func (s *DetectiveService) admitBoard(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, board *datatug.Board, access sharedProjectQueryAccess) error {
	if err := requireProjectObjectActive(ctx, tx, space, project, datatug.ProjectObjectRef{Kind: "board", ID: board.ID}); err != nil {
		return err
	}
	if board.Validate() != nil {
		return ErrDetectiveInvalid
	}
	parameters, err := assetParameterDefinitions(board.Parameters)
	if err != nil {
		return err
	}
	queries := map[string]*datatug.QueryDefWithFolderPath{}
	admission := assetBoardAdmission{service: s, ctx: ctx, tx: tx, actor: actor, space: space, project: project, environment: environment, parameters: parameters, queries: queries, access: access}
	for _, row := range board.Rows {
		for _, card := range row.Cards {
			if card.Ref != nil {
				// A reference resolves at view time ("Card not found" when absent), so
				// only its bindings are admitted here: each may name a board parameter.
				for _, binding := range card.Ref.Parameters {
					if _, exists := parameters[binding.BoardParameterID]; binding.BoardParameterID != "" && !exists {
						return ErrDetectiveInvalid
					}
				}
				continue
			}
			err := ErrDetectiveInvalid // a card with neither widget nor ref
			if card.Widget != nil {
				err = admission.visit(*card.Widget, 0)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// admitCard checks a project card's definition only, like admitBoard: scalar
// card parameters bind saved-query parameters, record parameters feed widgets
// that read their rows from a parameter.
func (s *DetectiveService) admitCard(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, card *datatug.Card, access sharedProjectQueryAccess) error {
	if err := requireProjectObjectActive(ctx, tx, space, project, datatug.ProjectObjectRef{Kind: "card", ID: card.ID}); err != nil {
		return err
	}
	if card.Validate() != nil {
		return ErrDetectiveInvalid
	}
	var scalar datatug.Parameters
	records := map[string]bool{}
	for _, p := range card.Parameters {
		switch p.Type {
		case "record", "recordset":
			if p.Lookup != nil || p.DefaultValue != nil || p.IsMultiValue {
				return ErrDetectiveInvalid
			}
			records[p.ID] = p.Type == "record"
		default:
			scalar = append(scalar, p.ParameterDef)
		}
	}
	parameters, err := assetParameterDefinitions(scalar)
	if err != nil {
		return err
	}
	admission := assetBoardAdmission{service: s, ctx: ctx, tx: tx, actor: actor, space: space, project: project, environment: environment, parameters: parameters, queries: map[string]*datatug.QueryDefWithFolderPath{}, access: access, recordParameters: records}
	return admission.visit(*card.Widget, 0)
}

// assetBoardAdmission shares one query cache across recursive widget validation.
type assetBoardAdmission struct {
	service                            *DetectiveService
	ctx                                context.Context
	tx                                 dal.ReadTransaction
	actor, space, project, environment string
	parameters                         map[string]datatug.ParameterDef
	queries                            map[string]*datatug.QueryDefWithFolderPath
	access                             sharedProjectQueryAccess
	// recordParameters are the ids of the card's record and recordset parameters.
	recordParameters map[string]bool
}

func (a assetBoardAdmission) visit(widget datatug.BoardWidget, depth int) error {
	if depth > 32 {
		return ErrDetectiveInvalid
	}
	encoded, err := json.Marshal(widget.Data)
	if err != nil {
		return ErrDetectiveInvalid
	}
	// Project only the common parameter definitions here; the complete widget
	// still passes its kind-specific strict decoder below.
	var base datatug.WidgetBase
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if decoder.Decode(&base) != nil {
		return ErrDetectiveInvalid
	}
	if _, err := assetParameterDefinitions(base.Parameters); err != nil {
		return err
	}
	switch widget.Name {
	case string(datatug.QueryTypeSQL):
		type settings datatug.SQLWidgetSettings
		var value struct {
			datatug.WidgetBase
			SQL    *settings                    `json:"sql"`
			Source *datatug.ParameterRowsSource `json:"source"`
		}
		if strictAssetDecode(encoded, &value) != nil {
			return ErrDetectiveInvalid
		}
		if value.Source != nil {
			// Rows come from a record or recordset parameter of the card, not a query.
			if _, declared := a.recordParameters[value.Source.Parameter]; value.SQL != nil || !declared {
				return ErrDetectiveInvalid
			}
			return nil
		}
		if value.SQL == nil {
			return ErrDetectiveInvalid
		}
		return a.service.admitBoardQuery(a.ctx, a.tx, a.actor, a.space, a.project, a.environment, value.SQL.QueryID, value.SQL.Parameters, a.parameters, a.queries, a.access)
	case "chart":
		var value datatug.ChartWidgetDef
		if strictAssetDecode(encoded, &value) != nil {
			return ErrDetectiveInvalid
		}
		for _, source := range value.Sources {
			if err := a.service.admitBoardQuery(a.ctx, a.tx, a.actor, a.space, a.project, a.environment, source.QueryID, source.Parameters, a.parameters, a.queries, a.access); err != nil {
				return err
			}
		}
	case "tabs":
		var value datatug.TabsWidgetDef
		if strictAssetDecode(encoded, &value) != nil {
			return ErrDetectiveInvalid
		}
		for _, tab := range value.Tabs {
			for _, widget := range tab.Widgets {
				if err := a.visit(widget, depth+1); err != nil {
					return err
				}
			}
			if tab.Widget.Name == "" && tab.Widget.Data == nil {
				continue
			}
			if err := a.visit(tab.Widget, depth+1); err != nil {
				return err
			}
		}
	case "text":
		var value datatug.TextWidgetDef
		if strictAssetDecode(encoded, &value) != nil {
			return ErrDetectiveInvalid
		}
	case "fields":
		var value datatug.FieldsWidgetDef
		if strictAssetDecode(encoded, &value) != nil {
			return ErrDetectiveInvalid
		}
		if value.Source.Parameter != "" {
			if _, exists := a.recordParameters[value.Source.Parameter]; !exists {
				return ErrDetectiveInvalid
			}
			return nil
		}
		return a.service.admitBoardQuery(a.ctx, a.tx, a.actor, a.space, a.project, a.environment, value.Source.QueryID, value.Source.Parameters, a.parameters, a.queries, a.access)
	default:
		return ErrDetectiveInvalid
	}
	return nil
}
func (s *DetectiveService) admitBoardQuery(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment, id string, bindings datatug.WidgetParameterBindings, parameters map[string]datatug.ParameterDef, queries map[string]*datatug.QueryDefWithFolderPath, access sharedProjectQueryAccess) error {
	query := queries[id]
	if query == nil {
		folder, leaf, err := splitDetectiveQueryID(id)
		if err != nil {
			return ErrDetectiveInvalid
		}
		r, q := models4datatug.NewSharedProjectQueryRecord(space, project, folder, leaf)
		if err = tx.Get(ctx, r); err != nil {
			if record.IsNotFound(err) {
				return ErrDetectiveUnauthorized
			}
			return err
		}
		if q.Validate() != nil {
			return ErrDetectiveUnavailable
		}
		if err := requireProjectObjectActive(ctx, tx, space, project, hostedQueryObject(folder, leaf)); err != nil {
			return err
		}
		body, _ := json.Marshal(q.Query)
		if err = s.admitAssetQuerySource(ctx, tx, space, project, environment, body, access); err != nil {
			return err
		}
		query = &q.Query
		queries[id] = query
	}
	schema, err := assetParameterDefinitions(query.Parameters)
	if err != nil {
		return err
	}
	supplied := map[string]bool{}
	for _, binding := range bindings {
		p, exists := schema[binding.ID]
		if !exists || supplied[binding.ID] {
			return ErrDetectiveInvalid
		}
		supplied[binding.ID] = true
		if binding.BoardParameterID != "" {
			bp, exists := parameters[binding.BoardParameterID]
			if !exists || bp.Type != p.Type || bp.IsMultiValue != p.IsMultiValue {
				return ErrDetectiveInvalid
			}
		} else if binding.Value != nil {
			if !assetBindingValue(binding.Value, p) {
				return ErrDetectiveInvalid
			}
		} else if p.IsRequired && p.DefaultValue == nil {
			return ErrDetectiveInvalid
		}
	}
	for _, p := range schema {
		if p.IsRequired && p.DefaultValue == nil && !supplied[p.ID] {
			return ErrDetectiveInvalid
		}
	}
	return nil
}
func assetBindingValue(value any, p datatug.ParameterDef) bool {
	check := func(v any) bool {
		body, err := json.Marshal(v)
		if err != nil {
			return false
		}
		typed, err := hostedTypedValue(body, p.Type)
		return err == nil && (!p.IsRequired || typed.Type != "null")
	}
	if !p.IsMultiValue {
		return check(value)
	}
	values, ok := value.([]any)
	if !ok {
		return false
	}
	for _, v := range values {
		if !check(v) {
			return false
		}
	}
	return true
}

// Demo execution has an executor-owned allowlist, so its permissive legacy
// source helper cannot authorize persisted board references. The host selects
// either actor-proven built-in composition or current environment bindings;
// a paid provider's failure never grants the built-in route.
func (s *DetectiveService) admitAssetQuerySource(ctx context.Context, tx dal.ReadTransaction, space, project, environment string, body []byte, access sharedProjectQueryAccess) error {
	if access.PrivateOwner || access.cloud != nil {
		var query datatug.QueryDefWithFolderPath
		if json.Unmarshal(body, &query) != nil {
			return ErrDetectiveInvalid
		}
		return admitPrivateCloudOwnerQuerySource(query)
	}
	_, shipping, err := shippingQuery(body)
	if err != nil {
		return err
	}
	if shipping {
		_, err := s.admitExecutionSource(ctx, tx, space, project, environment, body, access, nil)
		return err
	}
	if !access.Demo {
		return admittedHostedQuerySource(access, environment, body)
	}
	if access.builtinDemoCatalogue {
		var query datatug.QueryDefWithFolderPath
		if environment != "demo" || access.TemplateCommit != template4datatug.DemoProjectCommit || json.Unmarshal(body, &query) != nil || query.Type != datatug.QueryTypeTugQL || query.ConnectionID != "" {
			return ErrDetectiveUnauthorized
		}
		access.Demo = false
		access.EnvironmentSources = map[string][]HostedProjectSourceBinding{"demo": immutableDemoAssetSources()}
		return admittedHostedQuerySource(access, environment, body)
	}
	if s.paidEnvironments == nil {
		if access.TemplateCommit != template4datatug.DemoProjectCommit {
			return ErrDetectiveUnauthorized
		}
		access.Demo = false
		access.EnvironmentSources = map[string][]HostedProjectSourceBinding{environment: immutableDemoAssetSources()}
		return admittedHostedQuerySource(access, environment, body)
	}
	bindings, err := s.paidEnvironments.ReadProjectEnvironments(ctx, tx, space, project)
	if err != nil {
		return err
	}
	count := 0
	sources := []HostedProjectSourceBinding{}
	for _, binding := range bindings {
		if binding.SpaceID != space || binding.ProjectID != project {
			return ErrDetectiveUnauthorized
		}
		if binding.Name == environment {
			count++
			sources = binding.Sources
		}
	}
	if count != 1 || len(sources) == 0 || len(sources) > 100 {
		return ErrDetectiveUnauthorized
	}
	if err := validateHostedSourceBindings(sources); err != nil {
		return err
	}
	access.Demo = false
	access.EnvironmentSources = map[string][]HostedProjectSourceBinding{environment: sources}
	return admittedHostedQuerySource(access, environment, body)
}

func (s *DetectiveService) assetAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, write bool) (sharedProjectQueryAccess, error) {
	if access, found, err := s.privateCloudOwnerAssetAccess(ctx, tx, actor, space, project, environment, write); found || err != nil {
		return access, err
	}
	access, err := s.detectiveAccess(ctx, tx, actor, space, project, write)
	if err != nil {
		if record.IsNotFound(err) {
			return access, ErrDetectiveUnauthorized
		}
		return access, err
	}
	for _, allowed := range access.Environments {
		if allowed == environment {
			return access, nil
		}
	}
	return sharedProjectQueryAccess{}, ErrDetectiveUnauthorized
}

// immutableDemoAssetSources follows the operator-pinned embedded executor
// catalogue; the public preview is its single admitted Customer collection.
func immutableDemoAssetSources() []HostedProjectSourceBinding {
	sources := []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "chinook", Collection: "Customer"}}
	seen := map[HostedProjectSourceBinding]bool{}
	for _, q := range embeddedDemoQueries() {
		for _, table := range q.Federation.Tables {
			source := HostedProjectSourceBinding{Origin: HostedEmbeddedDemoOrigin, Database: table.Database, Collection: table.Name}
			if !seen[source] {
				sources = append(sources, source)
				seen[source] = true
			}
		}
	}
	return sources
}

// Shared by the existing paid admission and persisted asset references.
func validateHostedSourceBindings(sources []HostedProjectSourceBinding) error {
	seen := make(map[HostedProjectSourceBinding]bool, len(sources))
	for _, source := range sources {
		origin, err := url.Parse(source.Origin)
		if err != nil || origin.Scheme != "https" || origin.Host == "" || origin.User != nil || origin.RawQuery != "" || origin.Fragment != "" || source.Database == "" || source.Collection == "" || seen[source] {
			return ErrDetectiveUnavailable
		}
		seen[source] = true
	}
	return nil
}

// assetParameterDefinitions applies the same closed definition policy at board
// and recursive WidgetBase scopes. A legacy lookup carries inline SQL rather
// than an admitted saved-query identity.
func assetParameterDefinitions(definitions datatug.Parameters) (map[string]datatug.ParameterDef, error) {
	parameters := make(map[string]datatug.ParameterDef, len(definitions))
	for _, p := range definitions {
		if p.Lookup != nil || p.Validate() != nil {
			return nil, ErrDetectiveInvalid
		}
		if _, duplicate := parameters[p.ID]; duplicate {
			return nil, ErrDetectiveInvalid
		}
		switch p.Type {
		case "string", "integer", "number", "boolean", "decimal", "date", "datetime":
		default:
			return nil, ErrDetectiveInvalid
		}
		if p.DefaultValue != nil && !assetBindingValue(p.DefaultValue, p) {
			return nil, ErrDetectiveInvalid
		}
		parameters[p.ID] = p
	}
	return parameters, nil
}
