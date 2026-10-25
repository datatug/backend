package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func presentationFixture(t *testing.T) (*DetectiveService, HostedIncidentAction) {
	t.Helper()
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	a := models4datatug.ShippingAction{SpaceID: r.SpaceID, ProjectID: r.Project, SourceID: models4datatug.ShippingSourceID, OperationID: "initialize", Action: "initialize"}
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	_, err := s.ShippingAction(ctx, "actor", a)
	assetAssert.NoError(t, err)
	_, err = s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: r.SpaceID, ProjectID: r.Project, SourceID: a.SourceID, Environment: r.Environment, OperationID: "publish", Enabled: true})
	assetAssert.NoError(t, err)
	_, err = s.InstallShippingComponent(ctx, "actor", componentRequest(a))
	assetAssert.NoError(t, err)
	r.Message.Presentation = &incidents.NotePresentation{Kind: "demo-character", CharacterID: "maya"}
	return s, r
}

func TestIncidentPresentationCharactersKeepRealActorAndRetry(t *testing.T) {
	for _, id := range []string{"sarah", "maya", "daniel"} {
		t.Run(id, func(t *testing.T) {
			s, r := presentationFixture(t)
			r.Message.Presentation.CharacterID = id
			at := time.Date(2026, 10, 21, 13, 0, 0, 0, time.UTC)
			s.now = func() time.Time { return at }
			first, err := s.IncidentAction(context.Background(), "actor", r)
			assetAssert.NoError(t, err)
			if first.Event.Actor.ID != "actor" || first.Event.Actor.Kind != incidents.ActorHuman || !first.Event.At.Equal(at) {
				t.Fatalf("fictional attribution changed real actor/time: %+v", first.Event)
			}
			var note incidents.NoteAddedPayload
			assetAssert.NoError(t, json.Unmarshal(first.Event.Payload, &note))
			if note.Presentation == nil || note.Presentation.CharacterID != id || note.Body != r.Message.Body {
				t.Fatalf("presentation lost: %+v", note)
			}
			s.now = func() time.Time { return at.Add(time.Minute) }
			retry, err := s.IncidentAction(context.Background(), "actor", r)
			assetAssert.NoError(t, err)
			if !retry.Replayed || !retry.Event.At.Equal(at) || string(retry.Event.Payload) != string(first.Event.Payload) {
				t.Fatal("retry changed frozen event")
			}
			changed := r
			copyMessage := *r.Message
			changed.Message = &copyMessage
			changed.Message.Presentation = &incidents.NotePresentation{Kind: "demo-character", CharacterID: "sarah"}
			if id == "sarah" {
				changed.Message.Presentation.CharacterID = "daniel"
			}
			_, err = s.IncidentAction(context.Background(), "actor", changed)
			assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
			page, err := s.IncidentEvents(context.Background(), "actor", r.SpaceID, r.Project, r.Environment, r.IncidentRef, 1, 100)
			assetAssert.NoError(t, err)
			if len(page.Events) != 1 || string(page.Events[0].Payload) != string(first.Event.Payload) {
				t.Fatal("persisted history lost label")
			}
		})
	}
}

func revokePresentation(t *testing.T, s *DetectiveService, r HostedIncidentAction, kind string) {
	t.Helper()
	if kind == "adapter-disabled" {
		s.shippingSQL = false
		return
	}
	err := s.project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		switch kind {
		case "uninstalled":
			return tx.Delete(ctx, shippingKey(r.SpaceID, r.Project, shippingComponentInstallations, r.Environment))
		case "revoked":
			rec, _ := models4datatug.NewDetectiveDemoAdmissionRecord(r.SpaceID, r.Project)
			return tx.Delete(ctx, rec.Key())
		case "disabled":
			var p models4datatug.ShippingPublication
			rec, err := shippingGet(ctx, tx, shippingKey(r.SpaceID, r.Project, "shippingPublications", r.Environment), &p)
			if err != nil {
				return err
			}
			p.Enabled = false
			return tx.Set(ctx, rec)
		case "source-missing":
			return tx.Delete(ctx, shippingKey(r.SpaceID, r.Project, "shippingSources", ""))
		}
		return errors.New("unknown revocation")
	})
	assetAssert.NoError(t, err)
}

