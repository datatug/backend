package api4datatug_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestResolveActualRegisteredHTTPNativeJourney(t *testing.T) {
	testShippingNativeContextSelection(t, func(ctx context.Context, service *facade4datatug.DetectiveService, ref models4datatug.SharedProjectRef, evidence *models4datatug.ShippingEvidenceRequest, handlers map[string]http.HandlerFunc) {
		call := func(method, path string, input any) (json.RawMessage, *httptest.ResponseRecorder) {
			t.Helper()
			var raw []byte
			if input != nil {
				var err error
				raw, err = json.Marshal(input)
				if err != nil {
					t.Fatal(err)
				}
			}
			request := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer verified")
			response := httptest.NewRecorder()
			h := handlers[method+" "+strings.Split(path, "?")[0]]
			if h == nil {
				t.Fatal("unregistered route", path)
			}
			h(response, request)
			if response.Code != 200 {
				t.Fatalf("actual %s %d %s", path, response.Code, response.Body)
			}
			return append(json.RawMessage(nil), response.Body.Bytes()...), response
		}
		component, err := service.ReadShippingComponent(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, models4datatug.ShippingSourceID, "demo")
		if err != nil {
			t.Fatal(err)
		}
		call("POST", "/v0/datatug/shipping/component", models4datatug.ShippingComponentInstallRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "demo", OperationID: "http-resolve-component", ComponentID: component.Available.ComponentID, Version: component.Available.Version, ComponentDigest: component.Available.Digest})
		order := apicontract.NewIntegerValue("11045")
		baseline := facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "http-resolve-baseline", Evidence: evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: ref.ProjectID, Environment: "demo", CheckID: "shipping-request-received", Inputs: map[string]detective.InputValue{"order_id": {Scalar: &order}}}}
		baselineRaw, _ := call("POST", "/v0/datatug/detective/action", baseline)
		var baselineResult facade4datatug.HostedDetectiveResponse
		if json.Unmarshal(baselineRaw, &baselineResult) != nil || baselineResult.Run == nil || baselineResult.Run.Outcome != "pass" {
			t.Fatal("real baseline did not pass")
		}
		caseRaw, _ := call("POST", "/v0/datatug/detective/incident_action", facade4datatug.HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: "http-resolve-start-case", Type: "start-case", IncidentRef: evidence.IncidentRef, Case: &detective.Case{ID: "carrier-case", Title: "Investigate carrier assignment"}})
		var started facade4datatug.HostedIncidentResponse
		if json.Unmarshal(caseRaw, &started) != nil || started.Case == nil {
			t.Fatal("real Case absent")
		}
		evidence.CaseID = started.Case.ID
		one := apicontract.NewIntegerValue("1")
		check := detective.Check{ID: "carrier-assignment", Title: "Carrier assignment", Inputs: []detective.Input{{Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "assignment", Kind: "query", QueryID: "shipping/assignment-outcome", Bindings: []detective.Binding{{Input: "order_id", FromInput: "order_id"}}, Validators: []detective.Validator{{ID: "accepted", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}}}
		call("POST", "/v0/datatug/detective/action", facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "http-resolve-save-check", ActionRequest: detective.ActionRequest{Type: "save-check", Project: ref.ProjectID, Check: &check}})
		view, err := service.ProjectIncident(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo", evidence.IncidentRef)
		if err != nil {
			t.Fatal(err)
		}
		seq := view.Incident.LastSeq
		draftRaw, _ := call("POST", "/v0/datatug/detective/incident_action", facade4datatug.HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: "http-resolve-draft", Type: "criterion-draft", IncidentRef: evidence.IncidentRef, ExpectedSeq: &seq, Criterion: &facade4datatug.HostedCriterionDraft{Version: 1, CheckID: check.ID, MaxAgeSeconds: 3600}, Evidence: evidence})
		var draft facade4datatug.HostedIncidentResponse
		if json.Unmarshal(draftRaw, &draft) != nil || draft.Event == nil {
			t.Fatal("draft missing")
		}
		seq = draft.Event.Seq
		finalRaw, _ := call("POST", "/v0/datatug/detective/incident_action", facade4datatug.HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: "http-resolve-finalize", Type: "criterion-finalize", IncidentRef: evidence.IncidentRef, ExpectedSeq: &seq, CriterionVersion: 1})
		var finalized facade4datatug.HostedIncidentResponse
		if json.Unmarshal(finalRaw, &finalized) != nil || finalized.Incident.ResolutionCriterion == nil {
			t.Fatal("finalized criterion absent")
		}
		execute := func(operation, outcome string) json.RawMessage {
			t.Helper()
			raw, _ := call("POST", "/v0/datatug/detective/action", facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: operation, Evidence: evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: ref.ProjectID, CheckID: check.ID, CaseID: evidence.CaseID, Environment: "demo", Inputs: map[string]detective.InputValue{"order_id": {Scalar: &order}}}})
			var result facade4datatug.HostedDetectiveResponse
			if json.Unmarshal(raw, &result) != nil || result.Run == nil || result.Run.Outcome != outcome {
				t.Fatal("real executed outcome mismatch", operation)
			}
			return raw
		}
		red := execute("http-resolve-red", "fail")
		meta, _, err := service.ReadShippingRevision(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, models4datatug.ShippingSourceID, nil)
		if err != nil {
			t.Fatal(err)
		}
		correctedRaw, _ := call("POST", "/v0/datatug/shipping/action", models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "http-resolve-correct", Action: "correct", Expected: &meta.ShippingPointer})
		var corrected models4datatug.ShippingActionResponse
		if json.Unmarshal(correctedRaw, &corrected) != nil {
			t.Fatal("correction absent")
		}
		stillRed := execute("http-resolve-corrected-red", "fail")
		call("POST", "/v0/datatug/shipping/action", models4datatug.ShippingAction{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "http-resolve-replay", Action: "replay", Expected: &corrected.Current, OrderID: 11045})
		green := execute("http-resolve-green", "pass")
		var greenResponse facade4datatug.HostedDetectiveResponse
		if json.Unmarshal(green, &greenResponse) != nil || greenResponse.Run == nil {
			t.Fatal("green absent")
		}
		query := url.Values{"storage": {"firestore"}, "spaceID": {ref.SpaceID}, "project": {ref.ProjectID}, "environment": {"demo"}}
		discovered, _ := call("GET", "/v0/datatug/shipping/source-operations?"+query.Encode(), nil)
		var discovery facade4datatug.ShippingSourceOperationsResponse
		if json.Unmarshal(discovered, &discovery) != nil {
			t.Fatal("discovery invalid")
		}
		var recovery *incidents.SourceOperationRef
		for _, op := range discovery.Operations {
			if op.Reference.OperationID == "http-resolve-replay" {
				value := op.Reference
				recovery = &value
			}
		}
		if recovery == nil {
			t.Fatal("actual replay receipt not discoverable")
		}
		view, err = service.ProjectIncident(ctx, projectActorTestID, ref.SpaceID, ref.ProjectID, "demo", evidence.IncidentRef)
		if err != nil {
			t.Fatal(err)
		}
		seq = view.Incident.LastSeq
		runRef := incidents.CheckRunRef{StoreID: "firestore", ProjectID: ref.ProjectID, Environment: "demo", CheckID: greenResponse.Run.CheckID, CheckVersion: uint64(greenResponse.Run.Definition.Version), RunID: greenResponse.Run.ID}
		var greenOpen, beforeResolve, recoveryOpen, redOpen, stillRedOpen, stateBeforeResolve, beforeResolveEvents, afterResolve, afterResolveEvents json.RawMessage
		if os.Getenv("DATATUG_RESOLVE_HTTP_FIXTURE") != "" {
			checkQuery := maps.Clone(query)
			checkQuery.Set("checkId", runRef.CheckID)
			checkQuery.Set("checkVersion", strconv.FormatUint(runRef.CheckVersion, 10))
			checkQuery.Set("runId", runRef.RunID)
			greenOpen, _ = call("GET", "/v0/datatug/shipping/check-run?"+checkQuery.Encode(), nil)
			var opened facade4datatug.ShippingCheckRunOpenResponse
			if json.Unmarshal(greenOpen, &opened) != nil || opened.Run.ID != runRef.RunID || opened.Run.CheckID != runRef.CheckID || opened.Run.Outcome != "pass" || len(opened.Results) == 0 || opened.SourcePin.Revision.SHA256 == "" {
				t.Fatal("actual retained green Check absent")
			}
			recoveryOpen, _ = call("POST", "/v0/datatug/shipping/source-operation/open", facade4datatug.ShippingSourceOperationOpenRequest{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Environment: "demo", Reference: *recovery})
			var openedRecovery facade4datatug.ShippingSourceOperationOpenResponse
			if json.Unmarshal(recoveryOpen, &openedRecovery) != nil || !reflect.DeepEqual(openedRecovery.Reference, *recovery) || openedRecovery.Receipt.OperationID != recovery.OperationID || openedRecovery.Receipt.ActorID != recovery.ReceiptActorID || openedRecovery.Receipt.RequestSHA256 != recovery.RequestSHA256 || openedRecovery.Receipt.Revision.Generation != recovery.Result.Generation || openedRecovery.Receipt.Revision.Revision != recovery.Result.Revision || openedRecovery.Receipt.Revision.SHA256 != recovery.Result.SHA256 {
				t.Fatal("actual same-actor recovery receipt absent")
			}
			openHistorical := func(raw json.RawMessage) json.RawMessage {
				t.Helper()
				var action facade4datatug.HostedDetectiveResponse
				if json.Unmarshal(raw, &action) != nil || action.Run == nil {
					t.Fatal("actual historical Check absent")
				}
				q := maps.Clone(query)
				q.Set("checkId", action.Run.CheckID)
				q.Set("checkVersion", strconv.FormatInt(int64(action.Run.Definition.Version), 10))
				q.Set("runId", action.Run.ID)
				openedRaw, _ := call("GET", "/v0/datatug/shipping/check-run?"+q.Encode(), nil)
				var historical facade4datatug.ShippingCheckRunOpenResponse
				if json.Unmarshal(openedRaw, &historical) != nil || historical.Run.ID != action.Run.ID || historical.Run.Outcome != "fail" || len(historical.Results) == 0 {
					t.Fatal("actual retained failing Check absent")
				}
				return openedRaw
			}
			redOpen, stillRedOpen = openHistorical(red), openHistorical(stillRed)
			stateQuery := maps.Clone(query)
			stateQuery.Del("environment")
			stateBeforeResolve, _ = call("GET", "/v0/datatug/detective/state?"+stateQuery.Encode(), nil)
			var state detective.State
			if json.Unmarshal(stateBeforeResolve, &state) != nil || len(state.Runs) < 3 {
				t.Fatal("actual Check discovery absent")
			}
			incidentQuery := maps.Clone(query)
			incidentQuery.Set("incidentRef", evidence.IncidentRef)
			beforeResolve, _ = call("GET", "/v0/datatug/detective/incident?"+incidentQuery.Encode(), nil)
			beforeResolveEvents, _ = call("GET", "/v0/datatug/detective/incident_events?"+incidentQuery.Encode(), nil)
			var beforeEvents facade4datatug.HostedIncidentEvents
			if json.Unmarshal(beforeResolveEvents, &beforeEvents) != nil || beforeEvents.HasMore || beforeEvents.NextAfterSeq != seq {
				t.Fatal("actual pre-Resolve history absent or partial")
			}
			var before facade4datatug.HostedProjectIncident
			if json.Unmarshal(beforeResolve, &before) != nil || before.Incident.LastSeq != seq || before.Incident.ResolutionCriterion == nil || before.Incident.Resolution != nil {
				t.Fatal("actual pre-Resolve Incident absent")
			}
		}
		request := facade4datatug.HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", OperationID: "http-human-resolve", Type: "resolve", IncidentRef: evidence.IncidentRef, ExpectedSeq: &seq, CriterionVersion: finalized.Incident.ResolutionCriterion.Version, Run: &runRef, Recovery: recovery, HumanNote: "Replayed the request after correcting the carrier route, then verified the accepted assignment."}
		success, response := call("POST", "/v0/datatug/detective/incident_action", request)
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("resolution cached")
		}
		var resolved facade4datatug.HostedIncidentResponse
		if json.Unmarshal(success, &resolved) != nil || resolved.Event == nil || resolved.Event.Type != incidents.EventIncidentResolved || resolved.Incident.Resolution == nil || resolved.Incident.Status != incidents.StatusResolved {
			t.Fatal("actual public resolved projection absent")
		}
		retry, _ := call("POST", "/v0/datatug/detective/incident_action", request)
		var retried facade4datatug.HostedIncidentResponse
		if json.Unmarshal(retry, &retried) != nil || !retried.Replayed || retried.Event.ID != resolved.Event.ID {
			t.Fatal("exact HTTP retry duplicated resolution")
		}
		if path := os.Getenv("DATATUG_RESOLVE_HTTP_FIXTURE"); path != "" {
			incidentQuery := maps.Clone(query)
			incidentQuery.Set("incidentRef", evidence.IncidentRef)
			afterResolve, _ = call("GET", "/v0/datatug/detective/incident?"+incidentQuery.Encode(), nil)
			afterResolveEvents, _ = call("GET", "/v0/datatug/detective/incident_events?"+incidentQuery.Encode(), nil)
			var after facade4datatug.HostedProjectIncident
			var afterEvents facade4datatug.HostedIncidentEvents
			if json.Unmarshal(afterResolve, &after) != nil || !reflect.DeepEqual(after.Incident.Resolution, resolved.Incident.Resolution) || after.Incident.Status != incidents.StatusResolved || json.Unmarshal(afterResolveEvents, &afterEvents) != nil || afterEvents.HasMore || len(afterEvents.Events) == 0 || afterEvents.Events[len(afterEvents.Events)-1].ID != resolved.Event.ID {
				t.Fatal("actual cold resolved projection/history absent")
			}
			requestRaw, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			fixture, err := json.MarshalIndent(struct {
				Request             json.RawMessage `json:"request"`
				Success             json.RawMessage `json:"success"`
				Retry               json.RawMessage `json:"retry"`
				Baseline            json.RawMessage `json:"baseline"`
				Red                 json.RawMessage `json:"red"`
				StillRed            json.RawMessage `json:"stillRed"`
				Green               json.RawMessage `json:"green"`
				Discovery           json.RawMessage `json:"discovery"`
				GreenOpen           json.RawMessage `json:"greenOpen"`
				BeforeResolve       json.RawMessage `json:"beforeResolve"`
				RecoveryOpen        json.RawMessage `json:"recoveryOpen"`
				RedOpen             json.RawMessage `json:"redOpen"`
				StillRedOpen        json.RawMessage `json:"stillRedOpen"`
				StateBeforeResolve  json.RawMessage `json:"stateBeforeResolve"`
				BeforeResolveEvents json.RawMessage `json:"beforeResolveEvents"`
				AfterResolve        json.RawMessage `json:"afterResolve"`
				AfterResolveEvents  json.RawMessage `json:"afterResolveEvents"`
			}{requestRaw, success, retry, baselineRaw, red, stillRed, green, discovered, greenOpen, beforeResolve, recoveryOpen, redOpen, stillRedOpen, stateBeforeResolve, beforeResolveEvents, afterResolve, afterResolveEvents}, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, append(fixture, '\n'), 0600); err != nil {
				t.Fatal(err)
			}
		}
	})
}
