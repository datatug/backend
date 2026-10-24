package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestWorkSpecializedTransitionsRecoverEveryPersistenceInterruption(t *testing.T) {
	outcome := func(status string) string {
		if status == "resolved" || status == "watching" || status == "closed" {
			return "resolved"
		}
		return ""
	}
	statuses := []string{"investigating", "recovering", "resolved", "watching", "closed", "investigating"}
	for stage, status := range statuses {
		t.Run(fmt.Sprintf("%d-%s", stage, status), func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f := newWorkTestFixture(t)
				current := f.create("incident")
				for n := 0; n < stage; n++ {
					current = f.action(m.WorkAction{Action: "transition", ItemID: current.Item.ID, ExpectedVersion: current.Item.Version, Status: statuses[n], Summary: "Explicit recovery decision", Outcome: outcome(statuses[n])})
				}
				request := m.WorkAction{OperationID: "recover-transition", Action: "transition", ItemID: current.Item.ID, ExpectedVersion: current.Item.Version, Status: status, Summary: "Explicit recovery decision", Outcome: outcome(status)}
				fault := &workIOFault{target: boundary}
				f.inject(fault)
				result, err := f.request(request)
				f.s.project.db = f.db
				if boundary == 0 {
					if err != nil {
						t.Fatal(err)
					}
					observed = fault.count
				} else if err == nil && (!fault.triggered || result.Capabilities.CanEdit) {
					t.Fatalf("boundary%d did not reject/degrade interrupted transition", boundary)
				}
				recovered := f.action(request)
				if recovered.Item.Version != current.Item.Version+1 || recovered.Item.Status != status || len(recovered.Activity) != len(current.Activity)+1 {
					t.Fatalf("boundary%d lost/duplicated transition", boundary)
				}
				err = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
					var native incidents.Incident
					if e := readDetectiveTyped(ctx, tx, f.space, f.project, m.DetectiveIncidentRecordsCollection, recovered.Item.Incident.LegacyRef.IncidentID, &native); e != nil {
						return e
					}
					if string(native.Status) != status {
						t.Fatalf("native/canonical status drift: %s/%s", native.Status, status)
					}
					if stage == 5 && (native.ResolutionEpoch != 1 || native.Resolution != nil || native.ResolutionEventID != "" || native.Outcome != "") {
						t.Fatalf("reopen did not fence old proof: %+v", native)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestWorkSpecializedMetadataRejectsInvalidObjectsAndBindings(t *testing.T) {
	for _, raw := range []string{"{", "null", "[]"} {
		if _, e := stripWorkMetadata(m.DetectiveCasesCollection, []byte(raw)); !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatalf("strip %s: %v", raw, e)
		}
	}
	if _, e := stripWorkMetadata("unknown", []byte(`{}`)); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal(e)
	}
	f := newWorkTestFixture(t)
	c := f.create("case")
	i := f.create("incident")
	for _, mode := range []string{"invalid-json", "null", "typed-invalid", "case-mismatch", "incident-mismatch", "kind-mismatch", "absent-work"} {
		t.Run(mode, func(t *testing.T) {
			doc := m.DetectiveDocument{SpaceID: f.space, ProjectID: f.project, WorkItemID: c.Item.ID, Kind: m.DetectiveCasesCollection, ID: c.Item.Case.LegacyCaseID, Payload: []byte(`{}`)}
			switch mode {
			case "invalid-json":
				doc.Payload = []byte("{")
			case "null":
				doc.Payload = []byte("null")
			case "typed-invalid":
				doc.Payload = []byte(`{"title":[]}`)
			case "case-mismatch":
				doc.ID = "another-case"
			case "incident-mismatch":
				doc.Kind = m.DetectiveIncidentRecordsCollection
				doc.WorkItemID = i.Item.ID
				doc.ID = "another-incident"
			case "kind-mismatch":
				doc.Kind = "other"
			case "absent-work":
				doc.WorkItemID = "absent"
			}
			err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error { return hydrateWorkDocument(ctx, tx, &doc) })
			if err == nil {
				t.Fatal("invalid extension hydrated")
			}
		})
	}
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := u.putExtension(ctx, m.DetectiveCasesCollection, c.Item.Case.LegacyCaseID, "other-work", 1, detective.Case{}); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatal(e)
		}
		if e := u.putExtension(ctx, m.DetectiveCasesCollection, "new-extension", c.Item.ID, 1, func() {}); e == nil {
			t.Fatal("unencodable extension accepted")
		}
		if len(u.writes) != 0 {
			t.Fatal("rejected extension staged a write")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWorkSpecializedTransitionRejectsMissingOrInvalidRetainedEvidence(t *testing.T) {
	for _, mode := range []string{"missing-ref", "bad-json", "zero-seq", "over-capacity", "missing-event", "invalid-event"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			item := f.create("incident").Item
			if mode == "missing-ref" {
				item.Incident.LegacyRef = nil
			} else if mode == "missing-event" || mode == "invalid-event" {
				workBoundsPut(t, f, m.DetectiveIncidentRecordsCollection, item.Incident.LegacyRef.IncidentID, incidents.Incident{LastSeq: 2})
				if mode == "invalid-event" {
					workBoundsPut(t, f, m.DetectiveIncidentEventsCollection, hostedIncidentEventID(item.Incident.LegacyRef.IncidentID, 2), incidents.Event{ID: "invalid", Seq: 2})
				}
			} else {
				var raw any = map[string]any{"lastSeq": 0}
				if mode == "bad-json" {
					raw = []string{"wrong-shape"}
				}
				if mode == "over-capacity" {
					raw = map[string]any{"lastSeq": hostedIncidentMaxEvents}
				}
				if mode == "bad-json" {
					err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
						r, d := m.NewDetectiveDocumentRecord(f.space, f.project, m.DetectiveIncidentRecordsCollection, item.Incident.LegacyRef.IncidentID)
						if e := tx.Get(ctx, r); e != nil {
							return e
						}
						d.Payload = []byte(`["wrong-shape"]`)
						return tx.Set(ctx, r)
					})
					if err != nil {
						t.Fatal(err)
					}
				} else {
					workBoundsPut(t, f, m.DetectiveIncidentRecordsCollection, item.Incident.LegacyRef.IncidentID, raw)
				}
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
				return f.s.transitionWorkIncident(ctx, u, "actor", &item, m.WorkAction{OperationID: "unsafe", Action: "transition", Status: "investigating", Summary: "Investigate"})
			})
			if err == nil {
				t.Fatal("invalid retained evidence accepted")
			}
			if current := f.get(item.ID); current.Item.Version != item.Version {
				t.Fatal("failed native transition changed Work")
			}
		})
	}
}

