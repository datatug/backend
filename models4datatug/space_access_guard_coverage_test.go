package models4datatug

import (
	"slices"
	"testing"
)

// spaceAccessGuardProjectRef is the minimal reference accepted by
// SpaceAccessRequest.Validate: a cloud store, a safe project ID and a non-empty
// owning Space.
func spaceAccessGuardProjectRef() TeamProjectRef {
	return TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "project", SpaceID: "owner_space"}
}

func spaceAccessGuardContactRef() *SpaceAccessContactRef {
	return &SpaceAccessContactRef{SpaceID: "grantee_space", ContactID: "contact"}
}

func TestSpaceAccessGuardCoverageModelsValidateRejectsZeroBranches(t *testing.T) {
	projectRef := spaceAccessGuardProjectRef()
	tooManyRoles := make([]string, 33)
	for i := range tooManyRoles {
		tooManyRoles[i] = "viewer"
	}

	tests := []struct {
		name    string
		request SpaceAccessRequest
		wantErr string
	}{
		{
			name: "too_many_role_ids_wins_over_invalid_intent",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: "escalate", Roles: tooManyRoles,
			},
			wantErr: "too many role IDs",
		},
		{
			name: "thirty_two_role_ids_is_within_limit",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessSetRoles, Roles: tooManyRoles[:32],
			},
			wantErr: "",
		},
		{
			name: "unsupported_reference_invalid_project_ref",
			request: SpaceAccessRequest{
				ProjectRef:     TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "bad/project", SpaceID: "owner_space"},
				GranteeSpaceID: "grantee_space", Intent: SpaceAccessLink,
			},
			wantErr: "unsupported Space access reference",
		},
		{
			name: "unsupported_reference_non_cloud_store",
			request: SpaceAccessRequest{
				ProjectRef:     TeamProjectRef{StoreID: "github.com", ProjectID: "repo@owner@datatug", Branch: "main"},
				GranteeSpaceID: "grantee_space", Intent: SpaceAccessLink,
			},
			wantErr: "unsupported Space access reference",
		},
		{
			name: "unsupported_reference_missing_owning_space",
			request: SpaceAccessRequest{
				ProjectRef:     TeamProjectRef{StoreID: FirestoreStoreID, ProjectID: "project"},
				GranteeSpaceID: "grantee_space", Intent: SpaceAccessLink,
			},
			wantErr: "unsupported Space access reference",
		},
		{
			name: "unsupported_reference_invalid_grantee_space",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "bad space", Intent: SpaceAccessLink,
			},
			wantErr: "unsupported Space access reference",
		},
		{
			name: "unsupported_reference_wins_over_invalid_intent",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "", Intent: "escalate",
			},
			wantErr: "unsupported Space access reference",
		},
		{
			name: "invalid_intent",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space", Intent: "",
			},
			wantErr: "invalid Space access intent",
		},
		{
			name: "invalid_intent_unknown_value",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space", Intent: "grant_owner",
			},
			wantErr: "invalid Space access intent",
		},
		{
			name: "invalid_contact_reference_missing",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space", Intent: SpaceAccessUnlinkContact,
			},
			wantErr: "invalid contact reference",
		},
		{
			name: "invalid_contact_reference_space_id",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, Intent: SpaceAccessReadmitContact,
				ContactRef: &SpaceAccessContactRef{SpaceID: "bad space", ContactID: "contact"},
			},
			wantErr: "invalid contact reference",
		},
		{
			name: "invalid_contact_reference_contact_id",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, Intent: SpaceAccessSetContactRoles,
				ContactRef: &SpaceAccessContactRef{SpaceID: "grantee_space", ContactID: "bad/contact"},
			},
			wantErr: "invalid contact reference",
		},
		{
			name: "unexpected_contact_reference",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessLink, ContactRef: spaceAccessGuardContactRef(),
			},
			wantErr: "unexpected contact reference",
		},
		{
			name: "unknown_project_role",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessSetRoles, Roles: []string{"viewer", "admin"},
			},
			wantErr: "unknown project role",
		},
		{
			name: "link_does_not_accept_roles",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessLink, Roles: []string{"viewer"},
			},
			wantErr: "intent does not accept access roles",
		},
		{
			name: "clear_roles_does_not_accept_roles",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessClearRoles, Roles: []string{"owner"},
			},
			wantErr: "intent does not accept access roles",
		},
		{
			name: "unlink_does_not_accept_roles",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessUnlink, Roles: []string{"contributor"},
			},
			wantErr: "intent does not accept access roles",
		},
		{
			name: "set_roles_requires_explicit_roles",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessSetRoles,
			},
			wantErr: "set_roles requires an explicit roles array",
		},
		{
			name: "set_roles_accepts_empty_array",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessSetRoles, Roles: []string{},
			},
			wantErr: "",
		},
		{
			name: "set_contact_roles_requires_explicit_roles",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, Intent: SpaceAccessSetContactRoles,
				ContactRef: spaceAccessGuardContactRef(),
			},
			wantErr: "set_contact_roles requires explicit roles",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.request.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("valid request rejected: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("invalid request accepted: %+v", tt.request)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("error = %q, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestSpaceAccessGuardCoverageModelsValidateAcceptsValidPayloadsUnchanged(t *testing.T) {
	projectRef := spaceAccessGuardProjectRef()
	tests := []struct {
		name    string
		request SpaceAccessRequest
	}{
		{
			name: "link",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space", Intent: SpaceAccessLink,
			},
		},
		{
			name: "readmit",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space", Intent: SpaceAccessReadmit,
			},
		},
		{
			name: "set_roles_keeps_caller_order",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space",
				Intent: SpaceAccessSetRoles, Roles: []string{"owner", "contributor"},
			},
		},
		{
			name: "clear_roles",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "grantee_space", Intent: SpaceAccessClearRoles,
			},
		},
		{
			name: "unlink_contact",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, Intent: SpaceAccessUnlinkContact,
				ContactRef: spaceAccessGuardContactRef(),
			},
		},
		{
			name: "readmit_contact_ignores_grantee_space_id",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, GranteeSpaceID: "not a safe id", Intent: SpaceAccessReadmitContact,
				ContactRef: spaceAccessGuardContactRef(),
			},
		},
		{
			name: "set_contact_roles",
			request: SpaceAccessRequest{
				ProjectRef: projectRef, Intent: SpaceAccessSetContactRoles,
				ContactRef: spaceAccessGuardContactRef(), Roles: []string{"viewer"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rolesBefore := slices.Clone(tt.request.Roles)
			contactBefore := SpaceAccessContactRef{}
			if tt.request.ContactRef != nil {
				contactBefore = *tt.request.ContactRef
			}
			if err := tt.request.Validate(); err != nil {
				t.Fatalf("valid request rejected: %v", err)
			}
			if !slices.Equal(tt.request.Roles, rolesBefore) {
				t.Fatalf("validation rewrote roles: %v -> %v", rolesBefore, tt.request.Roles)
			}
			if tt.request.ContactRef != nil && *tt.request.ContactRef != contactBefore {
				t.Fatalf("validation rewrote contact reference: %v -> %v", contactBefore, *tt.request.ContactRef)
			}
		})
	}
}

