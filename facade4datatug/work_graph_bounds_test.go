package facade4datatug

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
)

func workBoundsSet(f *workTestFixture, r record.Record) error {
	return f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) })
}
func workBoundsPut(t *testing.T, f *workTestFixture, collection, id string, value any) {
	t.Helper()
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err := u.put(ctx, collection, id, 1, value); err != nil {
			return err
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestWorkGraphPreservesSymmetryCyclesAndRelink(t *testing.T) {
	f := newWorkTestFixture(t)
	a, b, c := f.create("task"), f.create("case"), f.create("task")
	a = f.action(m.WorkAction{Action: "link", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: b.Item.ID}})
	link := a.Links[0]
	if len(f.get(b.Item.ID).Links) != 1 {
		t.Fatal("reverse link missing")
	}
	if _, err := f.request(m.WorkAction{Action: "link", ItemID: b.Item.ID, ExpectedVersion: b.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: a.Item.ID}}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatal("symmetric duplicate accepted", err)
	}
	b = f.action(m.WorkAction{Action: "unlink", ItemID: b.Item.ID, ExpectedVersion: b.Item.Version, LinkID: link.ID})
	if len(f.get(a.Item.ID).Links) != 0 || len(b.Links) != 0 {
		t.Fatal("deleted edge indexed")
	}
	a = f.action(m.WorkAction{Action: "link", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: b.Item.ID}})
	if a.Links[0].ID != link.ID {
		t.Fatal("relinked edge identity changed")
	}
	a = f.action(m.WorkAction{Action: "link", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, Relation: "blocks", Target: &m.WorkTarget{Kind: "work", ID: b.Item.ID}})
	b = f.action(m.WorkAction{Action: "link", ItemID: b.Item.ID, ExpectedVersion: b.Item.Version, Relation: "blocks", Target: &m.WorkTarget{Kind: "work", ID: c.Item.ID}})
	if _, err := f.request(m.WorkAction{Action: "link", ItemID: c.Item.ID, ExpectedVersion: c.Item.Version, Relation: "blocks", Target: &m.WorkTarget{Kind: "work", ID: a.Item.ID}}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatal("cycle accepted", err)
	}
	if _, err := f.request(m.WorkAction{Action: "unlink", ItemID: c.Item.ID, ExpectedVersion: c.Item.Version, LinkID: link.ID}); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatal("unrelated endpoint deleted edge", err)
	}
	child := f.action(m.WorkAction{Action: "create", ParentID: a.Item.ID, ParentVersion: a.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "task", Title: "Child", Priority: "normal"}})
	if _, err := f.request(m.WorkAction{Action: "unlink", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, LinkID: child.Links[0].ID}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal("immutable parent removed", err)
	}
}
func TestWorkGraphRejectsMalformedAndMissingTargets(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task")
	for _, tc := range []struct {
		relation string
		target   *m.WorkTarget
	}{
		{"unknown", &m.WorkTarget{Kind: "work", ID: "missing"}}, {"related", nil},
		{"related", &m.WorkTarget{Kind: "work", ID: item.Item.ID}},
		{"related", &m.WorkTarget{Kind: "work", ID: "missing", ProjectID: "foreign"}},
		{"reference", &m.WorkTarget{Kind: "work", ID: "missing"}},
		{"related", &m.WorkTarget{Kind: "work", ID: "missing"}},
		{"related", &m.WorkTarget{Kind: "check", ID: "check", StoreID: "firestore", ProjectID: f.project}},
		{"reference", &m.WorkTarget{Kind: "check", ID: "check", StoreID: "git", ProjectID: f.project}},
		{"reference", &m.WorkTarget{Kind: "check", ID: "check", StoreID: "firestore", ProjectID: f.project, Folder: "foreign"}},
		{"reference", &m.WorkTarget{Kind: "check", ID: "missing", StoreID: "firestore", ProjectID: f.project}},
		{"reference", &m.WorkTarget{Kind: "query", ID: "missing", StoreID: "firestore", ProjectID: f.project, Folder: "../escape"}},
		{"reference", &m.WorkTarget{Kind: "query", ID: "missing", StoreID: "firestore", ProjectID: f.project}},
		{"reference", &m.WorkTarget{Kind: "watch", ID: "watch", StoreID: "firestore", ProjectID: f.project}},
	} {
		if _, err := f.request(m.WorkAction{Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Relation: tc.relation, Target: tc.target}); err == nil {
			t.Fatalf("invalid target accepted: %+v", tc)
		}
	}
	if _, err := f.request(m.WorkAction{Action: "unlink", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, LinkID: "missing"}); !errors.Is(err, ErrWorkNotFound) {
		t.Fatal(err)
	}
	query := sharedQuerySaveRequest(f.project, "save-corrupt-query")
	if _, err := f.s.project.SaveSharedProjectQuery(f.ctx, "actor", f.space, query); err != nil {
		t.Fatal(err)
	}
	f.s.project.db = incidentFaultDB{DB: f.db, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction { return workBoundsCorruptQueryWrite{tx} }}
	if _, err := f.request(m.WorkAction{Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "query", ID: "customers", Folder: "~", ProjectID: f.project, StoreID: "firestore"}}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal("corrupt query linked", err)
	}
	f.s.project.db = f.db
	target := m.WorkTarget{Kind: "work", ID: "missing"}
	id := m.WorkLinkID(item.Item.ID, "related", target)
	workBoundsPut(t, f, m.WorkLinksCollection, id, "corrupt-link")
	// Supply the real target to exercise retained edge decoding rather than existence.
	other := f.create("task")
	target.ID = other.Item.ID
	id = m.WorkLinkID(item.Item.ID, "related", target)
	workBoundsPut(t, f, m.WorkLinksCollection, id, "corrupt-link")
	if _, err := f.request(m.WorkAction{Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Relation: "related", Target: &target}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal("corrupt retained link overwritten", err)
	}
}
func TestWorkArtifactBacklinksPreserveDefinitionScope(t *testing.T) {
	f := newWorkTestFixture(t)
	a, b := f.create("task"), f.create("case")
	workBoundsPut(t, f, m.DetectiveChecksCollection, "shipment-check", map[string]string{"id": "shipment-check"})
	query := sharedQuerySaveRequest(f.project, "save-work-query")
	if _, err := f.s.project.SaveSharedProjectQuery(f.ctx, "actor", f.space, query); err != nil {
		t.Fatal(err)
	}
	for _, item := range []m.WorkDetail{a, b} {
		f.action(m.WorkAction{Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "check", ID: "shipment-check", StoreID: "firestore", ProjectID: f.project, Environment: "demo"}})
	}
	a = f.get(a.Item.ID)
	a = f.action(m.WorkAction{Action: "link", ItemID: a.Item.ID, ExpectedVersion: a.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "query", ID: query.Query.ID, Folder: query.Query.FolderPath, StoreID: "firestore", ProjectID: f.project}})
	checks, err := f.s.ArtifactLinks(f.ctx, "actor", f.space, f.project, "check", "shipment-check", "")
	if err != nil || len(checks.Items) != 2 || len(checks.Links) != 2 {
		t.Fatalf("backlinks %+v %v", checks, err)
	}
	queries, err := f.s.ArtifactLinks(f.ctx, "actor", f.space, f.project, "query", query.Query.ID, query.Query.FolderPath)
	if err != nil || len(queries.Items) != 1 || queries.Items[0].ID != a.Item.ID {
		t.Fatal("query backreference", err)
	}
	for _, tc := range []struct{ actor, kind, id, folder string }{{"outsider", "check", "shipment-check", ""}, {"actor", "watch", "shipment-check", ""}, {"actor", "check", "shipment-check", "bad"}, {"actor", "check", "missing", ""}, {"actor", "query", "missing", ""}, {"actor", "query", "customers", "../escape"}} {
		if _, err = f.s.ArtifactLinks(f.ctx, tc.actor, f.space, f.project, tc.kind, tc.id, tc.folder); err == nil {
			t.Fatalf("unsafe backlink lookup %+v", tc)
		}
	}
	f.s.project.db = sharedQueryReadFaultDB{DB: f.db, corruptRead: true}
	if _, err = f.s.ArtifactLinks(f.ctx, "actor", f.space, f.project, "query", "customers", "~"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal("corrupt definition admitted", err)
	}
	var absent *WorkService
	if _, err = absent.ArtifactLinks(f.ctx, "actor", f.space, f.project, "check", "shipment-check", ""); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal(err)
	}
}
func TestWorkGraphCapacityAndDepthAreBounded(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task")
	workBoundsPut(t, f, m.WorkControlCollection, "capacity", map[string]int{"count": 5000})
	if _, err := f.request(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "Overflow", Priority: "normal"}}); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatal("capacity overflow", err)
	}
	workBoundsPut(t, f, m.WorkControlCollection, "capacity", "malformed-count")
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err := u.reserveItems(ctx, 1); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatal(err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	workBoundsPut(t, f, m.WorkControlCollection, "capacity", map[string]int{"count": 1})
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err := u.reserveItems(ctx, -1); !errors.Is(err, ErrDetectiveCapacity) {
			t.Fatal("negative reservation", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A restored/corrupt parent chain must never hang or admit a cyclic child.
	parent := item.Item
	parent.ParentID = parent.ID
	workBoundsPut(t, f, m.WorkItemsCollection, parent.ID, parent)
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err := u.validateParentDepth(ctx, parent); !errors.Is(err, ErrDetectiveCapacity) {
			t.Fatal("cyclic restored parent", err)
		}
		parent.ParentID = "missing"
		if err := u.validateParentDepth(ctx, parent); !errors.Is(err, ErrWorkNotFound) {
			t.Fatal(err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, collection := range []string{m.WorkLinksCollection, "workProposals"} {
		t.Run(collection, func(t *testing.T) {
			g := newWorkTestFixture(t)
			limit := 200
			if collection == "workProposals" {
				limit = 100
			}
			err := g.db.RunReadwriteTransaction(g.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: g.space, project: g.project, at: sharedTestTime}
				for i := 0; i < limit; i++ {
					id := fmt.Sprintf("edge-%03d", i)
					var value any = m.WorkLink{ID: id, SourceID: "source", Target: m.WorkTarget{Kind: "work", ID: id}}
					if collection == "workProposals" {
						value = m.WorkProposal{ID: id, SourceID: "source", TargetID: id, State: "proposed"}
					}
					if err := u.put(ctx, collection, id, 1, value); err != nil {
						return err
					}
				}
				return u.flush(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			err = g.db.RunReadwriteTransaction(g.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: g.space, project: g.project, at: sharedTestTime}
				return u.reserveRelated(ctx, collection, "source")
			})
			if !errors.Is(err, ErrDetectiveCapacity) {
				t.Fatal("unbounded related list", err)
			}
		})
	}
}
func TestWorkActivityCursorAndImmutableVersions(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task")
	// Seed immutable historical events through the same index writer. No need to
	// manufacture 100 unrelated commands merely to test history pagination.
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		for v := int64(2); v <= 102; v++ {
			if err := u.putActivity(ctx, m.WorkActivity{ID: fmt.Sprint("history-", v), ItemID: item.Item.ID, Version: v, Action: "comment", ActorID: "actor", At: sharedTestTime}); err != nil {
				return err
			}
		}
		return u.flush(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	detail := f.get(item.Item.ID)
	if !detail.HasEarlierActivity || len(detail.Activity) != 100 {
		t.Fatal("detail lost history continuation")
	}
	page, err := f.s.Activity(f.ctx, "actor", f.space, f.project, item.Item.ID, "")
	if err != nil || len(page.Items) != 100 || page.NextCursor == "" || page.Items[0].Version != 102 {
		t.Fatalf("history %+v %v", page, err)
	}
	next, err := f.s.Activity(f.ctx, "actor", f.space, f.project, item.Item.ID, page.NextCursor)
	if err != nil || len(next.Items) != 2 || next.NextCursor != "" || next.Items[0].Version != 2 {
		t.Fatal("unstable cursor", err)
	}
	for _, cursor := range []string{"%", "e30", base64.RawURLEncoding.EncodeToString([]byte(`{"Binding":"foreign","Key":"valid"}`))} {
		if _, err = f.s.Activity(f.ctx, "actor", f.space, f.project, item.Item.ID, cursor); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatal("unsafe history cursor", err)
		}
	}
	if _, err = f.s.Activity(f.ctx, "outsider", f.space, f.project, item.Item.ID, ""); err == nil {
		t.Fatal("outsider read history")
	}
	if _, err = f.s.Activity(f.ctx, "actor", f.space, f.project, "missing", ""); !errors.Is(err, ErrWorkNotFound) {
		t.Fatal(err)
	}
	var absent *WorkService
	if _, err = absent.Activity(f.ctx, "actor", f.space, f.project, item.Item.ID, ""); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal(err)
	}
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err := u.putActivity(ctx, m.WorkActivity{ItemID: item.Item.ID, Version: 1}); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatal("history rewritten", err)
		}
		u.at = time.Time{}
		if err := u.putActivity(ctx, m.WorkActivity{ItemID: item.Item.ID, Version: 103}); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatal("unclocked history", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A query reader may fail after opening. No partial history or graph should be
// reported as a complete successful response, nor may malformed scoped rows pass.
func TestWorkIndexReaderFailuresAndCorruptHistory(t *testing.T) {
	for _, mode := range []string{"query", "next", "type", "payload", "foreign-item", "foreign-scope"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			item := f.create("task")
			sentinel := errors.New("interrupted reader")
			if mode == "payload" || mode == "foreign-item" || mode == "foreign-scope" {
				id := fmt.Sprintf("%020d", int64(9223372036854775807)-1)
				r := record.NewRecordWithData(record.NewKeyWithParentAndID(workActivityParent(f.space, f.project, item.Item.ID), m.WorkActivityCollection, id), new(m.DetectiveDocument))
				if err := f.db.Get(f.ctx, r); err != nil {
					t.Fatal(err)
				}
				d := r.Data().(*m.DetectiveDocument)
				if mode == "payload" {
					d.Payload = json.RawMessage(`"invalid-event"`)
				} else if mode == "foreign-item" {
					d.Payload = []byte(`{"itemId":"foreign"}`)
				} else {
					d.ProjectID = "foreign"
				}
				if err := workBoundsSet(f, r); err != nil {
					t.Fatal(err)
				}
			} else {
				db := sharedQueryReadFaultDB{DB: f.db}
				if mode == "query" {
					db.listQueryErr = sentinel
				}
				if mode == "next" {
					db.listNextErr = sentinel
				}
				if mode == "type" {
					db.invalidListType = true
				}
				f.s.project.db = db
			}
			if _, err := f.s.Activity(f.ctx, "actor", f.space, f.project, item.Item.ID, ""); err == nil {
				t.Fatal("corrupt/interrupted history succeeded")
			}
			err := f.s.project.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				return listWorkRelated(ctx, tx, f.space, f.project, m.WorkActivityCollection, item.Item.ID, 100, func(raw []byte) error {
					var event m.WorkActivity
					if json.Unmarshal(raw, &event) != nil || event.ItemID != item.Item.ID {
						return ErrDetectiveUnavailable
					}
					return nil
				})
			})
			if err == nil {
				t.Fatal("corrupt/interrupted related reader succeeded")
			}
		})
	}
}

