package models4datatug

import (
	"strings"
	"testing"
)

func TestTeamProjectGuardCoverageModelsValidateZeroBranches(t *testing.T) {
	tests := []struct {
		name    string
		ref     TeamProjectRef
		wantErr string
	}{
		{
			name:    "invalid_favorite_reference",
			ref:     TeamProjectRef{StoreID: "", ProjectID: "p"},
			wantErr: "invalid favorite project reference",
		},
		{
			name:    "unsupported_store",
			ref:     TeamProjectRef{StoreID: "local", ProjectID: "p"},
			wantErr: "favorites require a supported project store",
		},
		{
			name:    "invalid_project_api",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", ProjectAPI: "local", Branch: "main"},
			wantErr: "invalid favorite project authority",
		},
		{
			name:    "cloud_transport_on_cloud_store",
			ref:     TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "p", ProjectAPI: "cloud"},
			wantErr: "common cloud transport requires a GitHub branch without a Space",
		},
		{
			name:    "cloud_transport_without_branch",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", ProjectAPI: "cloud"},
			wantErr: "common cloud transport requires a GitHub branch without a Space",
		},
		{
			name:    "cloud_transport_with_space",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", ProjectAPI: "cloud", Branch: "main", SpaceID: "owner"},
			wantErr: "common cloud transport requires a GitHub branch without a Space",
		},
		{
			name:    "cloud_project_id_not_a_safe_segment",
			ref:     TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "../p"},
			wantErr: "invalid cloud team project reference",
		},
		{
			name:    "cloud_project_branch_must_be_empty",
			ref:     TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "p", Branch: "main"},
			wantErr: "invalid cloud team project reference",
		},
		{
			name:    "cloud_project_owning_space_not_a_safe_segment",
			ref:     TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "p", SpaceID: "../team"},
			wantErr: "invalid cloud team project reference",
		},
		{
			name:    "github_project_cannot_carry_space",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "main", SpaceID: "spoofed_owner"},
			wantErr: "GitHub project references cannot carry a cloud Space",
		},
		{
			name:    "github_project_not_three_parts",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner"},
			wantErr: "invalid GitHub team project reference",
		},
		{
			name:    "github_project_too_many_parts",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug@extra"},
			wantErr: "invalid GitHub team project reference",
		},
		{
			name:    "github_project_invalid_repo_name",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "bad name@owner@datatug"},
			wantErr: "invalid GitHub team project reference",
		},
		{
			name:    "github_project_dotdot_owner",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@..@datatug"},
			wantErr: "invalid GitHub team project reference",
		},
		{
			name:    "github_project_unsafe_folder",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@../private"},
			wantErr: "invalid GitHub team project reference",
		},
		{
			name:    "github_project_empty_folder",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@"},
			wantErr: "invalid GitHub team project reference",
		},
		{
			name:    "github_project_invalid_branch",
			ref:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "-main"},
			wantErr: "invalid GitHub project branch",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.ref.Validate()
			if err == nil {
				t.Fatalf("invalid reference accepted: %+v", tt.ref)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("error = %q, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestTeamProjectGuardCoverageModelsValidateAcceptsValidPayloadsUnchanged(t *testing.T) {
	tests := []struct {
		name string
		ref  TeamProjectRef
	}{
		{name: "cloud_root", ref: TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "p"}},
		{name: "cloud_space_owned", ref: TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "p", SpaceID: "owner"}},
		{name: "github_branch", ref: TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "feature/teams"}},
		{name: "github_cloud_transport", ref: TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", ProjectAPI: "cloud", Branch: "feature/teams"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := tt.ref
			if err := tt.ref.Validate(); err != nil {
				t.Fatalf("valid reference rejected: %v", err)
			}
			if tt.ref != before {
				t.Fatalf("validation rewrote the reference: %+v -> %+v", before, tt.ref)
			}
		})
	}
}

