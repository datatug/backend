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
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestWorkWatchReferenceHelpersRejectMalformedHistory(t *testing.T) {
	for _, operation := range []string{"linked", "reserve", "evidence", "existing-reference"} {
		t.Run(operation, func(t *testing.T) {
			f := newWorkTestFixture(t)
			item := f.create("case").Item
			target := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project}
			link := m.WorkLink{SourceID: item.ID, Relation: "reference", Target: target, CreatedBy: "actor", CreatedAt: sharedTestTime}
			link.ID = m.WorkLinkID(item.ID, link.Relation, target)
			collection, id := m.WorkLinksCollection, link.ID
			if operation == "evidence" {
				collection, id = workWatchEvidenceCollection, "evidence"
				workBoundsPut(t, f, collection, id, m.WorkWatchEvidence{ID: id, ItemID: item.ID})
			} else {
				workBoundsPut(t, f, collection, id, link)
			}
			workWatchCorruptDocument(t, f, collection, id, func(d *m.DetectiveDocument) { d.Payload = json.RawMessage(`"corrupt linked model"`) })
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
				switch operation {
				case "linked":
					_, e := watchItemLinked(ctx, tx, item, target.ID)
					return e
				case "reserve":
					return u.reserveWatchReferences(ctx, item, []m.WorkTarget{target})
				case "evidence":
					_, e := readWorkWatchEvidence(ctx, tx, f.space, f.project, item.ID)
					return e
				default:
					return u.addWatchReference(ctx, "actor", item, target)
				}
			})
			if !errors.Is(err, ErrDetectiveUnavailable) {
				t.Fatalf("malformed %s did not fail closed: %v", operation, err)
			}
		})
	}
}

