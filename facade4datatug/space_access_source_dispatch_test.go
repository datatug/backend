// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"strings"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/stretchr/testify/require"
)

func dispatchTestExecution() HostedSavedQueryExecution {
	return HostedSavedQueryExecution{
		ActorID: "actor", SpaceID: "space", ProjectID: "project", QueryID: "query", Revision: "rev", Environment: "env",
		QueryJSON: []byte(`{"q":1}`),
		Inputs:    map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(apicontract.NewIntegerValue("1"))},
		SourcePin: &models4datatug.ShippingSourcePin{SpaceID: "space", ProjectID: "project", SourceID: "source", Environment: "env", BindingRevision: 1},
		comparison: &models4datatug.ShippingComparisonAdmission{Version: 1, Declaration: datatug.QueryComparison{
			Kind: "pair", PrimaryInput: "order_id", ControlInput: "control_id",
			Projection: datatug.QueryComparisonProjection{
				MemberColumn: "member", ObservationColumn: "observation", LaneColumn: "lane",
				EventColumn: "event", SequenceColumn: "sequence", TimeColumn: "time",
				ClockDomainColumn: "clock_domain", PrecisionColumn: "precision",
				StatusColumn: "status", AnchorColumn: "anchor",
			},
		}, QueryID: "query", QueryRevision: "rev", ManifestRef: "manifest"},
		shippingEvidence: &models4datatug.ShippingEvidenceRequest{Retention: "project-pinned", IncidentRef: "incident", Context: models4datatug.ShippingEvidenceContext{SessionID: "session", ExpectedSessionVersion: 1, ExpectedContextSetID: "context", Scope: sessioncontext.Scope{EnvironmentID: "env", IdentityDomain: "domain"}}},
		shippingManifest: &models4datatug.ShippingAppliedManifest{Ref: "manifest", Version: 1, AuditSHA256: strings.Repeat("a", 64)},
	}
}

func TestSpaceSourceDispatchCaptureAndOutgoingAreIndependent(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service := &DetectiveService{project: project}
	request := dispatchTestExecution()
	outgoing, dispatch, err := service.newSpaceSourceDispatch(request)
	require.NoError(t, err)
	require.NotNil(t, dispatch)
	require.Equal(t, request.QueryJSON, dispatch.capture.QueryJSON)

	outgoing.QueryJSON[0] = '['
	outgoing.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewIntegerValue("2"))
	outgoing.SourcePin.SpaceID = "changed"
	outgoing.comparison.QueryID = "changed"
	outgoing.shippingEvidence.Retention = "changed"
	outgoing.shippingManifest.Ref = "changed"

	require.Equal(t, []byte(`{"q":1}`), dispatch.capture.QueryJSON)
	require.Equal(t, "space", dispatch.capture.SourcePin.SpaceID)
	require.Equal(t, "query", dispatch.capture.comparison.QueryID)
	require.Equal(t, "project-pinned", dispatch.capture.shippingEvidence.Retention)
	require.Equal(t, "manifest", dispatch.capture.shippingManifest.Ref)
	require.Equal(t, []byte(`{"q":1}`), request.QueryJSON, "the outgoing copy must not alias the caller request")
}

func TestSpaceSourceDispatchFenceRejectsChangedRequest(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service := &DetectiveService{project: project}
	outgoing, dispatch, err := service.newSpaceSourceDispatch(dispatchTestExecution())
	require.NoError(t, err)

	changed := outgoing
	changed.QueryJSON = []byte(`{"q":2}`)
	require.ErrorIs(t, dispatch.fence(context.Background(), changed, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveUnauthorized)
	require.ErrorIs(t, dispatch.fence(context.Background(), outgoing, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveConflict,
		"a rejected request still consumes the single-use fence")
}

func TestSpaceSourceDispatchFenceGuards(t *testing.T) {
	var nilDispatch *spaceSourceDispatch
	require.NoError(t, nilDispatch.fence(context.Background(), HostedSavedQueryExecution{}, strings.Repeat("a", 64), []byte("wire")))
	dispatch := &spaceSourceDispatch{}
	require.ErrorIs(t, dispatch.fence(context.Background(), HostedSavedQueryExecution{}, strings.Repeat("a", 64), []byte("wire")), ErrDetectiveUnauthorized)
}
