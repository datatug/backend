package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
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
	for _, token := range []string{"", "a.b.c", strings.Repeat("x", 1025), "!!!!.!!!!." + strings.Repeat("x", 43), "c3BhY2U.!!!!." + strings.Repeat("x", 43)} {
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

func TestSecurityPostmortemReportMutationsRecoverEveryPersistenceBoundary(t *testing.T) {
	for _, action := range []string{"publish", "create-link", "revoke-link"} {
		t.Run(action, func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f, s, d := postmortemFixture(t)
				if action != "save" {
					d = postmortemCommand(t, f, s, d, "setup-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}}})
				}
				if action == "approve" || action == "publish" || action == "create-link" || action == "revoke-link" {
					d = postmortemCommand(t, f, s, d, "setup-submit", m.PostmortemAction{Action: "submit"})
				}
				if action == "publish" || action == "create-link" || action == "revoke-link" {
					d = postmortemCommand(t, f, s, d, "setup-approve", m.PostmortemAction{Action: "approve"})
				}
				projection := &m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}}
				if action == "create-link" || action == "revoke-link" {
					d = postmortemCommand(t, f, s, d, "setup-publish", m.PostmortemAction{Action: "publish", Publication: projection, PreviewAcknowledged: true, ApprovedDigest: d.Work.Item.Postmortem.ApprovedDigest})
				}
				if action == "create-link" || action == "revoke-link" {
					d = postmortemCommand(t, f, s, d, "setup-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
				}
				r := securityPostmortemRequest(f, d, "fault-mutation", action)
				switch action {
				case "save":
					r.Draft = &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}}
				case "publish":
					r.Publication = projection
					r.PreviewAcknowledged = true
					r.ApprovedDigest = d.Work.Item.Postmortem.ApprovedDigest
				case "create-link":
					r.PublicationID = d.Publications[0].ID
				case "revoke-link":
					r.LinkID = d.Links[0].ID
				}
				fault := &workIOFault{target: boundary}
				f.inject(fault)
				_, firstErr := s.Action(f.ctx, "actor", r)
				f.s.project.db = f.db
				if boundary == 0 {
					if firstErr != nil {
						t.Fatal(firstErr)
					}
					observed = fault.count
				} else if !fault.triggered {
					t.Fatalf("%s boundary%d not exercised", action, boundary)
				}
				recovered, e := s.Action(f.ctx, "actor", r)
				if e != nil {
					t.Fatalf("%s boundary%d recovery: %v original%v", action, boundary, e, firstErr)
				}
				replay, e := s.Action(f.ctx, "actor", r)
				if e != nil || replay.Work.Item.Version != recovered.Work.Item.Version || recovered.Work.Item.Version != d.Work.Item.Version+1 {
					t.Fatalf("%s boundary%d duplicated mutation: %v", action, boundary, e)
				}
			}
		})
	}
}
func TestSecurityPostmortemOwnerActionsRejectProjectContributors(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	contributor := contactFixtureRef(f.space, "contributor")
	seedProjectContact(t, f.db, contributor, "contributor", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), contributor, string(m.ProjectRoleContributor))
	viewer := contactFixtureRef(f.space, "viewer")
	seedProjectContact(t, f.db, viewer, "viewer", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), viewer, string(m.ProjectRoleViewer))
	for _, who := range []string{"viewer", "contributor"} {
		for _, action := range []string{"approve", "publish", "create-link", "revoke-link"} {
			r := securityPostmortemRequest(f, d, "role-"+who+"-"+action, action)
			switch action {
			case "publish":
				r.Publication = &m.PostmortemPublicationDraft{}
				r.PreviewAcknowledged = true
				r.ApprovedDigest = d.Work.Item.Postmortem.ApprovedDigest
			case "create-link":
				r.PublicationID = d.Publications[0].ID
			case "revoke-link":
				r.LinkID = "unavailable"
			}
			if _, e := s.Action(f.ctx, who, r); !errors.Is(e, ErrDetectiveUnauthorized) {
				t.Fatalf("%s %s admitted: %v", who, action, e)
			}
			securityAssertUnchanged(t, f, s, d)
		}
	}
	mailer := &postmortemTestMail{}
	s.Email = mailer
	r := securityPostmortemRequest(f, d, "contributor-email", "send-email")
	r.Recipients = []string{"a@example.test"}
	r.PublicationID = d.Publications[0].ID
	r.Token = "not-a-grant"
	if _, e := s.Action(f.ctx, "contributor", r); !errors.Is(e, ErrDetectiveUnauthorized) || mailer.calls != 0 {
		t.Fatalf("contributor dispatched mail %v calls%d", e, mailer.calls)
	}
}
func TestSecurityPostmortemEmailConfigurationAndCorruptionFailClosed(t *testing.T) {
	for _, mode := range []string{"no-mailer", "bad-base", "corrupt-publication", "corrupt-budget"} {
		t.Run(mode, func(t *testing.T) {
			f, s, d := publishedPostmortem(t)
			d = postmortemCommand(t, f, s, d, "guard-link", m.PostmortemAction{Action: "create-link", PublicationID: d.Publications[0].ID})
			mailer := &postmortemTestMail{}
			s.Email = mailer
			r := securityPostmortemRequest(f, d, "guard-email", "send-email")
			r.Token = d.Token
			r.PublicationID = d.Publications[0].ID
			r.Recipients = []string{"a@example.test"}
			switch mode {
			case "no-mailer":
				s.Email = nil
			case "bad-base":
				s.PublicBaseURL = "http://untrusted.test"
			case "corrupt-publication":
				p := d.Publications[0]
				p.Content.Sections[0].Text = "Unapproved tampering"
				workBoundsPut(t, f, m.PostmortemPublicationsCollection, p.ID, p)
			case "corrupt-budget":
				day := f.s.project.now().UTC().Format("2006-01-02")
				workBoundsPut(t, f, "postmortemEmailBudgets", workHash([]string{d.Work.Item.ID, day}), postmortemEmailBudget{WorkItemID: "different", Day: day, Count: -1})
			}
			if _, e := s.Action(f.ctx, "actor", r); e == nil {
				t.Fatal("unsafe email admitted")
			}
			if mailer.calls != 0 {
				t.Fatal("unsafe email reached provider")
			}
		})
	}
}

