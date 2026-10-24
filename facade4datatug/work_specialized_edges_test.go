package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestWorkSpecializedTransitionsRecoverEveryPersistenceInterruption(t *testing.T) {
	statuses := []string{"investigating", "recovering", "resolved", "watching", "closed", "investigating"}
	for stage, status := range statuses {
		t.Run(fmt.Sprintf("%d-%s", stage, status), func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f := newWorkTestFixture(t)
				current := f.create("incident")
				for n := 0; n < stage; n++ {
					current = f.action(m.WorkAction{Action: "transition", ItemID: current.Item.ID, ExpectedVersion: current.Item.Version, Status: statuses[n], Summary: "Explicit recovery decision", Outcome: "resolved"})
				}
				request := m.WorkAction{OperationID: "recover-transition", Action: "transition", ItemID: current.Item.ID, ExpectedVersion: current.Item.Version, Status: status, Summary: "Explicit recovery decision", Outcome: "resolved"}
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
				return f.s.transitionWorkIncident(ctx, u, "actor", &item, m.WorkAction{OperationID: "unsafe", Action: "transition", Status: "investigating"})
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
