package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func assertResolveRefusedWithoutCommit(t *testing.T, s *DetectiveService, a models4datatug.ShippingAction, request HostedIncidentAction) {
	t.Helper()
	ctx := context.Background()
	readProjection := func() incidents.Incident {
		t.Helper()
		var item incidents.Incident
		assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			ref, e := incidents.ParseIncidentRef(request.IncidentRef)
			if e != nil {
				return e
			}
			var err error
			item, err = s.incidentStore.(*HostedIncidentStore).readProjection(ctx, tx, hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}, ref)
			return err
		}))
		return item
	}
	before := readProjection()
	response, err := s.IncidentAction(ctx, "actor", request)
	if err == nil || !reflect.DeepEqual(response, HostedIncidentResponse{}) {
		t.Fatal("invalid Resolve returned protected success", err, response)
	}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, _, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, resolveOperationID("actor", request.OperationID))
		if e != nil {
			return e
		}
		if r.Exists() {
			t.Fatal("failed Resolve left success intent")
		}
		return nil
	}))
	after := readProjection()
	assetAssert.Equal(t, before.LastSeq, after.LastSeq)
	assetAssert.Equal(t, before.Resolution, after.Resolution)

}
func TestResolveActualRecoveryAndRetainedProofRefusals(t *testing.T) {
	for _, mode := range []string{"red-run", "noop", "reset", "receipt-missing", "receipt-corrupt", "source-hash", "predecessor-missing", "predecessor-blob", "closure", "stale-run", "wrong-order-hash"} {
		t.Run(mode, func(t *testing.T) {
			s, a, run, request, red, _ := resolveJourneyFixture(t)
			ctx := context.Background()
			switch mode {
			case "red-run":
				ref, e := shippingCheckRunRef(a.ProjectID, red.Run)
				assetAssert.NoError(t, e)
				request.Run = &ref
			case "noop":
				meta, _, e := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
				assetAssert.NoError(t, e)
				noop := a
				noop.Action = "replay"
				noop.OperationID = "resolve-noop"
				noop.Expected = &meta.ShippingPointer
				noop.OrderID = 11045
				ack, e := s.ShippingAction(ctx, "actor", noop)
				assetAssert.NoError(t, e)
				ref, e := shippingOperationReference(a.SpaceID, a.ProjectID, ack.Receipt)
				assetAssert.NoError(t, e)
				request.Recovery = &ref
			case "reset":
				meta, _, e := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
				assetAssert.NoError(t, e)
				reset := a
				reset.Action = "reset"
				reset.OperationID = "resolve-before-new-generation"
				reset.Expected = &meta.ShippingPointer
				_, e = s.ShippingAction(ctx, "actor", reset)
				assetAssert.NoError(t, e)
			case "receipt-missing", "receipt-corrupt":
				mutateOriginalCheckReceipt(t, s, a, run.OperationID, func(receipt *models4datatug.DetectiveReceipt) bool {
					if mode == "receipt-missing" {
						return true
					}
					receipt.RequestDigest = "changed"
					return false
				})
			case "stale-run":
				at := s.now()
				s.now = func() time.Time { return at.Add(2 * time.Hour) }
			default:
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if mode == "closure" {
						r, value := models4datatug.NewDetectiveRunAcceptanceRecord(a.SpaceID, a.ProjectID, "actor", run.OperationID)
						if e := tx.Get(ctx, r); e != nil {
							return e
						}
						value.Root.DefinitionDigest = shippingHash([]byte("different closure"))
						return tx.Set(ctx, r)
					}
					if mode == "predecessor-missing" {
						return tx.Delete(ctx, shippingRevisionKey(a.SpaceID, a.ProjectID, request.Recovery.Result.Generation, "shippingRevisions", request.Recovery.Result.Revision-1))
					}
					if mode == "predecessor-blob" {
						var blob shippingBlob
						r, e := shippingGet(ctx, tx, shippingRevisionKey(a.SpaceID, a.ProjectID, request.Recovery.Result.Generation, models4datatug.ShippingBlobCollection, request.Recovery.Result.Revision-1), &blob)
						if e != nil {
							return e
						}
						blob.Bytes[0] ^= 1
						return tx.Set(ctx, r)
					}
					var receipt models4datatug.ShippingReceipt
					r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingActionReceipts", shippingHash([]byte("actor\x00"+request.Recovery.OperationID))), &receipt)
					if e != nil {
						return e
					}
					if mode == "wrong-order-hash" {
						var previous models4datatug.ShippingRevision
						_, e = shippingGet(ctx, tx, shippingRevisionKey(a.SpaceID, a.ProjectID, receipt.Revision.Generation, "shippingRevisions", receipt.Revision.Revision-1), &previous)
						if e != nil {
							return e
						}
						receipt.RequestSHA256 = shippingActionRequestDigest(models4datatug.ShippingAction{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, OperationID: receipt.OperationID, Action: "replay", Expected: &previous.ShippingPointer, OrderID: 11062})
						request.Recovery.RequestSHA256 = receipt.RequestSHA256
					} else {
						receipt.RequestSHA256 = shippingHash([]byte("corrupt source request"))
						request.Recovery.RequestSHA256 = receipt.RequestSHA256
					}
					return tx.Set(ctx, r)
				}))
			}
			assertResolveRefusedWithoutCommit(t, s, a, request)
		})
	}
}
func TestResolveFreshDomainAndExecutableProfileAreSourceOwned(t *testing.T) {
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	ctx := context.Background()
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	var captured resolveCapture
	var before, after []byte
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		captured, before, after, e = s.captureResolve(ctx, tx, scope, request)
		return e
	}))
	proof, err := prepareResolveProof(ctx, captured, before, after, request)
	assetAssert.NoError(t, err)
	assetAssert.Len(t, proof.ObservationRefs, 1)
	for _, mode := range []string{"sql", "alias", "parameter", "metadata", "row-order", "row-attempt", "row-config", "row-assignment"} {
		t.Run(mode, func(t *testing.T) {
			raw, e := json.Marshal(captured)
			assetAssert.NoError(t, e)
			var changed resolveCapture
			assetAssert.NoError(t, json.Unmarshal(raw, &changed))
			node := &changed.Run.Results[0]
			if mode == "sql" || mode == "alias" || mode == "parameter" || mode == "metadata" {
				var q datatug.QueryDefWithFolderPath
				assetAssert.NoError(t, strictAssetDecode(node.SavedQuery, &q))
				switch mode {
				case "sql":
					q.Text = "SELECT 1 AS order_id"
				case "alias":
					q.Text += " "
				case "parameter":
					q.Parameters[0].Title = "Changed parameter metadata"
				case "metadata":
					q.Recordsets[0].Columns[0].Name = "other_order"
				}
				node.SavedQuery, e = json.Marshal(q)
				assetAssert.NoError(t, e)
			} else {
				index := map[string]int{"row-order": 0, "row-attempt": 2, "row-config": 3, "row-assignment": 4}[mode]
				if index == 0 || index == 3 {
					node.Result.Recordset.Rows[0][index] = apicontract.NewIntegerValue("11062")
				} else {
					node.Result.Recordset.Rows[0][index] = apicontract.NewStringValue("different")
				}
			}
			p, e := prepareResolveProof(ctx, changed, before, after, request)
			if e == nil || !reflect.DeepEqual(p, incidents.ResolutionProof{}) {
				t.Fatal("unsupported profile or false observed row accepted", mode, e)
			}
		})
	}
}
func TestResolveEveryOwningWriteAtomicAndLostSuccess(t *testing.T) {
	for fail := 1; fail <= 4; fail++ {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			s, a, _, request, _, _ := resolveJourneyFixture(t)
			base := s.project.db
			s.project.db = criterionFaultDB{DB: base, fail: fail}
			assertResolveRefusedWithoutCommit(t, s, a, request)
			s.project.db = base
			response, err := s.IncidentAction(context.Background(), "actor", request)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, incidents.StatusResolved, response.Incident.Status)
		})
	}
	s, a, _, request, _, _ := resolveJourneyFixture(t)
	base := s.project.db
	s.project.db = criterionFaultDB{DB: base, completion: errors.New("lost commit response")}
	response, err := s.IncidentAction(context.Background(), "actor", request)
	if err == nil || !reflect.DeepEqual(response, HostedIncidentResponse{}) {
		t.Fatal("commit ambiguity returned unverified success")
	}
	s.project.db = base
	ack, err := s.IncidentAction(context.Background(), "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, true, ack.Replayed)
	assetAssert.Equal(t, *request.ExpectedSeq+1, ack.Event.Seq)
	view, err := s.ProjectIncident(context.Background(), "actor", a.SpaceID, a.ProjectID, "demo", request.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, ack.Event.Seq, view.Incident.LastSeq)
}

