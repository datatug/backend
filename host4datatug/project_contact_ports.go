// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/contactus/backend/dal4contactus"
	"github.com/sneat-co/contactus/backend/dbo4contactus"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/briefs4contactus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	core "github.com/sneat-co/sneat-go-core"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

// ProjectContacts binds DataTug's project-contact ports to current Contactus
// records. The DataTug service owns the assignment and reciprocal writes.
func ProjectContacts() projectContacts { return projectContacts{} }

type projectContacts struct{}

var _ facade4datatug.ProjectOwnerContactPort = projectContacts{}
var _ facade4datatug.CurrentProjectContactPort = projectContacts{}

func (projectContacts) ResolveProjectOwnerContact(ctx context.Context, tx dal.ReadTransaction, binding facade4datatug.SharedProjectCreateBinding) (contract4linkage.RelationshipEntityRef, error) {
	var empty contract4linkage.RelationshipEntityRef
	if tx == nil || currentProjectActorID(ctx) != binding.ActorID || binding.ActorID == "" || coretypes.ValidateSpaceID(coretypes.SpaceID(binding.SpaceID)) != nil {
		return empty, facade4datatug.ErrSharedProjectUnauthorized
	}
	actor := dbo4userus.NewUserEntry(binding.ActorID)
	if err := tx.Get(ctx, actor.Record); err != nil || actor.Data == nil {
		return empty, facade4datatug.ErrSharedProjectUnauthorized
	}
	spaceBrief := actor.Data.Spaces[binding.SpaceID]
	if spaceBrief == nil || !core.IsAlphanumericOrUnderscore(spaceBrief.UserContactID) || models4datatug.ValidateSharedProjectIdentifier(spaceBrief.UserContactID) != nil || briefs4contactus.ValidateContactIDRecordField("userContactID", spaceBrief.UserContactID, true) != nil {
		return empty, facade4datatug.ErrSharedProjectUnauthorized
	}
	spaceContacts := dal4contactus.NewContactusSpaceEntry(coretypes.SpaceID(binding.SpaceID))
	if err := tx.Get(ctx, spaceContacts.Record); err != nil || spaceContacts.Data == nil {
		return empty, facade4datatug.ErrSharedProjectUnauthorized
	}
	brief := spaceContacts.Data.GetContactBriefByContactID(spaceBrief.UserContactID)
	if brief == nil || brief.UserID != binding.ActorID {
		return empty, facade4datatug.ErrSharedProjectUnauthorized
	}
	return contract4linkage.RelationshipEntityRef{
		SpaceID: coretypes.SpaceID(binding.SpaceID),
		ItemRef: coretypes.ItemRef{ExtID: const4contactus.ExtensionID, Collection: dbo4contactus.SpaceContactsCollection, ItemID: spaceBrief.UserContactID},
	}, nil
}

var newContactEntry = dal4contactus.NewContactEntry

func (projectContacts) ReadCurrentProjectContact(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (facade4datatug.ProjectContactState, error) {
	state := facade4datatug.ProjectContactState{Ref: ref}
	if tx == nil || models4datatug.ValidateProjectContactRef(ref) != nil || !core.IsAlphanumericOrUnderscore(ref.ItemRef.ItemID) || briefs4contactus.ValidateContactIDRecordField("contactID", ref.ItemRef.ItemID, true) != nil {
		return state, facade4datatug.ErrSharedProjectUnauthorized
	}
	contact := newContactEntry(ref.SpaceID, ref.ItemRef.ItemID)
	if err := tx.Get(ctx, contact.Record); err != nil {
		if record.IsNotFound(err) {
			return state, nil
		}
		return state, err
	}
	if contact.Data == nil {
		return state, facade4datatug.ErrSharedProjectUnauthorized
	}
	state.Exists = true
	state.Active = contact.Data.Status == dbmodels.StatusActive
	state.UserID = contact.Data.UserID
	state.SpaceMember = slices.Contains(contact.Data.Roles, const4contactus.SpaceMemberRoleMember)
	state.Title = contact.Data.GetTitle()
	return state, nil
}

// Firestore transaction callbacks may wrap the authenticated request context,
// preserving values while changing its dynamic type. Facade's older getter
// panics when a context has no user; this adapter turns that into a refusal.
func currentProjectActorID(ctx context.Context) (actor string) {
	if ctx == nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			actor = ""
		}
	}()
	user := facade.GetUserContext(ctx)
	actor = user.GetUserID()
	return actor
}