type presentationAppendHook struct {
	incidents.APIStore
	before   func()
	captured *incidents.Mutation
}

func (s presentationAppendHook) Append(ctx context.Context, m incidents.Mutation) (incidents.AppendResult, error) {
	if s.captured != nil {
		*s.captured = m
	}
	if s.before != nil {
		s.before()
	}
	return s.APIStore.Append(ctx, m)
}

func TestIncidentPresentationRechecksCurrentEligibilityBeforeAppendAndReceipt(t *testing.T) {
	for _, kind := range []string{"disabled", "uninstalled", "revoked", "source-missing", "adapter-disabled"} {
		for _, phase := range []string{"intent", "append", "intent-retry", "store-receipt"} {
			t.Run(kind+"/"+phase, func(t *testing.T) {
				s, r := presentationFixture(t)
				original := s.incidentStore
				var mutation incidents.Mutation
				s.incidentStore = presentationAppendHook{APIStore: original, captured: &mutation}
				switch phase {
				case "intent":
					revokePresentation(t, s, r, kind)
				case "append":
					s.incidentStore = presentationAppendHook{APIStore: original, before: func() { revokePresentation(t, s, r, kind) }}
				default:
					_, err := s.IncidentAction(context.Background(), "actor", r)
					assetAssert.NoError(t, err)
					revokePresentation(t, s, r, kind)
				}
				if phase == "store-receipt" {
					_, err := original.Append(withHostedIncidentScope(context.Background(), "actor", r.SpaceID, r.Project, r.Environment), mutation)
					if err == nil {
						t.Fatal("receipt bypassed current eligibility")
					}
					return
				}
				_, err := s.IncidentAction(context.Background(), "actor", r)
				if err == nil {
					t.Fatal("ineligible fictional message accepted")
				}
				if phase == "append" {
					ref := mustIncidentRef(t, r.IncidentRef)
					event, _ := models4datatug.NewDetectiveDocumentRecord(r.SpaceID, r.Project, models4datatug.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, 2))
					if readErr := s.project.db.Get(context.Background(), event); !record.IsNotFound(readErr) {
						t.Fatalf("rejected append persisted second event: %v", readErr)
					}
				}

			})
		}
	}
}

func mustIncidentRef(t *testing.T, value string) incidents.IncidentRef {
	t.Helper()
	ref, err := incidents.ParseIncidentRef(value)
	assetAssert.NoError(t, err)
	return ref
}

