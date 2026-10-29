// Copyright 2026 Sneat.co
package models4datatug

import (
	"testing"
)

func TestCloudProjectSharingCountsOnlyOwnerQuotaMembers(t *testing.T) {
	sharing := CloudProjectSharing{Members: map[string]*CloudProjectMember{
		"a": {Basis: CloudJoinBasisOwnerQuota}, "b": {Basis: CloudJoinBasisJoinerPro}, "c": nil, "d": {Basis: CloudJoinBasisOwnerQuota},
	}}
	if got := sharing.OwnerQuotaMembers(); got != 2 {
		t.Fatalf("OwnerQuotaMembers() = %d, want 2", got)
	}
}

func TestCloudOwnerQuotaDigestBindsEveryField(t *testing.T) {
	base := CloudOwnerQuotaDigest("owner", "acct", "space", "project", "invite")
	if len(base) != 64 || base == CloudOwnerQuotaDigest("owner", "acct", "space", "project", "invite2") || base != CloudOwnerQuotaDigest("owner", "acct", "space", "project", "invite") {
		t.Fatalf("digest = %q", base)
	}
}

func TestCloudInviteContactIDIsStablePerOperation(t *testing.T) {
	a := CloudInviteContactID("p1", "op1")
	if a != CloudInviteContactID("p1", "op1") || a == CloudInviteContactID("p1", "op2") || a == CloudInviteContactID("p2", "op1") || ValidateSharedProjectIdentifier(a) != nil || len(a) != 25 {
		t.Fatalf("contact id = %q", a)
	}
}
