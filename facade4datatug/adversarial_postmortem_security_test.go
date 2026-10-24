package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/strongo/aichat/ai"
	"iter"
	"strings"
	"testing"
	"time"
)

type securityPostmortemProvider struct {
	calls      int
	output     string
	err        error
	before     func()
	structured bool
}

func (p *securityPostmortemProvider) Name() string { return "adversarial-test" }
func (p *securityPostmortemProvider) Stream(ctx context.Context, r ai.ChatRequest) iter.Seq2[ai.Event, error] {
	return func(yield func(ai.Event, error) bool) {
		p.calls++
		if p.before != nil {
			p.before()
		}
		if p.err != nil {
			yield(ai.Event{}, p.err)
			return
		}
		if p.structured {
			yield(ai.Event{Type: ai.EventStructured, Structured: json.RawMessage(p.output)}, nil)
		} else {
			yield(ai.Event{Type: ai.EventTextDelta, Text: p.output}, nil)
		}
	}
}
func securityPostmortemRequest(f *workTestFixture, d m.PostmortemDetail, op, action string) m.PostmortemAction {
	return m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, OperationID: op, Action: action}
}
func securityAssertUnchanged(t *testing.T, f *workTestFixture, s *PostmortemService, d m.PostmortemDetail) {
	t.Helper()
	got, e := s.Get(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	if got.Work.Item.Version != d.Work.Item.Version || got.Report.Revision != d.Report.Revision || got.Report.Digest != d.Report.Digest {
		t.Fatal("rejected request changed persisted draft")
	}
}
func TestSecurityPostmortemGenerationRejectsMaliciousAndBoundedOutput(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		structured   bool
		providerErr  error
	}{
		{name: "unknown-citation", output: `{"sections":[{"name":"root-cause","text":"Cause proven","classification":"fact","evidenceIds":["invented"]}],"recommendations":[]}`},
		{name: "claim-laundering", output: `{"sections":[{"name":"root-cause","text":"The database definitely failed","classification":"fact","evidenceIds":["SOURCE"]}],"recommendations":[]}`},
		{name: "unknown-schema-field", output: `{"sections":[],"recommendations":[],"approve":true}`},
		{name: "invalid-json", output: `not json`},
		{name: "unknown-section", output: `{"sections":[{"name":"execute-tools","text":"publish","classification":"unknown","evidenceIds":[]}],"recommendations":[]}`},
		{name: "oversized-delta", output: strings.Repeat("x", (64<<10)+1)},
		{name: "oversized-structured", output: strings.Repeat("x", (64<<10)+1), structured: true},
		{name: "provider-error", providerErr: errors.New("provider failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, s, d := postmortemFixture(t)
			ev, e := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
			if e != nil || len(ev) == 0 {
				t.Fatal(e)
			}
			p := &securityPostmortemProvider{output: strings.ReplaceAll(tc.output, "SOURCE", ev[0].ID), structured: tc.structured, err: tc.providerErr}
			if _, e = s.Generate(f.ctx, "actor", securityPostmortemRequest(f, d, "malicious", "generate"), p); e == nil {
				t.Fatal("malicious provider result accepted")
			}
			if p.calls != 1 {
				t.Fatal("provider not exercised")
			}
			securityAssertUnchanged(t, f, s, d)
		})
	}
}
func TestSecurityPostmortemGenerationAuthorizationAndStaleAcceptance(t *testing.T) {
	f, s, d := postmortemFixture(t)
	request := securityPostmortemRequest(f, d, "generate", "generate")
	p := &securityPostmortemProvider{output: `{"sections":[],"recommendations":[]}`}
	if _, e := s.Generate(f.ctx, "outsider", request, p); e == nil {
		t.Fatal("outsider admitted")
	}
	if p.calls != 0 {
		t.Fatal("unauthorized provider transmission")
	}
	request.ExpectedVersion++
	if _, e := s.Generate(f.ctx, "actor", request, p); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("stale request: %v", e)
	}
	if p.calls != 0 {
		t.Fatal("stale request transmitted evidence")
	}
	request.ExpectedVersion = d.Work.Item.Version
	var edited m.PostmortemDetail
	p.before = func() {
		edited = postmortemCommand(t, f, s, d, "concurrent-edit", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Manual edits survive", Classification: "unknown"}}}})
	}
	if _, e := s.Generate(f.ctx, "actor", request, p); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("stale output accepted: %v", e)
	}
	securityAssertUnchanged(t, f, s, edited)
}
func TestSecurityPostmortemPublicationAcknowledgementExpiryAndCrossReportScope(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	r := securityPostmortemRequest(f, d, "unsafe-publish", "publish")
	r.ApprovedDigest = d.Work.Item.Postmortem.ApprovedDigest
	r.Publication = &m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Safe", Classification: "unknown"}}}
	if _, e := s.Action(f.ctx, "actor", r); e == nil {
		t.Fatal("publication without acknowledgement")
	}
	securityAssertUnchanged(t, f, s, d)
	r.PreviewAcknowledged = true
	r.ApprovedDigest = "wrong"
	if _, e := s.Action(f.ctx, "actor", r); e == nil {
		t.Fatal("publication with stale approval digest")
	}
	securityAssertUnchanged(t, f, s, d)
	r = securityPostmortemRequest(f, d, "bad-link", "create-link")
	r.PublicationID = d.Publications[0].ID
	expiry := f.s.project.now().Add(31 * 24 * time.Hour)
	r.ExpiresAt = &expiry
	if _, e := s.Action(f.ctx, "actor", r); e == nil {
		t.Fatal("excessive expiry accepted")
	}
	securityAssertUnchanged(t, f, s, d)
	expiry = f.s.project.now().Add(-time.Second)
	if _, e := s.Action(f.ctx, "actor", r); e == nil {
		t.Fatal("expired link accepted")
	}
	for _, token := range []string{"", "a.b.c", strings.Repeat("x", 1025), "!!!!.!!!!." + strings.Repeat("x", 43)} {
		if _, e := s.Shared(f.ctx, token); !errors.Is(e, ErrWorkNotFound) {
			t.Fatalf("invalid share token yielded %v", e)
		}
	}
}
func TestSecurityPostmortemEmailRejectsHeadersAndStaleLinksBeforeProvider(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	d = postmortemCommand(t, f, s, d, "email-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	mailer := &postmortemTestMail{}
	s.Email = mailer
	for _, recipients := range [][]string{nil, {"a@example.test\r\nBcc: bad@example.test"}, {"Name <a@example.test>"}, {"a@example.test", "a@example.test"}, strings.Fields(strings.Repeat("a@example.test ", 11))} {
		r := securityPostmortemRequest(f, d, "reject-email", "send-email")
		r.Token = d.Token
		r.PublicationID = d.Publications[0].ID
		r.Recipients = recipients
		if _, e := s.Action(f.ctx, "actor", r); e == nil {
			t.Fatal("invalid recipients accepted")
		}
	}
	r := securityPostmortemRequest(f, d, "outsider-email", "send-email")
	r.Token = d.Token
	r.PublicationID = d.Publications[0].ID
	r.Recipients = []string{"a@example.test"}
	if _, e := s.Action(f.ctx, "outsider", r); e == nil {
		t.Fatal("outsider email admitted")
	}
	r.ExpectedVersion++
	if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("stale email accepted: %v", e)
	}
	r.ExpectedVersion = d.Work.Item.Version
	r.Token = "unknown"
	if _, e := s.Action(f.ctx, "actor", r); e == nil {
		t.Fatal("unknown link accepted")
	}
	if mailer.calls != 0 {
		t.Fatal("rejected request dispatched email")
	}
	securityAssertUnchanged(t, f, s, d)
}