func TestSecurityPostmortemGenerationCandidateCannotForgeAuthority(t *testing.T) {
	for _, mode := range []string{"viewer", "forged-candidate", "corrupt-candidate", "provider-approval", "provider-target-version"} {
		t.Run(mode, func(t *testing.T) {
			f, s, d := postmortemFixture(t)
			r := securityPostmortemRequest(f, d, "guard-generation", "generate")
			p := &securityPostmortemProvider{output: `{"sections":[],"recommendations":[]}`}
			actor := "actor"
			switch mode {
			case "viewer":
				ref := contactFixtureRef(f.space, "generation-viewer")
				seedProjectContact(t, f.db, ref, "viewer", true)
				linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, string(m.ProjectRoleViewer))
				actor = "viewer"
			case "forged-candidate":
				workBoundsPut(t, f, m.PostmortemCandidatesCollection, "candidate_"+workHash([]string{"actor", r.OperationID})[:32], m.PostmortemCandidate{WorkItemID: "another-report"})
			case "corrupt-candidate":
				workBoundsPut(t, f, m.PostmortemCandidatesCollection, "candidate_"+workHash([]string{"actor", r.OperationID})[:32], map[string]any{"expectedVersion": "not-an-integer"})
			case "provider-approval", "provider-target-version":
				var proposals []m.PostmortemRecommendation
				f, s, d, proposals = nativePostmortemFixture(t)
				r = securityPostmortemRequest(f, d, "guard-generation", "generate")
				valid := m.PostmortemDraft{Recommendations: proposals[:1]}
				raw, _ := json.Marshal(valid)
				if _, e := s.Generate(f.ctx, "actor", securityPostmortemRequest(f, d, "valid-baseline", "generate"), &securityPostmortemProvider{output: string(raw)}); e != nil {
					t.Fatalf("valid native control rejected: %v", e)
				}
				if mode == "provider-approval" {
					valid.Recommendations[0].State = "approved"
				} else {
					valid.Recommendations[0].TargetVersion = "spoof"
				}
				raw, _ = json.Marshal(valid)
				p.output = string(raw)
			}
			if _, e := s.Generate(f.ctx, actor, r, p); e == nil {
				t.Fatal("untrusted generation accepted")
			}
			if (mode == "viewer" || mode == "forged-candidate" || mode == "corrupt-candidate") && p.calls != 0 {
				t.Fatal("rejected authority/candidate transmitted evidence")
			}
			if strings.HasPrefix(mode, "provider-") {
				if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
					_, e := postmortemRead[m.PostmortemCandidate](ctx, tx, f.space, f.project, m.PostmortemCandidatesCollection, "candidate_"+workHash([]string{"actor", r.OperationID})[:32])
					if !errors.Is(e, ErrWorkNotFound) {
						t.Fatalf("rejected authority persisted candidate: %v", e)
					}
					return nil
				}); e != nil {
					t.Fatal(e)
				}
				native := s.Promote.(*NativePostmortemPromoter)
				queries, e := native.Detective.project.ListSharedProjectQueries(f.ctx, "actor", f.space, f.project)
				if e != nil {
					t.Fatal(e)
				}
				for _, q := range queries {
					if q.ID == "pm-query" {
						t.Fatal("provider authority created catalog query")
					}
				}
			}
			securityAssertUnchanged(t, f, s, d)
		})
	}
}