func TestWorkWatchReferenceReactivationPreservesMonotonicVersion(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("case").Item
	target := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project}
	link := m.WorkLink{SourceID: item.ID, Relation: "reference", Target: target, Deleted: true, CreatedBy: "old-owner", CreatedAt: sharedTestTime}
	link.ID = m.WorkLinkID(item.ID, link.Relation, link.Target)
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if e := u.put(ctx, m.WorkLinksCollection, link.ID, 7, link); e != nil {
			return e
		}
		return u.flush(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
			if e := u.addWatchReference(ctx, "actor", item, target); e != nil {
				return e
			}
			return u.flush(ctx)
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			_, document, e := readDetectiveDocument(ctx, tx, f.space, f.project, m.WorkLinksCollection, link.ID)
			if e != nil {
				return e
			}
			var current m.WorkLink
			if json.Unmarshal(document.Payload, &current) != nil || current.Deleted || document.Revision != 8 || current.CreatedBy != "actor" || len(document.WorkSubjects) != 2 {
				t.Fatalf("reactivation/retry changed history or lost indexes: %+v %+v", document, current)
			}
			linked, e := watchItemLinked(ctx, tx, item, target.ID)
			if e != nil || !linked {
				t.Fatalf("reactivated reference cannot be found: %t %v", linked, e)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWorkWatchReferenceAndReceiptCheckpointsPropagateReadFailure(t *testing.T) {
	for _, operation := range []string{"check-read", "missing-check", "link-read", "reserve-query", "receipt-read"} {
		t.Run(operation, func(t *testing.T) {
			f := newWorkTestFixture(t)
			item := f.create("case").Item
			fault := &workIOFault{target: 1}
			if operation == "missing-check" {
				fault.target = 0
			}
			if operation == "reserve-query" {
				fault.target = 2 // The missing link lookup succeeds before capacity is read.
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: workFaultWrite{tx, fault}, space: f.space, project: f.project, at: sharedTestTime}
				if operation == "receipt-read" {
					return u.putAndFlushWatchReceipt(ctx, "failed-receipt", workWatchReceipt{ItemID: item.ID})
				}
				target := m.WorkTarget{Kind: "watch", ID: "watch", StoreID: m.FirestoreStoreID, ProjectID: f.project}
				if operation == "check-read" || operation == "missing-check" {
					target.Kind = "check"
				}
				return u.addWatchReference(ctx, "actor", item, target)
			})
			if operation == "missing-check" {
				if !errors.Is(err, ErrWorkNotFound) {
					t.Fatal("absent Check became a reference", err)
				}
			} else if !fault.triggered || err == nil {
				t.Fatalf("%s checkpoint failed open: triggered=%t err=%v", operation, fault.triggered, err)
			}
			if err := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				links := 0
				e := listWorkRelated(ctx, tx, f.space, f.project, m.WorkLinksCollection, item.ID, 201, func([]byte) error { links++; return nil })
				if e != nil {
					return e
				}
				r, _, e := readDetectiveDocument(ctx, tx, f.space, f.project, workWatchReceiptsCollection, "failed-receipt")
				if links != 0 || e == nil && r.Exists() {
					t.Fatal("failed checkpoint committed a reference or receipt")
				}
				return e
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkWatchImportRequiresUsableCurrentContextAndValidEntries(t *testing.T) {
	for _, mode := range []string{"empty", "invalid-binding", "missing-session", "closed-buffer", "session-read", "wrong-source", "invalid-entry", "invalid-second-entry", "valid-link"} {
		t.Run(mode, func(t *testing.T) {
			f, h := newWorkWatchFixture(t)
			item := f.create("case").Item
			envs, err := f.s.environments(f.ctx, "actor", f.space, f.project)
			if err != nil {
				t.Fatal(err)
			}
			preview, _, err := watchPreview(h.events[0], f.s.watch.bindings[0], envs)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "empty" {
				ids, e := f.s.importWatchContext(f.ctx, nil, "actor", item, envs, h.events[0], m.WorkWatchContextPreview{}, "empty", false)
				if e != nil || len(ids) != 0 || len(f.context(item.ID).Entries) != 0 {
					t.Fatal("empty import changed context", ids, e)
				}
				return
			}
			switch mode {
			case "invalid-binding":
				item.ContextSessionID = ""
			case "missing-session":
				item.ContextSessionID = "missing-session"
			case "wrong-source":
				preview.Scope.IdentityDomain = "unrelated-source"
			case "invalid-entry":
				preview.Entries[0].Value.Kind = "unknown-value"
			case "invalid-second-entry":
				second := preview.Entries[0]
				second.Name, second.Value.Kind = "second_order", "unknown-value"
				preview.Entries = append(preview.Entries, second)
			}
			repo, err := f.s.contextRepository(f.space, f.project)
			if err != nil {
				t.Fatal(err)
			}
			var imported []string
			err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if mode == "session-read" {
					tx = workFaultWrite{tx, &workIOFault{target: 1}}
				}
				buffer, e := repo.BufferInTransaction(tx)
				if e != nil {
					return e
				}
				if mode == "closed-buffer" {
					if e = buffer.Flush(ctx); e != nil {
						return e
					}
				}
				imported, e = f.s.importWatchContext(ctx, buffer, "actor", item, envs, h.events[0], preview, "test-import", false)
				if e != nil {
					return e
				}
				return buffer.Flush(ctx)
			})
			if mode == "valid-link" {
				context := f.context(item.ID)
				if err != nil || len(imported) != 1 || len(context.Entries) != 1 || len(context.Bags) != 2 || context.Revisions[0].Provenance != "watch-event" || context.Revisions[0].LegacySourceID != "native/project/demo/watch/event-1" {
					t.Fatalf("isolated Watch import lost evidence: %+v %v", context, err)
				}
			} else {
				want := sessioncontext.ErrInvalid
				switch mode {
				case "missing-session":
					want = sessioncontext.ErrNotFound
				case "closed-buffer", "session-read":
					want = sessioncontext.ErrUnavailable
				case "wrong-source":
					want = sessioncontext.ErrForbidden
				}
				if !errors.Is(err, want) || len(f.context(f.get(item.ID).Item.ID).Entries) != 0 {
					t.Fatalf("invalid import changed persisted context: err=%v want=%v", err, want)
				}
			}
		})
	}
}

func workWatchSnapshotBytes(t *testing.T, snapshot sessioncontext.Snapshot) int {
	t.Helper()
	values := []any{snapshot.Session, snapshot.ContextSet}
	for _, bag := range snapshot.Bags {
		values = append(values, bag)
	}
	for _, entry := range snapshot.Entries {
		values = append(values, entry)
	}
	for _, revision := range snapshot.Revisions {
		values = append(values, revision)
	}
	size := 0
	for _, value := range values {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		size += len(encoded)
	}
	return size
}

// Core validates capacity when putting an entry. Watch then adds provenance to
// that staged revision, so its final snapshot check must still catch growth.
func TestWorkWatchImportProvenanceCapacityFailureRollsBackStagedEntry(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	item := f.create("case").Item
	envs, err := f.s.environments(f.ctx, "actor", f.space, f.project)
	if err != nil {
		t.Fatal(err)
	}
	preview, _, err := watchPreview(h.events[0], f.s.watch.bindings[0], envs)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := f.s.contextRepository(f.space, f.project)
	if err != nil {
		t.Fatal(err)
	}
	seed := func(extra int, revision int) {
		t.Helper()
		if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			buffer, e := repo.BufferInTransaction(tx)
			if e != nil {
				return e
			}
			service, p, e := f.s.workContext(buffer, "actor", item, envs, true)
			if e != nil {
				return e
			}
			snapshot, e := service.GetSnapshot(ctx, p, item.ContextSessionID)
			if e != nil {
				return e
			}
			for i := 0; i < 6; i++ {
				length := 600000 + extra/6
				if i < extra%6 {
					length++
				}
				value := apicontract.NewStringValue(strings.Repeat("x", length))
				id := fmt.Sprintf("capacity-entry-%d", i)
				subject := sessioncontext.Subject{ConceptID: "Finding", FieldID: "text", FieldMappingRef: "finding.text"}
				_, e = service.Execute(ctx, p, sessioncontext.Command{Action: "putEntry", OpID: fmt.Sprintf("capacity-put-%d-%d", revision, i), SessionID: item.ContextSessionID, ExpectedVersion: snapshot.Session.Version, BagID: snapshot.Bags[0].ID, ExpectedBagVersion: snapshot.Bags[0].Version, EntryID: id, ExpectedEntryVersion: int64(revision - 1), RevisionID: fmt.Sprintf("capacity-revision-%d-%d", i, revision), Alias: id, Subject: &subject, Value: &sessioncontext.ValueEnvelope{SchemaVersion: 1, Kind: "scalar", Scalar: &value}})
				if e != nil {
					return e
				}
				snapshot, e = service.GetSnapshot(ctx, p, item.ContextSessionID)
				if e != nil {
					return e
				}
			}
			return buffer.Flush(ctx)
		}); err != nil {
			t.Fatal("valid large context preparation", err)
		}
	}
	seed(0, 1)
	// Give filler revisions the same parent-coordinate shape before measuring
	// and padding; a first update otherwise adds parentRevisionId overhead.
	seed(0, 2)
	measuredBytes, provenanceBytes := 0, 0
	probeComplete := errors.New("rollback successful capacity measurement")
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		buffer, e := repo.BufferInTransaction(tx)
		if e != nil {
			return e
		}
		ids, e := f.s.importWatchContext(ctx, buffer, "actor", item, envs, h.events[0], preview, "capacity-import", false)
		if e != nil {
			return e
		}
		service, p, e := f.s.workContext(buffer, "actor", item, envs, true)
		if e != nil {
			return e
		}
		snapshot, e := service.GetSnapshot(ctx, p, item.ContextSessionID)
		if e != nil {
			return e
		}
		measuredBytes = workWatchSnapshotBytes(t, snapshot)
		for _, revision := range snapshot.Revisions {
			if revision.EntryID == ids[0] {
				stamped, _ := json.Marshal(revision)
				revision.Provenance, revision.LegacySourceID, revision.SourceDigest = "", "", ""
				plain, _ := json.Marshal(revision)
				provenanceBytes = len(stamped) - len(plain)
			}
		}
		return probeComplete
	})
	if !errors.Is(err, probeComplete) || provenanceBytes < 64 {
		t.Fatalf("failed bounded import measurement: %d %d %v", measuredBytes, provenanceBytes, err)
	}
	// Keep room for timestamp/version encoding differences while placing the
	// final stamped snapshot above the limit and the unstamped one below it.
	seed(sessioncontext.MaxSnapshotBytes-measuredBytes+provenanceBytes/2-16, 3)
	before := f.context(item.ID)
	if workWatchSnapshotBytes(t, before) >= sessioncontext.MaxSnapshotBytes || len(before.Entries) != 6 || len(before.Bags) != 1 {
		t.Fatal("capacity fixture is not a valid current snapshot")
	}
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		buffer, e := repo.BufferInTransaction(tx)
		if e != nil {
			return e
		}
		_, e = f.s.importWatchContext(ctx, buffer, "actor", item, envs, h.events[0], preview, "capacity-import", false)
		if e != nil {
			// A failed Core command poisons the buffer. A readable stamped
			// revision proves this error came from the final snapshot guard.
			entryID := "we_" + workHash([]string{item.ID, h.events[0].ID, preview.Entries[0].Name})[:32]
			revisionID := "wr_" + workHash([]string{entryID, h.events[0].ID})[:32]
			proof := buffer.View(ctx, func(reader sessioncontext.Reader) error {
				var revision sessioncontext.EntryRevision
				if _, readErr := reader.Load(ctx, sessioncontext.Revisions, revisionID, &revision); readErr != nil {
					return readErr
				}
				if revision.Provenance != "watch-event" {
					t.Fatal("capacity error happened before provenance stamping")
				}
				return nil
			})
			if proof != nil {
				t.Fatal("capacity error happened before a healthy stamped buffer", proof)
			}
			return e
		}
		return buffer.Flush(ctx)
	})
	after := f.context(item.ID)
	if !errors.Is(err, sessioncontext.ErrUnavailable) || after.Session.Version != before.Session.Version || len(after.Entries) != 6 || len(after.Bags) != 1 {
		t.Fatalf("post-provenance capacity failure: measured=%d provenance=%d before=%d unchanged=%t err=%v", measuredBytes, provenanceBytes, workWatchSnapshotBytes(t, before), after.Session.Version == before.Session.Version, err)
	}
}
