package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestIncidentMessageActualQueryAndExecutionAdmission(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	query := embeddedDemoQueries()[0]
	query.CreatedAt = "2026-10-01T00:00:00Z"
	query.FolderPath = "~"
	query.ID = "orders"
	err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		qr, q := models4datatug.NewSharedProjectQueryRecord(r.SpaceID, r.Project, "~", "orders")
		*q = models4datatug.SharedProjectQuery{Version: 1, SpaceID: r.SpaceID, ProjectID: r.Project, FolderPath: "~", QueryID: "orders", Query: query, Revision: models4datatug.SharedProjectQueryRevision(query), UpdatedAt: s.now().UTC()}
		return tx.Insert(ctx, qr)
	})
	if err != nil {
		t.Fatal(err)
	}
	r.Message.Assertion = ""
	r.Message.Refs = []incidents.ArtifactRef{{Kind: incidents.RefQuery, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "orders"}}}
	posted, err := s.IncidentAction(ctx, "actor", r)
	if err != nil || posted.Event.Assertion.Kind != incidents.AssertionClaim {
		t.Fatalf("query message %+v %v", posted, err)
	}
	execution := &apicontract.ExecutionRef{StoreID: "firestore", ProjectID: r.Project, ExecutionID: "message-execution"}
	result := apicontract.Result{Execution: execution, Recordset: apicontract.Recordset{Columns: []apicontract.Column{{Name: "invoice_id", Type: "integer"}}, Rows: [][]apicontract.TypedValue{{apicontract.NewIntegerValue("7")}}}, Limitations: []apicontract.Limitation{}, BindingsApplied: []apicontract.Binding{}, Provenance: apicontract.Provenance{Source: "fixture://admitted", QueryID: "orders", Mode: apicontract.ProvenanceModeLive, ObservedAt: s.now().UTC().Format(time.RFC3339), ExecutionProfile: apicontract.ExecutionProfileProtected}}

	encoded, _ := json.Marshal(result)
	digest := sha256.Sum256(encoded)
	snap := models4datatug.DetectiveQuerySnapshot{Version: 1, ActorID: "actor", SpaceID: r.SpaceID, ProjectID: r.Project, QueryID: "orders", Environment: "demo", Revision: models4datatug.SharedProjectQueryRevision(query), Fingerprint: hex.EncodeToString(digest[:]), Result: encoded, CreatedAt: dal.NormalizeTime(s.now().UTC()), ExpiresAt: dal.NormalizeTime(s.now().UTC().Add(time.Minute))}
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		sr, doc := models4datatug.NewDetectiveDocumentRecord(r.SpaceID, r.Project, models4datatug.DetectiveQuerySnapshotsCollection, execution.ExecutionID)
		return writeDetectiveDocumentWithExpiry(ctx, tx, sr, doc, r.SpaceID, r.Project, models4datatug.DetectiveQuerySnapshotsCollection, execution.ExecutionID, 1, snap, snap.CreatedAt, snap.ExpiresAt)
	})
	if err != nil {
		t.Fatal(err)
	}
	next := posted.Event.Seq
	r.ExpectedSeq = &next
	r.OperationID = "execution-message"
	r.Message.Refs = []incidents.ArtifactRef{{Kind: incidents.RefExecution, Execution: &incidents.ExecutionRef{StoreID: "firestore", ProjectID: r.Project, ExecutionID: execution.ExecutionID}}}
	if _, err = s.IncidentAction(ctx, "actor", r); err != nil {
		t.Fatalf("actual execution ref %v", err)
	}
	s.now = func() time.Time { return snap.ExpiresAt.Add(time.Second) }
	if _, err = s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveSnapshot) {
		t.Fatalf("expired execution retry %v", err)
	}
}

type messageFailTx struct{ dal.ReadTransaction }

func (messageFailTx) Get(context.Context, record.Record) error { return errors.New("read unavailable") }

