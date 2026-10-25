package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func TestWorkContextPolicySeparatesSourceAndWriteAuthority(t *testing.T) {
	item := m.WorkItem{ProjectID: "project"}
	envs := []m.WorkEnvironment{{EnvironmentID: "uat", IdentityDomain: "domain"}}
	policy := workContextPolicy("actor", item, envs, false)
	for _, action := range []string{"read", "copyContext", "readEntryRevision", "listEntryRevisions"} {
		if err := policy(context.Background(), sessioncontext.Access{Principal: sessioncontext.Principal{Actor: "actor", ProjectID: "project"}, Action: action, Scope: &sessioncontext.Scope{EnvironmentID: "uat", IdentityDomain: "domain"}}); err != nil {
			t.Fatal(action, err)
		}
	}
	for _, access := range []sessioncontext.Access{
		{Principal: sessioncontext.Principal{Actor: "foreign", ProjectID: "project"}, Action: "read"},
		{Principal: sessioncontext.Principal{Actor: "actor", ProjectID: "other"}, Action: "read"},
		{Principal: sessioncontext.Principal{Actor: "actor", ProjectID: "project"}, Action: "read", Scope: &sessioncontext.Scope{EnvironmentID: "uat", IdentityDomain: "other"}},
		{Principal: sessioncontext.Principal{Actor: "actor", ProjectID: "project"}, Action: "putEntry"},
	} {
		if !errors.Is(policy(context.Background(), access), sessioncontext.ErrForbidden) {
			t.Fatal("policy admitted foreign scope or mutation")
		}
	}
	if err := (workReadContext{}).Transact(context.Background(), func(sessioncontext.Transaction) error { t.Fatal("read view entered mutation"); return nil }); !errors.Is(err, sessioncontext.ErrReadOnly) {
		t.Fatal(err)
	}
}
func TestWorkContextRefreshIsExplicitAndVersionBound(t *testing.T) {
	f := newWorkTestFixture(t)
	parent := f.put(f.create("case").Item, "orderId")
	child := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "follow-parent", Draft: &m.WorkDraft{Type: "task", Title: "Remediate", Priority: "normal"}})
	parent = f.put(parent.Item, "shipmentId")
	source, target := f.context(parent.Item.ID), f.context(child.Item.ID)
	if len(target.Entries) != 1 {
		t.Fatal("parent edit silently propagated")
	}
	request := m.WorkAction{Action: "refresh-context", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, SourceSessionVersion: source.Session.Version, TargetSessionVersion: target.Session.Version}
	stale := request
	stale.SourceSessionVersion--
	if _, err := f.request(stale); err == nil {
		t.Fatal("stale source refresh accepted")
	}
	child = f.action(request)
	if len(f.context(child.Item.ID).Entries) != 2 || len(f.context(parent.Item.ID).Entries) != 2 {
		t.Fatal("explicit refresh lost context")
	}
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "archived", Summary: "Retain evidence"})
	request.ExpectedVersion = child.Item.Version
	request.TargetSessionVersion = f.context(child.Item.ID).Session.Version
	if _, err := f.request(request); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatal("archived parent refresh", err)
	}
	independent := f.create("task")
	request.ItemID = independent.Item.ID
	request.ExpectedVersion = independent.Item.Version
	if _, err := f.request(request); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal("independent refresh", err)
	}
	// Project metadata remains available after source revocation; context does not.
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return nil, sessioncontext.ErrForbidden
	}
	if _, err := f.s.Context(f.ctx, "actor", f.space, f.project, child.Item.ID); !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatal("revoked source returned values", err)
	}
	if v := f.get(child.Item.ID); v.Item.ID != child.Item.ID {
		t.Fatal("accountability disappeared")
	}
}
func workProposalFixture(t *testing.T) (*workTestFixture, m.WorkDetail, m.WorkDetail, m.WorkAction) {
	t.Helper()
	f := newWorkTestFixture(t)
	source := f.put(f.create("case").Item, "shipmentId")
	target := f.create("task")
	a, b := f.context(source.Item.ID), f.context(target.Item.ID)
	return f, source, target, m.WorkAction{Action: "propose-context", ItemID: source.Item.ID, ExpectedVersion: source.Item.Version, TargetItemID: target.Item.ID, TargetVersion: target.Item.Version, SourceSessionVersion: a.Session.Version, TargetSessionVersion: b.Session.Version, Selection: contextSelection(a)}
}
func TestWorkContextProposalValidationAndDismissal(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*m.WorkAction)
	}{
		{"empty selection", func(r *m.WorkAction) { r.Selection = nil }},
		{"self", func(r *m.WorkAction) { r.TargetItemID = r.ItemID }},
		{"missing target", func(r *m.WorkAction) { r.TargetItemID = "missing" }},
		{"stale target", func(r *m.WorkAction) { r.TargetVersion++ }},
		{"stale source session", func(r *m.WorkAction) { r.SourceSessionVersion++ }},
		{"stale target session", func(r *m.WorkAction) { r.TargetSessionVersion++ }},
		{"missing revision", func(r *m.WorkAction) { r.Selection[0].RevisionID = "missing" }},
		{"duplicate revision", func(r *m.WorkAction) { r.Selection = append(r.Selection, r.Selection[0]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, source, target, r := workProposalFixture(t)
			tc.edit(&r)
			if _, err := f.request(r); err == nil {
				t.Fatal("invalid proposal accepted")
			}
			if v := f.get(source.Item.ID); v.Item.Version != source.Item.Version || len(v.Proposals) != 0 {
				t.Fatal("failed proposal changed source")
			}
			if len(f.context(target.Item.ID).Entries) != 0 {
				t.Fatal("failed proposal changed target")
			}
		})
	}
	for _, mode := range []string{"cancel-context", "reject-context"} {
		t.Run(mode, func(t *testing.T) {
			f, _, target, r := workProposalFixture(t)
			source := f.action(r)
			id := source.Proposals[0].ID
			f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
				return nil, sessioncontext.ErrForbidden
			}
			selected := source
			if mode == "reject-context" {
				selected = target
			}
			dismissed := f.action(m.WorkAction{Action: mode, ItemID: selected.Item.ID, ExpectedVersion: selected.Item.Version, ProposalID: id})
			if len(dismissed.Proposals) != 0 || len(f.get(source.Item.ID).Proposals) != 0 || len(f.get(target.Item.ID).Proposals) != 0 {
				t.Fatal("dismissed proposal still indexed")
			}
			if _, err := f.request(m.WorkAction{Action: mode, ItemID: selected.Item.ID, ExpectedVersion: dismissed.Item.Version, ProposalID: id}); !errors.Is(err, ErrDetectiveConflict) {
				t.Fatal("dismissed proposal reused", err)
			}
		})
	}
}
func TestWorkContextRejectsForeignEnvelopeAndStaleExecution(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.put(f.create("task").Item, "orderId")
	snapshot := f.context(item.Item.ID)
	for _, cmd := range []*sessioncontext.Command{nil, {OpID: "different", SessionID: item.Item.ContextSessionID}, {OpID: "context-command", SessionID: "foreign-session"}} {
		if _, err := f.request(m.WorkAction{Action: "context", OperationID: "context-command", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, ContextCommand: cmd}); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatal("foreign envelope accepted", err)
		}
	}
	for _, r := range []m.WorkAction{
		{Action: "execution-snapshot", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, SourceSessionVersion: snapshot.Session.Version},
		{Action: "execution-snapshot", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, SourceSessionVersion: snapshot.Session.Version + 1, Selection: contextSelection(snapshot)},
		{Action: "execution-snapshot", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version, SourceSessionVersion: snapshot.Session.Version, Selection: []sessioncontext.EntryRef{{EntryID: "missing", RevisionID: "missing"}}},
	} {
		if _, err := f.request(r); err == nil {
			t.Fatal("invalid execution snapshot accepted")
		}
	}
	var nilService *WorkService
	if _, err := nilService.Context(f.ctx, "actor", f.space, f.project, item.Item.ID); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal(err)
	}
	if _, err := f.s.Context(f.ctx, "actor", f.space, f.project, "../escape"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatal(err)
	}
	if _, err := f.s.Context(f.ctx, "outsider", f.space, f.project, item.Item.ID); err == nil {
		t.Fatal("outsider read")
	}
	if _, err := f.s.Context(f.ctx, "actor", f.space, f.project, "missing"); !errors.Is(err, ErrWorkNotFound) {
		t.Fatal(err)
	}
}
func TestWorkProposalAcceptanceRevalidatesBothHeads(t *testing.T) {
	for _, mutation := range []string{"source", "target", "archive-source"} {
		t.Run(mutation, func(t *testing.T) {
			f, _, target, r := workProposalFixture(t)
			source := f.action(r)
			proposal := source.Proposals[0]
			if mutation == "target" {
				target = f.action(m.WorkAction{Action: "comment", ItemID: target.Item.ID, ExpectedVersion: target.Item.Version, Comment: "Changed before approval"})
			} else {
				command := m.WorkAction{Action: "comment", ItemID: source.Item.ID, ExpectedVersion: source.Item.Version, Comment: "Changed findings"}
				if mutation == "archive-source" {
					command.Action = "transition"
					command.Comment = ""
					command.Status = "archived"
					command.Summary = "Retain"
				}
				source = f.action(command)
			}
			if _, err := f.request(m.WorkAction{Action: "accept-context", ItemID: target.Item.ID, ExpectedVersion: target.Item.Version, ProposalID: proposal.ID}); !errors.Is(err, ErrDetectiveConflict) {
				t.Fatal("stale proposal accepted", err)
			}
			if len(f.context(target.Item.ID).Entries) != 0 {
				t.Fatal("rejected acceptance changed context")
			}
		})
	}
}
func TestWorkContextMutationStorageFailuresRollback(t *testing.T) {
	// Every actual read/write boundary during a refresh must fail closed or leave
	// a replayable committed receipt; the retried command copies entries once.
	observed := 0
	for boundary := 0; boundary <= observed; boundary++ {
		f := newWorkTestFixture(t)
		parent := f.put(f.create("case").Item, "orderId")
		child := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "follow-parent", Draft: &m.WorkDraft{Type: "task", Title: "Follow", Priority: "normal"}})
		parent = f.put(parent.Item, "shipmentId")
		a, b := f.context(parent.Item.ID), f.context(child.Item.ID)
		r := m.WorkAction{OperationID: "recover-refresh", Action: "refresh-context", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, SourceSessionVersion: a.Session.Version, TargetSessionVersion: b.Session.Version}
		fault := &workIOFault{target: boundary}
		f.inject(fault)
		result, err := f.request(r)
		f.s.project.db = f.db
		if boundary == 0 {
			if err != nil {
				t.Fatal(err)
			}
			observed = fault.count
		} else if err == nil && (!fault.triggered || result.Capabilities.CanEdit) {
			t.Fatalf("boundary%d did not fail closed", boundary)
		}
		result = f.action(r)
		if result.Item.Version != child.Item.Version+1 || len(f.context(child.Item.ID).Entries) != 2 {
			t.Fatalf("boundary%d duplicate/lost refresh", boundary)
		}
	}
}