func TestSecurityPostmortemGenerationPreviewReplayAndStaleApply(t *testing.T) {
	f, s, d := postmortemFixture(t)
	p := &securityPostmortemProvider{output: `{"sections":[{"name":"root-cause","text":"Unknown after review","classification":"unknown","evidenceIds":[]}],"recommendations":[]}`, structured: true}
	request := securityPostmortemRequest(f, d, "candidate", "generate")
	candidate, e := s.Generate(f.ctx, "actor", request, p)
	if e != nil {
		t.Fatal(e)
	}
	replay, e := s.Generate(f.ctx, "actor", request, p)
	if e != nil || replay.ID != candidate.ID || p.calls != 1 {
		t.Fatalf("candidate replay calls=%d err=%v", p.calls, e)
	}
	securityAssertUnchanged(t, f, s, d)
	d = postmortemCommand(t, f, s, d, "manual-after-preview", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Manual current draft", Classification: "unknown"}}}})
	apply := securityPostmortemRequest(f, d, "apply-stale", "apply-generation")
	apply.CandidateID = candidate.ID
	if _, e = s.Action(f.ctx, "actor", apply); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("old candidate overwrote edit: %v", e)
	}
	securityAssertUnchanged(t, f, s, d)
	request = securityPostmortemRequest(f, d, "cancelled", "generate")
	ctx, cancel := context.WithCancel(f.ctx)
	p.before = cancel
	if _, e = s.Generate(ctx, "actor", request, p); !errors.Is(e, context.Canceled) {
		t.Fatalf("cancelled generation accepted: %v", e)
	}
	securityAssertUnchanged(t, f, s, d)
}
func TestSecurityPostmortemPublicProjectionLimitsAndImmutableSnapshot(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	for _, tc := range []struct {
		name    string
		content m.PostmortemPublicationDraft
	}{
		{"internal-citation", m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown", EvidenceIDs: []string{"internal-id"}}}}},
		{"duplicate-section", m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Classification: "unknown"}, {Name: "root-cause", Classification: "unknown"}}}},
		{"unknown-section", m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "private-credentials", Classification: "unknown"}}}},
		{"classification", m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Classification: "approved"}}}},
		{"text-budget", m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Classification: "unknown", Text: strings.Repeat("x", (48<<10)+1)}}}},
		{"encoded-budget", m.PostmortemPublicationDraft{SafeCitationLabels: []string{strings.Repeat("x", 65<<10)}}},
		{"citation-count", m.PostmortemPublicationDraft{SafeCitationLabels: make([]string, 101)}},
		{"proposal-count", m.PostmortemPublicationDraft{ProposalSummaries: make([]string, 21)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := securityPostmortemRequest(f, d, "bad-publication-"+tc.name, "publish")
			r.Publication = &tc.content
			r.PreviewAcknowledged = true
			r.ApprovedDigest = d.Work.Item.Postmortem.ApprovedDigest
			if _, e := s.Action(f.ctx, "actor", r); e == nil {
				t.Fatal("unsafe public projection accepted")
			}
			securityAssertUnchanged(t, f, s, d)
		})
	}
	d = postmortemCommand(t, f, s, d, "immutable-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	token := d.Token
	d = postmortemCommand(t, f, s, d, "new-private-draft", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Private amended report", Classification: "unknown"}}}})
	public, e := s.Shared(f.ctx, token)
	if e != nil || public.Content.Sections[0].Text != "Unknown" {
		t.Fatalf("publication changed with draft: %+v %v", public, e)
	}
	if _, e = s.Action(f.ctx, "outsider", securityPostmortemRequest(f, d, "unauthorized-approve", "approve")); e == nil {
		t.Fatal("outsider approval admitted")
	}
	securityAssertUnchanged(t, f, s, d)
}
func TestSecurityPostmortemActiveLinkCapacityAndRevocationRelease(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	var first m.PostmortemLink
	for i := 0; i < 20; i++ {
		d = postmortemCommand(t, f, s, d, fmt.Sprintf("link-%d", i), m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
		if i == 0 {
			first = d.Links[0]
		}
	}
	if len(d.Links) != 20 {
		t.Fatal("links missing")
	}
	if _, e := s.Action(f.ctx, "actor", func() m.PostmortemAction {
		r := securityPostmortemRequest(f, d, "link-overflow", "create-link")
		r.PublicationID = d.Publications[0].ID
		return r
	}()); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatalf("link capacity bypassed: %v", e)
	}
	securityAssertUnchanged(t, f, s, d)
	d = postmortemCommand(t, f, s, d, "release-link", m.PostmortemAction{Action: "revoke-link", LinkID: first.ID})
	d = postmortemCommand(t, f, s, d, "replacement-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	if len(d.Links) != 20 {
		t.Fatalf("revoked link did not release active capacity: %d", len(d.Links))
	}
}

func TestSecurityPostmortemForeignPublicationAndLinkCannotBeAttached(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	d = postmortemCommand(t, f, s, d, "scope-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Separate investigation"})
	work := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Separate report", Priority: "normal"}})
	other, e := s.Get(f.ctx, "actor", f.space, f.project, work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	for _, action := range []string{"create-link", "revoke-link"} {
		r := securityPostmortemRequest(f, other, "foreign-"+action, action)
		if action == "create-link" {
			r.PublicationID = d.Publications[0].ID
		} else {
			r.LinkID = d.Links[0].ID
		}
		if _, e = s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveUnauthorized) {
			t.Fatalf("foreign %s: %v", action, e)
		}
		securityAssertUnchanged(t, f, s, other)
	}
	if _, e = s.Shared(f.ctx, d.Token); e != nil {
		t.Fatal("foreign revocation damaged original share", e)
	}
}
func TestSecurityPostmortemEmailRateLimitAndChangedOperationCannotResend(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	d = postmortemCommand(t, f, s, d, "rate-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	mailer := &postmortemTestMail{}
	s.Email = mailer
	r := securityPostmortemRequest(f, d, "rate-0", "send-email")
	r.Token = d.Token
	r.PublicationID = d.Publications[0].ID
	r.Recipients = []string{"a@example.test"}
	if _, e := s.Action(f.ctx, "actor", r); e != nil {
		t.Fatal(e)
	}
	r.Recipients = []string{"different@example.test"}
	if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveConflict) {
		t.Fatalf("operation payload changed: %v", e)
	}
	r.Recipients = []string{"a@example.test"}
	for i := 1; i < 10; i++ {
		r.OperationID = fmt.Sprintf("rate-%d", i)
		if _, e := s.Action(f.ctx, "actor", r); e != nil {
			t.Fatal(e)
		}
	}
	r.OperationID = "rate-overflow"
	if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatalf("daily send limit bypassed: %v", e)
	}
	if mailer.calls != 10 {
		t.Fatalf("provider calls=%d", mailer.calls)
	}
	securityAssertUnchanged(t, f, s, d)
}

