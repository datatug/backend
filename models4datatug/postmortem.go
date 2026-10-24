package models4datatug

import (
	"encoding/json"
	"time"
)

const PostmortemReportsCollection = "postmortemReports"
const PostmortemRevisionsCollection = "postmortemRevisions"
const PostmortemPublicationsCollection = "postmortemPublications"
const PostmortemLinksCollection = "postmortemLinks"
const PostmortemCandidatesCollection = "postmortemCandidates"
const PostmortemSendsCollection = "postmortemSends"

type WorkPostmortem struct {
	PublicationIDs   []string `json:"publicationIds,omitempty"`
	LinkIDs          []string `json:"linkIds,omitempty"`
	Revision         int64    `json:"revision"`
	ApprovedRevision int64    `json:"approvedRevision,omitempty"`
	ApprovedDigest   string   `json:"approvedDigest,omitempty"`
}
type PostmortemSection struct {
	Name           string   `json:"name"`
	Text           string   `json:"text"`
	Classification string   `json:"classification"`
	EvidenceIDs    []string `json:"evidenceIds"`
}
type PostmortemDependency struct {
	NativeID   string `json:"nativeId"`
	ProposalID string `json:"proposalId"`
	Revision   int64  `json:"revision"`
}
type PostmortemDecision struct {
	State     string    `json:"state"`
	ActorID   string    `json:"actorId"`
	At        time.Time `json:"at"`
	Revision  int64     `json:"revision"`
	Rationale string    `json:"rationale,omitempty"`
}
type PostmortemRecommendation struct {
	ValidationIssues []string               `json:"validationIssues,omitempty"`
	ID               string                 `json:"id"`
	Kind             string                 `json:"kind"`
	Revision         int64                  `json:"revision"`
	State            string                 `json:"state"`
	DTO              json.RawMessage        `json:"dto"`
	Dependencies     []PostmortemDependency `json:"dependencies"`
	EvidenceIDs      []string               `json:"evidenceIds"`
	Rationale        string                 `json:"rationale"`
	Decisions        []PostmortemDecision   `json:"decisions"`
	Target           *WorkTarget            `json:"target,omitempty"`
	TargetVersion    string                 `json:"targetVersion,omitempty"`
	SaveState        string                 `json:"saveState,omitempty"`
}
type PostmortemDraft struct {
	Sections        []PostmortemSection        `json:"sections"`
	Recommendations []PostmortemRecommendation `json:"recommendations"`
}
type PostmortemEvidence struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"`
	SourceID      string    `json:"sourceId"`
	SourceVersion int64     `json:"sourceVersion"`
	Digest        string    `json:"digest"`
	CapturedAt    time.Time `json:"capturedAt"`
	Summary       string    `json:"summary"`
	Availability  string    `json:"availability"`
}
type PostmortemReport struct {
	WorkItemID string               `json:"workItemId"`
	Revision   int64                `json:"revision"`
	Digest     string               `json:"digest"`
	Draft      PostmortemDraft      `json:"draft"`
	Evidence   []PostmortemEvidence `json:"evidence"`
	AuthorID   string               `json:"authorId"`
	At         time.Time            `json:"at"`
	Origin     string               `json:"origin"`
	ApprovedBy string               `json:"approvedBy,omitempty"`
	ApprovedAt *time.Time           `json:"approvedAt,omitempty"`
}
type PostmortemPublicationDraft struct {
	Sections           []PostmortemSection `json:"sections"`
	SafeCitationLabels []string            `json:"safeCitationLabels"`
	ProposalSummaries  []string            `json:"proposalSummaries"`
}
type PostmortemPublication struct {
	ID         string                     `json:"id"`
	WorkItemID string                     `json:"workItemId"`
	Revision   int64                      `json:"revision"`
	Digest     string                     `json:"digest"`
	Content    PostmortemPublicationDraft `json:"content"`
	ApprovedBy string                     `json:"approvedBy"`
	CreatedAt  time.Time                  `json:"createdAt"`
}
type PostmortemLink struct {
	ID            string    `json:"id"`
	WorkItemID    string    `json:"workItemId"`
	PublicationID string    `json:"publicationId"`
	TokenHash     string    `json:"-"`
	ExpiresAt     time.Time `json:"expiresAt"`
	Revoked       bool      `json:"revoked"`
	CreatedAt     time.Time `json:"createdAt"`
}
type PostmortemCandidate struct {
	Provider        string               `json:"provider"`
	Model           string               `json:"model"`
	ActorID         string               `json:"actorId"`
	RequestDigest   string               `json:"requestDigest"`
	ID              string               `json:"id"`
	WorkItemID      string               `json:"workItemId"`
	ExpectedVersion int64                `json:"expectedVersion"`
	Draft           PostmortemDraft      `json:"draft"`
	Evidence        []PostmortemEvidence `json:"evidence"`
	InputDigest     string               `json:"inputDigest"`
	CreatedAt       time.Time            `json:"createdAt"`
}
type PostmortemCapabilities struct {
	CanReconcile bool `json:"canReconcile"`
	CanApprove   bool `json:"canApprove"`
	CanPublish   bool `json:"canPublish"`
	CanShare     bool `json:"canShare"`
}
type PostmortemDetail struct {
	PromotionState      string                  `json:"promotionState,omitempty"`
	PromotionProposalID string                  `json:"promotionProposalId,omitempty"`
	Work                WorkDetail              `json:"work"`
	Report              PostmortemReport        `json:"report"`
	Capabilities        PostmortemCapabilities  `json:"capabilities"`
	Publications        []PostmortemPublication `json:"publications"`
	Links               []PostmortemLink        `json:"links"`
	Token               string                  `json:"token,omitempty"`
	Candidate           *PostmortemCandidate    `json:"candidate,omitempty"`
	SendStatus          string                  `json:"sendStatus,omitempty"`
}
type PostmortemAction struct {
	CriteriaAccepted    bool                        `json:"criteriaAccepted,omitempty"`
	Target              *WorkTarget                 `json:"target,omitempty"`
	TargetVersion       string                      `json:"targetVersion,omitempty"`
	SpaceID             string                      `json:"spaceID"`
	ProjectID           string                      `json:"projectID"`
	ItemID              string                      `json:"itemId"`
	OperationID         string                      `json:"operationId"`
	ExpectedVersion     int64                       `json:"expectedVersion"`
	Action              string                      `json:"action"`
	Draft               *PostmortemDraft            `json:"draft,omitempty"`
	ProposalID          string                      `json:"proposalId,omitempty"`
	Proposal            *PostmortemRecommendation   `json:"proposal,omitempty"`
	Decision            string                      `json:"decision,omitempty"`
	Rationale           string                      `json:"rationale,omitempty"`
	CandidateID         string                      `json:"candidateId,omitempty"`
	Publication         *PostmortemPublicationDraft `json:"publication,omitempty"`
	ApprovedDigest      string                      `json:"approvedDigest,omitempty"`
	PreviewAcknowledged bool                        `json:"previewAcknowledged,omitempty"`
	PublicationID       string                      `json:"publicationId,omitempty"`
	LinkID              string                      `json:"linkId,omitempty"`
	ExpiresAt           *time.Time                  `json:"expiresAt,omitempty"`
	Token               string                      `json:"token,omitempty"`
	Recipients          []string                    `json:"recipients,omitempty"`
	EarlyDraft          bool                        `json:"earlyDraft,omitempty"`
}
