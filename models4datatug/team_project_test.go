package models4datatug

import "testing"

func TestTeamProjectAssociationPreservesOwnerAcrossTeams(t *testing.T) {
	ref := TeamProjectRef{StoreID: "firestore", ProjectID: "project", SpaceID: "project_owner"}
	first, a, err := NewTeamProjectRecord("team_a", ref)
	if err != nil {
		t.Fatal(err)
	}
	second, b, err := NewTeamProjectRecord("team_b", ref)
	if err != nil {
		t.Fatal(err)
	}
	if a.Ref != ref || b.Ref != ref || first.Key().ID != second.Key().ID || first.Key().String() == second.Key().String() {
		t.Fatalf("association changed ownership or conflated team paths: %v %v", first.Key(), second.Key())
	}
	if got := first.Key().String(); got != "spaces/team_a/ext/datatug/teamProjects/"+ref.Key() {
		t.Fatalf("unexpected association placement: %s", got)
	}
	for _, changed := range []TeamProjectRef{
		{StoreID: "firestore", ProjectID: "project", SpaceID: "different_owner"},
		{StoreID: "firestore", ProjectID: "different_project", SpaceID: "project_owner"},
	} {
		if changed.Key() == ref.Key() {
			t.Fatal("different project authority shares identity")
		}
	}
	git := TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "main"}
	otherBranch := git
	otherBranch.Branch = "release"
	if git.Key() == otherBranch.Key() {
		t.Fatal("branches share identity")
	}
}

func TestTeamProjectReferenceRejectsUnsafeOrForeignAuthorities(t *testing.T) {
	valid := []TeamProjectRef{
		{StoreID: "firestore", ProjectID: "p"},
		{StoreID: "firestore", ProjectID: "p", SpaceID: "owner"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "feature/teams"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", ProjectAPI: "cloud", Branch: "feature/teams"},
	}
	for _, ref := range valid {
		if err := ref.Validate(); err != nil {
			t.Fatalf("valid %+v: %v", ref, err)
		}
	}
	invalid := []TeamProjectRef{
		{StoreID: "local", ProjectID: "p"},
		{StoreID: "firestore", ProjectID: "p", ProjectAPI: "local"},
		{StoreID: "firestore", ProjectID: "p", ProjectAPI: "cloud"},
		{StoreID: "firestore", ProjectID: "p", SpaceID: "owner", ProjectAPI: "cloud"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", ProjectAPI: "cloud"},
		{StoreID: "firestore", ProjectID: "../p"},
		{StoreID: "firestore", ProjectID: "p", SpaceID: "../team"},
		{StoreID: "firestore", ProjectID: "p", Branch: "main"},
		{StoreID: "github.com", ProjectID: "repo@owner@../private"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", SpaceID: "spoofed_owner"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "refs/../main"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "main.lock"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "feature//teams"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "/main"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "@"},
		{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: string([]byte{0xff})},
	}
	for _, ref := range invalid {
		if ref.Validate() == nil {
			t.Errorf("accepted unsafe %+v", ref)
		}
		if _, _, err := NewTeamProjectRecord("team", ref); err == nil {
			t.Errorf("constructed key for unsafe %+v", ref)
		}
	}
	if _, _, err := NewTeamProjectRecord("../team", valid[0]); err == nil {
		t.Fatal("accepted unsafe team ID")
	}
}

func TestBusinessTeamSpaceTypesExcludePersonalAndProjectSpaces(t *testing.T) {
	for _, kind := range []string{"team", "department", "company", "organization", "organisation", "business", "educator", "realtor"} {
		if !IsBusinessTeamSpaceType(kind) {
			t.Errorf("excluded business type %q", kind)
		}
	}
	for _, kind := range []string{"", "personal", "private", "family", "group", "space", "club", "system", "spot", "Company"} {
		if IsBusinessTeamSpaceType(kind) {
			t.Errorf("included nonbusiness type %q", kind)
		}
	}
}