func TestIncidentMessageExplicitInvalidAndFailedReferenceReads(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	for _, ref := range []incidents.ArtifactRef{
		{Kind: incidents.RefQuery},
		{Kind: incidents.RefQuery, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "?"}},
		{Kind: incidents.RefExecution, Execution: &incidents.ExecutionRef{StoreID: "firestore", ProjectID: r.Project, ExecutionID: "unavailable"}},
		{Kind: incidents.RefCheck, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "unavailable"}},
		{Kind: incidents.RefQuery, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "missing"}},
		{Kind: incidents.RefExecution, Execution: &incidents.ExecutionRef{StoreID: "firestore", ProjectID: "foreign", ExecutionID: "missing"}},
	} {
		if err := s.authorizeIncidentRefs(ctx, messageFailTx{}, "actor", r.SpaceID, r.Project, "demo", []incidents.ArtifactRef{ref}); err == nil {
			t.Fatal("invalid/failed reference read admitted")
		}
	}
	r.IncidentRef = "invalid"
	if _, err := s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("malformed incident %v", err)
	}
	r.IncidentRef = "foreign/INC-1"
	if _, err := s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign incident %v", err)
	}
	if validIncidentMessage(HostedIncidentMessage{Body: "text", Refs: []incidents.ArtifactRef{{Kind: incidents.RefQuery}}}) {
		t.Fatal("invalid ref shape")
	}
	var absent *DetectiveService
	if _, err := absent.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 0); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal(err)
	}
	if _, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", "invalid", 0, 0); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal(err)
	}
	if _, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", "foreign/INC-1", 0, 0); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatal(err)
	}
}

type messageStoreFault struct {
	incidents.APIStore
	projection                 *incidents.Incident
	events                     []incidents.Event
	projectionErr, errorEvents error
}

func (f messageStoreFault) Projection(ctx context.Context, r incidents.IncidentRef, at *time.Time) (incidents.Incident, error) {
	if f.projectionErr != nil {
		return incidents.Incident{}, f.projectionErr
	}
	if f.projection != nil {
		return *f.projection, nil
	}
	return f.APIStore.Projection(ctx, r, at)
}
func (f messageStoreFault) Events(ctx context.Context, r incidents.IncidentRef, after uint64) ([]incidents.Event, error) {
	if f.errorEvents != nil {
		return nil, f.errorEvents
	}
	if f.events != nil {
		return f.events, nil
	}
	return f.APIStore.Events(ctx, r, after)
}

func TestIncidentConversationStoreFailuresDoNotBecomeMessages(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	original := s.incidentStore
	ref, _ := incidents.ParseIncidentRef(r.IncidentRef)
	item, err := original.Projection(withHostedIncidentScope(ctx, "actor", r.SpaceID, r.Project, "demo"), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	failure := errors.New("provider unavailable")
	for name, fault := range map[string]messageStoreFault{
		"read failure":       {APIStore: original, projectionErr: failure},
		"foreign projection": {APIStore: original, projection: &incidents.Incident{}},
	} {
		t.Run(name, func(t *testing.T) {
			s.incidentStore = fault
			if _, err := s.IncidentAction(ctx, "actor", r); err == nil {
				t.Fatal("failed projection admitted message")
			}
			if _, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 100); err == nil {
				t.Fatal("failed projection returned history")
			}
		})
	}
	s.incidentStore = messageStoreFault{APIStore: original, errorEvents: failure}
	if _, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 100); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	// Corrupt persisted events must stop the page, rather than advertise a valid
	// deterministic projection from an unparseable context payload.
	s.incidentStore = messageStoreFault{APIStore: original, events: []incidents.Event{{Seq: 2, Type: incidents.EventContextFactAdded, Payload: json.RawMessage(`{`)}}}
	if _, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 100); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal(err)
	}
	s.incidentStore = messageStoreFault{APIStore: original, events: []incidents.Event{{Seq: 2, Refs: []incidents.ArtifactRef{{Kind: incidents.RefCheck, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "broken"}}}}}}
	// A failed provider read is propagated; only explicit denied/missing evidence
	// is withheld. Never turn infrastructure failure into an empty success page.
	baseDB := s.project.db
	s.project.db = incidentFaultDB{DB: baseDB, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return messageHistoryFailTx{ReadTransaction: tx} }}
	if _, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 100); err == nil {
		t.Fatal("failed evidence read became empty success")
	}
	s.project.db = baseDB
	s.incidentStore = original
	// Server clock invalidity must not commit a message.
	s.now = func() time.Time { return time.Time{} }
	if _, err := s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("zero server clock %v", err)
	}
	_ = item
}

type messageHistoryFailTx struct{ dal.ReadTransaction }