func TestResolveIndependent11062CannotBorrow11045(t *testing.T) {
	s, a, run, original, _, _ := resolveJourneyFixture(t)
	ctx := context.Background()
	selected, e := SessionOperationScopeFor(s.shippingSessions.options.Mounted, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, e)
	_, core, _, principal, e := s.shippingSessions.owner(ctx, "actor", selected)
	assetAssert.NoError(t, e)
	evidence := shippingFreshOrderContext(t, s, a, core, principal, "11062")
	view, e := s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", evidence.IncidentRef)
	assetAssert.NoError(t, e)
	seq := view.Incident.LastSeq
	draft := HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "criterion-11062", Type: "criterion-draft", IncidentRef: evidence.IncidentRef, ExpectedSeq: &seq, Criterion: &HostedCriterionDraft{Version: 1, CheckID: run.CheckID, MaxAgeSeconds: 3600}, Evidence: evidence}
	drafted, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	final := criterionFinalizeRequest(draft, drafted.Event.Seq)
	final.OperationID = "finalize-11062"
	_, e = s.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, e)
	run.OperationID = "independent-11062-red"
	run.Evidence = evidence
	run.CaseID = evidence.CaseID
	run.Inputs = map[string]detective.InputValue{"order_id": {Scalar: valuePointerFor11062()}}
	result, e := s.Action(ctx, "actor", run)
	assetAssert.NoError(t, e)
	assetAssert.Equal(t, "fail", result.Run.Outcome)
	view, e = s.ProjectIncident(ctx, "actor", a.SpaceID, a.ProjectID, "demo", evidence.IncidentRef)
	assetAssert.NoError(t, e)
	seq = view.Incident.LastSeq
	borrowed := original
	borrowed.IncidentRef = evidence.IncidentRef
	borrowed.ExpectedSeq = &seq
	borrowed.OperationID = "borrow-11045-for-11062"
	assertResolveRefusedWithoutCommit(t, s, a, borrowed)
}
func valuePointerFor11062() *apicontract.TypedValue {
	v := apicontract.NewIntegerValue("11062")
	return &v
}

