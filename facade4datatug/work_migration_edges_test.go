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
	for _, mode := range []string{"bad-case", "overflow-sequence", "too-many-links", "ambiguous-incident", "mapping-conflict", "original-corrupt", "work-collision", "mapping-collision", "original-collision", "missing-env", "missing-event", "wrong-event"} {
		t.Run(mode, func(t *testing.T) {
			f, plan := migrationEdgesFixture(t)
			want := ErrDetectiveUnavailable
			switch mode {
			case "bad-case":
				workBoundsPut(t, f, m.DetectiveCasesCollection, "case-one", detective.Case{ID: "other", Title: "bad", Version: 1, Status: "active"})
			case "overflow-sequence":
				workBoundsPut(t, f, m.DetectiveIncidentRecordsCollection, "INC-1", incidents.Incident{Ref: incidents.IncidentRef{StoreID: "retained", IncidentID: "INC-1"}, LastSeq: ^uint64(0), Status: incidents.StatusOpen})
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

func TestWorkMigrationPreservesCanonicalRecordsAndRejectsCorruptOriginals(t *testing.T) {
	f, plan := migrationEdgesFixture(t)
	if _, err := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); err != nil {
		t.Fatal(err)
	}
	f.create("case")
	f.create("incident")
	current, err := f.s.PlanMigration(f.ctx, "actor", f.space, f.project)
	if err != nil || current.Digest != plan.Digest || len(current.Entries) != 3 {
		t.Fatal("canonical records reimported", current, err)
	}
	for _, kind := range []string{"case", "incident"} {
		t.Run(kind, func(t *testing.T) {
			f, plan := migrationEdgesFixture(t)
			if _, err := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); err != nil {
				t.Fatal(err)
			}
			id := "case-one"
			if kind == "incident" {
				id = "INC-1"
			}
			mapID := workMigrationMappingID(kind, id)
			var entry WorkMigrationEntry
			for _, e := range plan.Entries {
				if e.Kind == kind && e.SourceID == id {
					entry = e
				}
			}
			raw := json.RawMessage(`[1]`)
			entry.SourceSHA256 = workHash(raw)
			workBoundsPut(t, f, workLegacyOriginals, mapID, raw)
			workBoundsPut(t, f, workLegacyMappings, mapID, entry)
			if _, err := f.s.PlanMigration(f.ctx, "actor", f.space, f.project); !errors.Is(err, ErrDetectiveUnavailable) {
				t.Fatal("corrupt original accepted", err)
			}
		})
	}
}

func TestWorkMigrationRequiresManagerAndConfiguredStorage(t *testing.T) {
	f, plan := migrationEdgesFixture(t)
	ref := contactFixtureRef(f.space, "developer")
	seedProjectContact(t, f.db, ref, "developer", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, string(m.ProjectRoleContributor))
	if _, err := f.s.PlanMigration(f.ctx, "developer", f.space, f.project); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatal(err)
	}
	if _, err := f.s.MigrateLegacy(f.ctx, "developer", f.space, f.project, plan.Digest); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatal(err)
	}
	f.s.mounted = nil
	if _, err := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); err == nil {
		t.Fatal("missing operational storage accepted")
	}
}

func TestWorkMigrationBoundsLargeBatchesAndCaseInventory(t *testing.T) {
	for _, large := range []bool{false, true} {
		t.Run(fmt.Sprint(large), func(t *testing.T) {
			f := newWorkTestFixture(t)
			count := 201
			if large {
				count = 12
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
				for n := 0; n < count; n++ {
					id := fmt.Sprintf("legacy-%03d", n)
					value := map[string]any{"id": id, "title": "Retained case", "status": "active", "version": 1}
					if large {
						value["retainedHistory"] = strings.Repeat("e", 200000)
					}
					if e := u.put(ctx, m.DetectiveCasesCollection, id, 1, value); e != nil {
						return e
					}
				}
				return u.flush(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := f.s.PlanMigration(f.ctx, "actor", f.space, f.project)
			if !large {
				if !errors.Is(err, ErrDetectiveCapacity) {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			first, err := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest)
			if err != nil || first.State != "migrating" || first.Imported < 1 || first.Imported >= count {
				t.Fatal("transaction byte budget not respected", first, err)
			}
			second, err := f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest)
			if err != nil || second.State != "ready" || second.Imported != count {
				t.Fatal(second, err)
			}
		})
	}
}

func TestWorkMigrationRejectsRelationCollisionAndCapacity(t *testing.T) {
	for _, capacity := range []bool{false, true} {
		t.Run(fmt.Sprint(capacity), func(t *testing.T) {
			f, plan := migrationEdgesFixture(t)
			incident := WorkLegacyID("incident", "retained/INC-1")
			count := 1
			if capacity {
				count = 200
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
				for n := 0; n < count; n++ {
					id := WorkLegacyID("case", "case-one")
					if capacity {
						id = fmt.Sprintf("retained-%d", n)
					}
					link := m.WorkLink{SourceID: id, Relation: "related", Target: m.WorkTarget{Kind: "work", ID: incident}, CreatedBy: "actor", CreatedAt: sharedTestTime}
					link.ID = m.WorkLinkID(link.SourceID, link.Relation, link.Target)
					if e := u.put(ctx, m.WorkLinksCollection, link.ID, 1, link); e != nil {
						return e
					}
				}
				return u.flush(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest)
			want := ErrDetectiveConflict
			if capacity {
				want = ErrDetectiveCapacity
			}
			if !errors.Is(err, want) {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkMigrationRejectsInvalidLegacyMetadataAndResolutionHistory(t *testing.T) {
	for _, mode := range []string{"blank-title", "invalid-incident", "missing-proof-event", "mismatched-proof-event", "excessive-events"} {
		t.Run(mode, func(t *testing.T) {
			f, _ := migrationEdgesFixture(t)
			if mode == "blank-title" {
				workBoundsPut(t, f, m.DetectiveCasesCollection, "case-one", detective.Case{ID: "case-one", Version: 1, Status: "active"})
			} else {
				err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					r, d := m.NewDetectiveDocumentRecord(f.space, f.project, m.DetectiveIncidentRecordsCollection, "INC-1")
					if e := tx.Get(ctx, r); e != nil {
						return e
					}
					var incident incidents.Incident
					if e := json.Unmarshal(d.Payload, &incident); e != nil {
						return e
					}
					incident.LastSeq = 2
					incident.Status = incidents.StatusResolved
					incident.Resolution = &incidents.ResolvedPayload{}
					incident.ResolutionEventID = "missing-resolution"
					if mode == "invalid-incident" {
						incident.Ref.IncidentID = "wrong-id"
					}
					if mode == "excessive-events" {
						incident.LastSeq = hostedIncidentMaxEvents + 1
					}
					d.Revision = int64(incident.LastSeq)
					d.Payload, _ = json.Marshal(incident)
					if e := tx.Set(ctx, r); e != nil {
						return e
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if mode == "mismatched-proof-event" {
					workBoundsPut(t, f, m.DetectiveIncidentEventsCollection, hostedIncidentEventID("INC-1", 2), incidents.Event{ID: "not-resolution", Type: incidents.EventIncidentStatus})
				}
			}
			plan, err := f.s.PlanMigration(f.ctx, "actor", f.space, f.project)
			if mode == "invalid-incident" {
				if !errors.Is(err, ErrDetectiveUnavailable) {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.s.MigrateLegacy(f.ctx, "actor", f.space, f.project, plan.Digest); err == nil {
				t.Fatal("invalid retained metadata/history imported")
			}
		})
	}
}
