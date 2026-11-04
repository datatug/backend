package facade4datatug

import (
	"context"
	"errors"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
)

var (
	ErrAccessControlUnavailable = errors.New("access control unavailable")
	ErrAccessControlDenied      = errors.New("access control denied")
	ErrAccessControlInvalid     = errors.New("invalid access control request")
	ErrAccessControlConflict    = errors.New("access control revision conflict")
)

// AccessActor contains host-verified facts, never fields decoded from a public
// request. A delegated user may request/revoke but has no Decision proof.
type AccessActor struct {
	Subject          dataaccess.Subject
	CredentialFamily AccessCredentialFamily
	ClientID         string
	ValidUntil       time.Time
	Decision         *AccessDecisionProof
	// AgentID selects a registered agent on an agent route. It is the one
	// caller-selected field here: the service binds it only to an active agent
	// this verified person registered in the scope's project.
	AgentID string
	// AgentSessionCredential is the agent session credential presented on an
	// agent route (D29); the service checks it, never a harness session ID.
	AgentSessionCredential string
}

// AgentSubject is the agent this verified person runs on an agent route: a
// registered agent on its own account (AgentID), or the agent acting for the
// person (same ID, kind agent). The service still binds AgentID before use.
func (a AccessActor) AgentSubject() dataaccess.Subject {
	id := a.AgentID
	if id == "" {
		id = a.Subject.ID
	}
	return dataaccess.Subject{Realm: a.Subject.Realm, Kind: dataaccess.Agent, ID: id}
}

type AccessCredentialFamily string

const (
	AccessCredentialFirebase          AccessCredentialFamily = "firebase"
	AccessCredentialProductDelegation AccessCredentialFamily = "product-delegation.v1"
)

// AccessDecisionProof identifies the independent binding checked by the host.
// SDK/provider verification belongs to that adapter, not this domain package.
type AccessDecisionProof struct {
	AuthTime        time.Time
	ValidUntil      time.Time
	BindingID       string
	BindingRevision int64
}

// AccessConnectionBindingPort reads the CURRENT real catalog/identity binding
// using the supplied transaction. It must neither write nor use a cached or
// caller-supplied fingerprint. The returned ID is AccessProtectionID(project,
// catalogConnectionID), and its Space is the supplied project's Space.
type AccessConnectionBindingPort interface {
	ResolveAccessConnection(context.Context, dal.ReadTransaction, models4datatug.SharedProjectRef, string) (dataaccess.ConnectionRef, error)
}

// AccessObjectCatalog contains trusted, preprovisioned request/display choices.
// Connection independently binds those choices to the actual current source.
// This descriptor grants no permission and is not native-source attestation.
type AccessObjectCatalog struct {
	Connection dataaccess.ConnectionRef
	Objects    []dataaccess.ObjectRef
}

// AccessObjectCatalogPort returns a detached, preprovisioned descriptor only.
// It must not open/probe a data source, evaluate permissions, mutate state or
// derive source facts from a caller. current is a comparison input, not a
// substitute for the independently provisioned descriptor's Connection.
type AccessObjectCatalogPort interface {
	ResolveAccessObjectCatalog(context.Context, AccessConnectionScope, dataaccess.ConnectionRef) (AccessObjectCatalog, error)
}

// AccessExactReadBinding enables one dormant exact profile only after the host
// independently qualifies its complete native inventory and closed mandatory
// policy source. It is not evidence that older deployed writers are fenced.
// No client command can install or change this capability.
type AccessExactReadBinding struct {
	Scope           AccessConnectionScope
	Connection      dataaccess.ConnectionRef
	NativeNamespace string
	Objects         []dataaccess.ObjectRef
	WriterRevision  int64
}

