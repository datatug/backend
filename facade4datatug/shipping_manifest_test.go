package facade4datatug

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

func TestShippingSelectedIdentitySeparatesMutableAuditAndNativeSelection(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixture(t)
	first, err := s.RunSavedQuery(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	opened, err := s.ReadShippingExecution(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
	assetAssert.NoError(t, err)
	original := opened.Manifest
	clone := func() models4datatug.ShippingAppliedManifest {
		body, err := json.Marshal(original)
		assetAssert.NoError(t, err)
		var value models4datatug.ShippingAppliedManifest
		assetAssert.NoError(t, strictAssetDecode(body, &value))
		return value
	}
	for _, tc := range []struct {
		name   string
		stable bool
		mutate func(*models4datatug.ShippingAppliedManifest)
	}{
		{"case-version", true, func(m *models4datatug.ShippingAppliedManifest) { m.CaseVersion++ }},
		{"case-id", true, func(m *models4datatug.ShippingAppliedManifest) { m.CaseID = "other-case" }},
		{"session-version", true, func(m *models4datatug.ShippingAppliedManifest) { m.Session.Version++ }},
		{"whole-context-set", true, func(m *models4datatug.ShippingAppliedManifest) {
			m.Session.ContextSetID = "new-set"
			m.ContextSet.ID = "new-set"
		}},
		{"bag-version", false, func(m *models4datatug.ShippingAppliedManifest) { m.Bag.Version++; m.ContextSet.Slots[0].BagVersion++ }},
		{"clear-version", false, func(m *models4datatug.ShippingAppliedManifest) { m.Bag.ClearVersion++ }},
		{"slot-version", false, func(m *models4datatug.ShippingAppliedManifest) { m.ContextSet.Slots[0].Version++ }},
		{"selected-revision", false, func(m *models4datatug.ShippingAppliedManifest) {
			m.Entries[0].RevisionID = "new-revision"
			m.Bag.Entries[0] = m.Entries[0]
			m.ContextSet.Slots[0].Entries[0] = m.Entries[0]
		}},
		{"generation-domain", false, func(m *models4datatug.ShippingAppliedManifest) {
			m.Scope.IdentityDomain = "new-generation"
			m.Bag.Scope = m.Scope
			m.ContextSet.Slots[0].Scope = m.Scope
		}},
		{"incident", false, func(m *models4datatug.ShippingAppliedManifest) { m.IncidentRef = "INC-999" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := clone()
			tc.mutate(&value)
			_, sealErr := sealShippingManifest(&value)
			assetAssert.NoError(t, sealErr)
			if (value.Ref == original.Ref) != tc.stable {
				t.Fatal("selected identity drift or selection collision")
			}
			assetAssert.NotEqual(t, original.AuditSHA256, value.AuditSHA256)
		})
	}
	for _, mutate := range []func(*models4datatug.ShippingAppliedManifest){
		func(m *models4datatug.ShippingAppliedManifest) { m.ContextSet.Slots = nil },
		func(m *models4datatug.ShippingAppliedManifest) { m.Bag.Entries = nil },
		func(m *models4datatug.ShippingAppliedManifest) {
			m.Inputs["order_id"] = apicontract.ScalarValue(apicontract.NewNumberValue(math.NaN()))
		},
	} {
		value := clone()
		mutate(&value)
		sealed, sealErr := sealShippingManifest(&value)
		assetAssert.Error(t, sealErr)
		if sealed != nil {
			t.Fatal("invalid selection returned a sealed manifest")
		}
	}
	for _, mutate := range []func(*models4datatug.ShippingAppliedManifest){func(m *models4datatug.ShippingAppliedManifest) { m.AuditSHA256 = "bad" }, func(m *models4datatug.ShippingAppliedManifest) { m.Ref = "bad" }, func(m *models4datatug.ShippingAppliedManifest) { m.CaseVersion++ }} {
		value := clone()
		mutate(&value)
		err := s.project.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			return s.authorizeShippingManifestOpen(ctx, tx, a.SpaceID, a.ProjectID, "demo", value)
		})
		assetAssert.ErrorIs(t, err, ErrDetectiveSnapshot)
	}
}
