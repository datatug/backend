package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func incidentMessageFixture(t *testing.T) (*DetectiveService, HostedIncidentAction) {
	t.Helper()
	_, project := sharedProjectQueryServiceFixture(t)
	s, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store, err := NewHostedIncidentStore(project, "detective-incidents")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ref, err := s.CreateOrResumeDemo(context.Background(), "actor", DetectiveDemoProjectRequest{OperationID: "conversation-demo"})
	if err != nil {
		t.Fatal(err)
	}
	order := apicontract.NewIntegerValue("11045")
	created, err := s.IncidentAction(context.Background(), "actor", HostedIncidentAction{Context: map[string]detective.InputValue{"order_id": {Scalar: &order}}, Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "conversation-create", Type: "create", Environment: "demo", Title: "Shipping request"})
	if err != nil {
		t.Fatal(err)
	}
	seq := created.Incident.LastSeq
	return s, HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, Environment: "demo", IncidentRef: created.Incident.Ref.String(), OperationID: "conversation-message", Type: "append-message", ExpectedSeq: &seq, Message: &HostedIncidentMessage{Body: "Where is the routing table?", Assertion: incidents.AssertionQuestion}}
}

func TestHostedIncidentConversationPersistsRetryAndSequence(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 10, 20, 20, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return at }
	first, err := s.IncidentAction(ctx, "actor", r)
	if err != nil {
		t.Fatal(err)
	}
	if first.Event == nil || first.Event.Seq != 2 || first.Event.Actor.ID != "actor" || first.Event.Actor.Via != "web" || !first.Event.At.Equal(at) || first.Event.Assertion.Kind != incidents.AssertionQuestion {
		t.Fatalf("bad event %+v", first)
	}
	s.now = func() time.Time { return at.Add(time.Minute) }
	retry, err := s.IncidentAction(ctx, "actor", r)
	if err != nil || !retry.Replayed || retry.Event.ID != first.Event.ID || !retry.Event.At.Equal(at) {
		t.Fatalf("retry %+v %v", retry, err)
	}
	changed := r
	changed.Message = &HostedIncidentMessage{Body: "different"}
	if _, err = s.IncidentAction(ctx, "actor", changed); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("changed payload %v", err)
	}
	stale := r
	stale.OperationID = "concurrent-message"
	if _, err = s.IncidentAction(ctx, "actor", stale); !errors.Is(err, incidents.ErrSequenceConflict) {
		t.Fatalf("sequence collision %v", err)
	}
	if _, err = s.IncidentAction(ctx, "stranger", r); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign actor %v", err)
	}
	page, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 1)
	if err != nil || len(page.Events) != 1 || !page.HasMore || page.NextAfterSeq != 1 {
		t.Fatalf("first page %+v %v", page, err)
	}
	page, err = s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, page.NextAfterSeq, 1)
	if err != nil || len(page.Events) != 1 || page.HasMore || page.Events[0].ID != first.Event.ID || page.NextAfterSeq != 2 {
		t.Fatalf("second page %+v %v", page, err)
	}
	if _, err = s.IncidentEvents(ctx, "stranger", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 1); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign history %v", err)
	}
	if _, err = s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "qa", r.IncidentRef, 0, 1); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign env %v", err)
	}
	if _, err = s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 3, 1); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("future cursor %v", err)
	}
	if _, err = s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 101); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unbounded page %v", err)
	}
}

