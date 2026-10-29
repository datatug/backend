// Copyright 2026 Sneat.co
package models4datatug

import (
	"encoding/json"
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

func TestSpaceProjectBriefKeyIncludesTheSpace(t *testing.T) {
	if a, b := SpaceProjectBriefKey("s1", "p"), SpaceProjectBriefKey("s2", "p"); a == b || a != "p@s1" {
		t.Fatalf("keys %q and %q", a, b)
	}
}

func TestSpaceProjectBriefJSONContract(t *testing.T) {
	encoded, err := json.Marshal(UserExt{Stores: map[string]*StoreBrief{FirestoreStoreID: {
		Title: FirestoreStoreTitle, Type: FirestoreStoreID,
		Projects: map[string]*ProjectBrief{SpaceProjectBriefKey("space1", "proj1"): {Title: "My first project", Access: AccessProtected, SpaceID: "space1", ProjectID: "proj1", Role: "viewer"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"stores":{"firestore":{"title":"DataTug cloud","type":"firestore",` +
		`"projects":{"proj1@space1":{"title":"My first project","access":"protected","spaceID":"space1","projectID":"proj1","role":"viewer"}}}}}`
	if string(encoded) != want {
		t.Errorf("user index JSON =\n%s\nwant\n%s", encoded, want)
	}
}
