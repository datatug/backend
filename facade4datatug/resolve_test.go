package facade4datatug

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func resolveJourneyFixture(t *testing.T) (*DetectiveService, models4datatug.ShippingAction, HostedDetectiveAction, HostedIncidentAction, ShippingCheckRunOpenResponse, ShippingCheckRunOpenResponse) {
	t.Helper()
	ctx := context.Background()
	s, a, query, _, _ := shippingEvidenceFixtureWithCase(t, true)
	bundle, err := loadShippingComponent()
	assetAssert.NoError(t, err)
	for _, q := range bundle.queries {
		if q.ID == "assignment-outcome" {
			shippingSaveTestQuery(t, s, a, q)
		}
	}
	check := shippingSaveTestCheck(t, s, a, "resolution-carrier-assignment", "shipping/assignment-outcome")
	current, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", query.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	seq := current.Incident.LastSeq
	draft := HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "resolve-draft", IncidentRef: query.Evidence.IncidentRef, ExpectedSeq: &seq, Type: "criterion-draft", Criterion: &HostedCriterionDraft{Version: 1, CheckID: check.ID, MaxAgeSeconds: 3600}, Evidence: query.Evidence}
	drafted, err := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	finalized, err := s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, drafted.Event.Seq))
	assetAssert.NoError(t, err)
	run := HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "resolve-red", Evidence: query.Evidence, ActionRequest: detective.ActionRequest{Type: "run-check", Project: a.ProjectID, CheckID: check.ID, CaseID: query.Evidence.CaseID, Environment: "demo", Inputs: criterionInputs(query.Inputs)}}
	execute := func(outcome string) ShippingCheckRunOpenResponse {
		t.Helper()
		result, e := s.Action(ctx, "actor", run)
		assetAssert.NoError(t, e)
		if result.Run == nil {
			t.Fatal("real run absent")
		}
		assetAssert.Equal(t, outcome, result.Run.Outcome)
		ref, e := shippingCheckRunRef(a.ProjectID, *result.Run)
		assetAssert.NoError(t, e)
		opened, e := s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", ref)
		assetAssert.NoError(t, e)
		return opened
	}
	red := execute("fail")
	correction := a
	correction.Action = "correct"
	correction.OperationID = "resolve-correction"
	correction.Expected = &red.SourcePin.Revision.ShippingPointer
	corrected, err := s.ShippingAction(ctx, "actor", correction)
	assetAssert.NoError(t, err)
	run.OperationID = "resolve-corrected-still-red"
	stillRed := execute("fail")
	assetAssert.Equal(t, red.Run.Definition, stillRed.Run.Definition)
	replay := a
	replay.OperationID = "resolve-replay"
	replay.Action = "replay"
	replay.Expected = &corrected.Current
	replay.OrderID = 11045
	recovered, err := s.ShippingAction(ctx, "actor", replay)
	assetAssert.NoError(t, err)
	run.OperationID = "resolve-green"
	green := execute("pass")
	assetAssert.Equal(t, red.Run.Definition, green.Run.Definition)
	ref, err := shippingCheckRunRef(a.ProjectID, green.Run)
	assetAssert.NoError(t, err)
	recovery, err := shippingOperationReference(a.SpaceID, a.ProjectID, recovered.Receipt)
	assetAssert.NoError(t, err)
	current, err = s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", query.Evidence.IncidentRef)
	assetAssert.NoError(t, err)
	seq = current.Incident.LastSeq
	request := HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "human-resolve", IncidentRef: draft.IncidentRef, ExpectedSeq: &seq, Type: "resolve", CriterionVersion: finalized.Incident.ResolutionCriterion.Version, Run: &ref, Recovery: &recovery, HumanNote: "Replayed the request after correcting the effective carrier route; verified the accepted assignment."}
	return s, a, run, request, red, green
}
func TestResolveActualSameDefinitionJourneyAtomicAndColdRetry(t *testing.T) {
	s, a, run, request, red, green := resolveJourneyFixture(t)
	ctx := context.Background()
	result, err := s.IncidentAction(ctx, "actor", request)
	assetAssert.NoError(t, err)
	if result.Event == nil || result.Event.Type != incidents.EventIncidentResolved || result.Incident.Status != incidents.StatusResolved || result.Incident.Resolution == nil || result.Incident.Resolution.HumanNote != request.HumanNote || result.Event.Seq != *request.ExpectedSeq+1 {
		t.Fatal("atomic actual resolved view missing", result)
	}
	proof := result.Incident.Resolution.Proof
	assetAssert.Equal(t, green.Run.StartedAt, proof.EvaluatedAt)
	assetAssert.Equal(t, green.Run.Definition.Version, red.Run.Definition.Version)
	cold, err := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, result.Incident.Resolution, cold.Incident.Resolution)
	selected, e := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, e)
	_, core, _, principal, e := s.shippingSessions.owner(ctx, "actor", selected)
	assetAssert.NoError(t, e)
	snapshot, e := core.GetSnapshot(ctx, principal, green.Manifest.Session.ID)
	assetAssert.NoError(t, e)
	_, e = core.Execute(ctx, principal, sessioncontext.Command{Action: "renameSession", OpID: "resolved-bookkeeping", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, Title: "Reviewed after successful resolution"})
	assetAssert.NoError(t, e)
	originalNow := s.now()
	s.now = func() time.Time { return originalNow.Add(2 * time.Hour) }
	ack, err := s.IncidentAction(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, true, ack.Replayed)
	assetAssert.Equal(t, result.Event, ack.Event)
	// A stable reset cannot rewrite historical success or refresh run age.
	meta, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
	assetAssert.NoError(t, err)
	reset := a
	reset.OperationID = "resolve-reset"
	reset.Action = "reset"
	reset.Expected = &meta.ShippingPointer
	_, err = s.ShippingAction(ctx, "actor", reset)
	assetAssert.NoError(t, err)
	ack, err = s.IncidentAction(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, true, ack.Replayed)
	assetAssert.Equal(t, result.Event, ack.Event)
	_, err = s.ReadShippingCheckRun(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *request.Run)
	assetAssert.NoError(t, err)
	_, err = s.OpenShippingSourceOperation(ctx, "actor", ShippingSourceOperationOpenRequest{a.SpaceID, a.ProjectID, "demo", *request.Recovery})
	assetAssert.NoError(t, err)
	changed := request
	changed.HumanNote += " changed"
	denied, err := s.IncidentAction(ctx, "actor", changed)
	if err == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
		t.Fatal("mutated success intent accepted")
	}
	if path := os.Getenv("DATATUG_RESOLVE_FIXTURE"); path != "" {
		raw, e := json.MarshalIndent(struct {
			Request      HostedIncidentAction   `json:"request"`
			Success      HostedIncidentResponse `json:"success"`
			Retry        HostedIncidentResponse `json:"retry"`
			Red          detective.CheckRun     `json:"red"`
			Green        detective.CheckRun     `json:"green"`
			GreenRequest HostedDetectiveAction  `json:"greenRequest"`
		}{request, result, ack, red.Run, green.Run, run}, "", "  ")
		assetAssert.NoError(t, e)
		assetAssert.NoError(t, os.WriteFile(path, append(raw, '\n'), 0600))
	}
}
