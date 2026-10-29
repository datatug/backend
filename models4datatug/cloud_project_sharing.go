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

// CloudProjectQuotaReservation is the quotaReservations[<inviteID>] record.
// ProjectSlot reports that this reservation holds the owner's shared-project
// slot (protectedProjectQuota.Allocated was incremented for it). Admission is
// the owner admission written when that slot is finalized.
type CloudProjectQuotaReservation struct {
	ContactID   string            `json:"contactID" firestore:"contactID"`
	UserID      string            `json:"userID" firestore:"userID"`
	ReservedAt  time.Time         `json:"reservedAt" firestore:"reservedAt"`
	ProjectSlot bool              `json:"projectSlot,omitempty" firestore:"projectSlot,omitempty"`
	Admission   *ProjectAdmission `json:"admission,omitempty" firestore:"admission,omitempty"`
}

// CloudProjectMember is the members[<contactID>] record of an admitted collaborator.
type CloudProjectMember struct {
	UserID   string    `json:"userID" firestore:"userID"`
	PayerID  string    `json:"payerID,omitempty" firestore:"payerID,omitempty"`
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

// SpaceProjectBriefKey is the key of a Space project's brief in a user's
// firestore store index. Identifiers never contain "@", so two Spaces' project
// IDs cannot collide.
func SpaceProjectBriefKey(spaceID, projectID string) string {
	return projectID + "@" + spaceID
}
