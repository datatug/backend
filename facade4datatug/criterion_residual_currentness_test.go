package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"reflect"
	"testing"
)

// Decorate only an actual provider representation. Negative inconsistencies
// must be refused; this wrapper never manufactures a successful admission.
type criterionResidualReadTx struct {
	dal.ReadTransaction
	change func(record.Record) error
}

func (tx criterionResidualReadTx) Get(ctx context.Context, r record.Record) error {
	if e := tx.ReadTransaction.Get(ctx, r); e != nil {
		return e
	}
	return tx.change(r)
}

type criterionResidualMount struct {
	sessioncontext.MountedDatabase
	calls int
}

func (m *criterionResidualMount) DB() dal.DB {
	m.calls++
	if m.calls == 4 {
		return nil
	}
	return m.MountedDatabase.DB()
}

func TestResolveResidualNativeCurrentSelectionAndOwnerFailures(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	var capture resolveCapture
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		capture, _, _, e = s.captureResolve(ctx, tx, scope, request)
		return e
	}))
	for _, mode := range []string{"mount-missing", "mount-rebound", "tx-missing", "case-mismatch", "manifest-mismatch"} {
		t.Run(mode, func(t *testing.T) {
			state := criterionCoverageClone(t, capture.State)
			mount := s.shippingSessions.options.Mounted
			defer func() { s.shippingSessions.options.Mounted = mount }()
			if mode == "mount-missing" {
				s.shippingSessions.options.Mounted = nil
			}
			if mode == "mount-rebound" {
				s.shippingSessions.options.Mounted = &criterionResidualMount{MountedDatabase: mount}
			}
			if mode == "case-mismatch" {
				state.Evidence.CaseID = "another-case"
			}
			if mode == "manifest-mismatch" {
				state.Criterion.Scope.AppliedManifestRef = "applied-another"
			}
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				if mode == "tx-missing" {
					tx = nil
				}
				out, e := s.resolveCurrentManifest(ctx, tx, scope, state, capture.Run.SourcePin, capture.Run.Manifest)
				if e == nil || !reflect.DeepEqual(out, models4datatug.ShippingAppliedManifest{}) {
					t.Fatal("invalid current native owner admitted", mode, e)
				}
				return nil
			}))
		})
	}
	selected, e := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, e)
	_, core, _, p, e := s.shippingSessions.owner(ctx, "actor", selected)
	assetAssert.NoError(t, e)
	snapshot, e := core.GetSnapshot(ctx, p, capture.State.Manifest.Session.ID)
	assetAssert.NoError(t, e)
	disabled := false
	slot := snapshot.ContextSet.Slots[0]
	_, e = core.Execute(ctx, p, sessioncontext.Command{OpID: "resolve-disable-selected-slot", Action: "applyContext", SessionID: snapshot.Session.ID, BagID: slot.BagID, ExpectedVersion: snapshot.Session.Version, ExpectedBagVersion: slot.BagVersion, ExpectedContextSetID: snapshot.ContextSet.ID, ExpectedSlotVersion: slot.Version, Scope: &capture.State.Evidence.Context.Scope, Enabled: &disabled, Selection: slot.Entries})
	assetAssert.NoError(t, e)
	assertResolveRefusedWithoutCommit(t, s, a, request)
}

func TestResolveResidualPredecessorAndRecoveryRequestIdentity(t *testing.T) {
	ctx := context.Background()
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	for _, mode := range []string{"missing-predecessor", "different-predecessor"} {
		t.Run(mode, func(t *testing.T) {
			hit := false
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				wrapped := criterionResidualReadTx{tx, func(r record.Record) error {
					if meta, ok := r.Data().(*models4datatug.ShippingRevision); ok && r.Exists() && r.Key().Collection() == "shippingRevisions" && !hit {
						hit = true
						if mode == "missing-predecessor" {
							return errors.New("predecessor unavailable")
						}
						meta.Generation = "different-generation"
					}
					return nil
				}}
				_, before, after, e := s.captureResolve(ctx, wrapped, scope, request)
				if !hit || e == nil || before != nil || after != nil {
					t.Fatal("invalid predecessor admitted", e)
				}
				return nil
			}))
		})
	}
}

