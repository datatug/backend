package facade4datatug

import (
	"context"
	"testing"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

// Founder decision 2026-11-04, Perimeter option A: the self-approval rule is
// re-checked on every read that relies on a grant, not only when approving.

func (f *accessUnitFixture) selfApprovedGrant(t *testing.T) AccessGrantView {
	t.Helper()
	f.service.options.AllowSelfApproval = true
	command := f.protectionCommand()
	command.AllowSelfApproval = true
	// The owner holds approval authority only through membership of the
	// "owner" project role; that role's delegation allows self-approval.
	command.Delegations[0].AllowSelfApproval = true
	if _, err := f.service.SetAccessProtection(context.Background(), f.owner, command); err != nil {
		t.Fatal(err)
	}
	requested, err := f.service.RequestAccess(context.Background(), f.owner, f.requestCommand())
	if err != nil {
		t.Fatal(err)
	}
	approved := f.decide(t, f.owner, requested, dataaccess.Approved)
	if d := approved.Grant.Decision; d == nil || !d.Self || d.By != f.owner.Subject {
		t.Fatalf("self approval not recorded: %+v", d)
	}
	return approved
}

func (f *accessUnitFixture) resolvedGrantIDs(t *testing.T, actor AccessActor) []string {
	t.Helper()
	resolution, err := f.service.ResolveAccess(context.Background(), actor, f.scope)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	ids := make([]string, 0, len(resolution.Grants))
	for _, grant := range resolution.Grants {
		ids = append(ids, grant.ID)
	}
	return ids
}

func TestAccessControlSelfApprovedGrantFollowsPolicySwitchOnEveryRead(t *testing.T) {
	f := newAccessUnitFixture(t)
	approved := f.selfApprovedGrant(t)
	if ids := f.resolvedGrantIDs(t, f.owner); len(ids) != 1 || ids[0] != approved.Grant.ID {
		t.Fatalf("self-approved grant while allowed: %v", ids)
	}
	f.changePolicy(t, func(p *models4datatug.AccessProtection) { p.AllowSelfApproval = false })
	if ids := f.resolvedGrantIDs(t, f.owner); len(ids) != 0 {
		t.Fatalf("self-approved grant honoured after the policy switched off: %v", ids)
	}
	_, snapshot, _, err := f.service.ResolveAccessWithExactSnapshot(context.Background(), f.owner, f.scope)
	if err != nil || snapshot != nil {
		t.Fatalf("legacy resolution: %v %v", snapshot, err)
	}
	f.changePolicy(t, func(p *models4datatug.AccessProtection) { p.AllowSelfApproval = true })
	if ids := f.resolvedGrantIDs(t, f.owner); len(ids) != 1 || ids[0] != approved.Grant.ID {
		t.Fatalf("self-approved grant not restored when switched back on: %v", ids)
	}
}

func TestAccessControlSelfApprovedGrantFollowsHostSwitchOnEveryRead(t *testing.T) {
	f := newAccessUnitFixture(t)
	approved := f.selfApprovedGrant(t)
	f.service.options.AllowSelfApproval = false
	if ids := f.resolvedGrantIDs(t, f.owner); len(ids) != 0 {
		t.Fatalf("self-approved grant honoured after the host switched off: %v", ids)
	}
	f.service.options.AllowSelfApproval = true
	if ids := f.resolvedGrantIDs(t, f.owner); len(ids) != 1 || ids[0] != approved.Grant.ID {
		t.Fatalf("self-approved grant not restored: %v", ids)
	}
}

func TestAccessControlGrantApprovedByAnotherIgnoresSelfApprovalSwitch(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	approved := f.decide(t, f.owner, f.request(t, ""), dataaccess.Approved)
	if approved.Grant.Decision.Self {
		t.Fatal("decision by another subject recorded as self")
	}
	// Self-approval is off by default for both the host and the policy.
	if f.service.options.AllowSelfApproval {
		t.Fatal("fixture default changed")
	}
	if ids := f.resolvedGrantIDs(t, f.sam); len(ids) != 1 || ids[0] != approved.Grant.ID {
		t.Fatalf("grant approved by another subject: %v", ids)
	}
}

func TestAccessControlSelfMarkerFailsClosedWhenApproverDisagrees(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	approved := f.decide(t, f.owner, f.request(t, ""), dataaccess.Approved)
	// A record whose markers disagree is treated as self-approved.
	f.changeGrant(t, approved.Grant.ID, func(g *models4datatug.AccessGrant) { g.Grant.Decision.Self = true })
	if ids := f.resolvedGrantIDs(t, f.sam); len(ids) != 0 {
		t.Fatalf("self-marked grant honoured with self-approval off: %v", ids)
	}
	f.changeGrant(t, approved.Grant.ID, func(g *models4datatug.AccessGrant) {
		g.Grant.Decision.Self = false
		g.Grant.Decision.By = g.Grant.Subject
	})
	if ids := f.resolvedGrantIDs(t, f.sam); len(ids) != 0 {
		t.Fatalf("grant decided by its subject honoured with self-approval off: %v", ids)
	}
}

func TestAccessControlSelfApprovedGrantDeniedWhenSettingUnreadable(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.selfApprovedGrant(t)
	// A protection record that no longer passes validation hides the setting.
	f.changePolicy(t, func(p *models4datatug.AccessProtection) { p.Protection.Revision = 0 })
	if _, err := f.service.ResolveAccess(context.Background(), f.owner, f.scope); err != ErrAccessControlDenied {
		t.Fatalf("unreadable setting: %v", err)
	}
	// A grant whose approver cannot be read is denied as a whole.
	f = newAccessUnitFixture(t)
	approved := f.selfApprovedGrant(t)
	f.changeGrant(t, approved.Grant.ID, func(g *models4datatug.AccessGrant) { g.Grant.Decision = nil })
	if _, err := f.service.ResolveAccess(context.Background(), f.owner, f.scope); err != ErrAccessControlDenied {
		t.Fatalf("unreadable approver: %v", err)
	}
}
