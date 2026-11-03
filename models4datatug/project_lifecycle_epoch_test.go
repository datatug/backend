package models4datatug

import (
	"encoding/hex"
	"testing"
)

func TestProjectLifecycleEpochIsOpaqueAndStable(t *testing.T) {
	project := new(SharedLinkedProject)
	if err := project.InitializeProjectLifecycleEpoch(); err != nil {
		t.Fatal(err)
	}
	first := project.ProjectLifecycleEpoch
	if len(first) != 32 {
		t.Fatalf("epoch length = %d, want 32", len(first))
	}
	if _, err := hex.DecodeString(first); err != nil {
		t.Fatalf("epoch is not hex: %v", err)
	}
	if err := ValidateProjectLifecycleEpoch(first); err != nil {
		t.Fatalf("minted epoch is not canonical: %v", err)
	}
	if ValidateProjectLifecycleEpoch("") == nil || ValidateProjectLifecycleEpoch("incarnation_one") == nil {
		t.Fatal("non-canonical project lifecycle epochs were accepted")
	}
	if err := project.InitializeProjectLifecycleEpoch(); err != nil {
		t.Fatal(err)
	}
	if project.ProjectLifecycleEpoch != first {
		t.Fatal("initialization of an existing incarnation must be a no-op")
	}
}

func TestAdmissionIdentityBindsProjectIncarnationButKeyStaysCurrentRow(t *testing.T) {
	base := SpaceGrantAdmission{
		OwningSpaceID: "owner_space", ProjectID: "project", GranteeSpaceID: "grantee",
		GrantGeneration: 3, MembershipGeneration: "m", BindingGeneration: "b",
		ContactSpaceID: "grantee", ContactID: "contact",
	}
	first := base
	first.ProjectLifecycleEpoch = "incarnation_one"
	second := base
	second.ProjectLifecycleEpoch = "incarnation_two"
	if first.Identity() == second.Identity() {
		t.Fatal("project incarnation must change the full admission identity")
	}
	if first.Key() != second.Key() {
		t.Fatal("project incarnation must not change the current-row key")
	}
}

func TestAdmissionIdentityBindsRootAndProjectIncarnationsButKeyStaysCurrentRow(t *testing.T) {
	base := SpaceGrantAdmission{
		OwningSpaceID: "owner_space", ProjectID: "project", GranteeSpaceID: "grantee",
		GrantGeneration: 3, MembershipGeneration: "m", BindingGeneration: "b",
		ContactSpaceID: "grantee", ContactID: "contact",
	}
	first := base
	first.RootLifecycleEpoch, first.ProjectLifecycleEpoch = "root_one", "project_one"
	second := base
	second.RootLifecycleEpoch, second.ProjectLifecycleEpoch = "root_two", "project_one"
	third := base
	third.RootLifecycleEpoch, third.ProjectLifecycleEpoch = "root_one", "project_two"
	if first.Identity() == second.Identity() || first.Identity() == third.Identity() || second.Identity() == third.Identity() {
		t.Fatal("root/project incarnations must all change the full admission identity")
	}
	if first.Key() != second.Key() || first.Key() != third.Key() {
		t.Fatal("root/project incarnations must not change the stable current-row key")
	}
}

func TestProjectLifecycleEpochRotationIsFreshAndRejectsMalformedPrior(t *testing.T) {
	project := new(SharedLinkedProject)
	if err := project.InitializeProjectLifecycleEpoch(); err != nil {
		t.Fatal(err)
	}
	first := project.ProjectLifecycleEpoch
	if err := project.RotateProjectLifecycleEpoch(); err != nil {
		t.Fatal(err)
	}
	second := project.ProjectLifecycleEpoch
	if second == "" || second == first {
		t.Fatalf("rotation did not mint a fresh epoch: %q -> %q", first, second)
	}
	if err := ValidateProjectLifecycleEpoch(second); err != nil {
		t.Fatalf("rotated epoch is not canonical: %v", err)
	}
	if err := project.InitializeProjectLifecycleEpoch(); err != nil || project.ProjectLifecycleEpoch != second {
		t.Fatalf("initializer lost idempotence after rotation: %q %v", project.ProjectLifecycleEpoch, err)
	}
	malformed := &SharedLinkedProject{ProjectLifecycleEpoch: "incarnation_one"}
	if err := malformed.InitializeProjectLifecycleEpoch(); err == nil {
		t.Fatal("initializer silently accepted a malformed existing epoch")
	}
	if err := malformed.RotateProjectLifecycleEpoch(); err == nil {
		t.Fatal("rotation silently accepted a malformed existing epoch")
	}
	if malformed.ProjectLifecycleEpoch != "incarnation_one" {
		t.Fatalf("rejected rotation repaired the epoch: %q", malformed.ProjectLifecycleEpoch)
	}
}
