package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

func TestPostmortemReadGuardsDoNotExposeWrongOrMissingWork(t *testing.T) {
	for _, s := range []*PostmortemService{nil, {}} {
		if _, e := s.Get(context.Background(), "actor", "space", "project", "item"); !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatalf("unconfigured read: %v", e)
		}
		if _, e := s.Revisions(context.Background(), "actor", "space", "project", "item"); !errors.Is(e, ErrDetectiveUnavailable) {
			t.Fatalf("unconfigured revisions: %v", e)
		}
	}
	f, s, d := postmortemFixture(t)
	if _, e := s.Get(f.ctx, "actor", f.space, f.project, "absent"); !errors.Is(e, ErrWorkNotFound) {
		t.Fatalf("missing Work: %v", e)
	}
	for _, tc := range []struct {
		actor, id string
		want      error
	}{{"outsider", d.Work.Item.ID, ErrSharedProjectUnauthorized}, {"actor", "absent", ErrWorkNotFound}} {
		if _, e := s.Revisions(f.ctx, tc.actor, f.space, f.project, tc.id); !errors.Is(e, tc.want) {
			t.Fatalf("unauthorized/missing revisions: %v", e)
		}
	}
	other := f.create("case")
	if _, e := s.Revisions(f.ctx, "actor", f.space, f.project, other.Item.ID); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatalf("Case treated as report: %v", e)
	}
	e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := currentPostmortem(ctx, tx, other.Item)
		return e
	})
	if !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatalf("untyped Work accepted: %v", e)
	}
	e = invariantStore(t, f, func(ctx context.Context, u *workUnit) error {
		item := d.Work.Item
		item.Postmortem.Revision = 1
		return u.put(ctx, m.WorkItemsCollection, item.ID, item.Version, item)
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := s.Revisions(f.ctx, "actor", f.space, f.project, d.Work.Item.ID); !errors.Is(e, ErrWorkNotFound) {
		t.Fatalf("missing revision accepted: %v", e)
	}
	if e := invariantStore(t, f, func(ctx context.Context, u *workUnit) error {
		return u.put(ctx, m.PostmortemRevisionsCollection, "wrong-type", 1, "invalid document type")
	}); e != nil {
		t.Fatal(e)
	}
	e = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := postmortemRead[m.PostmortemReport](ctx, tx, f.space, f.project, m.PostmortemRevisionsCollection, "wrong-type")
		return e
	})
	if !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatalf("corrupt typed document admitted: %v", e)
	}
	if postmortemReportDigest(m.PostmortemReport{}) != postmortemReportDigest(emptyPostmortem("other")) {
		t.Fatal("nil/empty normalization changed content digest")
	}
}
func TestPostmortemCreationAndTransitionCannotBypassReportAuthority(t *testing.T) {
	f := newWorkTestFixture(t)
	active := f.create("case")
	task := f.create("task")
	task = f.action(m.WorkAction{Action: "transition", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Status: "in-progress", Summary: "Started"})
	task = f.action(m.WorkAction{Action: "transition", ItemID: task.Item.ID, ExpectedVersion: task.Item.Version, Status: "done", Summary: "Completed"})
	for _, r := range []m.WorkAction{
		{Action: "create", Draft: &m.WorkDraft{Type: "postmortem", Title: "Report", Priority: "normal"}},
		{Action: "create", ParentID: active.Item.ID, ParentVersion: active.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Report", Priority: "normal"}},
		{Action: "create", ParentID: task.Item.ID, ParentVersion: task.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Report", Priority: "normal"}},
		{Action: "create", EarlyDraft: true, Draft: &m.WorkDraft{Type: "task", Title: "Task", Priority: "normal"}},
	} {
		if _, e := f.request(r); !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatalf("creation authority bypass: %v", e)
		}
	}
	parent := f.action(m.WorkAction{Action: "transition", ItemID: active.Item.ID, ExpectedVersion: active.Item.Version, Status: "closed", Summary: "Unknown cause"})
	report := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Report", Priority: "normal"}})
	if _, e := f.request(m.WorkAction{Action: "transition", ItemID: report.Item.ID, ExpectedVersion: report.Item.Version, Status: "approved", Summary: "Bypassed review"}); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatalf("generic transition bypass: %v", e)
	}
	current := f.get(report.Item.ID)
	if current.Item.Version != report.Item.Version || current.Item.Status != "draft" {
		t.Fatal("rejected transition altered report")
	}
}
func TestPostmortemWorkWatchLinksUseNativeScopeAuthority(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task")
	r := m.WorkAction{Action: "link", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "watch", StoreID: "firestore", ProjectID: f.project, Environment: "demo", ID: "prevent-recurrence"}}
	if _, e := f.request(r); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatalf("missing Watch authority: %v", e)
	}
	calls := 0
	f.s.watchArtifact = func(_ context.Context, _ dal.ReadTransaction, actor, space, project, environment, id string) error {
		calls++
		if actor != "actor" || space != f.space || project != f.project || environment != "demo" || id != "prevent-recurrence" {
			t.Fatal("Watch scope changed")
		}
		return ErrDetectiveUnauthorized
	}
	if _, e := f.request(r); !errors.Is(e, ErrDetectiveUnauthorized) || calls != 1 {
		t.Fatalf("Watch denial ignored e=%v calls=%d", e, calls)
	}
	f.s.watchArtifact = func(context.Context, dal.ReadTransaction, string, string, string, string, string) error { return nil }
	linked := f.action(r)
	if len(linked.Links) != 1 || linked.Links[0].Target.Environment != "demo" || linked.Links[0].Target.ID != r.Target.ID {
		t.Fatal("Watch identity lost")
	}
}