func TestWorkGraphAndReadStorageErrorsAreNotSwallowed(t *testing.T) {
	for _, mode := range []string{"link", "unlink", "link-check", "link-query", "artifact-check", "artifact-query", "activity"} {
		t.Run(mode, func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f := newWorkTestFixture(t)
				item := f.create("task")
				other := f.create("case")
				request := m.WorkAction{OperationID: "graph-repeat", Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Relation: "related", Target: &m.WorkTarget{Kind: "work", ID: other.Item.ID}}
				if mode == "unlink" {
					item = f.action(request)
					request = m.WorkAction{OperationID: "unlink-repeat", Action: "unlink", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, LinkID: item.Links[0].ID}
				}
				if mode == "link-check" {
					workBoundsPut(t, f, m.DetectiveChecksCollection, "check", map[string]string{"id": "check"})
					request.Relation = "reference"
					request.Target = &m.WorkTarget{Kind: "check", ID: "check", StoreID: "firestore", ProjectID: f.project}
				}
				if mode == "link-query" {
					q := sharedQuerySaveRequest(f.project, "save-query")
					if _, err := f.s.project.SaveSharedProjectQuery(f.ctx, "actor", f.space, q); err != nil {
						t.Fatal(err)
					}
					request.Relation = "reference"
					request.Target = &m.WorkTarget{Kind: "query", ID: q.Query.ID, Folder: q.Query.FolderPath, StoreID: "firestore", ProjectID: f.project}
				}
				if mode == "artifact-check" {
					workBoundsPut(t, f, m.DetectiveChecksCollection, "check", map[string]string{"id": "check"})
					item = f.action(m.WorkAction{Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "check", ID: "check", StoreID: "firestore", ProjectID: f.project}})
				}
				if mode == "artifact-query" {
					q := sharedQuerySaveRequest(f.project, "save-query")
					if _, err := f.s.project.SaveSharedProjectQuery(f.ctx, "actor", f.space, q); err != nil {
						t.Fatal(err)
					}
					item = f.action(m.WorkAction{Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "query", ID: q.Query.ID, Folder: q.Query.FolderPath, StoreID: "firestore", ProjectID: f.project}})
				}
				fault := &workIOFault{target: boundary}
				f.inject(fault)
				var err error
				var result m.WorkDetail
				switch mode {
				case "artifact-check":
					_, err = f.s.ArtifactLinks(f.ctx, "actor", f.space, f.project, "check", "check", "")
				case "artifact-query":
					_, err = f.s.ArtifactLinks(f.ctx, "actor", f.space, f.project, "query", "customers", "~")
				case "activity":
					_, err = f.s.Activity(f.ctx, "actor", f.space, f.project, item.Item.ID, "")
				default:
					result, err = f.request(request)
				}
				f.s.project.db = f.db
				if boundary == 0 {
					if err != nil {
						t.Fatal(err)
					}
					observed = fault.count
				} else if err == nil && (!fault.triggered || mode != "link" && mode != "unlink" && mode != "link-check" && mode != "link-query" || result.Capabilities.CanEdit) {
					t.Fatalf("boundary%d swallowed required read/write", boundary)
				}
				if mode == "link-check" || mode == "link-query" {
					result = f.action(request)
					if len(result.Links) != 1 {
						t.Fatal("lost artefact reference")
					}
				}
				if mode == "link" || mode == "unlink" {
					result = f.action(request)
					want := 1
					if mode == "unlink" {
						want = 0
					}
					if len(result.Links) != want || len(f.get(other.Item.ID).Links) != want {
						t.Fatal("partial graph mutation")
					}
				}
			}
		})
	}
}

