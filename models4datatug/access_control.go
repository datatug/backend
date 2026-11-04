package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

// AccessDelegation is private control-plane policy. Project editing and role
// assignment permissions never imply this independently configured authority.
type AccessDelegation struct {
	RoleID            string                  `json:"roleId" firestore:"roleId"`
	Permissions       []dataaccess.Permission `json:"permissions" firestore:"permissions"`
	MaxReadSeconds    int                     `json:"maxReadSeconds" firestore:"maxReadSeconds"`
	AllowSelfApproval bool                    `json:"allowSelfApproval" firestore:"allowSelfApproval"`
}

// AccessExactReadPolicy is private, same-record exact policy storage. None of
// its generations or source facts are part of a public access projection.
type AccessExactReadPolicy struct {
	Version        int     `json:"-" firestore:"version"`
	Generation     int64   `json:"-" firestore:"generation"`
	CoarseRevision int64   `json:"-" firestore:"coarseRevision"`
	WriterRevision int64   `json:"-" firestore:"writerRevision"`
	SnapshotJSON   *string `json:"-" firestore:"snapshotJSON"`
}

func (AccessExactReadPolicy) Format(state fmt.State, _ rune) {
	_, _ = state.Write([]byte("[private exact policy]"))
}
func (AccessExactReadPolicy) LogValue() slog.Value { return slog.StringValue("[private exact policy]") }

type AccessProtection struct {
	ExactRead           *AccessExactReadPolicy `json:"-" firestore:"exactRead,omitempty"`
	ProjectID           string                 `json:"projectId" firestore:"projectId"`
	CatalogConnectionID string                 `json:"catalogConnectionId" firestore:"catalogConnectionId"`
	Protection          AccessProtectionData   `json:"protection" firestore:"protection"`
	Delegations         []AccessDelegation     `json:"delegations" firestore:"delegations"`
	AllowSelfApproval   bool                   `json:"allowSelfApproval" firestore:"allowSelfApproval"`
	UpdatedBy           dataaccess.Subject     `json:"updatedBy" firestore:"updatedBy"`
	UpdatedAt           time.Time              `json:"updatedAt" firestore:"updatedAt"`
}

// AccessProtectionData is the private storage shape of the shared protection.
// Firestore's SDK requires exact string map keys; a map[Permission]int panics
// during transform extraction. Core constructs remain the external contract.
type AccessProtectionData struct {
	ID                   string                 `json:"id" firestore:"id"`
	Fingerprint          dataaccess.Fingerprint `json:"fingerprint" firestore:"fingerprint"`
	Name                 string                 `json:"name" firestore:"name"`
	Environment          string                 `json:"environment,omitempty" firestore:"environment,omitempty"`
	ReadOnly             bool                   `json:"readOnly" firestore:"readOnly"`
	ReadPosture          dataaccess.ReadPosture `json:"readPosture" firestore:"readPosture"`
	AgentRead            dataaccess.AgentRead   `json:"agentRead" firestore:"agentRead"`
	MaxDuration          map[string]int         `json:"maxDuration,omitempty" firestore:"maxDuration,omitempty"`
	MandatoryFineGrained bool                   `json:"mandatoryFineGrained" firestore:"mandatoryFineGrained"`
	Revision             int64                  `json:"revision" firestore:"revision"`
}

func (p AccessProtectionData) CoreProtection() dataaccess.ConnectionProtection {
	maximum := make(map[dataaccess.Permission]int, len(p.MaxDuration))
	for permission, seconds := range p.MaxDuration {
		maximum[dataaccess.Permission(permission)] = seconds
	}
	return dataaccess.ConnectionProtection{ID: p.ID, Fingerprint: p.Fingerprint, Name: p.Name, Environment: p.Environment,
		ReadOnly: p.ReadOnly, ReadPosture: p.ReadPosture, AgentRead: p.AgentRead, MaxDuration: maximum,
		MandatoryFineGrained: p.MandatoryFineGrained, Revision: p.Revision}
}

