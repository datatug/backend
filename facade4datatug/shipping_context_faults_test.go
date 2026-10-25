package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"testing"
)

func TestShippingPinnedCaptureRequiresEveryCurrentNativeRecord(t *testing.T) {
	for _, collection := range []string{sessioncontext.Sessions, sessioncontext.ContextSets, sessioncontext.Entries, sessioncontext.Revisions, sessioncontext.Bags, models4datatug.DetectiveCasesCollection} {
		t.Run(collection, func(t *testing.T) {
			s, a, request, _, _ := shippingEvidenceFixture(t)
			ctx := context.Background()
			before, err := s.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
			assetAssert.NoError(t, err)
			base := s.project.db
			seen := 0
			s.project.db = shippingReadFaultDB{DB: base, collection: collection, nth: 1, seen: &seen}
			response, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.Error(t, err)
			if seen == 0 || response.Result.Execution != nil {
				t.Fatal("native capture failed open")
			}
			s.project.db = base
			after, err := s.IncidentEvents(ctx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence.IncidentRef, 0, 100)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before, after)
		})
	}
}

func TestShippingCaptureRejectsChangedNativeSelectedState(t *testing.T) {
	for _, mode := range []string{"disabled-set", "changed-slot", "wrong-bag-scope", "wrong-revision-subject"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			authority, err := s.prepareShippingContext(ctx, "actor", a.SpaceID, a.ProjectID, request.Evidence)
			assetAssert.NoError(t, err)
			var pin *models4datatug.ShippingSourcePin
			err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				access, e := s.detectiveExecutionAccess(ctx, tx, "actor", a.SpaceID, a.ProjectID)
				if e != nil {
					return e
				}
				pin, e = s.shippingSourceInTx(ctx, tx, a.SpaceID, a.ProjectID, "demo", access, nil)
				return e
			})
			assetAssert.NoError(t, err)
			err = authority.repo.Transact(ctx, func(tx sessioncontext.Transaction) error {
				switch mode {
				case "disabled-set", "changed-slot":
					var set sessioncontext.AppliedContextSet
					version, e := tx.Load(ctx, sessioncontext.ContextSets, request.Evidence.Context.ExpectedContextSetID, &set)
					if e != nil {
						return e
					}
					if mode == "disabled-set" {
						set.Enabled = false
					} else {
						set.Slots[0].BagVersion++
					}
					return tx.Save(ctx, sessioncontext.ContextSets, set.ID, set, version, "actor", set.SessionID)
				case "wrong-bag-scope":
					bagID := authority.snapshot.ContextSet.Slots[0].BagID
					var bag sessioncontext.Bag
					version, e := tx.Load(ctx, sessioncontext.Bags, bagID, &bag)
					if e != nil {
						return e
					}
					bag.Scope.IdentityDomain = "other"
					return tx.Save(ctx, sessioncontext.Bags, bag.ID, bag, version, "actor", bag.SessionID)
				default:
					id := request.Evidence.Context.Bindings[0].RevisionID
					var revision sessioncontext.EntryRevision
					version, e := tx.Load(ctx, sessioncontext.Revisions, id, &revision)
					if e != nil {
						return e
					}
					revision.Subject.ModelRevision = "other"
					return tx.Save(ctx, sessioncontext.Revisions, id, revision, version, "actor", request.Evidence.Context.SessionID)
				}
			})
			assetAssert.NoError(t, err)
			err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				_, e := s.captureShippingManifest(ctx, tx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence, authority, pin, request.Inputs)
				return e
			})
			assetAssert.Error(t, err)
		})
	}
}

func TestShippingFinalizationRechecksCurrentPublicationAndNativeSelection(t *testing.T) {
	for _, mode := range []string{"publication", "selected-context"} {
		t.Run(mode, func(t *testing.T) {
			s, a, request, core, principal := shippingEvidenceFixtureWithCase(t, false)
			ctx := context.Background()
			base := s.project.db
			calls := 0
			s.project.db = shippingFaultDB{DB: base, before: func() {
				calls++
				if calls != 2 {
					return
				}
				s.project.db = base
				if mode == "publication" {
					_, err := s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "revoke-during-execution", ExpectedRevision: 1, Enabled: false})
					assetAssert.NoError(t, err)
				} else {
					snapshot, err := core.GetSnapshot(ctx, principal, request.Evidence.Context.SessionID)
					assetAssert.NoError(t, err)
					enabled := false
					_, err = core.Execute(ctx, principal, sessioncontext.Command{OpID: "disable-during-execution", Action: "applyContext", SessionID: snapshot.Session.ID, BagID: snapshot.ContextSet.Slots[0].BagID, ExpectedVersion: snapshot.Session.Version, ExpectedBagVersion: snapshot.ContextSet.Slots[0].BagVersion, ExpectedContextSetID: snapshot.ContextSet.ID, ExpectedSlotVersion: snapshot.ContextSet.Slots[0].Version, Scope: &request.Evidence.Context.Scope, Enabled: &enabled, Selection: snapshot.ContextSet.Slots[0].Entries})
					assetAssert.NoError(t, err)
				}
			}}
			result, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.Error(t, err)
			if calls != 2 || result.Result.Execution != nil {
				t.Fatal("finalization did not refuse stale accepted authority")
			}
			s.project.db = base
			receipt, _ := models4datatug.NewDetectiveReceiptRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
			_ = base.Get(ctx, receipt)
			if receipt.Exists() {
				t.Fatal("revoked finalization published success")
			}
		})
	}
}