// Internal admission tests use the exact transaction adapter to prove no write
// was staged when a participant tries accepting or dismissing another's proposal.
func TestWorkProposalParticipantCannotApproveForOwner(t *testing.T) {
	f, _, target, r := workProposalFixture(t)
	source := f.action(r)
	proposal := source.Proposals[0]
	err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		item := target.Item
		_, err := f.s.contextMutation(ctx, u, "contributor", workAccess{}, &item, m.WorkAction{Action: "accept-context", ProposalID: proposal.ID}, []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "source-demo"}}, &m.WorkDetail{})
		if !errors.Is(err, ErrDetectiveUnauthorized) || len(u.writes) != 0 {
			t.Fatal("participant approved owner context", err)
		}
		for _, action := range []string{"cancel-context", "reject-context", "unknown"} {
			e := f.s.dismissProposal(ctx, u, "contributor", workAccess{}, item, m.WorkAction{Action: action, ProposalID: proposal.ID})
			if e == nil {
				t.Fatal(action, "admitted")
			}
		}
		if err := f.s.dismissProposal(ctx, u, "actor", workAccess{}, item, m.WorkAction{Action: "reject-context", ProposalID: "../escape"}); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatal(err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(fmt.Sprint(err))
	}
}

func TestWorkProposalAndExecutionRecoverStorageInterruptions(t *testing.T) {
	for _, mode := range []string{"inherit", "propose", "accept", "execute", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			observed := 0
			for boundary := 0; boundary <= observed; boundary++ {
				f, source, target, proposalRequest := workProposalFixture(t)
				request := proposalRequest
				switch mode {
				case "inherit":
					request = m.WorkAction{Action: "create", ParentID: source.Item.ID, ParentVersion: source.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "task", Title: "Inherited task", Priority: "normal"}}
				case "accept", "cancel":
					source = f.action(proposalRequest)
					request = m.WorkAction{Action: "accept-context", ItemID: target.Item.ID, ExpectedVersion: target.Item.Version, ProposalID: source.Proposals[0].ID}
					if mode == "cancel" {
						request.Action = "cancel-context"
						request.ItemID = source.Item.ID
						request.ExpectedVersion = source.Item.Version
					}
				case "execute":
					snapshot := f.context(source.Item.ID)
					request = m.WorkAction{Action: "execution-snapshot", ItemID: source.Item.ID, ExpectedVersion: source.Item.Version, SourceSessionVersion: snapshot.Session.Version, Selection: contextSelection(snapshot)}
				}
				request.OperationID = "recover-" + mode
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
					t.Fatalf("boundary%d did not fail closed", boundary)
				}
				result = f.action(request)
				switch mode {
				case "inherit":
					if len(f.context(result.Item.ID).Entries) != 1 || result.Item.Version != 1 {
						t.Fatal("lost/duplicated inherited snapshot")
					}
				case "propose":
					if len(result.Proposals) != 1 || result.Item.Version != source.Item.Version+1 {
						t.Fatal("lost/duplicated proposal")
					}
				case "accept":
					if len(f.context(target.Item.ID).Entries) != 1 || len(result.Proposals) != 0 || f.get(source.Item.ID).Item.Version != source.Item.Version+1 {
						t.Fatal("partial proposal acceptance")
					}
				case "execute":
					if result.ExecutionSessionID == "" || result.Item.Version != source.Item.Version+1 {
						t.Fatal("lost execution receipt")
					}
				case "cancel":
					if len(result.Proposals) != 0 || len(f.get(target.Item.ID).Proposals) != 0 {
						t.Fatal("lost cancellation")
					}
				}
			}
		})
	}
}