type AccessGrant struct {
	ProjectID           string                 `json:"projectId" firestore:"projectId"`
	CatalogConnectionID string                 `json:"catalogConnectionId" firestore:"catalogConnectionId"`
	SubjectRealm        string                 `json:"subjectRealm" firestore:"subjectRealm"`
	SubjectID           string                 `json:"subjectId" firestore:"subjectId"`
	Fingerprint         dataaccess.Fingerprint `json:"fingerprint" firestore:"fingerprint"`
	// AgentUserRealm and AgentUserID index an agent grant by the person the
	// agent asks first (Perimeter REQ:agent-asks-its-user); empty otherwise.
	AgentUserRealm string `json:"agentUserRealm,omitempty" firestore:"agentUserRealm,omitempty"`
	AgentUserID    string `json:"agentUserId,omitempty" firestore:"agentUserId,omitempty"`
	// AgentSessionID indexes a grant filed in an agent session (D29), so ending
	// the session finds its "This session" approvals and pending requests.
	AgentSessionID string `json:"agentSessionId,omitempty" firestore:"agentSessionId,omitempty"`
	// GrantJSON preserves the shared strict wire contract. Firestore decodes
	// an empty [] into a nil slice, which would erase requires:[] presence.
	GrantJSON string           `json:"grantJson" firestore:"grantJson"`
	Grant     dataaccess.Grant `json:"-" firestore:"-"`
	CreatedAt time.Time        `json:"createdAt" firestore:"createdAt"`
}

func (g *AccessGrant) EncodeGrant() error {
	value, err := json.Marshal(g.Grant)
	if err == nil {
		g.GrantJSON = string(value)
	}
	return err
}

func (g *AccessGrant) DecodeGrant() error {
	value, err := dataaccess.DecodeGrant([]byte(g.GrantJSON))
	if err == nil {
		g.Grant = value
	}
	return err
}

type AccessEvent struct {
	CredentialFamily string             `json:"credentialFamily" firestore:"credentialFamily"`
	ClientID         string             `json:"clientId,omitempty" firestore:"clientId,omitempty"`
	ProjectID        string             `json:"projectId" firestore:"projectId"`
	ConnectionID     string             `json:"connectionId" firestore:"connectionId"`
	GrantID          string             `json:"grantId,omitempty" firestore:"grantId,omitempty"`
	Action           string             `json:"action" firestore:"action"`
	Actor            dataaccess.Subject `json:"actor" firestore:"actor"`
	At               time.Time          `json:"at" firestore:"at"`
	Revision         int64              `json:"revision" firestore:"revision"`
	DecisionBinding  string             `json:"decisionBinding,omitempty" firestore:"decisionBinding,omitempty"`
	DecisionRevision int64              `json:"decisionRevision,omitempty" firestore:"decisionRevision,omitempty"`
	// Agent events (Perimeter REQ:agent-asks-its-user) name the agent and the
	// person it belongs to; references only, never data or query text.
	Agent       *dataaccess.Subject `json:"agent,omitempty" firestore:"agent,omitempty"`
	AgentUser   *dataaccess.Subject `json:"agentUser,omitempty" firestore:"agentUser,omitempty"`
	ForOwnAgent bool                `json:"forOwnAgent,omitempty" firestore:"forOwnAgent,omitempty"`
	ByAgentUser bool                `json:"byAgentUser,omitempty" firestore:"byAgentUser,omitempty"`
	Dormant     bool                `json:"dormant,omitempty" firestore:"dormant,omitempty"`
	// Lifetime and AgentSessionID record an approval's lifetime and the agent
	// session it was filed or used in (D29); empty when not applicable.
	Lifetime       string `json:"lifetime,omitempty" firestore:"lifetime,omitempty"`
	AgentSessionID string `json:"agentSessionId,omitempty" firestore:"agentSessionId,omitempty"`
	// Reason is the end reason of agent.session.ended / agent.session.expired.
	Reason string `json:"reason,omitempty" firestore:"reason,omitempty"`
	// IdempotencyKey is set on events that must be written exactly once.
	IdempotencyKey string `json:"idempotencyKey,omitempty" firestore:"idempotencyKey,omitempty"`
}

// AccessProtectionID is stable and Space-local. Canonical JSON separates the
// project and catalog identifiers without delimiter ambiguity.
func AccessProtectionID(projectID, catalogConnectionID string) string {
	encoded, _ := json.Marshal([3]string{"datatug-access-protection/1", projectID, catalogConnectionID})
	digest := sha256.Sum256(encoded)
	return "ap-" + hex.EncodeToString(digest[:])
}

func NewAccessProtectionRecord(spaceID, protectionID string) (record.Record, *AccessProtection) {
	value := new(AccessProtection)
	return record.NewRecordWithData(record.NewKeyWithParentAndID(sharedProjectExtensionKey(spaceID), "accessProtections", protectionID), &accessProtectionStorage{AccessProtection: value}), value
}

func NewAccessGrantRecord(spaceID, grantID string) (record.Record, *AccessGrant) {
	value := new(AccessGrant)
	return record.NewRecordWithData(record.NewKeyWithParentAndID(sharedProjectExtensionKey(spaceID), "accessGrants", grantID), value), value
}