func TestShippingContextConfigurationAndMetadataRejectAbsentAuthority(t *testing.T) {
	var absent *DetectiveService
	assetAssert.ErrorIs(t, absent.ConfigureShippingSessionContext(nil), ErrDetectiveUnavailable)
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	assetAssert.ErrorIs(t, s.ConfigureShippingSessionContext(nil), ErrDetectiveUnavailable)
	other := &DetectiveService{}
	assetAssert.ErrorIs(t, other.ConfigureShippingSessionContext(s.shippingSessions), ErrDetectiveUnavailable)
	_, _, err := s.ShippingContextScope(context.Background(), "", a.SpaceID, a.ProjectID, "demo")
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	assetAssert.ErrorIs(t, s.AuthorizeShippingSessionScope(context.Background(), "actor", a.SpaceID, a.ProjectID, sessioncontext.Scope{}), ErrDetectiveInvalid)
	_, _, err = s.ShippingContextScope(context.Background(), "stranger", a.SpaceID, a.ProjectID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Error(t, s.AuthorizeShippingSessionScope(context.Background(), "stranger", a.SpaceID, a.ProjectID, request.Evidence.Context.Scope))
	scope := request.Evidence.Context.Scope
	scope.IdentityDomain = "unpublished-generation"
	assetAssert.ErrorIs(t, s.AuthorizeShippingSessionScope(context.Background(), "actor", a.SpaceID, a.ProjectID, scope), ErrDetectiveUnauthorized)
}

func TestShippingCaptureCannotUseMissingServerAuthorityOrCallerOrder(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	ctx := context.Background()
	authority, err := s.prepareShippingContext(ctx, "actor", a.SpaceID, a.ProjectID, request.Evidence)
	assetAssert.NoError(t, err)
	var pin *models4datatug.ShippingSourcePin
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := s.detectiveExecutionAccess(ctx, tx, "actor", a.SpaceID, a.ProjectID)
		if e != nil {
			return e
		}
		pin, e = s.shippingSourceInTx(ctx, tx, a.SpaceID, a.ProjectID, "demo", access, nil)
		return e
	})
	assetAssert.NoError(t, err)
	for _, auth := range []*shippingContextAuthority{nil, authority} {
		suppliedPin := pin
		if auth != nil {
			suppliedPin = nil
		}
		_, err = s.captureShippingManifest(ctx, nil, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence, auth, suppliedPin, request.Inputs)
		assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	}
	_, err = s.captureShippingManifest(ctx, nil, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence, authority, pin, request.Inputs)
	assetAssert.Error(t, err)
	wrong := apicontract.NewIntegerValue("11062")
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := s.captureShippingManifest(ctx, tx, "actor", a.SpaceID, a.ProjectID, "demo", request.Evidence, authority, pin, map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(wrong)})
		return e
	})
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
}

func TestShippingCaseProgressRefusesNewMismatchedAdmissionButKeepsHistoricalEvidence(t *testing.T) {
	for _, mode := range []string{"closed", "different-order"} {
		t.Run(mode, func(t *testing.T) {
			s, a, request, _, _ := shippingEvidenceFixture(t)
			ctx := context.Background()
			produced, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.NoError(t, err)
			var selected detective.Case
			err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveCasesCollection, request.Evidence.CaseID, &selected)
			})
			assetAssert.NoError(t, err)
			if mode == "closed" {
				selected.Status = "closed"
				selected.ClosureReason = "Historical case completed"
			} else {
				value := apicontract.NewIntegerValue("11062")
				selected.Context = map[string]detective.InputValue{"order_id": {Scalar: &value}}
			}
			_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "case-progress", IfMatch: selected.Version, ActionRequest: detective.ActionRequest{Type: "update-case", Project: a.ProjectID, Case: &selected}})
			assetAssert.NoError(t, err)
			request.OperationID = "new-after-case-progress"
			_, err = s.RunSavedQuery(ctx, "actor", request)
			assetAssert.Error(t, err)
			historical, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *produced.Result.Execution)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, produced.Result, historical.Result)
		})
	}
}