func TestSecurityPostmortemGenerationRejectsChangedParentAndReconcilesSameOperation(t *testing.T) {
	t.Run("source-changed", func(t *testing.T) {
		f, s, d := postmortemFixture(t)
		r := securityPostmortemRequest(f, d, "source-change", "generate")
		p := &securityPostmortemProvider{output: `{"sections":[],"recommendations":[]}`, before: func() {
			parent := f.get(d.Work.Item.ParentID)
			parent.Item.Version++
			parent.Item.UpdatedAt = parent.Item.UpdatedAt.Add(time.Second)
			if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: parent.Item.UpdatedAt}
				if e := u.put(ctx, m.WorkItemsCollection, parent.Item.ID, parent.Item.Version, parent.Item); e != nil {
					return e
				}
				return u.flush(ctx)
			}); err != nil {
				t.Fatal(err)
			}
		}}
		if _, e := s.Generate(f.ctx, "actor", r, p); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("changed source accepted: %v", e)
		}
		securityAssertUnchanged(t, f, s, d)
	})
	t.Run("same-operation", func(t *testing.T) {
		f, s, d := postmortemFixture(t)
		r := securityPostmortemRequest(f, d, "same-provider-operation", "generate")
		winner := &securityPostmortemProvider{output: `{"sections":[{"name":"root-cause","text":"Winning candidate","classification":"unknown","evidenceIds":[]}],"recommendations":[]}`}
		loser := &securityPostmortemProvider{output: `{"sections":[{"name":"root-cause","text":"Later candidate","classification":"unknown","evidenceIds":[]}],"recommendations":[]}`, before: func() {
			if _, e := s.Generate(f.ctx, "actor", r, winner); e != nil {
				t.Fatal(e)
			}
		}}
		candidate, e := s.Generate(f.ctx, "actor", r, loser)
		if e != nil || candidate.Draft.Sections[0].Text != "Winning candidate" {
			t.Fatalf("concurrent operation replaced winner: %v", e)
		}
		securityAssertUnchanged(t, f, s, d)
	})
}
func TestSecurityPostmortemEmailSummaryIsBoundedApprovedText(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	projection := m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "executive-summary", Text: strings.Repeat("界", 1200), Classification: "unknown"}, {Name: "root-cause", Text: "Must not append after executive summary", Classification: "unknown"}}}
	d = postmortemCommand(t, f, s, d, "summary-publish", m.PostmortemAction{Action: "publish", Publication: &projection, PreviewAcknowledged: true, ApprovedDigest: d.Work.Item.Postmortem.ApprovedDigest})
	publication := d.Publications[len(d.Publications)-1]
	d = postmortemCommand(t, f, s, d, "summary-link", m.PostmortemAction{Action: "create-link", PublicationID: publication.ID})
	mailer := &postmortemTestMail{}
	s.Email = mailer
	r := securityPostmortemRequest(f, d, "summary-email", "send-email")
	r.Token = d.Token
	r.PublicationID = publication.ID
	r.Recipients = []string{"a@example.test"}
	if _, e := s.Action(f.ctx, "actor", r); e != nil {
		t.Fatal(e)
	}
	if len(mailer.messages) != 1 || !strings.Contains(mailer.messages[0].Body, strings.Repeat("界", 1000)+"…") || strings.Contains(mailer.messages[0].Body, "Must not append") {
		t.Fatal("email exceeded approved bounded summary")
	}
}

func TestSecurityPostmortemGenerationCandidateEnvelopeBudget(t *testing.T) {
	f, s, d := postmortemFixture(t)
	ev, e := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil || len(ev) == 0 {
		t.Fatal(e)
	}
	draft := m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: strings.Repeat("x", 48<<10), Classification: "unknown"}}}
	var raw []byte
	for {
		next, _ := json.Marshal(draft)
		if len(next) > (64<<10)-300 {
			break
		}
		raw = next
		draft.Sections[0].EvidenceIDs = append(draft.Sections[0].EvidenceIDs, ev[0].ID)
	}
	p := &securityPostmortemProvider{output: string(raw)}
	if _, e = s.Generate(f.ctx, "actor", securityPostmortemRequest(f, d, "candidate-envelope", "generate"), p); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatalf("oversized persisted candidate accepted: %v", e)
	}
	securityAssertUnchanged(t, f, s, d)
}

