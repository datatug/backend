package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/dal-go/record"
)

const SpaceAccessPolicyVersion = "datatug-space-access/1"
const SpaceAccessMaxCohort = 20
const SpaceAccessMaxGrants = 20
const SpaceAccessMaxGraphBytes = 65536

type SpaceAccessIntent string

const (
	SpaceAccessLink            SpaceAccessIntent = "link"
	SpaceAccessSetRoles        SpaceAccessIntent = "set_roles"
	SpaceAccessClearRoles      SpaceAccessIntent = "clear_roles"
	SpaceAccessReadmit         SpaceAccessIntent = "readmit"
	SpaceAccessUnlink          SpaceAccessIntent = "unlink"
	SpaceAccessUnlinkContact   SpaceAccessIntent = "unlink_contact"
	SpaceAccessReadmitContact  SpaceAccessIntent = "readmit_contact"
	SpaceAccessSetContactRoles SpaceAccessIntent = "set_contact_roles"
)

type SpaceAccessContactRef struct {
	SpaceID   string `json:"spaceID" firestore:"spaceID"`
	ContactID string `json:"contactID" firestore:"contactID"`
}

type SpaceAccessRequest struct {
	ProjectRef     TeamProjectRef         `json:"projectRef"`
	GranteeSpaceID string                 `json:"granteeSpaceID"`
	Intent         SpaceAccessIntent      `json:"intent"`
	Roles          []string               `json:"roles,omitempty"`
	ContactRef     *SpaceAccessContactRef `json:"contactRef,omitempty"`
}

func (r SpaceAccessRequest) ContactIntent() bool {
	return r.Intent == SpaceAccessUnlinkContact || r.Intent == SpaceAccessReadmitContact || r.Intent == SpaceAccessSetContactRoles
}