func TestCriterionResidualCurrentDesignationAndSecondProjectionRead(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	final := criterionFinalizeRequest(draft, first.Event.Seq)
	_, e = s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, e)
	_, e = s.Action(ctx, "actor", run)
	assetAssert.NoError(t, e)
	root := readCriterionAcceptance(t, s, a, run).Root
	fenceID := criterionFenceID(criterionReadOperation(t, s, final).State)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	ref, e := incidents.ParseIncidentRef(draft.IncidentRef)
	assetAssert.NoError(t, e)
	for _, mode := range []string{"non-native-store", "state-disagrees", "second-projection", "second-fence-missing"} {
		t.Run(mode, func(t *testing.T) {
			owner := s.incidentStore
			defer func() { s.incidentStore = owner }()
			if mode == "non-native-store" {
				s.incidentStore = messageStoreFault{APIStore: owner}
			}
			hits := 0
			fenceReads := 0
			assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				wrapped := criterionResidualReadTx{tx, func(r record.Record) error {
					doc, ok := r.Data().(*models4datatug.DetectiveDocument)
					if !ok || !r.Exists() {
						return nil
					}
					if mode == "second-fence-missing" && doc.ID == fenceID {
						fenceReads++
						if fenceReads == 2 {
							r.SetError(record.ErrRecordNotFound)
							return nil
						}
					}
					if doc.Kind == models4datatug.DetectiveIncidentRecordsCollection && doc.ID == ref.IncidentID {
						hits++
						if mode == "state-disagrees" || (mode == "second-projection" && hits == 2) {
							var value incidents.Incident
							assetAssert.NoError(t, strictAssetDecode(doc.Payload, &value))
							value.ResolutionCriterion.MaxAgeSeconds++
							raw, e := json.Marshal(value)
							if e != nil {
								return e
							}
							doc.Payload = raw
						}
					}
					return nil
				}}
				out, writes, e := func() (*models4datatug.DetectiveRootAcceptance, []criterionFenceWrite, error) {
					value := criterionCoveragePointer(t, root)
					w, e := s.stageCriterionRoot(ctx, wrapped, scope, value, s.now())
					return value, w, e
				}()
				if e == nil || writes != nil {
					t.Fatal("inconsistent current fence admitted", mode, out, e)
				}
				return nil
			}))
		})
	}
}

func TestCriterionResidualIndexedFenceMustDeriveFromItsActualPayload(t *testing.T) {
	ctx := context.Background()
	s, a, run, draft := criterionFixture(t)
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	old := criterionReadOperation(t, s, draft).State
	next := criterionCoverageClone(t, draft)
	next.OperationID = "residual-next-scope"
	next.ExpectedSeq = &first.Event.Seq
	next.Criterion.Version = 2
	next.Evidence = criterionAlternateEvidence(t, s, draft)
	created, e := s.IncidentAction(ctx, "actor", next)
	assetAssert.NoError(t, e)
	nextFinal := criterionFinalizeRequest(next, created.Event.Seq)
	nextFinal.OperationID = "residual-next-final"
	_, e = s.IncidentAction(ctx, "actor", nextFinal)
	assetAssert.NoError(t, e)
	replacement := criterionReadOperation(t, s, nextFinal).State
	// Both payloads were actually admitted, but a valid state cannot be moved
	// beneath another immutable fence key. This models durable-store corruption.
	criterionCoveragePut(t, s, draft, criterionFenceID(old), replacement)
	run.OperationID = "residual-key-mismatch-root"
	run.Evidence = next.Evidence
	out, e := s.Action(ctx, "actor", run)
	if e == nil || out.Run != nil {
		t.Fatal("valid fence payload acquired another fence identity", e)
	}
	r, _ := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
	e = s.project.db.Get(ctx, r)
	if e != nil && !record.IsNotFound(e) {
		t.Fatal(e)
	}
	if r.Exists() {
		t.Fatal("fence substitution retained root acceptance")
	}
}

func TestCriterionResidualAppendPreparationRefusesExistingEventCollision(t *testing.T) {
	ctx := context.Background()
	s, a, _, draft := criterionFixture(t)
	appended, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	store := s.incidentStore.(*HostedIncidentStore)
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		projection, e := store.readProjection(ctx, tx, scope, appended.Event.Incident)
		if e != nil {
			return e
		}
		writes, e := store.prepareAppendWrites(ctx, tx, scope, *appended.Event, projection, "already-owned")
		if e == nil || writes != nil {
			t.Fatal("existing immutable event was staged for overwrite")
		}
		return nil
	}))
}