func (tx messageHistoryFailTx) Get(ctx context.Context, r record.Record) error {
	if strings.Contains(r.Key().String(), models4datatug.DetectiveChecksCollection) {
		return errors.New("evidence provider unavailable")
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type messageWriteReadFault struct {
	dal.ReadwriteTransaction
	match string
}

func (tx messageWriteReadFault) Get(ctx context.Context, r record.Record) error {
	if tx.match == "*" || strings.Contains(r.Key().String(), tx.match) {
		return errors.New("admission read unavailable")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func TestIncidentMessageIntentFailuresRemainRetryable(t *testing.T) {
	for _, match := range []string{"*", models4datatug.DetectiveIncidentIntentsCollection} {
		t.Run(match, func(t *testing.T) {
			s, r := incidentMessageFixture(t)
			ctx := context.Background()
			base := s.project.db
			s.project.db = incidentFaultDB{DB: base, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
				return messageWriteReadFault{ReadwriteTransaction: tx, match: match}
			}}
			if _, err := s.IncidentAction(ctx, "actor", r); err == nil {
				t.Fatal("failed intent admission succeeded")
			}
			s.project.db = base
			retried, err := s.IncidentAction(ctx, "actor", r)
			if err != nil || retried.Event.Seq != 2 {
				t.Fatalf("retry after admission failure %+v %v", retried, err)
			}
		})
	}
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	first, err := s.IncidentAction(ctx, "actor", r)
	if err != nil {
		t.Fatal(err)
	}
	id := models4datatug.DetectiveProjectScopeKey("incident-message", "actor", r.OperationID)
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		ir, doc, err := readDetectiveDocument(ctx, tx, r.SpaceID, r.Project, models4datatug.DetectiveIncidentIntentsCollection, id)
		if err != nil {
			return err
		}
		var intent hostedIncidentMessageIntent
		if err = json.Unmarshal(doc.Payload, &intent); err != nil {
			return err
		}
		intent.Mutation.Event.Actor.ID = "forged"
		doc.Payload, _ = json.Marshal(intent)
		return tx.Set(ctx, ir)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("corrupt frozen authority replay %v", err)
	}
	page, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 100)
	if err != nil || len(page.Events) != 2 || page.Events[1].ID != first.Event.ID {
		t.Fatalf("failed retry changed history %+v %v", page, err)
	}
}

func TestIncidentReferenceCorruptionAndSourceAdmission(t *testing.T) {
	for _, variant := range []string{"invalid-definition", "foreign-principal"} {
		t.Run(variant, func(t *testing.T) {
			s, r := incidentMessageFixture(t)
			ctx := context.Background()
			query := embeddedDemoQueries()[0]
			query.CreatedAt = "2026-10-01T00:00:00Z"
			query.FolderPath = "~"
			query.ID = "orders"
			if variant == "foreign-origin" {
				query.Federation.OVDBBaseURL = "https://foreign.invalid"
			}
			err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				qr, q := models4datatug.NewSharedProjectQueryRecord(r.SpaceID, r.Project, "~", "orders")
				*q = models4datatug.SharedProjectQuery{Version: 1, SpaceID: r.SpaceID, ProjectID: r.Project, FolderPath: "~", QueryID: "orders", Query: query, Revision: models4datatug.SharedProjectQueryRevision(query), UpdatedAt: s.now().UTC()}

				return tx.Insert(ctx, qr)
			})
			if err != nil {
				t.Fatal(err)
			}
			if variant == "invalid-definition" {
				base := s.project.db
				s.project.db = incidentFaultDB{DB: base, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return messageCorruptQueryRead{ReadTransaction: tx} }}
			}
			actor := "actor"
			if variant == "foreign-principal" {
				actor = "stranger"
			}
			err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return s.authorizeIncidentRefs(ctx, tx, actor, r.SpaceID, r.Project, "demo", []incidents.ArtifactRef{{Kind: incidents.RefQuery, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "orders"}}})
			})
			if err == nil {
				t.Fatal("corrupt/foreign saved query admitted")
			}
		})
	}
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		cr, doc, err := readDetectiveDocument(ctx, tx, r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, "validate-invoice")
		if err != nil {
			return err
		}
		doc.Payload = []byte(`{"id":"different","version":0}`)
		return tx.Set(ctx, cr)
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return s.authorizeIncidentRefs(ctx, tx, "actor", r.SpaceID, r.Project, "demo", []incidents.ArtifactRef{{Kind: incidents.RefCheck, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "validate-invoice"}}})
	})
	if !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("mismatched check %v", err)
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		sr, doc := models4datatug.NewDetectiveDocumentRecord(r.SpaceID, r.Project, models4datatug.DetectiveQuerySnapshotsCollection, "bad-snapshot")
		at := s.now().UTC()
		return writeDetectiveDocumentWithExpiry(ctx, tx, sr, doc, r.SpaceID, r.Project, models4datatug.DetectiveQuerySnapshotsCollection, "bad-snapshot", 1, []string{"not a snapshot"}, at, at.Add(time.Minute))
	})
	if err != nil {
		t.Fatal(err)
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return s.authorizeIncidentRefs(ctx, tx, "actor", r.SpaceID, r.Project, "demo", []incidents.ArtifactRef{{Kind: incidents.RefExecution, Execution: &incidents.ExecutionRef{StoreID: "firestore", ProjectID: r.Project, ExecutionID: "bad-snapshot"}}})
	})
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("corrupt execution %v", err)
	}
}

