package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func hostedDependency(t *testing.T, kind string, value any) datatug.ProjectDefinitionDependency {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return datatug.ProjectDefinitionDependency{Kind: kind, Data: body}
}
func TestHostedLifecycleExternalTugQLRequiresExactSingleCatalogue(t *testing.T) {
	source := map[string]any{"Type": datatug.QueryTypeTugQL, "StructuredBody": true, "Text": "from: {database: external, name: Customer}\nlimit: 20\n"}
	federation := datatug.QueryFederation{OVDBBaseURL: "https://source.example/ovdb", Tables: []datatug.QueryFederationTable{{Database: "external", Name: "Customer"}}}
	for _, mode := range []string{"valid", "malformed", "sql", "unstructured", "oversized", "invalid YAML", "unbounded", "schema", "duplicate table", "different source", "empty catalog"} {
		t.Run(mode, func(t *testing.T) {
			value := map[string]any{}
			for k, v := range source {
				value[k] = v
			}
			f := federation
			f.Tables = append([]datatug.QueryFederationTable(nil), f.Tables...)
			switch mode {
			case "sql":
				value["Type"] = datatug.QueryTypeSQL
			case "unstructured":
				value["StructuredBody"] = false
			case "oversized":
				value["Text"] = strings.Repeat("x", maxHostedQueryBytes+1)
			case "invalid YAML":
				value["Text"] = "["
			case "unbounded":
				value["Text"] = "from: {database: external, name: Customer}\n"
			case "schema":
				f.Tables[0].Schema = "internal"
			case "duplicate table":
				f.Tables = append(f.Tables, f.Tables[0])
			case "different source":
				f.Tables[0].Name = "Other"
			}
			request := hostedDependency(t, "query-source", value)
			if mode == "malformed" {
				request.Data = []byte(`{"unknown":true}`)
			}
			catalog := []datatug.QueryFederation{f}
			if mode == "empty catalog" {
				catalog = nil
			}
			if known := proveExternalTugQL(request, catalog); known != (mode == "valid") {
				t.Fatal("unproven physical source admitted", mode, known)
			}
		})
	}
}
func TestHostedLifecycleExternalFederationChecksOwningProviderAndBounds(t *testing.T) {
	f := newHostedLifecycleFixture(t)
	scope := f.scope
	federation := datatug.QueryFederation{OVDBBaseURL: "https://source.example/ovdb", Tables: []datatug.QueryFederationTable{{Database: "external", Name: "Customer"}}}
	request := hostedDependency(t, "federation", federation)
	if known, err := f.services.Project.hostedLifecycle.proveExternalFederation(context.Background(), nil, scope, request); err != nil || known {
		t.Fatal("missing owning source provider admitted", known, err)
	}
	for _, mode := range []string{"valid", "malformed federation", "provider failure", "too many environments", "wrong scope", "duplicate environment", "invalid source", "too many sources", "source bytes", "canceled", "unmatched"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			source := HostedProjectSourceBinding{Origin: federation.OVDBBaseURL, Database: "external", Collection: "Customer"}
			bindings := []HostedProjectEnvironmentBinding{{SpaceID: scope.SpaceID, ProjectID: scope.Project, Name: "prod", Sources: []HostedProjectSourceBinding{source}}}
			switch mode {
			case "too many environments":
				bindings = make([]HostedProjectEnvironmentBinding, 101)
			case "wrong scope":
				bindings[0].SpaceID = "other"
			case "duplicate environment":
				bindings = append(bindings, bindings[0])
			case "invalid source":
				bindings[0].Sources[0].Origin = "file:///local"
			case "too many sources":
				bindings[0].Sources = make([]HostedProjectSourceBinding, 101)
			case "source bytes":
				bindings[0].Sources[0].Database = strings.Repeat("x", 16<<20)
			case "unmatched":
				bindings[0].Sources[0].Collection = "Other"
			case "canceled":
				cancel()
			}
			provider := mockHostedProjectEnvironmentProvider{fn: func(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error) {
				if mode == "provider failure" {
					return nil, errUsageReader
				}
				return bindings, nil
			}}
			p := &hostedProjectLifecycleInventory{detective: &DetectiveService{paidEnvironments: provider}}
			req := request
			if mode == "malformed federation" {
				req.Data = []byte(`{"tables":null}`)
			}
			known, err := p.proveExternalFederation(ctx, nil, scope, req)
			switch mode {
			case "valid":
				if err != nil || !known {
					t.Fatal("exact source binding rejected", known, err)
				}
			case "malformed federation", "unmatched":
				if err != nil || known {
					t.Fatal("unresolved source was admitted", known, err)
				}
			default:
				if err == nil || known {
					t.Fatal("invalid provider proof was admitted", known, err)
				}
			}
			if mode == "provider failure" {
				if _, known, err := p.resolveDefinitionReferences(ctx, nil, scope, []datatug.ProjectDefinitionDependency{req}); known || !errors.Is(err, errUsageReader) {
					t.Fatal("provider failure lost in composition", known, err)
				}
			}
		})
	}
}