func TestSecurityPostmortemDistributedLinkExpiresAtReadTime(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	d = postmortemCommand(t, f, s, d, "expiring-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
	if _, e := s.Shared(f.ctx, d.Token); e != nil {
		t.Fatal("fresh link unavailable", e)
	}
	before := f.s.project.now
	expiry := d.Links[0].ExpiresAt
	f.s.project.now = func() time.Time { return expiry }
	if _, e := s.Shared(f.ctx, d.Token); !errors.Is(e, ErrWorkNotFound) {
		t.Fatalf("distributed link usable at exact expiry: %v", e)
	}
	f.s.project.now = func() time.Time { return expiry.Add(time.Hour) }
	if _, e := s.Shared(f.ctx, d.Token); !errors.Is(e, ErrWorkNotFound) {
		t.Fatalf("distributed link usable after expiry: %v", e)
	}
	f.s.project.now = before
}

// A project-visible Work backlink must not expand a different principal's private Watch.
func TestSecurityPostmortemWatchBacklinkDoesNotExpandPrivateDefinition(t *testing.T) {
	cloud := newWatchAuthorityMultiownerFixture(t)
	cloud.s.detective.project.db = watchAuthorityDB{cloud.s.detective.project.db}
	db := cloud.s.detective.project.db
	work, e := NewWorkService(cloud.s.detective.project, migrationTestMount{db}, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "training", IdentityDomain: "native-source"}}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	work.ConfigureWatchArtifacts(cloud.s)
	ctx := context.Background()
	plan, e := work.PlanMigration(ctx, "actor", cloud.scope.SpaceID, cloud.scope.ProjectID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = work.MigrateLegacy(ctx, "actor", cloud.scope.SpaceID, cloud.scope.ProjectID, plan.Digest); e != nil {
		t.Fatal(e)
	}
	f := &workTestFixture{t: t, ctx: ctx, db: db, s: work, space: cloud.scope.SpaceID, project: cloud.scope.ProjectID}
	handler, e := cloud.s.ForUser(ctx, "actor", cloud.scope)
	if e != nil {
		t.Fatal(e)
	}
	store := handler.(*watchdaemon.Server).Store.(*watch.Store)
	actor := watch.Actor{ID: "actor", Scope: cloud.scope.Scope(), SharedEditor: true}
	definition := cloud.definition
	definition.Title = "Private owner-only settings"
	definition.Lifecycle = "paused"
	saved, e := store.PutDefinition(ctx, actor, definition, "private-for-reference", 0)
	if e != nil {
		t.Fatal(e)
	}
	d := f.create("task")
	d = f.action(m.WorkAction{Action: "link", ItemID: d.Item.ID, ExpectedVersion: d.Item.Version, Relation: "reference", Target: &m.WorkTarget{Kind: "watch", ID: saved.ID, StoreID: "firestore", ProjectID: f.project, Environment: "training"}})
	handler, e = cloud.s.ForUser(ctx, "bob", cloud.scope)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = handler.(*watchdaemon.Server).Store.(*watch.Store).GetDefinition(ctx, watch.Actor{ID: "bob", Scope: cloud.scope.Scope(), SharedEditor: true}, saved.ID); !errors.Is(e, watch.ErrNotFound) {
		t.Fatalf("private definition disclosed: %v", e)
	}
	detail, e := work.Get(ctx, "bob", f.space, f.project, d.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	payload, e := json.Marshal(detail)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(payload), saved.Title) {
		t.Fatal("Work expanded private Watch definition")
	}
	if len(detail.Links) != 1 || detail.Links[0].Target.ID != saved.ID {
		t.Fatal("project provenance missing")
	}
}

func TestSecurityPostmortemEmailStorageFaultsNeverResend(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		t.Run(fmt.Sprintf("io-%d", boundary), func(t *testing.T) {
			f, s, d := publishedPostmortem(t)
			d = postmortemCommand(t, f, s, d, "fault-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
			mailer := &postmortemTestMail{}
			s.Email = mailer
			r := securityPostmortemRequest(f, d, "fault-send", "send-email")
			r.Token = d.Token
			r.PublicationID = d.Publications[0].ID
			r.Recipients = []string{"recipient@example.test"}
			fault := &workIOFault{target: boundary}
			f.inject(fault)
			_, firstErr := s.Action(f.ctx, "actor", r)
			f.s.project.db = f.db
			if boundary == 0 {
				if firstErr != nil {
					t.Fatal(firstErr)
				}
				observed = fault.count
				if observed == 0 {
					t.Fatal("no persistence boundaries observed")
				}
			} else if !fault.triggered {
				t.Fatal("fault boundary was not exercised")
			}
			result, e := s.Action(f.ctx, "actor", r)
			if e != nil {
				t.Fatalf("recovery failed: %v (original %v)", e, firstErr)
			}
			if mailer.calls > 1 {
				t.Fatalf("storage interruption duplicated provider send: %d", mailer.calls)
			}
			if result.SendStatus != "sent" && result.SendStatus != "unknown" {
				t.Fatalf("unsafe recovery status %s", result.SendStatus)
			}
			securityAssertUnchanged(t, f, s, d)
		})
	}
}
func TestSecurityPostmortemGenerationAcceptanceStorageFaultsPreserveDraft(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		t.Run(fmt.Sprintf("io-%d", boundary), func(t *testing.T) {
			f, s, d := postmortemFixture(t)
			request := securityPostmortemRequest(f, d, "fault-generation", "generate")
			fault := &workIOFault{target: boundary}
			p := &securityPostmortemProvider{output: `{"sections":[{"name":"root-cause","text":"Unknown","classification":"unknown","evidenceIds":[]}],"recommendations":[]}`, before: func() { f.inject(fault) }}
			_, firstErr := s.Generate(f.ctx, "actor", request, p)
			f.s.project.db = f.db
			p.before = nil
			if boundary == 0 {
				if firstErr != nil {
					t.Fatal(firstErr)
				}
				observed = fault.count
				if observed == 0 {
					t.Fatal("acceptance transaction not exercised")
				}
			} else if !fault.triggered {
				t.Fatal("fault boundary was not exercised")
			}
			candidate, e := s.Generate(f.ctx, "actor", request, p)
			if e != nil || candidate.ID == "" {
				t.Fatalf("generation retry failed: %v (original %v)", e, firstErr)
			}
			replay, e := s.Generate(f.ctx, "actor", request, p)
			if e != nil || replay.ID != candidate.ID {
				t.Fatalf("accepted candidate not idempotent: %v", e)
			}
			securityAssertUnchanged(t, f, s, d)
		})
	}
}
