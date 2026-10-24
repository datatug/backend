package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func migrationEdgesFixture(t *testing.T) (*workTestFixture, WorkMigrationReport) {
	t.Helper()
	f := newWorkTestFixture(t)
	ref := incidents.IncidentRef{StoreID: "retained", IncidentID: "INC-1"}
	actor := incidents.Actor{Kind: incidents.ActorHuman, ID: "actor"}
	payload, _ := json.Marshal(incidents.CreatedPayload{UID: "retained-incident", Title: "Retained shipment", Reporter: actor, Projects: []incidents.ProjectRef{hostedIncidentProject(f.space, f.project, "demo")}})
	event := incidents.Event{ID: "original", Seq: 1, At: sharedTestTime, VisibleAt: sharedTestTime, Incident: ref, Actor: actor, Type: incidents.EventIncidentCreated, Assertion: incidents.Assertion{Kind: incidents.AssertionClaim}, Payload: payload}
	projection, err := incidents.Fold([]incidents.Event{event}, nil)
	if err != nil {
		t.Fatal(err)
	}
	workBoundsPut(t, f, m.DetectiveIncidentEventsCollection, hostedIncidentEventID(ref.IncidentID, 1), event)
	workBoundsPut(t, f, m.DetectiveIncidentRecordsCollection, ref.IncidentID, projection)
	for _, id := range []string{"case-one", "case-two"} {
		workBoundsPut(t, f, m.DetectiveCasesCollection, id, detective.Case{ID: id, Title: "Retained case", Status: "closed", ClosureReason: "Retained evidence accepted", Version: 1, CreatedAt: sharedTestTime, UpdatedAt: sharedTestTime, IncidentRefs: []string{ref.String(), ref.String(), "missing/INC-9"}, Evidence: []detective.EvidenceRef{{ID: "e", Kind: "external", Ref: "https://example.test/evidence"}}})
	}
	plan, err := f.s.PlanMigration(f.ctx, "actor", f.space, f.project)
	if err != nil {
		t.Fatal(err)
	}
	return f, plan
}

func TestWorkMigrationRecoversEveryPersistenceInterruption(t *testing.T) {
	for _, mode := range []string{"plan", "import", "replanned-import"} {
		t.Run(mode, func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f, plan := migrationEdgesFixture(t)
				if mode == "replanned-import" {
					if _, err := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); err != nil {
						t.Fatal(err)
					}
				}
				fault := &workIOFault{target: boundary}
				f.inject(fault)
				var err error
				if mode == "import" {
					_, err = f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest)
				} else {
					_, err = f.s.PlanMigration(f.ctx, "actor", f.space, f.project)
				}
				f.s.project.db = f.db
				if boundary == 0 {
					if err != nil {
						t.Fatal(err)
					}
					observed = fault.count
				} else if err == nil || !fault.triggered {
					t.Fatalf("boundary %d did not reject interrupted %s: %v", boundary, mode, err)
				}
				if mode == "import" && boundary > 0 {
					err = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
						_, v, e := readWorkMigrationControl(ctx, tx, f.space, f.project)
						if e != nil {
							return e
						}
						if v != 0 {
							t.Fatal("failed batch advanced migration cursor")
						}
						for _, entry := range plan.Entries {
							r, _, e := readDetectiveDocument(ctx, tx, f.space, f.project, m.WorkItemsCollection, entry.WorkID)
							if e != nil {
								return e
							}
							if r.Exists() {
								t.Fatal("failed batch committed a canonical item")
							}
						}
						return nil
					})
					if err != nil {
						t.Fatal(err)
					}
				}
				result, err := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest)
				if err != nil || result.State != "ready" || result.Imported != 3 {
					t.Fatalf("retry boundary%d: %+v %v", boundary, result, err)
				}
				restored, err := f.s.PlanMigration(f.ctx, "actor", f.space, f.project)
				if err != nil || restored.Digest != plan.Digest || restored.Imported != 3 || restored.RelatedLinks != 2 {
					t.Fatalf("stable retained plan: %+v %v", restored, err)
				}
				detail := f.get(WorkLegacyID("case", "case-one"))
				if detail.Item.Closure == nil || detail.Item.Closure.Summary != "Retained evidence accepted" || len(detail.Links) != 1 {
					t.Fatal("retry lost closure or duplicated links")
				}
			}
		})
	}
}

func TestWorkMigrationRejectsInvalidInputsAndCorruptControl(t *testing.T) {
	f, plan := migrationEdgesFixture(t)
	var absent *WorkService
	if _, e := absent.PlanMigration(f.ctx, "actor", f.space, f.project); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	if _, e := absent.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
	if _, e := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, "bad"); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
	original := f.s.environments
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return nil, ErrDetectiveUnauthorized
	}
	if _, e := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal(e)
	}
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) { return nil, nil }
	if _, e := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	f.s.environments = original
	for _, control := range []workMigrationControl{{SchemaVersion: 2, State: "ready"}, {SchemaVersion: 1, State: "unknown"}, {SchemaVersion: 1, State: "migrating", Cursor: 2, Total: 1}} {
		workBoundsPut(t, f, m.WorkControlCollection, workMigrationControlID, control)
		if _, e := f.s.PlanMigration(f.ctx, "actor", f.space, f.project); !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatal(e)
		}
	}
	workBoundsPut(t, f, m.WorkControlCollection, workMigrationControlID, workMigrationControl{SchemaVersion: 1, State: "migrating", Digest: strings.Repeat("a", 64)})
	if _, e := f.s.PlanMigration(f.ctx, "actor", f.space, f.project); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal(e)
	}
	if _, e := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal(e)
	}
	workBoundsPut(t, f, m.WorkControlCollection, workMigrationControlID, workMigrationControl{SchemaVersion: 1, State: "migrating", Digest: plan.Digest, Total: 4})
	if _, e := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatal(e)
	}
}

