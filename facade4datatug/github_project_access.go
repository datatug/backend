package facade4datatug

import (
	"context"
	"errors"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

var ErrGitHubProjectNotRegistered = errors.New("GitHub project is not registered")

type GitHubProjectAccess struct {
	SpaceID         string
	SharedProjectID string
	Binding         models4datatug.GitHubProjectBinding
	// ActivityScope is present only for a validated registered Business v2
	// admission. It is a client-side selector, not an authorization grant.
	ActivityScope *GitHubActivityScope `json:"-"`
}

type GitHubActivityScope struct {
	SpaceID   string `json:"spaceID"`
	ProjectID string `json:"projectID"`
}

// AuthorizeGitHubProjectWrite adds a current configured Pro or Business grant to registered
// linked-contact membership. GitHub itself independently decides whether the
// current actor can write; Space roles are not a second GitHub edit ACL.
func (s *SharedProjectService) AuthorizeGitHubProjectWrite(ctx context.Context, actorID string, repositoryID int64, owner, name, folder string) (GitHubProjectAccess, error) {
	access, err := s.ResolveGitHubProject(ctx, actorID, repositoryID, owner, name, folder)
	if err != nil {
		return access, err
	}
	if (s.paid == nil && s.business == nil) || s.now == nil {
		return GitHubProjectAccess{}, ErrSharedProjectUnavailable
	}
	at := s.now().UTC()
	err = s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(access.SpaceID, access.SharedProjectID)
		if err := tx.Get(txCtx, projectRecord); err != nil || project.Status != models4datatug.GitHubProjectReady || project.GitHub == nil || project.GitHub.RepositoryID != repositoryID {
			return keepTxAbort(ErrSharedProjectUnauthorized, err)
		}
		projectRef := contract4linkage.RelationshipEntityRef{SpaceID: coretypes.SpaceID(access.SpaceID), ItemRef: contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: access.SharedProjectID}}
		admission, err := readLinkedProjectAdmissionForBusinessMode(txCtx, tx, projectRef, project, configuredBusinessMode(s))
		if err != nil || admission == nil {
			return keepTxAbort(ErrSharedProjectUnauthorized, err)
		}
		return s.verifyCurrentProjectService(txCtx, tx, admission, at)
	})
	if err != nil {
		return GitHubProjectAccess{}, err
	}
	return access, nil
}

// ResolveGitHubProject verifies a ready immutable locator, paid admission
// provenance and a CURRENT active linked contact for this Firebase UID. It
// deliberately does not require an active paid term: reads survive a Pro plan
// ending. The caller also needs fresh GitHub user+App read authority for the
// exact immutable repository; this Space proof never replaces that check.
func (s *SharedProjectService) ResolveGitHubProject(ctx context.Context, actorID string, repositoryID int64, owner, name, folder string) (GitHubProjectAccess, error) {
	var result GitHubProjectAccess
	if s == nil || sharedProjectPortAbsent(s.db) {
		return result, ErrSharedProjectUnavailable
	}
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) (err error) {
		result, err = s.ResolveGitHubProjectInTransaction(ctx, tx, actorID, repositoryID, owner, name, folder)
		return err
	})
	return result, err
}

// ResolveGitHubProjectInTransaction reuses the current registered-project read
// gate in an owning transaction; it performs no provider or permission writes.
func (s *SharedProjectService) ResolveGitHubProjectInTransaction(ctx context.Context, tx dal.ReadTransaction, actorID string, repositoryID int64, owner, name, folder string) (GitHubProjectAccess, error) {
	var result GitHubProjectAccess
	if s == nil || tx == nil || s.ownerLinks == nil || sharedProjectPortAbsent(s.ownerLinks.contacts) || actorID == "" || repositoryID < 1 {
		return result, ErrSharedProjectUnavailable
	}
	locatorRecord, locator := models4datatug.NewGitHubProjectLocatorRecord(repositoryID, folder)
	if err := tx.Get(ctx, locatorRecord); err != nil {
		if record.IsNotFound(err) {
			return result, ErrGitHubProjectNotRegistered
		}
		return result, err
	}
	if locator.Validate() != nil || locator.Status != models4datatug.GitHubProjectReady {
		return result, ErrSharedProjectUnauthorized
	}
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(locator.SpaceID, locator.ProjectID)
	if err := tx.Get(ctx, projectRecord); err != nil {
		return result, keepTxAbort(ErrSharedProjectUnauthorized, err)
	}
	b := project.GitHub
	if b == nil || b.Validate() != nil || b.RepositoryID != repositoryID || b.Folder != folder || !strings.EqualFold(b.Owner, owner) || !strings.EqualFold(b.Name, name) || project.Storage != models4datatug.GithubStoreID || project.Status != models4datatug.GitHubProjectReady || project.Access != models4datatug.AccessProtected || len(project.UserIDs) != 0 {
		return result, ErrSharedProjectUnauthorized
	}
	projectRef := contract4linkage.RelationshipEntityRef{
		SpaceID: coretypes.SpaceID(locator.SpaceID),
		ItemRef: contract4linkage.ItemRef{ExtID: "datatug", Collection: "projects", ItemID: locator.ProjectID},
	}
	admission, err := readCurrentGitHubProjectMember(ctx, tx, *s.ownerLinks, s.rootLifecycle, projectRef, project, actorID, configuredBusinessMode(s))
	if err != nil {
		return result, keepTxAbort(ErrSharedProjectUnauthorized, err)
	}
	if err := verifyGitHubAdmissionSource(ctx, tx, admission, project); err != nil {
		return result, err
	}
	var activityScope *GitHubActivityScope
	if admission.Version == 2 && admission.Product == BusinessProjectProductID && s.business != nil &&
		admission.Mode == string(s.business.Mode()) && admission.PayerID == locator.SpaceID && admission.ServiceID == BusinessProjectServiceID {
		activityScope = &GitHubActivityScope{SpaceID: locator.SpaceID, ProjectID: locator.ProjectID}
	}
	result = GitHubProjectAccess{SpaceID: locator.SpaceID, SharedProjectID: locator.ProjectID, Binding: *b, ActivityScope: activityScope}
	return result, nil
}

func configuredBusinessMode(s *SharedProjectService) string {
	if s != nil && s.business != nil {
		return string(s.business.Mode())
	}
	return ""
}