func (r SpaceAccessRequest) Validate() error {
	if len(r.Roles) > 32 {
		return errors.New("too many role IDs")
	}
	if r.ProjectRef.Validate() != nil || r.ProjectRef.StoreID != FirestoreStoreID || r.ProjectRef.SpaceID == "" || !r.ContactIntent() && ValidateSharedProjectIdentifier(r.GranteeSpaceID) != nil {
		return errors.New("unsupported Space access reference")
	}
	switch r.Intent {
	case SpaceAccessLink, SpaceAccessSetRoles, SpaceAccessClearRoles, SpaceAccessReadmit, SpaceAccessUnlink, SpaceAccessUnlinkContact, SpaceAccessReadmitContact, SpaceAccessSetContactRoles:
	default:
		return errors.New("invalid Space access intent")
	}
	if r.ContactIntent() {
		if r.ContactRef == nil || ValidateSharedProjectIdentifier(r.ContactRef.SpaceID) != nil || ValidateSharedProjectIdentifier(r.ContactRef.ContactID) != nil {
			return errors.New("invalid contact reference")
		}
	} else if r.ContactRef != nil {
		return errors.New("unexpected contact reference")
	}
	_, err := NormalizeSpaceAccessRoles(r.Roles)
	if err != nil {
		return err
	}
	if (r.Intent == SpaceAccessLink || r.Intent == SpaceAccessClearRoles || r.Intent == SpaceAccessUnlink) && len(r.Roles) > 0 {
		return errors.New("intent does not accept access roles")
	}
	if r.Intent == SpaceAccessSetRoles && r.Roles == nil {
		return errors.New("set_roles requires an explicit roles array")
	}
	if r.Intent == SpaceAccessSetContactRoles && r.Roles == nil {
		return errors.New("set_contact_roles requires explicit roles")
	}
	return nil
}
func NormalizeSpaceAccessRoles(roles []string) ([]string, error) {
	out := slices.Clone(roles)
	for _, role := range out {
		if role != "viewer" && role != "contributor" && role != "owner" {
			return nil, errors.New("unknown project role")
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
func SpaceAccessIdentity(parts ...string) string {
	b, _ := json.Marshal(append([]string{SpaceAccessPolicyVersion}, parts...))
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type SpaceAccessCounts struct {
	Eligible     int   `json:"eligible"`
	Admitted     int   `json:"admitted"`
	Blocked      int   `json:"blocked"`
	NewContacts  int   `json:"newContacts"`
	Reserved     int   `json:"reserved"`
	ContactLimit int64 `json:"contactLimit"`
	MaxCohort    int   `json:"maxCohort"`
}
type SpaceAccessBlocker struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type SpaceAccessRevisions struct {
	Project   int64  `json:"project"`
	Space     int64  `json:"space"`
	Authority string `json:"authority"`
	Policy    string `json:"policy"`
}
type SpaceAccessPreview struct {
	PreviewID      string               `json:"previewID"`
	ExpiresAt      time.Time            `json:"expiresAt"`
	GranteeSpaceID string               `json:"granteeSpaceID"`
	Roles          []string             `json:"roles"`
	Intent         SpaceAccessIntent    `json:"intent"`
	Revisions      SpaceAccessRevisions `json:"revisions"`
	Counts         SpaceAccessCounts    `json:"counts"`
	Blockers       []SpaceAccessBlocker `json:"blockers"`
	PayerKind      string               `json:"payerKind"`
	SourceCaveat   string               `json:"sourceCaveat"`
	OwnerWarning   bool                 `json:"ownerWarning"`
}
type SpaceAccessCommit struct {
	GranteeSpaceID  string            `json:"granteeSpaceID"`
	Generation      int64             `json:"generation"`
	Revision        int64             `json:"revision"`
	AdmissionCounts SpaceAccessCounts `json:"admissionCounts"`
	AuditReceipt    string            `json:"auditReceipt"`
}
type SpaceAccessBasis struct {
	Kind    string   `json:"kind"`
	SpaceID string   `json:"spaceID,omitempty"`
	Roles   []string `json:"roles"`
	State   string   `json:"state"`
}
type SpaceAccessGrant struct {
	Roles      []string `json:"roles"`
	Generation int64    `json:"generation"`
	Revision   int64    `json:"revision"`
	State      string   `json:"state"`
}
type SpaceAccessContact struct {
	ContactRef     SpaceAccessContactRef `json:"contactRef"`
	Title          string                `json:"title,omitempty"`
	Roles          []string              `json:"roles"`
	EffectiveRoles []string              `json:"effectiveRoles"`
	State          string                `json:"state"`
	BlockedReason  string                `json:"blockedReason,omitempty"`
}
type SpaceAccessView struct {
	Contacts          []SpaceAccessContact        `json:"contacts,omitempty"`
	ProjectRef        TeamProjectRef              `json:"projectRef"`
	Spaces            map[string]SpaceAccessGrant `json:"spaces"`
	EffectiveRoles    []string                    `json:"effectiveRoles"`
	Bases             []SpaceAccessBasis          `json:"bases"`
	CanManage         bool                        `json:"canManage"`
	RecoveryQualified bool                        `json:"recoveryQualified"`
	Blockers          []SpaceAccessBlocker        `json:"blockers"`
}

// SpaceAccessOperation is constructed by the trusted executing host from the
// verified actor and immutable native source/operation. It is not an HTTP DTO.
type SpaceAccessOperation struct {
	ActorID       string
	ProjectRef    TeamProjectRef
	SourceID      string
	OperationID   string
	RequestDigest string
	RequiresWrite bool
}
type SpaceAccessDispatchTicket struct {
	ID     string
	Fenced bool
}

type SpaceProjectListing struct {
	ProjectRef     TeamProjectRef `json:"projectRef"`
	Title          string         `json:"title"`
	AccessRequired bool           `json:"accessRequired"`
}

// Private provenance records hold no authoritative role sets. Access roles
// always come from the current reciprocal native project/Space graph.
type SpaceGrantAdmission struct {
	AdmissionIdentity string `json:"admissionIdentity" firestore:"admissionIdentity"`
	GenerationIndex   string `json:"generationIndex" firestore:"generationIndex"`
	OwningSpaceID     string `json:"owningSpaceID" firestore:"owningSpaceID"`
	ProjectID         string `json:"projectID" firestore:"projectID"`
	GranteeSpaceID    string `json:"granteeSpaceID" firestore:"granteeSpaceID"`
	GrantGeneration   int64  `json:"grantGeneration" firestore:"grantGeneration"`
	// RootLifecycleEpoch binds the admission to the current native grantee
	// Space (root) incarnation. Archive/restore of that root rotates it. It is
	// part of the full tuple identity but not of the stable current-row key:
	// a lifecycle transition replaces the current payload in place.
	RootLifecycleEpoch string `json:"rootLifecycleEpoch,omitempty" firestore:"rootLifecycleEpoch,omitempty"`
	// ProjectLifecycleEpoch binds the admission to the current project
	// incarnation. It is part of the full tuple identity but deliberately not
	// part of the stable current-row key: archive/restore replaces the payload,
	// it does not create a second current row for the same contact.
	ProjectLifecycleEpoch string `json:"projectLifecycleEpoch,omitempty" firestore:"projectLifecycleEpoch,omitempty"`
	MembershipGeneration  string `json:"membershipGeneration" firestore:"membershipGeneration"`
	BindingGeneration     string `json:"bindingGeneration" firestore:"bindingGeneration"`
	ContactSpaceID        string `json:"contactSpaceID" firestore:"contactSpaceID"`
	ContactID             string `json:"contactID" firestore:"contactID"`
	State                 string `json:"state" firestore:"state"`
	// RefusalAnchorReliable records whether a suppressed/blocked decision was
	// anchored to a complete CURRENT native tuple (member/binding/root/project).
	// A legacy, missing or metadata-repaired proof is recorded as false: the
	// refusal then survives every replayed event and only an explicit Owner
	// readmission can restore the member. It is deliberately excluded from
	// Identity()/GenerationIndex so existing immutable admission identities keep
	// their meaning.
	RefusalAnchorReliable bool `json:"refusalAnchorReliable,omitempty" firestore:"refusalAnchorReliable,omitempty"`
}

// The document is the CURRENT row for one qualified contact in one grant
// generation. Epoch changes replace this payload; the full tuple identity is
// retained separately and every read verifies it against current native facts.
func (a SpaceGrantAdmission) Identity() string {
	b, _ := json.Marshal([]any{SpaceAccessPolicyVersion, "admission", a.OwningSpaceID, a.ProjectID, a.GranteeSpaceID, a.GrantGeneration, a.RootLifecycleEpoch, a.ProjectLifecycleEpoch, a.MembershipGeneration, a.BindingGeneration, a.ContactSpaceID, a.ContactID})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func SpaceAdmissionGenerationIndex(owner, project, grantee string, generation int64, state string) string {
	b, _ := json.Marshal([]any{SpaceAccessPolicyVersion, "generation", owner, project, grantee, generation, state})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (a *SpaceGrantAdmission) Seal() {
	a.AdmissionIdentity = a.Identity()
	a.GenerationIndex = SpaceAdmissionGenerationIndex(a.OwningSpaceID, a.ProjectID, a.GranteeSpaceID, a.GrantGeneration, a.State)
}
func (a *SpaceGrantAdmission) Key() string {
	a.Seal()
	b, _ := json.Marshal([]any{SpaceAccessPolicyVersion, "current", a.OwningSpaceID, a.ProjectID, a.GranteeSpaceID, a.GrantGeneration, a.ContactSpaceID, a.ContactID})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func NewSpaceAccessRecord(space, project, collection, id string, data any) record.Record {
	if a, ok := data.(*SpaceGrantAdmission); ok && a.ContactID != "" && a.GrantGeneration > 0 {
		a.Seal()
	}
	p, _ := NewSharedProjectRecord(space, project)
	return record.NewRecordWithData(record.NewKeyWithParentAndID(p.Key(), collection, id), data)
}

// NewSpaceAccessRecordRaw builds the same key as NewSpaceAccessRecord but
// never seals its data. Read paths must validate the RAW stored
// AdmissionIdentity/GenerationIndex before any Key() or sealing constructor can
// overwrite them; a sealing read would make a corrupted row look self-consistent.
func NewSpaceAccessRecordRaw(space, project, collection, id string, data any) record.Record {
	p, _ := NewSharedProjectRecord(space, project)
	return record.NewRecordWithData(record.NewKeyWithParentAndID(p.Key(), collection, id), data)
}