func TestWorkMigrationLegacyConversionBoundaries(t *testing.T) {
	source := workMigrationSource{entry: WorkMigrationEntry{Kind: "case", WorkID: "case_legacy"}}
	for _, raw := range []string{"{", `{"title":"","status":"active"}`, `{"title":"case","status":"unknown"}`} {
		source.payload = json.RawMessage(raw)
		if _, e := workItemFromLegacy(source, "actor", "space", "project", sharedTestTime); !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatal(e)
		}
	}
	source.payload = json.RawMessage(`{"id":"legacy","title":"case","status":"archived","closureReason":"Retained"}`)
	item, e := workItemFromLegacy(source, "actor", "space", "project", sharedTestTime)
	if e != nil || item.CreatedAt != sharedTestTime || item.UpdatedAt != sharedTestTime || item.Closure.Summary != "Retained" {
		t.Fatal(item, e)
	}
	source.entry.Kind = "incident"
	source.payload = json.RawMessage("{")
	if _, e = workItemFromLegacy(source, "actor", "space", "project", sharedTestTime); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal(e)
	}
	source.entry.Kind = "unknown"
	if _, e = workItemFromLegacy(source, "actor", "space", "project", sharedTestTime); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
}

func TestWorkMigrationRejectsAmbiguousOrInvalidInventory(t *testing.T) {
	for _, mode := range []string{"bad-case", "too-many-links", "ambiguous-incident", "mapping-conflict", "original-corrupt", "work-collision", "mapping-collision", "original-collision", "missing-env", "missing-event", "wrong-event"} {
		t.Run(mode, func(t *testing.T) {
			f, plan := migrationEdgesFixture(t)
			want := ErrDetectiveUnavailable
			switch mode {
			case "bad-case":
				workBoundsPut(t, f, m.DetectiveCasesCollection, "case-one", detective.Case{ID: "other", Title: "bad", Version: 1, Status: "active"})
			case "too-many-links":
				c := detective.Case{ID: "case-one", Title: "case", Version: 1, Status: "active", IncidentRefs: make([]string, 21)}
				workBoundsPut(t, f, m.DetectiveCasesCollection, c.ID, c)
				want = ErrDetectiveCapacity
			case "ambiguous-incident":
				workBoundsPut(t, f, m.DetectiveIncidentRecordsCollection, "INC-1", incidents.Incident{Ref: incidents.IncidentRef{StoreID: "retained", IncidentID: "INC-1"}, LastSeq: 1, Status: incidents.StatusOpen})
				want = ErrWorkMigrationRequired
			case "mapping-conflict", "original-corrupt":
				if _, e := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); e != nil {
					t.Fatal(e)
				}
				id := workMigrationMappingID("case", "case-one")
				if mode == "mapping-conflict" {
					workBoundsPut(t, f, workLegacyMappings, id, WorkMigrationEntry{WorkID: "other"})
				} else {
					workBoundsPut(t, f, workLegacyOriginals, id, map[string]any{"changed": true})
				}
			case "work-collision":
				workBoundsPut(t, f, m.WorkItemsCollection, plan.Entries[0].WorkID, map[string]any{"collision": true})
				want = ErrDetectiveConflict
			case "mapping-collision":
				workBoundsPut(t, f, workLegacyMappings, workMigrationMappingID("incident", "INC-1"), map[string]any{"collision": true})
				want = ErrDetectiveConflict
			case "original-collision":
				workBoundsPut(t, f, workLegacyOriginals, workMigrationMappingID("incident", "INC-1"), map[string]any{"collision": true})
				want = ErrDetectiveConflict
			case "missing-env":
				f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
					return []m.WorkEnvironment{{EnvironmentID: "other", IdentityDomain: "other"}}, nil
				}
				want = ErrDetectiveUnauthorized
			case "missing-event":
				workBoundsPut(t, f, m.DetectiveIncidentEventsCollection, hostedIncidentEventID("INC-1", 1), map[string]any{})
			case "wrong-event":
				workBoundsPut(t, f, m.DetectiveIncidentEventsCollection, hostedIncidentEventID("INC-1", 1), incidents.Event{Type: incidents.EventIncidentCreated, Incident: incidents.IncidentRef{StoreID: "other", IncidentID: "INC-1"}})
			}
			var e error
			if mode == "work-collision" || mode == "mapping-collision" || mode == "original-collision" || mode == "missing-env" || mode == "missing-event" || mode == "wrong-event" {
				_, e = f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest)
			} else {
				_, e = f.s.PlanMigration(f.ctx, "actor", f.space, f.project)
			}
			if !errors.Is(e, want) {
				t.Fatalf("%s: %v want %v", mode, e, want)
			}
		})
	}
}
