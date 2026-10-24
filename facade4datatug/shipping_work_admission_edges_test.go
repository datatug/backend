package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestShippingWorkExecutionAdmissionRejectsChangedNativeAuthority(t *testing.T) {
	for _, mode := range []string{"incident-reference-scope", "incident-context-cleared", "case-reciprocal-id", "case-work-id-alias", "case-status-alias", "attachment-stream-read"} {
		t.Run(mode, func(t *testing.T) {
			f := canonicalShippingWorkFixture(t)
			ctx := f.w.ctx
			before, err := f.s.ProjectIncident(ctx, "actor", f.w.space, f.w.project, f.request.Environment, f.request.Evidence.IncidentRef)
			if err != nil {
				t.Fatal(err)
			}
			base := f.s.project.db
			seen := 0
			want := ErrDetectiveUnauthorized
			switch mode {
			case "incident-reference-scope":
				// Hydration checks the native Incident ID. Capture must also
				// compare the full store/environment reference before execution.
				workWatchCorruptDocument(t, f.w, m.WorkItemsCollection, f.incident.Item.ID, func(document *m.DetectiveDocument) {
					var item m.WorkItem
					if json.Unmarshal(document.Payload, &item) != nil {
						t.Fatal("fixture Work item is not decodable")
					}
					item.Incident.LegacyRef.StoreID += "-foreign-scope"
					document.Payload, err = json.Marshal(item)
					if err != nil {
						t.Fatal(err)
					}
				})
			case "incident-context-cleared":
				// A previously copied private criterion cannot authorize new
				// Incident evidence after its current canonical bag is cleared.
				snapshot := f.w.context(f.incident.Item.ID)
				entry := snapshot.Entries[0]
				var bag sessioncontext.Bag
				for _, candidate := range snapshot.Bags {
					if candidate.ID == entry.BagID {
						bag = candidate
					}
				}
				command := sessioncontext.Command{Action: "clearBag", OpID: "clear-current-incident-context", SessionID: snapshot.Session.ID, ExpectedVersion: snapshot.Session.Version, BagID: bag.ID, ExpectedBagVersion: bag.Version}
				f.w.action(m.WorkAction{Action: "context", OperationID: command.OpID, ItemID: f.incident.Item.ID, ExpectedVersion: f.w.get(f.incident.Item.ID).Item.Version, ContextCommand: &command})
				want = ErrDetectiveConflict
			case "case-reciprocal-id":
				// Native hydration must reject an inconsistent canonical Case
				// association before it can become a second evidence authority.
				workWatchCorruptDocument(t, f.w, m.WorkItemsCollection, f.child.Item.ID, func(document *m.DetectiveDocument) {
					var item m.WorkItem
					if json.Unmarshal(document.Payload, &item) != nil {
						t.Fatal("fixture Work item is not decodable")
					}
					item.Case.LegacyCaseID = "different-native-case"
					document.Payload, err = json.Marshal(item)
					if err != nil {
						t.Fatal(err)
					}
				})
				want = ErrDetectiveUnavailable
			case "case-work-id-alias", "case-status-alias":
				// Go's typed JSON decoder accepts case aliases. Hydration's
				// canonical map key must not conceal a later conflicting alias.
				if mode == "case-status-alias" {
					f.w.action(m.WorkAction{Action: "transition", ItemID: f.child.Item.ID, ExpectedVersion: f.w.get(f.child.Item.ID).Item.Version, Status: "closed", Summary: "Investigation complete", CriteriaAccepted: true})
				}
				workWatchCorruptDocument(t, f.w, m.DetectiveCasesCollection, f.child.Item.Case.LegacyCaseID, func(document *m.DetectiveDocument) {
					var fields map[string]any
					if json.Unmarshal(document.Payload, &fields) != nil {
						t.Fatal("fixture Case is not decodable")
					}
					if mode == "case-status-alias" {
						fields["ſtatus"] = "active"
					} else {
						fields["workitemid"] = "different-canonical-work"
					}
					document.Payload, err = json.Marshal(fields)
					if err != nil {
						t.Fatal(err)
					}
				})
				if err = base.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
					var selected detective.Case
					if e := readDetectiveTyped(ctx, tx, f.w.space, f.w.project, m.DetectiveCasesCollection, f.child.Item.Case.LegacyCaseID, &selected); e != nil {
						return e
					}
					canonical, e := workLegacyAuthority(ctx, tx, f.w.space, f.w.project, "case", selected.ID)
					if e != nil {
						return e
					}
					if canonical == nil || canonical.ID != f.child.Item.ID || mode == "case-work-id-alias" && selected.WorkItemID != "different-canonical-work" || mode == "case-status-alias" && canonical.Status != "closed" {
						t.Fatal("fixture did not reproduce the stored JSON alias mismatch")
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			case "attachment-stream-read":
				// Capture reads projections; the first stream read occurs only
				// while staging the attachment after the real SQL execution.
				f.s.project.db = shippingReadFaultDB{DB: base, collection: m.DetectiveIncidentEventsCollection, nth: 1, seen: &seen}
				want = nil // Preserve the adapter's original scoped read error.
			}
			stateDigest := func() string {
				t.Helper()
				parts := []string{}
				for _, id := range []string{f.incident.Item.ID, f.child.Item.ID} {
					r, d := m.NewDetectiveDocumentRecord(f.w.space, f.w.project, m.WorkItemsCollection, id)
					if e := base.Get(ctx, r); e != nil {
						t.Fatal(e)
					}
					parts = append(parts, workHash(d))
				}
				revision, source, e := f.s.ReadShippingRevision(ctx, "actor", f.w.space, f.w.project, m.ShippingSourceID, nil)
				if e != nil {
					t.Fatal(e)
				}
				return workHash(append(parts, workHash(revision), workHash(source)))
			}
			unchanged := stateDigest()
			response, err := f.s.RunSavedQuery(ctx, "actor", f.request)
			f.s.project.db = base
			if err == nil || response.Result.Execution != nil || want != nil && !errors.Is(err, want) {
				t.Fatalf("%s published rejected evidence: %+v %v", mode, response, err)
			}
			if mode == "attachment-stream-read" && seen != 1 {
				t.Fatal("attachment staging read was not reached", seen)
			}
			shippingAssertNoQueryPublication(t, f.s, f.request, before.Incident.LastSeq)
			if stateDigest() != unchanged {
				t.Fatal("rejected execution changed canonical Work or source revision bytes")
			}
			acceptance, value := m.NewDetectiveQueryAcceptanceRecord(f.w.space, f.w.project, "actor", f.request.OperationID)
			if e := base.Get(ctx, acceptance); e != nil && !record.IsNotFound(e) {
				t.Fatal(e)
			}
			if acceptance.Exists() && value.Completed {
				t.Fatal("failed native admission left a completed acceptance")
			}
			if mode != "attachment-stream-read" && acceptance.Exists() {
				t.Fatal("rejected native authority was admitted for execution")
			}
			if mode == "attachment-stream-read" && (!acceptance.Exists() || value.Manifest == nil) {
				t.Fatal("attachment failure did not follow a real accepted execution")
			}
		})
	}
}
