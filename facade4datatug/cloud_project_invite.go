// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/facade"
)

// CloudProjectInviteCommand is the create_invite request. The actor comes
// from the verified request context.
type CloudProjectInviteCommand struct {
	SpaceID, ProjectID, OperationID string
	Role, Channel, Email            string
}

// CloudProjectInviteResult is the create_invite response.
type CloudProjectInviteResult struct {
	InviteID string `json:"inviteID"`
	Pin      string `json:"pin"`
	JoinURL  string `json:"joinUrl"`
}

func (c *CloudProjectInviteCommand) normalize() error {
	if c.Role == "" {
		c.Role = string(models4datatug.ProjectRoleViewer)
	}
	if c.Channel == "" {
		c.Channel = "link"
	}
	for _, id := range []string{c.SpaceID, c.ProjectID, c.OperationID} {
		if models4datatug.ValidateSharedProjectIdentifier(id) != nil {
			return ErrCloudProjectSharingInvalid
		}
	}
	if c.Role != string(models4datatug.ProjectRoleViewer) && c.Role != string(models4datatug.ProjectRoleContributor) {
		return ErrCloudProjectSharingInvalid
	}
	switch c.Channel {
	case "link":
		return nil
	case "email":
		// invitus builds Sneat links and copy for email; DataTug email invites
		// wait for a product host and template there.
		return ErrCloudProjectEmailInvitesUnavailable
	default:
		return ErrCloudProjectSharingInvalid
	}
}

// CloudProjectInviteMessage is the DataTug invite text.
func CloudProjectInviteMessage(owner, projectTitle string) string {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = "Someone"
	}
	return fmt.Sprintf("%s invited you to the DataTug project %q", owner, projectTitle)
}

func (s *SharedProjectService) cloudJoinURL(inviteID, projectID, pin string) string {
	return fmt.Sprintf("%s/join/group?id=%s&project=%s#pin=%s", s.sharing.appOrigin, url.QueryEscape(inviteID), url.QueryEscape(projectID), url.QueryEscape(pin))
}

// cloudInviteAuthority is what create_invite reads before any write.
type cloudInviteAuthority struct {
	title, ownerTitle, replayInviteID string
}

func (s *SharedProjectService) readCloudInviteAuthority(ctx context.Context, tx dal.ReadTransaction, actorID string, command CloudProjectInviteCommand) (cloudInviteAuthority, error) {
	var out cloudInviteAuthority
	_, project, err := readCloudProject(ctx, tx, command.SpaceID, command.ProjectID)
	if err != nil {
		return out, err
	}
	if managedSpaceProject(project) {
		return out, spaceAccessError("typed_assignment_required")
	}
	if project.Archived != nil {
		return out, ErrCloudProjectUnavailable
	}
	if project.Members[models4datatug.CloudInviteContactID(command.ProjectID, command.OperationID)] != nil {
		// This operation's invite was already accepted; a new operation ID makes a new invite.
		return out, ErrSharedProjectConflict
	}
	_, parties, err := s.readCloudProjectParties(ctx, tx, cloudProjectRef(command.SpaceID, command.ProjectID), project)
	if err != nil {
		return out, err
	}
	actor := parties[actorID]
	if !actor.permissions().CanManageAssignments {
		return out, ErrSharedProjectUnauthorized
	}
	out.title, out.ownerTitle = project.Title, actor.state.Title
	for inviteID, invite := range project.Invites {
		if invite != nil && invite.OperationID == command.OperationID {
			out.replayInviteID = inviteID
		}
	}
	return out, nil
}

// CreateCloudProjectInvite lets any project owner, Free or Pro, invite a
// friend. It writes a Space contact with no user linked, a Sneat invite and a
// pending invites[<inviteID>] record. It checks and consumes no plan or quota,
// writes no role edge and leaves the project's access unchanged. It is
// idempotent by operation ID across both of its transactions: the contact ID
// is derived from the operation, so a retry after a failed second transaction
// adopts the contact and invite the first attempt wrote.
func (s *SharedProjectService) CreateCloudProjectInvite(ctx facade.ContextWithUser, command CloudProjectInviteCommand) (CloudProjectInviteResult, error) {
	var result CloudProjectInviteResult
	if !s.sharingReady() || sharedProjectPortAbsent(ctx) || sharedProjectPortAbsent(ctx.User()) || ctx.User().GetUserID() == "" {
		return result, ErrCloudProjectSharingUnavailable
	}
	actorID := ctx.User().GetUserID()
	if err := command.normalize(); err != nil {
		return result, err
	}
	var authority cloudInviteAuthority
	if err := s.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) (err error) {
		authority, err = s.readCloudInviteAuthority(txCtx, tx, actorID, command)
		return err
	}); err != nil {
		return result, err
	}
	if authority.replayInviteID != "" {
		state, err := s.sharing.invites.ReadInvite(ctx, command.SpaceID, authority.replayInviteID)
		if err != nil || state.FromUserID != actorID || state.Pin == "" {
			return result, ErrCloudProjectInviteInvalid
		}
		return CloudProjectInviteResult{InviteID: authority.replayInviteID, Pin: state.Pin, JoinURL: s.cloudJoinURL(authority.replayInviteID, command.ProjectID, state.Pin)}, nil
	}
	contactID := models4datatug.CloudInviteContactID(command.ProjectID, command.OperationID)
	ticket, err := s.sharing.invites.CreateMemberInvite(ctx, CloudProjectInviteRequest{
		SpaceID: command.SpaceID, ProjectID: command.ProjectID, ProjectTitle: authority.title, ContactID: contactID,
		Message: CloudProjectInviteMessage(authority.ownerTitle, authority.title),
	})
	if err != nil {
		return result, err
	}
	if models4datatug.ValidateSharedProjectIdentifier(ticket.InviteID) != nil || ticket.ContactID != contactID || ticket.Pin == "" {
		return result, ErrCloudProjectSharingUnavailable
	}
	at := s.now().UTC()
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if _, err := s.readCloudInviteAuthority(txCtx, tx, actorID, command); err != nil {
			return err
		}
		projectRecord, _ := models4datatug.NewSharedLinkedProjectRecord(command.SpaceID, command.ProjectID)
		return tx.Update(txCtx, projectRecord.Key(), []update.Update{
			update.ByFieldPath([]string{"invites", ticket.InviteID}, &models4datatug.CloudProjectInvite{
				ContactID: ticket.ContactID, Role: command.Role, CreatedAt: at, OperationID: command.OperationID,
			}),
		})
	})
	if err != nil {
		return result, err
	}
	return CloudProjectInviteResult{InviteID: ticket.InviteID, Pin: ticket.Pin, JoinURL: s.cloudJoinURL(ticket.InviteID, command.ProjectID, ticket.Pin)}, nil
}
