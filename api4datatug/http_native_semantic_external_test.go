package api4datatug_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

// Invoked by the actual native HTTP Session/Bag/Apply composition, also reused
// by its owner-controlled SDK harness. No private context or verifier is faked.
func testNativeSemanticActualHTTP(t *testing.T, ctx context.Context, s *facade4datatug.DetectiveService, ref models4datatug.SharedProjectRef, evidence *models4datatug.ShippingEvidenceRequest, handlers map[string]http.HandlerFunc) {
	t.Helper()
	_, err := s.InstallShippingComponent(ctx, projectActorTestID, models4datatug.ShippingComponentInstallRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "http-install-semantic", ComponentID: template4datatug.ShippingComponentID, Version: template4datatug.ShippingComponentVersion, ComponentDigest: template4datatug.ShippingComponentDigest})
	if err != nil {
		t.Fatal(err)
	}
	var lastResponse []byte
	call := func(method, path string, body any, out any) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(method, "/v0/datatug/semantic/"+path, strings.NewReader(string(raw)))
		r.Header.Set("Authorization", "Bearer verified")
		r.Header.Set("Content-Type", "application/json")
		if body != nil && r.ContentLength <= 0 {
			t.Fatal("missing actual positive body")
		}
		key := method + " " + strings.Split(r.URL.Path, "?")[0]
		handler := handlers[key]
		if handler == nil {
			t.Fatal("missing native semantic route")
		}
		w := httptest.NewRecorder()
		handler(w, r)
		lastResponse = append([]byte(nil), w.Body.Bytes()...)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	q := url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}, "environment": {"demo"}, "sourceId": {models4datatug.ShippingSourceID}}
	var schema models4datatug.NativeSemanticSchema
	call("GET", "schema?"+q.Encode(), nil, &schema)
	scope := models4datatug.NativeSemanticScope{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", Evidence: *evidence}
	browse := func(name string) models4datatug.NativeSemanticSelectionRequest {
		var rows models4datatug.NativeSemanticRows
		call("POST", "browse", models4datatug.NativeSemanticBrowseRequest{NativeSemanticScope: scope, SchemaToken: schema.SchemaToken, Collection: name}, &rows)
		if len(rows.Rows) != 1 {
			t.Fatal("missing current-order row")
		}
		return models4datatug.NativeSemanticSelectionRequest{NativeSemanticScope: scope, Selection: models4datatug.NativeSemanticSelection{SchemaToken: schema.SchemaToken, Collection: name, RowToken: rows.Rows[0].RowToken, Column: "request_id"}}
	}
	selected := browse("requests")
	var resolved models4datatug.NativeSemanticResolution
	call("POST", "resolve", selected, &resolved)
	if resolved.Entity != "ShippingRequest" || resolved.Provenance != "declared" {
		t.Fatal("actual physical cell unresolved")
	}
	var related models4datatug.NativeSemanticRelated
	call("POST", "related", selected, &related)
	if len(related.Lookups) != 0 {
		t.Fatal("learned mapping secretly seeded")
	}
	view := browse("current_routes")
	entity, err := s.ReadProjectEntity(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo", "ShippingRequest")
	if err != nil {
		t.Fatal(err)
	}
	var ack dto.SaveEntityResponse
	call("POST", "mappings/add", models4datatug.NativeSemanticMappingRequest{NativeSemanticSelectionRequest: view, OperationID: "http-add-route-view", EntityID: "ShippingRequest", FieldID: "id", IfMatch: entity.Revision}, &ack)
	current, err := s.ReadProjectEntity(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo", "ShippingRequest")
	if err != nil || current.Revision != ack.Revision {
		t.Fatal("canonical Entity reopen failed")
	}
	call("POST", "related", selected, &related)
	if len(related.Lookups) != 1 || related.Lookups[0].Collection != "current_routes" {
		t.Fatal("mapping did not change Core Related")
	}
	var rows models4datatug.NativeSemanticRows
	call("POST", "related/read", models4datatug.NativeSemanticRelatedReadRequest{NativeSemanticSelectionRequest: selected, Lookup: related.Lookups[0]}, &rows)
	if len(rows.Rows) != 1 {
		t.Fatal("broken route disappeared")
	}
	var suggestions models4datatug.NativeSemanticApplicable
	call("POST", "applicable", selected, &suggestions)
	if len(suggestions.Queries) < 8 {
		t.Fatal("query applicability omitted installed catalogue")
	}

	for _, check := range suggestions.Checks {
		if check.Title == "" || len(check.DefinitionDigest) != 64 || check.Revision == "" || check.Ready != (check.Preflight.State == "input-bindable") {
			t.Fatal("missing actual admitted binding preflight")
		}
	}
	if output := os.Getenv("DATATUG_NATIVE_PREFLIGHT_HTTP_FIXTURE"); output != "" {
		if !json.Valid(lastResponse) {
			t.Fatal("missing actual HTTP response fixture")
		}
		if err := os.WriteFile(output, lastResponse, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