type AccessControlOptions struct {
	// SpaceDecisions is trusted caller-transaction storage, never eligibility.
	SpaceDecisions contract4spaceus.DataAccessDecisionStore
	// DecisionOperators is private exact Space/realm/User/UID composition.
	DecisionOperators     map[string][]dataaccess.Subject
	ExactReadBindings     []AccessExactReadBinding
	Project               *SharedProjectService
	IDs                   IDGenerator
	Connections           AccessConnectionBindingPort
	Objects               AccessObjectCatalogPort
	Realm                 string
	MaxReadSeconds        int
	DecisionsEnabled      bool
	OwnerBootstrapEnabled bool
	AllowSelfApproval     bool
}

type AccessProjectScope struct {
	SpaceID   string `json:"spaceID"`
	ProjectID string `json:"projectId"`
}

type AccessConnectionScope struct {
	AccessProjectScope
	ConnectionID string `json:"connectionId"`
}

// AccessRecordReadCommand selects one record; host-owned source binding and
// Core authorization remain entirely inside the injected read port.
type AccessRecordReadCommand struct {
	AccessConnectionScope
	Collection string `json:"collection"`
	ID         string `json:"id"`
}

// AccessTableReadCommand selects Core's closed, bounded table preview. It carries
// no native filename, query, source proof or caller-selected authorization.
type AccessTableReadCommand struct {
	AccessConnectionScope
	Operation dataaccess.TableRead `json:"operation"`
}

type AccessRecordReadResult struct {
	Record map[string]any `json:"record"`
}

type AccessProtectionCommand struct {
	AccessConnectionScope
	ExpectedRevision  int64                             `json:"expectedRevision"`
	ReadPosture       dataaccess.ReadPosture            `json:"readPosture"`
	MaxReadSeconds    int                               `json:"maxReadSeconds"`
	AllowSelfApproval bool                              `json:"allowSelfApproval"`
	Delegations       []models4datatug.AccessDelegation `json:"delegations"`
}

type AccessRequestCommand struct {
	AccessProjectScope
	Request dataaccess.AccessRequest `json:"request"`
}

type AccessDecisionCommand struct {
	AccessProjectScope
	GrantID          string     `json:"-"`
	ExpectedRevision int64      `json:"expectedRevision"`
	Note             string     `json:"note"`
	ExpiresAt        *time.Time `json:"expiresAt,omitempty"`
}

type AccessProtectionView struct {
	Connection             dataaccess.ConnectionRef          `json:"connection"`
	ObjectScopes           []dataaccess.GrantScope           `json:"objectScopes,omitempty"`
	Protection             dataaccess.ConnectionProtection   `json:"protection"`
	CatalogConnectionID    string                            `json:"catalogConnectionId"`
	CanRequest             bool                              `json:"canRequest"`
	CanApprove             bool                              `json:"canApprove"`
	CanConfigure           bool                              `json:"canConfigure"`
	MaxReadSeconds         int                               `json:"maxReadSeconds"`
	AllowedPermissions     []dataaccess.Permission           `json:"allowedPermissions"`
	DurationChoicesSeconds []int                             `json:"durationChoicesSeconds"`
	RoleChoices            []string                          `json:"roleChoices"`
	Delegations            []models4datatug.AccessDelegation `json:"delegations"`
	AllowSelfApproval      bool                              `json:"allowSelfApproval"`
	ServerTime             time.Time                         `json:"serverTime"`
}

type AccessGrantView struct {
	Grant           dataaccess.Grant      `json:"grant"`
	EffectiveState  dataaccess.GrantState `json:"effectiveState"`
	CanApprove      bool                  `json:"canApprove"`
	CanRevoke       bool                  `json:"canRevoke"`
	CanRequestAgain bool                  `json:"canRequestAgain"`
	// Agent requests (Perimeter REQ:agent-asks-its-user).
	ForOwnAgent          bool `json:"forOwnAgent,omitempty"`
	CanRefuse            bool `json:"canRefuse,omitempty"`
	CanForward           bool `json:"canForward,omitempty"`
	AgentUserLacksAccess bool `json:"agentUserLacksAccess,omitempty"`
}

type AccessGrantList struct {
	Grants     []AccessGrantView `json:"grants"`
	ServerTime time.Time         `json:"serverTime"`
}