func TestIncidentPresentationOrdinaryForeignAndTampered(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ordinary, err := s.IncidentAction(context.Background(), "actor", r)
	assetAssert.NoError(t, err)
	if string(ordinary.Event.Payload) != `{"body":"Where is the routing table?"}` {
		t.Fatal("old body-only payload changed")
	}
	r.OperationID = "uninstalled-fictional"
	r.Message.Presentation = &incidents.NotePresentation{Kind: "demo-character", CharacterID: "maya"}
	_, err = s.IncidentAction(context.Background(), "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	s, r = presentationFixture(t)
	_, err = s.IncidentAction(context.Background(), "stranger", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	for _, p := range []*incidents.NotePresentation{{Kind: "human", CharacterID: "maya"}, {Kind: "demo-character", CharacterID: "actor"}, {Kind: "demo-character", CharacterID: "Maya"}, {Kind: "demo-character"}} {
		r.Message.Presentation = p
		_, err = s.IncidentAction(context.Background(), "actor", r)
		assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	}
	for _, body := range []string{`{"body":"text","presentation":{"kind":"demo-character","characterId":"maya","uid":"other"}}`, `{"body":"text","presentation":{"kind":"demo-character","characterId":"maya","name":"Admin"}}`} {
		var m HostedIncidentMessage
		if apicontract.DecodeStrict([]byte(body), &m) == nil {
			t.Fatal("authority field accepted")
		}
	}
}

func TestIncidentPresentationCannotTurnOrdinaryProjectIntoDemo(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(ctx, sharedCommand())
	assetAssert.NoError(t, err)
	s, err := NewDetectiveService(project, nil)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{{SpaceID: created.SpaceID, ProjectID: created.ProjectID, Name: "training", NativeSources: []string{models4datatug.ShippingSourceID}}}}))
	store, err := NewHostedIncidentStore(project, "detective-incidents")
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigureIncidents(store, "detective-incidents"))
	createdIncident, err := s.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: created.SpaceID, Project: created.ProjectID, Environment: "training", OperationID: "ordinary-incident", Type: "create", Title: "Ordinary incident"})
	assetAssert.NoError(t, err)
	seq := createdIncident.Incident.LastSeq
	r := HostedIncidentAction{Storage: "firestore", SpaceID: created.SpaceID, Project: created.ProjectID, Environment: "training", OperationID: "ordinary-message", Type: "append-message", IncidentRef: createdIncident.Incident.Ref.String(), ExpectedSeq: &seq, Message: &HostedIncidentMessage{Body: "Ordinary Me"}}
	_, err = s.IncidentAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	r.OperationID = "ordinary-fictional"
	r.Message.Presentation = &incidents.NotePresentation{Kind: "demo-character", CharacterID: "maya"}
	_, err = s.IncidentAction(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}

func TestIncidentPresentationDoesNotBypassReferenceRedaction(t *testing.T) {
	s, r := presentationFixture(t)
	ctx := context.Background()
	r.Message.Refs = []incidents.ArtifactRef{{Kind: incidents.RefCheck, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: r.Environment, ID: "shipping-request-received"}}}
	_, err := s.IncidentAction(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rec, _ := models4datatug.NewDetectiveDocumentRecord(r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, "shipping-request-received")
		return tx.Delete(ctx, rec.Key())
	}))
	page, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, r.Environment, r.IncidentRef, 1, 100)
	assetAssert.NoError(t, err)
	if len(page.Events) != 0 || page.NextAfterSeq != 2 {
		t.Fatalf("withheld fictional message leaked: %+v", page)
	}
}

func TestIncidentOrdinaryMessageDoesNotNeedShippingEligibility(t *testing.T) {
	for _, kind := range []string{"disabled", "uninstalled", "source-missing", "adapter-disabled"} {
		t.Run(kind, func(t *testing.T) {
			s, r := presentationFixture(t)
			revokePresentation(t, s, r, kind)
			r.Message.Presentation = nil
			result, err := s.IncidentAction(context.Background(), "actor", r)
			assetAssert.NoError(t, err)
			if result.Event.Actor.ID != "actor" || string(result.Event.Payload) != `{"body":"Where is the routing table?"}` {
				t.Fatal("ordinary attribution changed")
			}
		})
	}
}

func TestIncidentPresentationAuthorizationFailuresAreNotAbsence(t *testing.T) {
	s, r := presentationFixture(t)
	ctx := context.Background()
	assetAssert.ErrorIs(t, s.authorizeIncidentPresentation(ctx, messageFailTx{}, "actor", r.SpaceID, r.Project, r.Environment, &incidents.NotePresentation{Kind: "human", CharacterID: "maya"}), ErrDetectiveInvalid)
	if err := s.authorizeIncidentPresentation(ctx, messageFailTx{}, "actor", r.SpaceID, r.Project, r.Environment, r.Message.Presentation); err == nil {
		t.Fatal("authorization storage failure admitted presentation")
	}
	t.Run("bundle-unavailable", func(t *testing.T) {
		saved := shippingComponentFiles
		t.Cleanup(func() { shippingComponentFiles = saved })
		shippingComponentFiles = func() (map[string][]byte, error) { return nil, errors.New("bundle unavailable") }
		_, err := s.IncidentAction(ctx, "actor", r)
		assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	})
	t.Run("installation-read-failed", func(t *testing.T) {
		base := s.project.db
		t.Cleanup(func() { s.project.db = base })
		seen := 0
		s.project.db = shippingReadFaultDB{DB: base, collection: shippingComponentInstallations, nth: 1, seen: &seen}
		_, err := s.IncidentAction(ctx, "actor", r)
		if err == nil {
			t.Fatal("installation read failure admitted presentation")
		}
	})
}

