package models4datatug

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dal-go/record"
	"github.com/datatug/backend/template4datatug"
)

const TeamProjectsCollection = "teamProjects"

// TeamProjectRef is an exact navigation selector, never a membership or access
// grant. SpaceID remains the project's owning Space, not the associated team.
// Branch and transport remain part of identity, as they are for favorites.
type TeamProjectRef FavoriteProject

func (p TeamProjectRef) Validate() error {
	if err := FavoriteProject(p).Validate(); err != nil {
		return err
	}
	if p.ProjectAPI != "" && (p.StoreID == FirestoreStoreID || p.SpaceID != "" || p.Branch == "") {
		return errors.New("common cloud transport requires a GitHub branch without a Space")
	}
	if p.StoreID == FirestoreStoreID {
		if ValidateSharedProjectIdentifier(p.ProjectID) != nil || p.Branch != "" || (p.SpaceID != "" && ValidateSharedProjectIdentifier(p.SpaceID) != nil) {
			return errors.New("invalid cloud team project reference")
		}
		return nil
	}
	if p.SpaceID != "" {
		return errors.New("GitHub project references cannot carry a cloud Space")
	}
	parts := strings.Split(p.ProjectID, "@")
	if len(parts) != 3 || !teamGitHubName(parts[0]) || !teamGitHubName(parts[1]) || template4datatug.ValidateFolder(parts[2]) != nil {
		return errors.New("invalid GitHub team project reference")
	}
	return validateTeamProjectBranch(p.Branch)
}

func validateTeamProjectBranch(branch string) error {
	if branch == "" {
		return nil
	}
	if !utf8.ValidString(branch) || branch == "@" || strings.TrimSpace(branch) != branch ||
		strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "/") ||
		strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "//") ||
		strings.Contains(branch, "@{") || strings.ContainsAny(branch, " ~^:?*[\\") ||
		strings.IndexFunc(branch, unicode.IsControl) >= 0 {
		return errors.New("invalid GitHub project branch")
	}
	for _, segment := range strings.Split(branch, "/") {
		if strings.HasPrefix(segment, ".") || strings.HasSuffix(segment, ".lock") {
			return errors.New("invalid GitHub project branch segment")
		}
	}
	return nil
}

func teamGitHubName(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 100 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		default:
			return false
		}
	}
	return true
}

func (p TeamProjectRef) Key() string { return FavoriteProject(p).Key() }

// IsBusinessTeamSpaceType accepts business types from existing Space records,
// including strings that predate or extend Core's current enum. It excludes
// generic groups, personal/family Spaces and DataTug's dedicated project Spaces.
func IsBusinessTeamSpaceType(spaceType string) bool {
	switch spaceType {
	case "team", "department", "company", "organization", "organisation", "business", "educator", "realtor":
		return true
	default:
		return false
	}
}

// TeamProjectAssociation is owned by the team Space. The same exact project
// selector can appear in any number of teams without changing its ownership.
// Consumers must separately prove current team membership and project access;
// this record and its title are never authorization evidence.
type TeamProjectAssociation struct {
	Ref   TeamProjectRef `json:"ref" firestore:"ref"`
	Title string         `json:"title" firestore:"title"`
}

func (a TeamProjectAssociation) Validate() error {
	if err := a.Ref.Validate(); err != nil {
		return err
	}
	return ValidateSharedProjectTitle(a.Title)
}

// NewTeamProjectRecord validates selectors before constructing a key under the
// approved Space extension path. No global reverse index or ACL is created.
func NewTeamProjectRecord(teamID string, ref TeamProjectRef) (record.Record, *TeamProjectAssociation, error) {
	if err := ValidateSharedProjectIdentifier(teamID); err != nil {
		return nil, nil, err
	}
	if err := ref.Validate(); err != nil {
		return nil, nil, err
	}
	value := &TeamProjectAssociation{Ref: ref}
	key := record.NewKeyWithParentAndID(sharedProjectExtensionKey(teamID), TeamProjectsCollection, ref.Key())
	return record.NewRecordWithData(key, value), value, nil
}