// Corruption is injected after an actual retained definition read. The fixture
// rejects invalid definitions on Set, so this models a damaged provider response.
type workBoundsCorruptQueryWrite struct{ dal.ReadwriteTransaction }

func (tx workBoundsCorruptQueryWrite) Get(ctx context.Context, r record.Record) error {
	return (sharedQueryReadFaultTx{ReadTransaction: tx.ReadwriteTransaction, corruptRead: true}).Get(ctx, r)
}

func workBoundsIndexedPayload(t *testing.T, f *workTestFixture, collection, id, subject string, payload any) {
	t.Helper()
	r, d := m.NewDetectiveDocumentRecord(f.space, f.project, collection, id)
	if err := prepareDetectiveDocument(d, f.space, f.project, collection, id, 1, payload, sharedTestTime, time.Time{}); err != nil {
		t.Fatal(err)
	}
	d.WorkSubjects = []string{subject}
	if err := workBoundsSet(f, r); err != nil {
		t.Fatal(err)
	}
}
func TestWorkRelatedRejectsMalformedPayloads(t *testing.T) {
	for _, collection := range []string{m.WorkLinksCollection, m.WorkActivityCollection, "workProposals"} {
		t.Run(collection, func(t *testing.T) {
			f := newWorkTestFixture(t)
			item := f.create("task")
			if collection == m.WorkActivityCollection {
				id := fmt.Sprintf("%020d", int64(9223372036854775807)-1)
				r := record.NewRecordWithData(record.NewKeyWithParentAndID(workActivityParent(f.space, f.project, item.Item.ID), collection, id), new(m.DetectiveDocument))
				if err := f.db.Get(f.ctx, r); err != nil {
					t.Fatal(err)
				}
				r.Data().(*m.DetectiveDocument).Payload = []byte(`"bad-event"`)
				if err := workBoundsSet(f, r); err != nil {
					t.Fatal(err)
				}
			} else {
				workBoundsIndexedPayload(t, f, collection, "malformed", item.Item.ID, "invalid-object")
			}
			if _, err := f.s.Get(f.ctx, "actor", f.space, f.project, item.Item.ID); err == nil {
				t.Fatal("malformed related payload returned successful detail")
			}
		})
	}
}
func TestWorkArtifactRestoredIndexDamageFailsClosed(t *testing.T) {
	for _, mode := range []string{"capacity", "wrong-target", "invalid-payload", "missing-source"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			item := f.create("task")
			target := m.WorkTarget{Kind: "check", ID: "check", StoreID: "firestore", ProjectID: f.project}
			workBoundsPut(t, f, m.DetectiveChecksCollection, "check", map[string]string{"id": "check"})
			subject := workArtifactSubject(target)
			count := 1
			if mode == "capacity" {
				count = 201
			}
			for i := 0; i < count; i++ {
				id := fmt.Sprintf("restored-%03d", i)
				link := m.WorkLink{ID: id, SourceID: item.Item.ID, Relation: "reference", Target: target}
				var value any = link
				if mode == "wrong-target" {
					link.Target.ID = "other"
					value = link
				}
				if mode == "invalid-payload" {
					value = "invalid-link"
				}
				if mode == "missing-source" {
					link.SourceID = "missing"
					value = link
				}
				workBoundsIndexedPayload(t, f, m.WorkLinksCollection, id, subject, value)
			}
			_, err := f.s.ArtifactLinks(f.ctx, "actor", f.space, f.project, "check", "check", "")
			want := ErrDetectiveUnavailable
			if mode == "capacity" {
				want = ErrDetectiveCapacity
			}
			if mode == "missing-source" {
				want = ErrWorkNotFound
			}
			if !errors.Is(err, want) {
				t.Fatal("damaged artifact index admitted", err)
			}
		})
	}
}
func TestWorkBlocksTraversalRevisitsAndCorruption(t *testing.T) {
	f := newWorkTestFixture(t)
	for _, edge := range [][2]string{{"a", "b"}, {"a", "c"}, {"b", "d"}, {"c", "d"}} {
		id := m.WorkLinkID(edge[0], "blocks", m.WorkTarget{Kind: "work", ID: edge[1]})
		workBoundsPut(t, f, m.WorkLinksCollection, id, m.WorkLink{ID: id, SourceID: edge[0], Relation: "blocks", Target: m.WorkTarget{Kind: "work", ID: edge[1]}})
	}
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		return u.validateBlocks(ctx, "new", "a")
	})
	if err != nil {
		t.Fatal("diamond falsely treated as cycle", err)
	}
	workBoundsIndexedPayload(t, f, m.WorkLinksCollection, "bad-edge", "a", "corrupt-link")
	err = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		return u.validateBlocks(ctx, "new", "a")
	})
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal("damaged graph admitted", err)
	}
}

