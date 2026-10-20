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
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestIncidentMessageActualQueryAndExecutionAdmission(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	query := embeddedDemoQueries()[0]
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
	snap := models4datatug.DetectiveQuerySnapshot{Version: 1, ActorID: "actor", SpaceID: r.SpaceID, ProjectID: r.Project, QueryID: "orders", Environment: "demo", Revision: models4datatug.SharedProjectQueryRevision(query), Fingerprint: hex.EncodeToString(digest[:]), Result: encoded, CreatedAt: s.now().UTC(), ExpiresAt: s.now().UTC().Add(time.Minute)}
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