type messageNthReadDB struct {
	dal.DB
	count  int
	failAt int
}

func (db *messageNthReadDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, opts ...dal.TransactionOption) error {
	db.count++
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if db.count == db.failAt {
			return f(ctx, messageFailTx{ReadTransaction: tx})
		}
		return f(ctx, tx)
	}, opts...)
}

func TestIncidentProjectionPolicyFailuresAndRequiredVisibility(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	r.Message.Refs = []incidents.ArtifactRef{{Kind: incidents.RefCheck, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "validate-invoice"}}}
	posted, err := s.IncidentAction(ctx, "actor", r)
	if err != nil {
		t.Fatal(err)
	}
	ref := posted.Incident.Ref
	store := s.incidentStore
	item, err := store.Projection(withHostedIncidentScope(ctx, "actor", r.SpaceID, r.Project, "demo"), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	events, err := store.Events(withHostedIncidentScope(ctx, "actor", r.SpaceID, r.Project, "demo"), ref, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.incidentStore = messageStoreFault{APIStore: store, errorEvents: errors.New("event history unavailable")}
	if _, err = s.currentHostedIncidentView(ctx, "actor", r.SpaceID, r.Project, "demo", item); err == nil {
		t.Fatal("failed history allowed legacy body")
	}
	if _, err = s.ProjectIncident(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef); err == nil {
		t.Fatal("failed history allowed detail body")
	}
	if _, err = s.ProjectIncidents(ctx, "actor", r.SpaceID, r.Project, "demo"); err == nil {
		t.Fatal("failed history allowed summary body")
	}
	s.incidentStore = messageStoreFault{APIStore: store, projection: &item, events: events}
	base := s.project.db
	s.project.db = &messageNthReadDB{DB: base, failAt: 1}
	if _, err = s.currentHostedIncidentView(ctx, "actor", r.SpaceID, r.Project, "demo", item); err == nil {
		t.Fatal("revoked project admission allowed summary")
	}
	s.project.db = &messageNthReadDB{DB: base, failAt: 2}
	if _, err = s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 50); err == nil {
		t.Fatal("revoked final page admission allowed history")
	}
	s.project.db = incidentFaultDB{DB: base, wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction { return messageHistoryFailTx{ReadTransaction: tx} }}
	if _, err = s.currentHostedIncidentView(ctx, "actor", r.SpaceID, r.Project, "demo", item); err == nil {
		t.Fatal("provider failure allowed summary")
	}
	s.project.db = base
	s.incidentStore = store
	err = base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		cr, _ := models4datatug.NewDetectiveDocumentRecord(r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, "validate-invoice")
		return tx.Delete(ctx, cr.Key())
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.currentHostedIncidentView(ctx, "actor", r.SpaceID, r.Project, "demo", item, posted.Event.ID); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("required hidden event was returned %v", err)
	}
}

type messageCorruptQueryRead struct{ dal.ReadTransaction }

func (tx messageCorruptQueryRead) Get(ctx context.Context, r record.Record) error {
	if err := tx.ReadTransaction.Get(ctx, r); err != nil {
		return err
	}
	if q, ok := r.Data().(*models4datatug.SharedProjectQuery); ok {
		q.Revision = "corrupt"
	}
	return nil
}