// A restored provider may expose more nodes than current project capacity. This
// finite generated chain tests the traversal's hard work budget without writing
// thousands of unrelated project records or relying on a wall-clock timeout.
type workBoundsChainTx struct {
	dal.ReadwriteTransaction
	space, project string
	count          int
}

func (tx *workBoundsChainTx) ExecuteQueryToRecordsReader(_ context.Context, _ dal.Query) (dal.RecordsReader, error) {
	tx.count++
	id := fmt.Sprintf("edge-%d", tx.count)
	r, d := m.NewDetectiveDocumentRecord(tx.space, tx.project, m.WorkLinksCollection, id)
	link := m.WorkLink{ID: id, SourceID: fmt.Sprint("node-", tx.count-1), Relation: "blocks", Target: m.WorkTarget{Kind: "work", ID: fmt.Sprint("node-", tx.count)}}
	if err := prepareDetectiveDocument(d, tx.space, tx.project, m.WorkLinksCollection, id, 1, link, sharedTestTime, time.Time{}); err != nil {
		return nil, err
	}
	return &workBoundsSingleReader{value: r}, nil
}

type workBoundsSingleReader struct {
	dal.RecordsReader
	value record.Record
}

func (r *workBoundsSingleReader) Next() (record.Record, error) {
	if r.value == nil {
		return nil, dal.ErrNoMoreRecords
	}
	v := r.value
	r.value = nil
	return v, nil
}
func (r *workBoundsSingleReader) Close() error { return nil }
func TestWorkBlocksTraversalHasHardNodeBudget(t *testing.T) {
	tx := &workBoundsChainTx{space: "space", project: "project"}
	u := &workUnit{tx: tx, space: "space", project: "project"}
	if err := u.validateBlocks(context.Background(), "source", "node-0"); !errors.Is(err, ErrDetectiveCapacity) || tx.count != 5000 {
		t.Fatal("unbounded restored graph traversal", err, tx.count)
	}
}