func TestTeamProjectGuardCoverageModelsValidateTeamProjectBranch(t *testing.T) {
	valid := []string{
		"",
		"main",
		"release-1.0.0",
		"feature/teams",
		"a/b/c",
		"user.email/feature_x",
	}
	for _, branch := range valid {
		if err := validateTeamProjectBranch(branch); err != nil {
			t.Errorf("valid branch %q rejected: %v", branch, err)
		}
	}

	invalid := []struct {
		name    string
		branch  string
		wantErr string
	}{
		{name: "at_sign_only", branch: "@", wantErr: "invalid GitHub project branch"},
		{name: "leading_space", branch: " main", wantErr: "invalid GitHub project branch"},
		{name: "trailing_space", branch: "main ", wantErr: "invalid GitHub project branch"},
		{name: "leading_dash", branch: "-main", wantErr: "invalid GitHub project branch"},
		{name: "leading_slash", branch: "/main", wantErr: "invalid GitHub project branch"},
		{name: "trailing_slash", branch: "main/", wantErr: "invalid GitHub project branch"},
		{name: "trailing_dot", branch: "main.", wantErr: "invalid GitHub project branch"},
		{name: "double_dot", branch: "release..1", wantErr: "invalid GitHub project branch"},
		{name: "double_slash", branch: "feature//teams", wantErr: "invalid GitHub project branch"},
		{name: "brace_at", branch: "main@{1}", wantErr: "invalid GitHub project branch"},
		{name: "space", branch: "ma in", wantErr: "invalid GitHub project branch"},
		{name: "tilde", branch: "main~1", wantErr: "invalid GitHub project branch"},
		{name: "caret", branch: "main^", wantErr: "invalid GitHub project branch"},
		{name: "colon", branch: "main:1", wantErr: "invalid GitHub project branch"},
		{name: "question", branch: "main?", wantErr: "invalid GitHub project branch"},
		{name: "asterisk", branch: "main*", wantErr: "invalid GitHub project branch"},
		{name: "bracket", branch: "main[1]", wantErr: "invalid GitHub project branch"},
		{name: "backslash", branch: `main\1`, wantErr: "invalid GitHub project branch"},
		{name: "control", branch: "ma\nin", wantErr: "invalid GitHub project branch"},
		{name: "invalid_utf8", branch: string([]byte{0xff}), wantErr: "invalid GitHub project branch"},
		{name: "segment_leading_dot", branch: ".hidden", wantErr: "invalid GitHub project branch segment"},
		{name: "nested_segment_leading_dot", branch: "feature/.hidden", wantErr: "invalid GitHub project branch segment"},
		{name: "segment_lock_suffix", branch: "main.lock", wantErr: "invalid GitHub project branch segment"},
		{name: "nested_segment_lock_suffix", branch: "feature/teams.lock", wantErr: "invalid GitHub project branch segment"},
	}

	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTeamProjectBranch(tt.branch)
			if err == nil {
				t.Fatalf("invalid branch %q accepted", tt.branch)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("branch %q error = %q, want %q", tt.branch, err, tt.wantErr)
			}
		})
	}
}

func TestTeamProjectGuardCoverageModelsTeamGitHubName(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "empty", value: "", want: false},
		{name: "single_dot", value: ".", want: false},
		{name: "double_dot", value: "..", want: false},
		{name: "too_long", value: strings.Repeat("a", 101), want: false},
		{name: "max_length", value: strings.Repeat("a", 100), want: true},
		{name: "allowed_characters", value: "Repo_Name-1.0", want: true},
		{name: "space", value: "re po", want: false},
		{name: "at_sign", value: "repo@owner", want: false},
		{name: "slash", value: "repo/owner", want: false},
		{name: "non_ascii", value: "répo", want: false},
		{name: "control", value: "repo\n", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := teamGitHubName(tt.value); got != tt.want {
				t.Fatalf("teamGitHubName(%q) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestTeamProjectGuardCoverageModelsAssociationValidate(t *testing.T) {
	validRef := TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "p", SpaceID: "owner"}

	association := TeamProjectAssociation{Ref: validRef, Title: "Team project"}
	before := association
	if err := association.Validate(); err != nil {
		t.Fatalf("valid association rejected: %v", err)
	}
	if association != before {
		t.Fatalf("validation rewrote the association: %+v", association)
	}

	if err := (TeamProjectAssociation{Ref: TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "bad/id"}, Title: "Team project"}).Validate(); err == nil || err.Error() != "invalid cloud team project reference" {
		t.Fatalf("invalid ref error = %v", err)
	}
	if err := (TeamProjectAssociation{Ref: validRef, Title: " padded"}).Validate(); err == nil || !strings.Contains(err.Error(), "title must contain 1..200 characters") {
		t.Fatalf("invalid title error = %v", err)
	}
	if err := (TeamProjectAssociation{Ref: validRef, Title: ""}).Validate(); err == nil {
		t.Fatal("empty title accepted")
	}
}
