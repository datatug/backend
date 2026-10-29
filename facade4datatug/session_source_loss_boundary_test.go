package facade4datatug

import (
	"github.com/dal-go/record"
	models4datatug "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"testing"
)

func TestNativeSessionSourcePublicationRevokedAfterPinDeniesAcceptance(t *testing.T) {
	f := newHostedSessionFixture(t)
	s := f.detective
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	a := models4datatug.ShippingAction{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "native-shipping-init", Action: "initialize"}
	_, err := s.ShippingAction(f.ctx, "actor", a)
	assetAssert.NoError(t, err)
	{
		_, err = s.PublishShippingSource(f.ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "native-shipping-publication", Enabled: true})
		assetAssert.NoError(t, err)
	}
	q := shippingSQLDefinition("SELECT @invoice_id AS n")
	q.FolderPath = "detective"
	q.ID = "native-shipping"
	q.Parameters = datatug.Parameters{{ID: "invoice_id", Type: "integer", IsRequired: true}}
	shippingSaveTestQuery(t, s, a, q)
	one := apicontract.NewIntegerValue("1")
	check := detective.Check{ID: "native-shipping-check", Title: "Native shipping source", Inputs: []detective.Input{{Name: "invoice_id", Type: "integer", Cardinality: "scalar", Required: true}}, Steps: []detective.Step{{ID: "read", Kind: "query", QueryID: "detective/native-shipping", Bindings: []detective.Binding{{Input: "invoice_id", FromInput: "invoice_id"}}, Validators: []detective.Validator{{ID: "one", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}}}}}
	_, err = s.Action(f.ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "save-native-shipping-check", ActionRequest: detective.ActionRequest{Type: "save-check", Project: a.ProjectID, Check: &check}})
	assetAssert.NoError(t, err)
	f.request.CheckID = check.ID
	pinHostedOperationWithoutClaim(t, f)
	repo, _, owner, p, e := f.bridge.owner(f.ctx, "actor", f.scope)
	if e != nil {
		t.Fatal(e)
	}
	accepted, e := owner.ResolveOperation(f.ctx, p, f.request.OpID)
	if e != nil {
		t.Fatal(e)
	}
	fence, pinned, _, e := owner.ClaimDispatchOnce(f.ctx, p, accepted.Identity)
	if e != nil {
		t.Fatal(e)
	}
	execution := &sessionNativeExecution{repo: repo, owner: owner, principal: p, fence: fence, pin: pinned}
	_, e = s.PublishShippingSource(f.ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "revoke-after-native-pin", ExpectedRevision: 1, Enabled: false})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Action(f.ctx, "actor", execution.action()); e == nil || f.executor.count() != 0 {
		t.Fatal("revoked current source accepted or executed", f.executor.count(), e)
	}
	r, _ := models4datatug.NewDetectiveRunAcceptanceRecord(f.scope.SpaceID, f.scope.ProjectID, "actor", accepted.Identity.NativeOperationID)
	if e = f.db.Get(f.ctx, r); !record.IsNotFound(e) {
		t.Fatal("source denial persisted native acceptance", e)
	}
}
