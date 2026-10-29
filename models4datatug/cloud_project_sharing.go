// Copyright 2026 Sneat.co
package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// Join bases of a cloud project member. Only CloudJoinBasisOwnerQuota members
// count against the owner's Pro quota (plans-and-ai-metering REQ plan-record).
const (
	CloudJoinBasisOwner      = "owner"
	CloudJoinBasisJoinerPro  = "joiner_pro"
	CloudJoinBasisOwnerQuota = "owner_quota"
)

// CloudProjectSharing is the share-and-join state stored on a project created
// by create_cloud_project, at spaces/{spaceID}/ext/datatug/projects/{projectID}.
// The role edges themselves live only in the Linkage graph.
type CloudProjectSharing struct {
	// Invites are pending invites by Sneat invite ID. A pending invite grants nothing.
	Invites map[string]*CloudProjectInvite `json:"invites,omitempty" firestore:"invites,omitempty"`
	// QuotaReservations hold the owner's quota for a join between the
	// reservation and the invite claim, keyed by invite ID.
	QuotaReservations map[string]*CloudProjectQuotaReservation `json:"quotaReservations,omitempty" firestore:"quotaReservations,omitempty"`
	// QuotaSlot is set while the owner's project slot is held for an unfinalized join.
	QuotaSlot *CloudProjectQuotaSlot `json:"quotaSlot,omitempty" firestore:"quotaSlot,omitempty"`
	// Members records the join basis of each admitted collaborator by contact ID.
	Members map[string]*CloudProjectMember `json:"members,omitempty" firestore:"members,omitempty"`
}

// CloudProjectInvite is the pending invites[<inviteID>] record.
type CloudProjectInvite struct {
	ContactID   string    `json:"contactID" firestore:"contactID"`
	Role        string    `json:"role" firestore:"role"`
	CreatedAt   time.Time `json:"createdAt" firestore:"createdAt"`
	OperationID string    `json:"operationID,omitempty" firestore:"operationID,omitempty"`
}

// CloudProjectQuotaReservation is the quotaReservations[<inviteID>] record: the
// joiner holds one owner-quota collaborator place until the claim finalizes.
// It carries no plan, payer or subscription data, because every Space member
// can read the project document.
type CloudProjectQuotaReservation struct {
	UserID     string    `json:"userID" firestore:"userID"`
	ReservedAt time.Time `json:"reservedAt" firestore:"reservedAt"`
}

// CloudProjectQuotaSlot records that the owner's shared-project slot is held
// for this project (protectedProjectQuota.Allocated counts it) while no owner
// admission exists yet. The first owner-quota join to finalize turns it into
// the admission and clears it.
type CloudProjectQuotaSlot struct {
	InviteID   string    `json:"inviteID" firestore:"inviteID"`
	UserID     string    `json:"userID" firestore:"userID"`
	ReservedAt time.Time `json:"reservedAt" firestore:"reservedAt"`
}

// CloudProjectMember is the members[<contactID>] record of an admitted
// collaborator. It holds no account or payer ID: the gates re-resolve a Pro
// joiner's personal account on each check.
type CloudProjectMember struct {
	UserID   string    `json:"userID" firestore:"userID"`
	Role     string    `json:"role" firestore:"role"`
	Basis    string    `json:"basis" firestore:"basis"`
	InviteID string    `json:"inviteID" firestore:"inviteID"`
	JoinedAt time.Time `json:"joinedAt" firestore:"joinedAt"`
}

// OwnerQuotaMembers counts the collaborators admitted under the owner's plan.
func (s CloudProjectSharing) OwnerQuotaMembers() int64 {
	var count int64
	for _, member := range s.Members {
		if member != nil && member.Basis == CloudJoinBasisOwnerQuota {
			count++
		}
	}
	return count
}

// CloudOwnerQuotaDigest is the request digest of the owner admission a cloud
// project receives on its first owner-quota join.
func CloudOwnerQuotaDigest(ownerID, payerID, spaceID, projectID, inviteID string) string {
	b, _ := json.Marshal([6]string{"cloud-project-owner-quota/1", ownerID, payerID, spaceID, projectID, inviteID})
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

// CloudInviteContactID is the Space contact create_invite writes for one
// client operation. It is derived from the project and the operation ID, so a
// retry adopts the contact, and with it the invite, that an earlier attempt
// created instead of writing a second pair.
func CloudInviteContactID(projectID, operationID string) string {
	b, _ := json.Marshal([3]string{"cloud-project-invite-contact/1", projectID, operationID})
	digest := sha256.Sum256(b)
	return "dtinv" + hex.EncodeToString(digest[:10])
}