func TestHostedIncidentConversationTypedRefsRecheckOnRetryAndRead(t *testing.T) {
	s, r := incidentMessageFixture(t)
	ctx := context.Background()
	// The normal demo already has real saved queries. The attachment is a query
	// definition reference, never mislabeled as a run or a verified outcome.
	ref := incidents.ArtifactRef{Kind: incidents.RefQuery, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "invented-query"}}
	r.Message.Refs = []incidents.ArtifactRef{ref}
	if _, err := s.IncidentAction(ctx, "actor", r); err == nil {
		t.Fatal("invented query accepted")
	}
	ref.Kind = incidents.RefCheck
	ref.Artifact.ID = "validate-invoice"
	r.Message.Refs = []incidents.ArtifactRef{ref}
	first, err := s.IncidentAction(ctx, "actor", r)
	if err != nil {
		t.Fatalf("real check definition attachment %v", err)
	}
	if len(first.Event.Refs) != 1 {
		t.Fatal("attachment lost")
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		q, _ := models4datatug.NewDetectiveDocumentRecord(r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, "validate-invoice")
		return tx.Delete(ctx, q.Key())
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("revoked retry %v", err)
	}
	page, err := s.IncidentEvents(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 1, 1)
	if err != nil || len(page.Events) != 0 || page.NextAfterSeq != 2 || page.HasMore {
		t.Fatalf("withheld cursor %+v %v", page, err)
	}
	detail, err := s.ProjectIncident(ctx, "actor", r.SpaceID, r.Project, "demo", r.IncidentRef)
	if err != nil || len(detail.Incident.Notes) != 0 || len(detail.Incident.AssetRefs) != 0 {
		t.Fatalf("revoked detail leaked %+v %v", detail, err)
	}
	summaries, err := s.ProjectIncidents(ctx, "actor", r.SpaceID, r.Project, "demo")
	if err != nil || len(summaries.Incidents) != 1 || len(summaries.Incidents[0].Notes) != 0 || len(summaries.Incidents[0].AssetRefs) != 0 {
		t.Fatalf("revoked summary leaked %+v %v", summaries, err)
	}
	r.OperationID = "different-refs"
	r.Message.Refs = []incidents.ArtifactRef{{Kind: incidents.RefQuery, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: "foreign", Environment: "demo", ID: "query"}}}
	if _, err = s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign typed ref %v", err)
	}
	r.Message.Refs = []incidents.ArtifactRef{{Kind: incidents.RefBoard, Artifact: &incidents.ProjectArtifactRef{StoreID: "firestore", ProjectID: r.Project, Environment: "demo", ID: "board"}}}
	if _, err = s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unsupported ref %v", err)
	}
	r.Message.Refs = []incidents.ArtifactRef{{Kind: incidents.RefExecution, Execution: &incidents.ExecutionRef{StoreID: "firestore", ProjectID: r.Project, ExecutionID: "invented-run"}}}
	if _, err = s.IncidentAction(ctx, "actor", r); !errors.Is(err, ErrDetectiveSnapshot) {
		t.Fatalf("invented execution %v", err)
	}
}

func TestHostedIncidentMessageShape(t *testing.T) {
	_, r := incidentMessageFixture(t)
	for name, mutate := range map[string]func(*HostedIncidentAction){
		"system assertion":  func(r *HostedIncidentAction) { r.Message.Assertion = incidents.AssertionDeterministicResult },
		"empty":             func(r *HostedIncidentAction) { r.Message.Body = "  " },
		"oversize":          func(r *HostedIncidentAction) { r.Message.Body = strings.Repeat("x", 4001) },
		"ambiguous version": func(r *HostedIncidentAction) { r.IfMatch = 1 },
		"no sequence":       func(r *HostedIncidentAction) { r.ExpectedSeq = nil },
		"case mutation":     func(r *HostedIncidentAction) { r.CaseID = "case" },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := r
			m := *r.Message
			candidate.Message = &m
			mutate(&candidate)
			if incidentActionShape(candidate) {
				t.Fatal("invalid shape admitted")
			}
		})
	}
	old := r
	old.Type = "create"
	old.Title = "title"
	old.IncidentRef = ""
	if incidentActionShape(old) {
		t.Fatal("create accepted message/expectedSeq fields")
	}

}

func TestHostedIncidentConversationConcurrentExpectedSequence(t *testing.T) {
	s, r := incidentMessageFixture(t)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, id := range []string{"writer-one", "writer-two"} {
		request := r
		request.OperationID = id
		go func() { <-start; _, err := s.IncidentAction(context.Background(), "actor", request); results <- err }()
	}
	close(start)
	successes, conflicts := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			successes++
		} else if errors.Is(err, incidents.ErrSequenceConflict) {
			conflicts++
		} else {
			t.Fatalf("unexpected concurrent append error %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes=%d conflicts=%d", successes, conflicts)
	}
	page, err := s.IncidentEvents(context.Background(), "actor", r.SpaceID, r.Project, "demo", r.IncidentRef, 0, 100)
	if err != nil || len(page.Events) != 2 {
		t.Fatalf("concurrent history %+v %v", page, err)
	}
}
