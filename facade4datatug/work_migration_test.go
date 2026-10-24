package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

type migrationTestMount struct{ db dal.DB }

func (m migrationTestMount) ID() string { return "work-migration-db" }
func (m migrationTestMount) DB() dal.DB { return m.db }

func TestWorkMigrationBatchesResumeAndRetainOriginalEvidence(t *testing.T) {
	ctx := context.Background()
	db, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewWorkService(project, migrationTestMount{db}, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "demo-identity"}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: created.SpaceID, project: created.ProjectID, at: sharedTestTime}
		for n := 0; n < 21; n++ {
			id := fmt.Sprintf("case-%02d", n)
			c := detective.Case{ID: id, Title: "Investigation", Status: "active", Version: 1, Context: map[string]detective.InputValue{}, IncidentRefs: []string{"incident-store/INC-1", "missing-store/INC-9"}, Evidence: []detective.EvidenceRef{{ID: "e", Kind: "external", Ref: "https://example.test/evidence"}}, CreatedAt: sharedTestTime, UpdatedAt: sharedTestTime}
			if e := u.put(ctx, m.DetectiveCasesCollection, id, 1, c); e != nil {
				return e
			}
		}
		ref := incidents.IncidentRef{StoreID: "incident-store", IncidentID: "INC-1"}
		who := incidents.Actor{Kind: incidents.ActorHuman, ID: "actor"}
		body, _ := json.Marshal(incidents.CreatedPayload{UID: "original-incident", Title: "Delayed shipment", Reporter: who, Projects: []incidents.ProjectRef{hostedIncidentProject(created.SpaceID, created.ProjectID, "demo")}})
		event := incidents.Event{ID: "original-create", Seq: 1, At: sharedTestTime, VisibleAt: sharedTestTime, Incident: ref, Actor: who, Type: incidents.EventIncidentCreated, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: body}
		incident, e := incidents.Fold([]incidents.Event{event}, nil)
		if e != nil {
			return e
		}
		if e = u.put(ctx, m.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, 1), 1, event); e != nil {
			return e
		}
		if e = u.put(ctx, m.DetectiveIncidentRecordsCollection, ref.IncidentID, 1, incident); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	planned, err := service.PlanMigration(ctx, "actor", created.SpaceID, created.ProjectID)
	if err != nil || planned.Cases != 21 || planned.Incidents != 1 || planned.RelatedLinks != 21 || planned.UnresolvedLegacyLinks != 21 {
		t.Fatalf("plan: %+v %v", planned, err)
	}
	if _, err = service.MigrateLegacy(ctx, "actor", created.SpaceID, created.ProjectID, strings.Repeat("0", 64)); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("wrong digest: %v", err)
	}
	// A legitimate legacy update after dry-run invalidates the whole plan.
	err = db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		var c detective.Case
		if e := readDetectiveTyped(ctx, tx, created.SpaceID, created.ProjectID, m.DetectiveCasesCollection, "case-20", &c); e != nil {
			return e
		}
		c.Version++
		c.Title = "Changed after planning"
		u := &workUnit{tx: tx, space: created.SpaceID, project: created.ProjectID, at: sharedTestTime}
		if e := u.put(ctx, m.DetectiveCasesCollection, c.ID, c.Version, c); e != nil {
			return e
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.MigrateLegacy(ctx, "actor", created.SpaceID, created.ProjectID, planned.Digest); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("stale source plan accepted: %v", err)
	}
	planned, err = service.PlanMigration(ctx, "actor", created.SpaceID, created.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.MigrateLegacy(ctx, "actor", created.SpaceID, created.ProjectID, planned.Digest)
	if err != nil || first.Imported != 20 || first.State != "migrating" {
		t.Fatalf("batch 1: %+v %v", first, err)
	}
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var capacity struct {
			Count int `json:"count"`
		}
		if e := readDetectiveTyped(ctx, tx, created.SpaceID, created.ProjectID, m.WorkControlCollection, "capacity", &capacity); e != nil {
			return e
		}
		if capacity.Count != 22 {
			t.Fatalf("pending imports not reserved: %d", capacity.Count)
		}
		_, e := workLegacyAuthority(ctx, tx, created.SpaceID, created.ProjectID, "case", "case-00")
		return e
	})
	if !errors.Is(err, ErrWorkMigrationRequired) {
		t.Fatalf("migration fence: %v", err)
	}
	second, err := service.MigrateLegacy(ctx, "actor", created.SpaceID, created.ProjectID, planned.Digest)
	if err != nil || second.Imported != 22 || second.State != "ready" {
		t.Fatalf("batch 2: %+v %v", second, err)
	}
	replay, err := service.MigrateLegacy(ctx, "actor", created.SpaceID, created.ProjectID, planned.Digest)
	if err != nil || replay.Imported != 22 || replay.State != "ready" {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	err = db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var capacity struct {
			Count int `json:"count"`
		}
		if e := readDetectiveTyped(ctx, tx, created.SpaceID, created.ProjectID, m.WorkControlCollection, "capacity", &capacity); e != nil {
			return e
		}
		if capacity.Count != 22 {
			t.Fatalf("resume double-counted imports: %d", capacity.Count)
		}
		item, e := workLegacyAuthority(ctx, tx, created.SpaceID, created.ProjectID, "case", "case-00")
		if e != nil {
			return e
		}
		if item == nil || item.Case.LegacyCaseID != "case-00" || item.OwnerID != "actor" {
			t.Fatalf("mapping: %+v", item)
		}
		_, original, e := readDetectiveDocument(ctx, tx, created.SpaceID, created.ProjectID, workLegacyOriginals, workMigrationMappingID("case", "case-00"))
		if e != nil {
			return e
		}
		var c detective.Case
		if json.Unmarshal(original.Payload, &c) != nil || len(c.Evidence) != 1 || c.Evidence[0].Ref != "https://example.test/evidence" {
			t.Fatalf("original evidence lost: %s", original.Payload)
		}
		var current detective.Case
		if e = readDetectiveTyped(ctx, tx, created.SpaceID, created.ProjectID, m.DetectiveCasesCollection, "case-00", &current); e != nil {
			return e
		}
		if current.WorkItemID != item.ID || current.Version != 1 || len(current.Evidence) != 1 || current.Title != item.Title {
			t.Fatalf("canonical view lost extension state: %+v", current)
		}
		target := m.WorkTarget{Kind: "work", ID: WorkLegacyID("incident", "incident-store/INC-1")}
		var link m.WorkLink
		if e = readDetectiveTyped(ctx, tx, created.SpaceID, created.ProjectID, m.WorkLinksCollection, m.WorkLinkID(item.ID, "related", target), &link); e != nil {
			return e
		}
		if link.Target != target || link.SourceID != item.ID {
			t.Fatalf("canonical relation missing: %+v", link)
		}
		_, e = workLegacyAuthority(ctx, tx, created.SpaceID, created.ProjectID, "case", "missing")
		if !errors.Is(e, ErrWorkMigrationRequired) {
			t.Fatalf("unmapped legacy writer accepted: %v", e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.PlanMigration(ctx, "outsider", created.SpaceID, created.ProjectID); err == nil {
		t.Fatal("unauthorized migration allowed")
	}
}

func TestWorkLegacyIDsPreserveSourceIdentity(t *testing.T) {
	for _, id := range []string{"case-1", strings.Repeat("a", 128)} {
		if !detectiveID(WorkLegacyID("case", id)) {
			t.Fatalf("invalid canonical ID: %s", WorkLegacyID("case", id))
		}
	}
	if WorkLegacyID("incident", "store-a/INC-1") == WorkLegacyID("incident", "store-b/INC-1") {
		t.Fatal("store identity collision")
	}
}