func TestIncidentPresentationDirectStoreNeedsServiceEvenForReceipt(t *testing.T) {
	s, r := presentationFixture(t)
	original := s.incidentStore
	var mutation incidents.Mutation
	s.incidentStore = presentationAppendHook{APIStore: original, captured: &mutation}
	_, err := s.IncidentAction(context.Background(), "actor", r)
	assetAssert.NoError(t, err)
	store, ok := original.(*HostedIncidentStore)
	if !ok {
		t.Fatal("expected hosted store")
	}
	saved := store.service
	t.Cleanup(func() { store.service = saved })
	store.service = nil
	_, err = store.Append(withHostedIncidentScope(context.Background(), "actor", r.SpaceID, r.Project, r.Environment), mutation)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}

func TestIncidentPresentationMalformedStorePayloadIsRejectedBeforeReceipt(t *testing.T) {
	s, r := presentationFixture(t)
	original := s.incidentStore
	var mutation incidents.Mutation
	s.incidentStore = presentationAppendHook{APIStore: original, captured: &mutation}
	_, err := s.IncidentAction(context.Background(), "actor", r)
	assetAssert.NoError(t, err)
	for _, payload := range []string{`{"body":`, `{"body":"text","presentation":{"kind":"demo-character","characterId":"maya","uid":"other"}}`} {
		changed := mutation
		changed.Event.Payload = json.RawMessage(payload)
		_, err = original.Append(withHostedIncidentScope(context.Background(), "actor", r.SpaceID, r.Project, r.Environment), changed)
		assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	}
}

func TestIncidentPresentationAppendPropagatesReceiptReadFailure(t *testing.T) {
	s, r := presentationFixture(t)
	original := s.incidentStore
	var mutation incidents.Mutation
	s.incidentStore = presentationAppendHook{APIStore: original, captured: &mutation}
	_, err := s.IncidentAction(context.Background(), "actor", r)
	assetAssert.NoError(t, err)
	base := s.project.db
	s.project.db = incidentFaultDB{DB: base, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &presentationReceiptFault{ReadwriteTransaction: tx}
	}}
	_, err = original.Append(withHostedIncidentScope(context.Background(), "actor", r.SpaceID, r.Project, r.Environment), mutation)
	if err == nil || err.Error() != "receipt read failed" {
		t.Fatalf("receipt outage hidden %v", err)
	}
}

type presentationReceiptFault struct{ dal.ReadwriteTransaction }