func TestShippingSelectedOrderRequiresActualIncidentContext(t *testing.T) {
	for _, mode := range []string{"missing-order", "different-order", "corrupt-projection-scope"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
			if mode == "corrupt-projection-scope" {
				ref, e := incidents.ParseIncidentRef(request.Evidence.IncidentRef)
				assetAssert.NoError(t, e)
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID)
					if e != nil {
						return e
					}
					var projection incidents.Incident
					if e = strictAssetDecode(doc.Payload, &projection); e != nil {
						return e
					}
					projection.CanonicalContext.Facts[0].Scope = nil
					doc.Payload, e = detectiveJSON(projection)
					if e != nil {
						return e
					}
					return tx.Set(ctx, r)
				}))
			} else {
				var values map[string]detective.InputValue
				if mode == "different-order" {
					other := apicontract.NewIntegerValue("11062")
					values = map[string]detective.InputValue{"order_id": {Scalar: &other}}
				}
				created, err := s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "another-native-incident", Type: "create", Title: "Another request", Context: values})
				assetAssert.NoError(t, err)
				request.Evidence.IncidentRef = created.Incident.Ref.String()
			}
			request.OperationID = "wrong-native-incident"
			_, err := s.RunSavedQuery(ctx, "actor", request)
			assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
			acceptance, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
			_ = s.project.db.Get(ctx, acceptance)
			if acceptance.Exists() {
				t.Fatal("mismatched native Incident created accepted evidence")
			}
		})
	}
}

func TestShippingCannotAdmitUnselectedNativeEntryWithSameTypedOrder(t *testing.T) {
	ctx := context.Background()
	s, a, request, core, principal := shippingEvidenceFixtureWithCase(t, false)
	snapshot, err := core.GetSnapshot(ctx, principal, request.Evidence.Context.SessionID)
	assetAssert.NoError(t, err)
	_, subject, err := s.ShippingContextScope(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	order := apicontract.NewIntegerValue("11045")
	_, err = core.Execute(ctx, principal, sessioncontext.Command{OpID: "put-unselected-order", Action: "putEntry", SessionID: snapshot.Session.ID, BagID: snapshot.Bags[0].ID, EntryID: "unselected-order", RevisionID: "unselected-order-r1", ExpectedVersion: snapshot.Session.Version, ExpectedBagVersion: snapshot.Bags[0].Version, Scope: &request.Evidence.Context.Scope, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &order}})
	assetAssert.NoError(t, err)
	snapshot, err = core.GetSnapshot(ctx, principal, snapshot.Session.ID)
	assetAssert.NoError(t, err)
	enabled := true
	_, err = core.Execute(ctx, principal, sessioncontext.Command{OpID: "reapply-selected-original", Action: "applyContext", SessionID: snapshot.Session.ID, BagID: snapshot.Bags[0].ID, ExpectedVersion: snapshot.Session.Version, ExpectedBagVersion: snapshot.Bags[0].Version, ExpectedContextSetID: snapshot.ContextSet.ID, ExpectedSlotVersion: snapshot.ContextSet.Slots[0].Version, Scope: &request.Evidence.Context.Scope, Enabled: &enabled, Selection: []sessioncontext.EntryRef{{EntryID: "shipping-order", RevisionID: "shipping-order-r1"}}})
	assetAssert.NoError(t, err)
	snapshot, err = core.GetSnapshot(ctx, principal, snapshot.Session.ID)
	assetAssert.NoError(t, err)
	request.Evidence.Context.ExpectedSessionVersion = snapshot.Session.Version
	request.Evidence.Context.ExpectedContextSetID = snapshot.ContextSet.ID
	request.Evidence.Context.Bindings[0] = models4datatug.ShippingEvidenceBinding{InputName: "order_id", EntryID: "unselected-order", RevisionID: "unselected-order-r1"}
	_, err = s.RunSavedQuery(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
}

func TestShippingNativeContextHostAuthorityIsRequired(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	_, err := s.prepareShippingContext(ctx, "actor", a.SpaceID, "invalid/project", request.Evidence)
	assetAssert.Error(t, err)
	options := s.shippingSessions.options
	options.ActiveAccount = func(context.Context, string) error { return sessioncontext.ErrForbidden }
	host, err := NewHostedSessionDetectiveService(options)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigureShippingSessionContext(host))
	_, err = s.prepareShippingContext(ctx, "actor", a.SpaceID, a.ProjectID, request.Evidence)
	assetAssert.Error(t, err)
}

func TestShippingPinnedEvidenceRequiresConfiguredNativeIncidentStore(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	s.incidentStore = nil
	_, err := s.RunSavedQuery(context.Background(), "actor", request)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	acceptance, _ := models4datatug.NewDetectiveQueryAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", request.OperationID)
	_ = s.project.db.Get(context.Background(), acceptance)
	if acceptance.Exists() {
		t.Fatal("unconfigured Incident store admitted attached evidence")
	}
}