func AccessGrantsCollection(spaceID string) dal.CollectionRef {
	return dal.NewCollectionRef("accessGrants", "", sharedProjectExtensionKey(spaceID))
}

func NewAccessEventRecord(spaceID, eventID string) (record.Record, *AccessEvent) {
	value := new(AccessEvent)
	return record.NewRecordWithData(record.NewKeyWithParentAndID(sharedProjectExtensionKey(spaceID), "accessEvents", eventID), value), value
}

// AccessAgentActive and AccessAgentDisabled are the states of a registered agent.
const (
	AccessAgentActive   = "active"
	AccessAgentDisabled = "disabled"
)

// AccessAgent is an AI agent on its own account in one project (Perimeter
// REQ:agent-access). The person who registered it is its user: the agent asks
// them first and never exceeds their access. It carries no credential.
type AccessAgent struct {
	ProjectID         string             `json:"projectId" firestore:"projectId"`
	Name              string             `json:"name" firestore:"name"`
	RegisteredBy      dataaccess.Subject `json:"registeredBy" firestore:"registeredBy"`
	RegisteredByRealm string             `json:"registeredByRealm" firestore:"registeredByRealm"`
	RegisteredByID    string             `json:"registeredById" firestore:"registeredById"`
	State             string             `json:"state" firestore:"state"`
	CreatedAt         time.Time          `json:"createdAt" firestore:"createdAt"`
	UpdatedAt         time.Time          `json:"updatedAt" firestore:"updatedAt"`
	Revision          int64              `json:"revision" firestore:"revision"`
}

func NewAccessAgentRecord(spaceID, agentID string) (record.Record, *AccessAgent) {
	value := new(AccessAgent)
	return record.NewRecordWithData(record.NewKeyWithParentAndID(sharedProjectExtensionKey(spaceID), "accessAgents", agentID), value), value
}

func AccessAgentsCollection(spaceID string) dal.CollectionRef {
	return dal.NewCollectionRef("accessAgents", "", sharedProjectExtensionKey(spaceID))
}

// Agent session states (Perimeter REQ:agent-sessions). A session that left
// AccessAgentSessionActive never returns to it.
const (
	AccessAgentSessionActive  = "active"
	AccessAgentSessionEnded   = "ended"
	AccessAgentSessionExpired = "expired"
)

// AccessAgentSession is a server-minted agent session (D29). The harness
// session ID and the credential are kept only as SHA-256 digests: the harness
// ID is a lookup key, never authority, and the credential is never stored.
type AccessAgentSession struct {
	ProjectID           string    `json:"projectId" firestore:"projectId"`
	AgentID             string    `json:"agentId" firestore:"agentId"`
	UserRealm           string    `json:"userRealm" firestore:"userRealm"`
	UserID              string    `json:"userId" firestore:"userId"`
	Harness             string    `json:"harness" firestore:"harness"`
	HarnessDigest       string    `json:"harnessDigest" firestore:"harnessDigest"`
	CredentialDigest    string    `json:"credentialDigest" firestore:"credentialDigest"`
	CredentialExpiresAt time.Time `json:"credentialExpiresAt" firestore:"credentialExpiresAt"`
	// The credential replaced by a restart stays valid until its own expiry.
	PreviousCredentialDigest    string     `json:"previousCredentialDigest,omitempty" firestore:"previousCredentialDigest,omitempty"`
	PreviousCredentialExpiresAt time.Time  `json:"previousCredentialExpiresAt,omitempty" firestore:"previousCredentialExpiresAt,omitempty"`
	StartedAt                   time.Time  `json:"startedAt" firestore:"startedAt"`
	LastUsedAt                  time.Time  `json:"lastUsedAt" firestore:"lastUsedAt"`
	MaxEndsAt                   time.Time  `json:"maxEndsAt" firestore:"maxEndsAt"`
	EndedAt                     *time.Time `json:"endedAt,omitempty" firestore:"endedAt,omitempty"`
	EndReason                   string     `json:"endReason,omitempty" firestore:"endReason,omitempty"`
	State                       string     `json:"state" firestore:"state"`
	Revision                    int64      `json:"revision" firestore:"revision"`
}

func NewAccessAgentSessionRecord(spaceID, sessionID string) (record.Record, *AccessAgentSession) {
	value := new(AccessAgentSession)
	return record.NewRecordWithData(record.NewKeyWithParentAndID(sharedProjectExtensionKey(spaceID), "accessAgentSessions", sessionID), value), value
}

func AccessAgentSessionsCollection(spaceID string) dal.CollectionRef {
	return dal.NewCollectionRef("accessAgentSessions", "", sharedProjectExtensionKey(spaceID))
}