func (tx *presentationReceiptFault) Get(ctx context.Context, r record.Record) error {
	if strings.Contains(r.Key().String(), models4datatug.DetectiveIncidentReceiptsCollection) {
		return errors.New("receipt read failed")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func TestIncidentHistoryPresentationCapability(t *testing.T) {
	s, r := presentationFixture(t)
	seen := 0
	s.project.db = shippingReadFaultDB{DB: s.project.db, collection: shippingComponentInstallations, nth: 2, seen: &seen}
	page, err := s.IncidentEvents(context.Background(), "actor", r.SpaceID, r.Project, r.Environment, r.IncidentRef, 0, 1)
	assetAssert.NoError(t, err)
	data, err := json.Marshal(page)
	assetAssert.NoError(t, err)
	var wire struct {
		MessagePresentation *struct {
			Status       string   `json:"status"`
			Kind         string   `json:"kind"`
			CharacterIDs []string `json:"characterIds"`
		} `json:"messagePresentation"`
	}
	assetAssert.NoError(t, json.Unmarshal(data, &wire))
	if wire.MessagePresentation == nil || wire.MessagePresentation.Status != "available" || wire.MessagePresentation.Kind != "demo-character" || strings.Join(wire.MessagePresentation.CharacterIDs, ",") != "sarah,maya,daniel" {
		t.Fatalf("missing current canonical presentation capability: %s", data)
	}
	if seen != 1 {
		t.Fatalf("expected one owning admission, got %d installation reads", seen)
	}
	if len(page.Events) != 1 || page.NextAfterSeq != 1 {
		t.Fatalf("capability changed history: %+v", page)
	}
	// A second page must evaluate current admission again, even when empty.
	page, err = s.IncidentEvents(context.Background(), "actor", r.SpaceID, r.Project, r.Environment, r.IncidentRef, 1, 1)
	assetAssert.NoError(t, err)
	if seen != 2 || len(page.Events) != 0 || page.MessagePresentation.Status != "unavailable" {
		t.Fatalf("page reused stale admission: %+v, reads %d", page, seen)
	}
}

func TestIncidentHistoryPresentationRefusalAndOutage(t *testing.T) {
	for _, kind := range []string{"disabled", "uninstalled", "source-missing", "adapter-disabled"} {
		t.Run(kind, func(t *testing.T) {
			s, r := presentationFixture(t)
			first, err := s.IncidentAction(context.Background(), "actor", r)
			assetAssert.NoError(t, err)
			revokePresentation(t, s, r, kind)
			page, err := s.IncidentEvents(context.Background(), "actor", r.SpaceID, r.Project, r.Environment, r.IncidentRef, 1, 1)
			assetAssert.NoError(t, err)
			if page.MessagePresentation == nil || page.MessagePresentation.Status != func() string {
				if kind == "source-missing" {
					return "unavailable"
				}
				return "not-eligible"
			}() || len(page.MessagePresentation.CharacterIDs) != 0 || len(page.Events) != 1 || page.Events[0].ID != first.Event.ID {
				t.Fatalf("optional refusal changed admitted history: %+v", page)
			}
			_, err = s.IncidentAction(context.Background(), "actor", r)
			if err == nil {
				t.Fatal("stale capability authorized persona retry")
			}
			r.Message.Presentation = nil
			r.OperationID = "ordinary-after-refusal"
			seq := first.Incident.LastSeq
			r.ExpectedSeq = &seq
			_, err = s.IncidentAction(context.Background(), "actor", r)
			assetAssert.NoError(t, err)
		})
	}
	t.Run("optional-storage-outage", func(t *testing.T) {
		s, r := presentationFixture(t)
		seen := 0
		s.project.db = shippingReadFaultDB{DB: s.project.db, collection: shippingComponentInstallations, nth: 1, seen: &seen}
		page, err := s.IncidentEvents(context.Background(), "actor", r.SpaceID, r.Project, r.Environment, r.IncidentRef, 0, 1)
		assetAssert.NoError(t, err)
		if len(page.Events) != 1 || page.MessagePresentation.Status != "unavailable" {
			t.Fatalf("optional failure hid valid history: %+v", page)
		}
	})
}

func TestIncidentHistoryPresentationCanonicalSetFailsClosed(t *testing.T) {
	s, r := presentationFixture(t)
	for _, ids := range [][]string{nil, {"sarah", "maya"}, {"sarah", "maya", "actor"}, {"sarah", "maya", "maya"}, {"maya", "sarah", "daniel"}} {
		// A failing transaction proves malformed configuration cannot even reach admission.
		reads := 0
		capability := s.incidentMessagePresentationInTx(context.Background(), presentationNoReadTx{reads: &reads}, "actor", r.SpaceID, r.Project, r.Environment, ids)
		if capability.Status != "unavailable" || len(capability.CharacterIDs) != 0 || reads != 0 {
			t.Fatalf("invalid set advertised: %+v", capability)
		}
	}
}

type presentationNoReadTx struct {
	dal.ReadTransaction
	reads *int
}

func (tx presentationNoReadTx) Get(context.Context, record.Record) error {
	*tx.reads++
	return errors.New("unexpected admission read")
}