func TestIncidentReferencePaidSourceAdmission(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	query := embeddedDemoQueries()[0]
	query.CreatedAt = "2026-10-01T00:00:00Z"
	query.FolderPath = "~"
	query.ID = "orders"
	save := sharedQuerySaveRequest(ref.ProjectID, "incident-source-definition")
	save.Query = query
	if _, err = project.SaveSharedProjectQuery(ctx, "actor", ref.SpaceID, save); err != nil {
		t.Fatal(err)
	}
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The project owns this definition, but its requested physical collection is
	// outside the admitted environment. Definition attachment cannot grant it.
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "crm", Collection: "Customer"}}}
	if err = service.ConfigurePaidEnvironments(paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{binding}}); err != nil {
		t.Fatal(err)
	}
	err = project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return service.authorizeIncidentRefs(ctx, tx, "actor", ref.SpaceID, ref.ProjectID, "prod", []incidents.ArtifactRef{{Kind: incidents.RefQuery, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: ref.ProjectID, Environment: "prod", ID: "orders"}}})
	})
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unadmitted source ref %v", err)
	}
}

func TestIncidentMessageEnvironmentAndAtomicReplayAdmission(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	store := s.incidentStore
	ref, _ := incidents.ParseIncidentRef(r.IncidentRef)
	item, err := store.Projection(withHostedIncidentScope(ctx, "actor", r.SpaceID, r.Project, "demo"), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Even a provider claiming a plausible foreign-environment projection cannot
	// bypass the facade's independently admitted environment list.
	item.Projects[0].Environment = "qa"
	for i := range item.CanonicalContext.Facts {
		scope := *item.CanonicalContext.Facts[i].Scope
		scope.Environment = "qa"
		item.CanonicalContext.Facts[i].Scope = &scope
	}
	s.incidentStore = messageStoreFault{APIStore: store, projection: &item}
	r.Environment = "qa"
	if _, err = s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("unadmitted environment %v", err)
	}
	s.incidentStore = store
	r.Environment = "demo"
	// Invoke the durable provider directly to prove it rechecks attachments even
	// if revocation occurs after the facade's admitted-intent transaction.
	body, _ := json.Marshal(incidents.NoteAddedPayload{Body: "reference revoked before append"})
	mutation := incidents.Mutation{MutationID: "revoked-at-append", Incident: ref, ExpectedSeq: r.ExpectedSeq, Event: incidents.EventDraft{At: s.now().UTC(), Actor: incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: "web"}, Type: incidents.EventNoteAdded, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: body, Refs: []incidents.ArtifactRef{{Kind: incidents.RefCheck, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "missing"}}}}}
	if _, err = store.Append(withHostedIncidentScope(ctx, "actor", r.SpaceID, r.Project, "demo"), mutation); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("provider append did not recheck ref %v", err)
	}
}

func TestIncidentConversationReplyFailureAndLinkedProjectionPolicy(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	store := s.incidentStore
	unavailable := errors.New("history provider unavailable")
	s.incidentStore = messageStoreFault{APIStore: store, errorEvents: unavailable}
	if _, err := s.IncidentAction(ctx, "actor", r); !errors.Is(err, unavailable) {
		t.Fatalf("failed reply policy %v", err)
	}
	s.incidentStore = store
	replay, err := s.IncidentAction(ctx, "actor", r)
	if err != nil || !replay.Replayed || replay.Event.Seq != 2 {
		t.Fatalf("reply-loss retry duplicated event %+v %v", replay, err)
	}
	c, err := s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: r.SpaceID, OperationID: "conversation-case", ActionRequest: detective.ActionRequest{Project: r.Project, Type: "create-case", Case: &detective.Case{ID: "conversation-case", Title: "Order issue"}}})
	if err != nil {
		t.Fatal(err)
	}
	link := HostedIncidentAction{Storage: "firestore", SpaceID: r.SpaceID, Project: r.Project, Environment: "demo", OperationID: "conversation-link", Type: "link", CaseID: c.Case.ID, IfMatch: c.Case.Version, IncidentRef: r.IncidentRef}
	if _, err = s.IncidentAction(ctx, "actor", link); err != nil {
		t.Fatal(err)
	}
	s.incidentStore = messageStoreFault{APIStore: store, errorEvents: unavailable}
	if _, err = s.LinkedIncidents(ctx, "actor", r.SpaceID, r.Project, c.Case.ID); !errors.Is(err, unavailable) {
		t.Fatalf("linked projection leaked on failed policy %v", err)
	}
	link.OperationID = "conversation-link-policy-failed"
	if _, err = s.IncidentAction(ctx, "actor", link); !errors.Is(err, unavailable) {
		t.Fatalf("action projection leaked on failed policy %v", err)
	}
}