func TestWorkCapacityAdoptionCountsExistingRecordsAndRejectsReadFailure(t *testing.T) {
	for _, failQuery := range []bool{false, true} {
		t.Run(fmt.Sprint(failQuery), func(t *testing.T) {
			f := newWorkTestFixture(t)
			f.create("task")
			f.create("case")
			if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				return tx.Delete(ctx, m.NewDetectiveDocumentKey(f.space, f.project, m.WorkControlCollection, "capacity"))
			}); err != nil {
				t.Fatal(err)
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if failQuery {
					tx = workBoundsQueryFailureTx{tx}
				}
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
				if err := u.reserveItems(ctx, 1); err != nil {
					return err
				}
				return u.flush(ctx)
			})
			if failQuery {
				if err == nil {
					t.Fatal("failed count admitted reservation")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			r, d := m.NewDetectiveDocumentRecord(f.space, f.project, m.WorkControlCollection, "capacity")
			if err = f.db.Get(f.ctx, r); err != nil {
				t.Fatal(err)
			}
			var state struct{ Count int }
			if json.Unmarshal(d.Payload, &state) != nil || state.Count != 3 {
				t.Fatal("existing capacity discarded")
			}
		})
	}
}

type workBoundsQueryFailureTx struct{ dal.ReadwriteTransaction }

func (tx workBoundsQueryFailureTx) ExecuteQueryToRecordsReader(context.Context, dal.Query) (dal.RecordsReader, error) {
	return nil, errors.New("count unavailable")
}