func TestWorkSpecializedCaseClosureAndLegacyMalformedReferences(t *testing.T) {
	f := newWorkTestFixture(t)
	current := f.create("case")
	current = f.action(m.WorkAction{Action: "transition", ItemID: current.Item.ID, ExpectedVersion: current.Item.Version, Status: "closed", Summary: "Evidence complete"})
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var c detective.Case
		if e := readDetectiveTyped(ctx, tx, f.space, f.project, m.DetectiveCasesCollection, current.Item.Case.LegacyCaseID, &c); e != nil {
			return e
		}
		if c.ClosureReason != "Evidence complete" {
			t.Fatal("canonical closure missing from native read")
		}
		refs, e := workCaseIncidentRefs(ctx, tx, current.Item, []string{"historical free text", "historical free text", "missing/INC-1"})
		if e != nil {
			return e
		}
		if len(refs) != 2 {
			t.Fatalf("lost/duplicated retained unresolved refs: %v", refs)
		}
		_, e = workLegacyAuthority(ctx, tx, f.space, f.project, "query", "anything")
		if !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatal(e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWorkSpecializedAuthorizationAndResolutionStagingFailClosed(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("case").Item
	err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := authorizeLegacyWorkMutation(ctx, tx, f.s.project, "outsider", f.space, f.project, "case", item.Case.LegacyCaseID, false)
		if e == nil {
			t.Fatal("outsider native edit admitted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	closed := f.action(m.WorkAction{Action: "transition", ItemID: item.ID, ExpectedVersion: item.Version, Status: "closed", Summary: "Complete"})
	archived := f.action(m.WorkAction{Action: "transition", ItemID: item.ID, ExpectedVersion: closed.Item.Version, Status: "archived", Summary: "Archive retained evidence"})
	err = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := authorizeLegacyWorkMutation(ctx, tx, f.s.project, "actor", f.space, f.project, "case", archived.Item.Case.LegacyCaseID, false)
		if !errors.Is(e, ErrDetectiveConflict) {
			t.Fatal(e)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	incident := f.create("incident")
	incident = f.action(m.WorkAction{Action: "transition", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Status: "investigating", Summary: "Investigate"})
	incident = f.action(m.WorkAction{Action: "transition", ItemID: incident.Item.ID, ExpectedVersion: incident.Item.Version, Status: "recovering", Summary: "Recover"})
	for _, boundary := range []int{1, 2} {
		err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			fault := &workIOFault{target: boundary}
			_, e := prepareWorkResolve(ctx, workFaultWrite{tx, fault}, hostedIncidentScope{actor: "actor", space: f.space, project: f.project, environment: "demo"}, incident.Item, HostedIncidentAction{OperationID: "native-stage", HumanNote: "Verified"}, sharedTestTime)
			if e == nil || !fault.triggered {
				t.Fatal("resolution staging ignored storage failure")
			}
			return e
		})
		if err == nil {
			t.Fatal("failed staging committed")
		}
	}
	if f.get(incident.Item.ID).Item.Version != incident.Item.Version {
		t.Fatal("failed resolution changed metadata")
	}
}

func TestWorkSpecializedConstructorsAndResolutionGuards(t *testing.T) {
	f := newWorkTestFixture(t)
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		badCase := m.WorkItem{ID: "bad/id", Type: "case", Title: "Case", Case: &m.WorkCase{}}
		if e := f.s.specializedMutation(ctx, u, "actor", &badCase, m.WorkAction{Action: "create"}); e == nil {
			t.Fatal("bad case ID accepted")
		}
		badIncident := m.WorkItem{ID: "valid", Type: "incident", Incident: &m.WorkIncident{Environment: "demo"}}
		absent := &WorkService{}
		if e := absent.specializedMutation(ctx, u, "actor", &badIncident, m.WorkAction{Action: "create"}); e == nil {
			t.Fatal("missing incident store accepted")
		}
		if e := f.s.specializedMutation(ctx, u, "actor", &badIncident, m.WorkAction{Action: "create", OperationID: "bad-title"}); e == nil {
			t.Fatal("invalid incident domain metadata accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, withCriterion := range []bool{false, true} {
		item := f.create("incident").Item
		if withCriterion {
			err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, d := m.NewDetectiveDocumentRecord(f.space, f.project, m.DetectiveIncidentRecordsCollection, item.Incident.LegacyRef.IncidentID)
				if e := tx.Get(ctx, r); e != nil {
					return e
				}
				var fields map[string]any
				if e := json.Unmarshal(d.Payload, &fields); e != nil {
					return e
				}
				fields["resolutionCriterion"] = map[string]any{}
				d.Payload, _ = json.Marshal(fields)
				return tx.Set(ctx, r)
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
			status := "closed"
			if withCriterion {
				status = "resolved"
			}
			e := f.s.transitionWorkIncident(ctx, u, "actor", &item, m.WorkAction{Action: "transition", OperationID: "unsafe-close", Status: status, Outcome: "resolved", Summary: "Unsafe"})
			if !errors.Is(e, m.ErrWorkTransition) {
				t.Fatalf("invalid resolution admitted: %v", e)
			}
			return e
		})
		if !errors.Is(err, m.ErrWorkTransition) {
			t.Fatal(err)
		}
	}
}

func TestWorkLegacyAuthorityRechecksEveryStorageBoundary(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("case").Item
	count := 0
	for boundary := 0; boundary <= count; boundary++ {
		fault := &workIOFault{target: boundary}
		err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, e := workLegacyAuthority(ctx, workFaultRead{tx, fault}, f.space, f.project, "case", item.Case.LegacyCaseID)
			return e
		})
		if boundary == 0 {
			if err != nil {
				t.Fatal(err)
			}
			count = fault.count
		} else if err == nil || !fault.triggered {
			t.Fatal("legacy authority ignored interrupted read")
		}
	}
}
