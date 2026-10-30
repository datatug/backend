package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"strings"
	"testing"
)

type postmortemTestMail struct {
	calls    int
	fail     bool
	messages []PostmortemEmailMessage
}

func (m *postmortemTestMail) Send(_ context.Context, message PostmortemEmailMessage) (string, error) {
	m.calls++
	m.messages = append(m.messages, message)
	if m.fail {
		return "", errors.New("provider unavailable")
	}
	return "provider-receipt", nil
}
func postmortemFixture(t *testing.T) (*workTestFixture, *PostmortemService, m.PostmortemDetail) {
	t.Helper()
	f := newWorkTestFixture(t)
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Closed with unknown cause"})
	work := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Report", Priority: "normal"}})
	service := &PostmortemService{Work: f.s, PublicBaseURL: "https://datatug.example"}
	result, e := service.Get(f.ctx, "actor", f.space, f.project, work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	return f, service, result
}
func postmortemCommand(t *testing.T, f *workTestFixture, s *PostmortemService, detail m.PostmortemDetail, op string, r m.PostmortemAction) m.PostmortemDetail {
	t.Helper()
	r.SpaceID = f.space
	r.ProjectID = f.project
	r.ItemID = detail.Work.Item.ID
	r.ExpectedVersion = detail.Work.Item.Version
	r.OperationID = op
	out, e := s.Action(f.ctx, "actor", r)
	if e != nil {
		t.Fatalf("%s: %v", op, e)
	}
	return out
}
func publishedPostmortem(t *testing.T) (*workTestFixture, *PostmortemService, m.PostmortemDetail) {
	t.Helper()
	f, s, d := postmortemFixture(t)
	d = postmortemCommand(t, f, s, d, "save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}, Recommendations: []m.PostmortemRecommendation{}}})
	d = postmortemCommand(t, f, s, d, "submit", m.PostmortemAction{Action: "submit"})
	d = postmortemCommand(t, f, s, d, "approve", m.PostmortemAction{Action: "approve"})
	d = postmortemCommand(t, f, s, d, "publish", m.PostmortemAction{Action: "publish", ApprovedDigest: d.Work.Item.Postmortem.ApprovedDigest, PreviewAcknowledged: true, Publication: &m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}, SafeCitationLabels: []string{}, ProposalSummaries: []string{}}})
	return f, s, d
}
func TestPostmortemPublicationTokensRevocationAndEmailReplay(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	if len(d.Publications) != 1 {
		t.Fatal("publication missing")
	}
	d = postmortemCommand(t, f, s, d, "link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	token := d.Token
	if token == "" || len(d.Links) != 1 {
		t.Fatal("link missing")
	}
	public, e := s.Shared(f.ctx, token)
	if e != nil || public.WorkItemID != "" || public.ApprovedBy != "" || public.Content.Sections[0].Text != "Unknown" {
		t.Fatalf("unsafe publication %+v %v", public, e)
	}
	mailer := &postmortemTestMail{}
	s.Email = mailer
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "email", Action: "send-email", PublicationID: d.Publications[0].ID, Token: token, Recipients: []string{"recipient@example.com"}}
	sent, e := s.Action(f.ctx, "actor", r)
	if e != nil || sent.SendStatus != "sent" {
		t.Fatalf("send %+v %v", sent, e)
	}
	replay, e := s.Action(f.ctx, "actor", r)
	if e != nil || replay.SendStatus != "sent" || mailer.calls != 1 {
		t.Fatalf("duplicate send calls=%d status=%s err=%v", mailer.calls, replay.SendStatus, e)
	}
	e = f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		intent, e := postmortemRead[postmortemSend](ctx, tx, f.space, f.project, m.PostmortemSendsCollection, "send_"+workHash([]string{"actor", "email"})[:32])
		raw, _ := json.Marshal(intent)
		if strings.Contains(string(raw), token) || strings.Contains(string(raw), "recipient@example.com") {
			t.Fatal("sensitive send material retained")
		}
		return e
	})
	if e != nil {
		t.Fatal(e)
	}
	d = postmortemCommand(t, f, s, d, "revoke", m.PostmortemAction{Action: "revoke-link", LinkID: d.Links[0].ID})
	if _, e = s.Shared(f.ctx, token); !errors.Is(e, ErrWorkNotFound) {
		t.Fatal("revoked token readable")
	}
}
func TestPostmortemEmailTransactionRetryDoesNotDispatchTwice(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	d = postmortemCommand(t, f, s, d, "link-retry", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	mailer := &postmortemTestMail{}
	s.Email = mailer
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "same-send", Action: "send-email", PublicationID: d.Publications[0].ID, Token: d.Token, Recipients: []string{"recipient@example.com"}}
	f.s.project.db = retryPlanDB{DB: f.db, between: func() {
		f.s.project.db = f.db
		if _, e := s.Action(f.ctx, "actor", r); e != nil {
			t.Fatal(e)
		}
	}}
	out, e := s.Action(f.ctx, "actor", r)
	if e != nil || out.SendStatus != "sent" || mailer.calls != 1 {
		t.Fatalf("retry dispatched %d sends status=%s err=%v", mailer.calls, out.SendStatus, e)
	}
}
func TestPostmortemEmailAmbiguityIsNotRetried(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	d = postmortemCommand(t, f, s, d, "link-unknown", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	mailer := &postmortemTestMail{fail: true}
	s.Email = mailer
	r := m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: "unknown-send", Action: "send-email", PublicationID: d.Publications[0].ID, Token: d.Token, Recipients: []string{"recipient@example.com"}}
	for range 2 {
		out, e := s.Action(f.ctx, "actor", r)
		if e != nil || out.SendStatus != "unknown" {
			t.Fatalf("ambiguity not surfaced %s %v", out.SendStatus, e)
		}
	}
	if mailer.calls != 1 {
		t.Fatalf("ambiguous delivery resent %d", mailer.calls)
	}
}
func TestPostmortemDeletedReportAndCorruptPublicationAreNotPublic(t *testing.T) {
	for _, mode := range []string{"deleted-report", "corrupt-publication", "deleted-project"} {
		t.Run(mode, func(t *testing.T) {
			f, s, d := publishedPostmortem(t)
			d = postmortemCommand(t, f, s, d, "integrity-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
			token := d.Token
			if mode == "corrupt-publication" {
				p := d.Publications[0]
				p.Content.Sections[0].Text = "Unreviewed replacement"
				workBoundsPut(t, f, m.PostmortemPublicationsCollection, p.ID, p)
			} else {
				e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if mode == "deleted-report" {
						return tx.Delete(ctx, m.NewDetectiveDocumentKey(f.space, f.project, m.WorkItemsCollection, d.Work.Item.ID))
					}
					r, _ := m.NewSharedProjectRecord(f.space, f.project)
					return tx.Delete(ctx, r.Key())
				})
				if e != nil {
					t.Fatal(e)
				}
			}
			if _, e := s.Shared(f.ctx, token); !errors.Is(e, ErrWorkNotFound) {
				t.Fatalf("%s left accessible link %v", mode, e)
			}
		})
	}
}