func TestSpaceAccessGuardCoverageModelsNormalizeSpaceAccessRoles(t *testing.T) {
	tests := []struct {
		name    string
		roles   []string
		want    []string
		wantErr string
	}{
		{name: "nil", roles: nil, want: nil},
		{name: "empty", roles: []string{}, want: []string{}},
		{name: "unknown_role_admin", roles: []string{"viewer", "admin"}, wantErr: "unknown project role"},
		{name: "unknown_role_empty", roles: []string{""}, wantErr: "unknown project role"},
		{name: "unknown_role_case_sensitive", roles: []string{"Viewer"}, wantErr: "unknown project role"},
		{
			name:  "sorts_and_compacts",
			roles: []string{"owner", "viewer", "owner", "contributor", "viewer"},
			want:  []string{"contributor", "owner", "viewer"},
		},
		{name: "already_canonical", roles: []string{"contributor", "owner"}, want: []string{"contributor", "owner"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := slices.Clone(tt.roles)
			got, err := NormalizeSpaceAccessRoles(tt.roles)
			if !slices.Equal(tt.roles, input) {
				t.Fatalf("normalization mutated its input: %v -> %v", input, tt.roles)
			}
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("invalid roles accepted: %v", tt.roles)
				}
				if err.Error() != tt.wantErr {
					t.Fatalf("error = %q, want %q", err, tt.wantErr)
				}
				if got != nil {
					t.Fatalf("normalization returned roles with an error: %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("valid roles rejected: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("normalized = %v, want %v", got, tt.want)
			}
			if tt.want == nil && got != nil {
				t.Fatalf("normalized nil roles = %v, want nil", got)
			}
		})
	}
}

// TestSpaceAccessGuardCoverageModelsContactIntent locks the contact-intent
// classification the zero branches above depend on.
func TestSpaceAccessGuardCoverageModelsContactIntent(t *testing.T) {
	contact := []SpaceAccessIntent{SpaceAccessUnlinkContact, SpaceAccessReadmitContact, SpaceAccessSetContactRoles}
	for _, intent := range contact {
		if !(SpaceAccessRequest{Intent: intent}).ContactIntent() {
			t.Errorf("intent %q not classified as a contact intent", intent)
		}
	}
	for _, intent := range []SpaceAccessIntent{SpaceAccessLink, SpaceAccessSetRoles, SpaceAccessClearRoles, SpaceAccessReadmit, SpaceAccessUnlink, ""} {
		if (SpaceAccessRequest{Intent: intent}).ContactIntent() {
			t.Errorf("intent %q misclassified as a contact intent", intent)
		}
	}
}