func TestResolveCurrentAccountSourceAndExpectedSequenceFinalFences(t *testing.T) {
	for _, mode := range []string{"account", "source", "receipt", "chat", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s, a, _, request, _, _ := resolveJourneyFixture(t)
			base := s.project.db
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			moving := &sourceOperationMovingDB{DB: base}
			moving.change = func() {
				switch mode {
				case "account":
					s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
				case "cancel":
					cancel()
				case "source":
					meta, _, e := s.ReadShippingRevision(context.Background(), "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
					assetAssert.NoError(t, e)
					reset := a
					reset.OperationID = "resolve-final-reset"
					reset.Action = "reset"
					reset.Expected = &meta.ShippingPointer
					_, e = s.ShippingAction(context.Background(), "actor", reset)
					assetAssert.NoError(t, e)
				case "receipt":
					mutateOriginalCheckReceipt(t, s, a, "resolve-green", func(r *models4datatug.DetectiveReceipt) bool { r.RequestDigest = "changed after capture"; return false })
				case "chat":
					seq := *request.ExpectedSeq
					_, e := s.IncidentAction(context.Background(), "actor", HostedIncidentAction{Storage: "firestore", SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: "resolve-concurrent-chat", Type: "append-message", IncidentRef: request.IncidentRef, ExpectedSeq: &seq, Message: &HostedIncidentMessage{Body: "Concurrent human note"}})
					assetAssert.NoError(t, e)
				}
			}
			s.project.db = moving
			response, err := s.IncidentAction(ctx, "actor", request)
			if !moving.fired || err == nil || !reflect.DeepEqual(response, HostedIncidentResponse{}) {
				t.Fatal("stale Resolve escaped current final fence", mode, err)
			}
			s.project.db = base
			assetAssert.NoError(t, base.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				ref, e := incidents.ParseIncidentRef(request.IncidentRef)
				if e != nil {
					return e
				}
				item, e := s.incidentStore.(*HostedIncidentStore).readProjection(ctx, tx, hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}, ref)
				if e != nil {
					return e
				}
				if item.Resolution != nil || item.Status == incidents.StatusResolved {
					t.Fatal("failed final fence committed resolution")
				}
				return nil
			}))
		})
	}
}

func TestResolveSuccessfulReplayRejectsCorruptImmutableLinkageAndRevocation(t *testing.T) {
	for _, mode := range []string{"actor", "sequence", "state", "payload", "missing-event-receipt", "account", "publication"} {
		t.Run(mode, func(t *testing.T) {
			s, a, _, request, _, _ := resolveJourneyFixture(t)
			ctx := context.Background()
			resolved, err := s.IncidentAction(ctx, "actor", request)
			assetAssert.NoError(t, err)
			switch mode {
			case "account":
				s.shippingSessions.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
			case "publication":
				_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "resolved-revoke", ExpectedRevision: 1, Enabled: false})
				assetAssert.NoError(t, err)
			default:
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if mode == "missing-event-receipt" {
						return tx.Delete(ctx, models4datatug.NewDetectiveDocumentKey(a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentReceiptsCollection, hostedIncidentReceiptID(resolved.Event.ID)))
					}
					r, doc, e := readDetectiveDocument(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, resolveOperationID("actor", request.OperationID))
					if e != nil {
						return e
					}
					var op resolveOperation
					if e = strictAssetDecode(doc.Payload, &op); e != nil {
						return e
					}
					switch mode {
					case "actor":
						op.Mutation.Event.Actor.ID = "foreign"
					case "sequence":
						value := *op.Mutation.ExpectedSeq + 1
						op.Mutation.ExpectedSeq = &value
					case "state":
						op.State.Evidence.Context.SessionID = "another-session"
					case "payload":
						var p incidents.ResolvedPayload
						if e = strictAssetDecode(op.Mutation.Event.Payload, &p); e != nil {
							return e
						}
						p.HumanNote = "Changed stored note"
						op.Mutation.Event.Payload, e = json.Marshal(p)
						if e != nil {
							return e
						}
					}
					doc.Payload, e = detectiveJSON(op)
					if e != nil {
						return e
					}
					return tx.Set(ctx, r)
				}))
			}
			response, e := s.IncidentAction(ctx, "actor", request)
			if e == nil || !reflect.DeepEqual(response, HostedIncidentResponse{}) {
				t.Fatal("corrupt/revoked replay disclosed success", mode, e)
			}
		})
	}
}