type workBoundsMount struct {
	db dal.DB
	id string
}

func (m workBoundsMount) DB() dal.DB { return m.db }
func (m workBoundsMount) ID() string { return m.id }
func TestWorkContextRejectsDamagedMountAndMissingTransaction(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("task")
	original := f.s.mounted
	f.s.mounted = workBoundsMount{f.db, "../invalid-mount"}
	if _, err := f.s.Context(f.ctx, "actor", f.space, f.project, item.Item.ID); !errors.Is(err, sessioncontext.ErrInvalid) {
		t.Fatal("invalid mount reader", err)
	}
	if _, err := f.request(m.WorkAction{Action: "context", ItemID: item.Item.ID, ExpectedVersion: item.Item.Version}); !errors.Is(err, sessioncontext.ErrInvalid) {
		t.Fatal("invalid mount mutation", err)
	}
	f.s.mounted = workBoundsMount{criterionOriginalEmptyAdapterDB{f.db}, original.ID()}
	if _, err := f.s.Context(f.ctx, "actor", f.space, f.project, item.Item.ID); !errors.Is(err, sessioncontext.ErrInvalid) {
		t.Fatal("unidentified adapter reader", err)
	}
	f.s.mounted = original
	if _, err := f.s.contextMutation(f.ctx, &workUnit{}, "actor", workAccess{}, &item.Item, m.WorkAction{Action: "context"}, nil, &m.WorkDetail{}); !errors.Is(err, sessioncontext.ErrInvalid) {
		t.Fatal("missing transaction accepted", err)
	}
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) { return nil, nil }
	if _, err := f.request(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "No source", Priority: "normal"}}); !errors.Is(err, sessioncontext.ErrUnavailable) {
		t.Fatal("unconfigured source create", err)
	}
	f.s.environments = func(context.Context, string, string, string) ([]m.WorkEnvironment, error) {
		return []m.WorkEnvironment{{EnvironmentID: "demo", IdentityDomain: "source-demo"}}, nil
	}
	if _, err := f.request(m.WorkAction{Action: "create", Draft: &m.WorkDraft{Type: "task", Title: "Foreign source", Priority: "normal"}, ContextScope: &sessioncontext.Scope{EnvironmentID: "other", IdentityDomain: "other"}}); !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatal("foreign explicit source admitted", err)
	}
}
func TestWorkContextCorruptAssociationsCannotBeReadOrCopied(t *testing.T) {
	for _, mode := range []string{"read", "mutate", "inherit", "propose", "accept", "refresh"} {
		t.Run(mode, func(t *testing.T) {
			f, source, target, r := workProposalFixture(t)
			request := m.WorkAction{Action: "context", ItemID: source.Item.ID, ExpectedVersion: source.Item.Version}
			corrupt := source.Item
			switch mode {
			case "inherit":
				request = m.WorkAction{Action: "create", ParentID: source.Item.ID, ParentVersion: source.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "task", Title: "Child", Priority: "normal"}}
			case "propose":
				request = r
				corrupt = target.Item
			case "accept":
				source = f.action(r)
				request = m.WorkAction{Action: "accept-context", ItemID: target.Item.ID, ExpectedVersion: target.Item.Version, ProposalID: source.Proposals[0].ID}
				corrupt = source.Item
			case "refresh":
				child := f.action(m.WorkAction{Action: "create", ParentID: source.Item.ID, ParentVersion: source.Item.Version, Inheritance: "follow-parent", Draft: &m.WorkDraft{Type: "task", Title: "Child", Priority: "normal"}})
				request = m.WorkAction{Action: "refresh-context", ItemID: child.Item.ID, ExpectedVersion: child.Item.Version, SourceSessionVersion: r.SourceSessionVersion, TargetSessionVersion: f.context(child.Item.ID).Session.Version}
			}
			corrupt.CreatedBy = ""
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
				if err := u.put(ctx, m.WorkItemsCollection, corrupt.ID, corrupt.Version, corrupt); err != nil {
					return err
				}
				return u.flush(ctx)
			})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "read" {
				_, err = f.s.Context(f.ctx, "actor", f.space, f.project, source.Item.ID)
			} else {
				_, err = f.request(request)
			}
			if !errors.Is(err, sessioncontext.ErrInvalid) {
				t.Fatal("corrupt association admitted", err)
			}
		})
	}
}