func TestSecurityPostmortemEvidenceInputBudgetPreventsProviderTransmission(t *testing.T) {
	f, s, d := postmortemFixture(t)
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: f.s.project.now()}
		for i := 0; i < 95; i++ {
			id := strings.Repeat("history", 17) + fmt.Sprintf("-%03d", i)
			event := m.WorkActivity{ID: id, ItemID: d.Work.Item.ParentID, Version: int64(i + 100), ActorID: "actor", Action: "transition", Outcome: "recorded", At: u.at}
			if e := u.put(ctx, m.WorkActivityCollection, id, 1, event); e != nil {
				return e
			}
		}
		return u.flush(ctx)
	}); e != nil {
		t.Fatal(e)
	}
	ev, e := s.Evidence(f.ctx, "actor", f.space, f.project, d.Work.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	input, _ := json.Marshal(ev)
	if len(input) <= 32<<10 {
		t.Fatalf("fixture not over input budget: %d", len(input))
	}
	p := &securityPostmortemProvider{output: `{"sections":[],"recommendations":[]}`}
	if _, e = s.Generate(f.ctx, "actor", securityPostmortemRequest(f, d, "input-budget", "generate"), p); !errors.Is(e, ErrDetectiveCapacity) || p.calls != 0 {
		t.Fatalf("large evidence transmitted: calls=%d err=%v", p.calls, e)
	}
	securityAssertUnchanged(t, f, s, d)
}

func TestSecurityPostmortemGenerationRechecksAssignmentAndCandidateReceipt(t *testing.T) {
	t.Run("assignment-revoked", func(t *testing.T) {
		f, s, d := postmortemFixture(t)
		ref := contactFixtureRef(f.space, "generation-assignee")
		seedProjectContact(t, f.db, ref, "contributor", true)
		linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, string(m.ProjectRoleContributor))
		assigned := f.action(m.WorkAction{Action: "edit", ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, Draft: &m.WorkDraft{Type: "postmortem", Title: d.Work.Item.Title, Priority: "normal", OwnerID: "actor", AssigneeIDs: []string{"contributor"}, PrimaryAssigneeID: "contributor"}})
		d.Work = assigned
		var latest m.WorkDetail
		p := &securityPostmortemProvider{output: `{"sections":[],"recommendations":[]}`, before: func() {
			latest = f.action(m.WorkAction{Action: "edit", ItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, Draft: &m.WorkDraft{Type: "postmortem", Title: d.Work.Item.Title, Priority: "normal", OwnerID: "actor", AssigneeIDs: []string{"actor"}, PrimaryAssigneeID: "actor"}})
		}}
		if _, e := s.Generate(f.ctx, "contributor", securityPostmortemRequest(f, d, "revoked-generation", "generate"), p); !errors.Is(e, ErrDetectiveUnauthorized) {
			t.Fatalf("revoked assignee accepted candidate: %v", e)
		}
		d.Work = latest
		securityAssertUnchanged(t, f, s, d)
	})
	t.Run("conflicting-receipt-during-provider", func(t *testing.T) {
		f, s, d := postmortemFixture(t)
		r := securityPostmortemRequest(f, d, "receipt-race", "generate")
		p := &securityPostmortemProvider{output: `{"sections":[],"recommendations":[]}`, before: func() {
			workBoundsPut(t, f, m.PostmortemCandidatesCollection, "candidate_"+workHash([]string{"actor", r.OperationID})[:32], m.PostmortemCandidate{WorkItemID: d.Work.Item.ID, ExpectedVersion: d.Work.Item.Version, ActorID: "actor", RequestDigest: "conflicting"})
		}}
		if _, e := s.Generate(f.ctx, "actor", r, p); !errors.Is(e, ErrDetectiveConflict) {
			t.Fatalf("conflicting candidate receipt overwritten: %v", e)
		}
		securityAssertUnchanged(t, f, s, d)
	})
}
func TestSecurityPostmortemGeneratedNativeProposalsRemainUnpromoted(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	raw, e := json.Marshal(m.PostmortemDraft{Recommendations: proposals})
	if e != nil {
		t.Fatal(e)
	}
	provider := &securityPostmortemProvider{output: string(raw)}
	candidate, e := s.Generate(f.ctx, "actor", securityPostmortemRequest(f, d, "native-candidate", "generate"), provider)
	if e != nil {
		t.Fatal(e)
	}
	if len(candidate.Draft.Recommendations) != 3 {
		t.Fatal("native proposals lost")
	}
	for _, p := range candidate.Draft.Recommendations {
		if p.State != "proposed" || p.Revision != 1 || p.Target != nil {
			t.Fatal("provider acquired catalog authority")
		}
	}
	native := s.Promote.(*NativePostmortemPromoter)
	state, e := native.Detective.State(f.ctx, "actor", f.space, f.project, "")
	if e != nil {
		t.Fatal(e)
	}
	for _, c := range state.Checks {
		if c.ID == "pm-check" {
			t.Fatal("generation created catalog Check")
		}
	}
	securityAssertUnchanged(t, f, s, d)
}

