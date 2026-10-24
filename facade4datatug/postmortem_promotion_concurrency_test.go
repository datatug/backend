package facade4datatug

import (
	"context"
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"testing"
	"time"
)

type postmortemBlockedPromoter struct {
	delegate         PostmortemPromoter
	starts, releases map[string]chan struct{}
}

func (p postmortemBlockedPromoter) Save(ctx context.Context, actor string, w m.WorkItem, r m.PostmortemRecommendation, op string) (m.WorkTarget, string, error) {
	target, version, err := p.delegate.Save(ctx, actor, w, r, op)
	if err != nil {
		return target, version, err
	}
	// The native effect is accepted; block only its return/finalization.
	close(p.starts[r.ID])
	select {
	case <-ctx.Done():
		return m.WorkTarget{}, "", ctx.Err()
	case <-p.releases[r.ID]:
	}
	return target, version, nil
}

type postmortemAsyncResult struct {
	detail m.PostmortemDetail
	err    error
}

func TestPostmortemCancelledOldPromotionCannotOverwriteNewPendingOperation(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	first := proposals[0]
	first.ID = "first"
	second := first
	second.ID = "second"
	var q datatug.QueryDefWithFolderPath
	_ = json.Unmarshal(second.DTO, &q)
	q.ID = "second-query"
	second.DTO, _ = json.Marshal(q)
	d = postmortemCommand(t, f, s, d, "concurrent-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Recommendations: []m.PostmortemRecommendation{first, second}}})
	for _, id := range []string{"first", "second"} {
		d = postmortemCommand(t, f, s, d, "concurrent-approve-"+id, m.PostmortemAction{Action: "proposal-decision", ProposalID: id, Decision: "approved"})
	}
	native := s.Promote.(*NativePostmortemPromoter)
	s.Detective = native.Detective
	blocked := postmortemBlockedPromoter{delegate: native, starts: map[string]chan struct{}{"first": make(chan struct{}), "second": make(chan struct{})}, releases: map[string]chan struct{}{"first": make(chan struct{}), "second": make(chan struct{})}}
	s.Promote = blocked
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	results := make(chan postmortemAsyncResult, 2)
	run := func(id, op string, version int64) {
		go func() {
			r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: version, OperationID: op, Action: "promote", ProposalID: id}
			detail, e := s.Action(ctx, "actor", r)
			results <- postmortemAsyncResult{detail, e}
		}()
	}
	waitStarted := func(id string) {
		t.Helper()
		select {
		case <-blocked.starts[id]:
		case <-time.After(5 * time.Second):
			t.Fatal("promotion did not reach native boundary: " + id)
		}
	}
	waitResult := func() postmortemAsyncResult {
		t.Helper()
		select {
		case result := <-results:
			return result
		case <-time.After(5 * time.Second):
			t.Fatal("native promotion did not finish")
			return postmortemAsyncResult{}
		}
	}
	run("first", "first-op", d.Work.Item.Version)
	waitStarted("first")
	cancelled := postmortemCommand(t, f, s, d, "cancel-first", m.PostmortemAction{Action: "cancel-promotion"})
	run("second", "second-op", cancelled.Work.Item.Version)
	waitStarted("second")
	close(blocked.releases["first"])
	old := waitResult()
	if old.err != nil || old.detail.PromotionState != "pending" {
		t.Fatalf("old completion overwrote new lock state=%s err=%v", old.detail.PromotionState, old.err)
	}
	close(blocked.releases["second"])
	current := waitResult()
	if current.err != nil || current.detail.PromotionState != "saved" {
		t.Fatalf("new promotion failed state=%s err=%v", current.detail.PromotionState, current.err)
	}
	if current.detail.Report.Draft.Recommendations[0].Target != nil || current.detail.Report.Draft.Recommendations[1].Target == nil {
		t.Fatal("operation fencing mapped an obsolete approval")
	}
}