func TestSecurityPostmortemGenerationFullStorageSweepAndColdConfiguration(t *testing.T) {
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		f, s, d := postmortemFixture(t)
		r := securityPostmortemRequest(f, d, "full-generation-fault", "generate")
		p := &securityPostmortemProvider{output: `{"sections":[],"recommendations":[]}`}
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		_, firstErr := s.Generate(f.ctx, "actor", r, p)
		f.s.project.db = f.db
		if boundary == 0 {
			if firstErr != nil {
				t.Fatal(firstErr)
			}
			observed = fault.count
		} else if !fault.triggered {
			t.Fatalf("boundary%d never exercised", boundary)
		}
		if _, e := s.Generate(f.ctx, "actor", r, p); e != nil {
			t.Fatalf("generation recovery boundary%d: %v", boundary, e)
		}
		securityAssertUnchanged(t, f, s, d)
	}
	f, s, d := postmortemFixture(t)
	p := &securityPostmortemProvider{output: `{"sections":[],"recommendations":[]}`}
	r := securityPostmortemRequest(f, d, "cold-config", "generate")
	if _, e := (*PostmortemService)(nil).Generate(f.ctx, "actor", r, p); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatalf("nil host admitted: %v", e)
	}
	if _, e := s.Generate(f.ctx, "actor", r, nil); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatalf("missing provider admitted: %v", e)
	}
	r.OperationID = "invalid/operation"
	if _, e := s.Generate(f.ctx, "actor", r, p); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatalf("invalid identity admitted: %v", e)
	}
	r = securityPostmortemRequest(f, d, "invalid-action", "unknown")
	if _, e := s.Generate(f.ctx, "actor", r, p); e == nil {
		t.Fatal("unknown generation action admitted")
	}
	if p.calls != 0 {
		t.Fatal("cold invalid request transmitted evidence")
	}
}
func TestSecurityPostmortemPublicationCapacityPreservesApprovedHistory(t *testing.T) {
	f, s, d := publishedPostmortem(t)
	projection := &m.PostmortemPublicationDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Reviewed public text", Classification: "unknown"}}}
	for i := 1; i < 20; i++ {
		d = postmortemCommand(t, f, s, d, fmt.Sprintf("publication-%d", i), m.PostmortemAction{Action: "publish", Publication: projection, PreviewAcknowledged: true, ApprovedDigest: d.Work.Item.Postmortem.ApprovedDigest})
	}
	r := securityPostmortemRequest(f, d, "publication-overflow", "publish")
	r.Publication = projection
	r.PreviewAcknowledged = true
	r.ApprovedDigest = d.Work.Item.Postmortem.ApprovedDigest
	if _, e := s.Action(f.ctx, "actor", r); !errors.Is(e, ErrDetectiveCapacity) {
		t.Fatalf("publication capacity bypassed: %v", e)
	}
	securityAssertUnchanged(t, f, s, d)
}

func TestSecurityPostmortemGenerationRevalidatesNativeSourceAfterProvider(t *testing.T) {
	f, s, d, proposals := nativePostmortemFixture(t)
	raw, _ := json.Marshal(m.PostmortemDraft{Recommendations: proposals[:1]})
	native := s.nativeDetective()
	p := &securityPostmortemProvider{output: string(raw), before: func() {
		if _, e := native.PublishShippingSource(f.ctx, "actor", m.ShippingPublicationRequest{SpaceID: f.space, ProjectID: f.project, SourceID: m.ShippingSourceID, Environment: "demo", OperationID: "revoke-during-provider", ExpectedRevision: 1, Enabled: false}); e != nil {
			t.Fatal(e)
		}
	}}
	if _, e := s.Generate(f.ctx, "actor", securityPostmortemRequest(f, d, "revoked-proposal-source", "generate"), p); e == nil {
		t.Fatal("candidate retained authority from revoked source")
	}
	securityAssertUnchanged(t, f, s, d)
}
