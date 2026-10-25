// Package personalcloudlogs4datatug defines personal, direct-read Cloud Logging
// authorization. Provider SDKs, encrypted storage and distributed leases belong
// to the host. This package never persists log entries or query criteria.
package personalcloudlogs4datatug

import (
	"context"
	"errors"
	"time"
)

var (
	ErrUnsupported  = errors.New("unsupported_query")
	ErrInvalid      = errors.New("invalid_request")
	ErrUnauthorized = errors.New("unauthorized")
	ErrNotFound     = errors.New("not_found")
	ErrConflict     = errors.New("account_unavailable")
	ErrExpired      = errors.New("reconnect_required")
	ErrDenied       = errors.New("permission_denied")
	ErrThrottled    = errors.New("throttled")
	ErrUnavailable  = errors.New("unavailable")
)

const (
	Active           = "active"
	Revoking         = "revocation_pending"
	Retired          = "retired"
	MaxEntries       = 200
	MaxResponseBytes = 2 << 20
	MaxPages         = 20
	QueryTimeout     = 30 * time.Second
	MaxWindow        = 24 * time.Hour
)

// Identity is constructed ONLY by the host after Firebase/active DataTug grant
// verification. Browser is true only for a verified Firebase browser session.
type Identity struct {
	UID     string
	Browser bool
}

type Pending struct {
	StateHash, UID, FinishKeyHash, Verifier, Nonce string
	ExpiresAt                                      time.Time
	ActivationEpoch                                uint64
}

// ActivationStatus describes the private per-user OAuth activation fence.
// Epoch zero is always uninitialized and paused, including legacy rows.
type ActivationStatus struct {
	Initialized bool   `json:"initialized"`
	Paused      bool   `json:"paused"`
	Epoch       uint64 `json:"epoch"`
}

// ActivationReconciliation reports durable registry state only. Provider
// revocation is not attested by this result.
type ActivationReconciliation struct {
	Status               ActivationStatus `json:"status"`
	ActiveGrants         int              `json:"activeGrants"`
	RevokingGrants       int              `json:"revokingGrants"`
	PendingRemaining     bool             `json:"pendingRemaining"`
	CompletionsRemaining bool             `json:"completionsRemaining"`
	DurableReconciled    bool             `json:"durableReconciled"`
}

// ActivationLifecycle is the server-only pause/resume and bounded
// reconciliation seam. It is separate from Registry so ordinary registry
// fakes and adapters do not need lifecycle controls.
type ActivationLifecycle interface {
	Status(context.Context, string) (ActivationStatus, error)
	Pause(context.Context, string, uint64) (ActivationStatus, error)
	Resume(context.Context, string, uint64) (ActivationStatus, error)
	Reconcile(context.Context, string, uint64, int) (ActivationReconciliation, error)
}

// Grant is server-only. Ciphertext must be encrypted under a managed key with
// UID, ID and Generation authenticated as associated data. Never serialize
// into API responses. Server-only encrypted persistence may serialize this record.
type Grant struct {
	RevocationConfirmed                                      *bool
	PreviousRevocationUnconfirmed                            bool
	ID, UID, OAuthProject, Subject, Email, Generation, State string
	Ciphertext                                               []byte
	CreatedAt, DisconnectAt                                  time.Time
}

type GrantInfo struct {
	RevocationConfirmed           *bool  `json:"revocationConfirmed,omitempty"`
	PreviousRevocationUnconfirmed bool   `json:"previousRevocationUnconfirmed,omitempty"`
	ID                            string `json:"id"`
	Email                         string `json:"email"`
	State                         string `json:"state"`
}

type Connection struct {
	ID         string `json:"id"`
	GrantID    string `json:"grantId"`
	UID        string `json:"-"`
	Generation string `json:"-"`
	Project    string `json:"projectId"`
	View       string `json:"logViewId"`
	Active     bool   `json:"active"`
}

type Listing struct {
	Grants      []GrantInfo  `json:"grants"`
	Connections []Connection `json:"connections"`
}

// Registry operations are serializable and server-only. ActivateCompletion atomically
// reserves (OAuthProject, Subject) globally, including revoking grants, and must
// return ErrConflict without disclosing another UID. No timeout takeover exists.
// All owner checks return ErrNotFound for absent OR foreign records. Every write
// checks current generation; CreateConnection also checks the grant is active.
// BeginDisconnect atomically disables the grant and all children before returning.
// FinishCleanup releases subject ownership only after the host cleanup barrier;
// it destroys Ciphertext and persists the confirmed/unconfirmed revocation outcome
// in a credential-free terminal audit record. Preserve this outcome by subject
// after releasing its active reservation; a later activation must carry the last
// terminal outcome into PreviousRevocationUnconfirmed on the new grant.
// No method accepts log payloads, query filters, business IDs or query results.
type Registry interface {
	SavePending(context.Context, Pending) error
	// ConsumePending atomically checks expiry and removes state once. UID and
	// browser binding come only from the authenticated start request.
	ConsumePending(context.Context, string, time.Time) (Pending, error)
	SaveCompletion(context.Context, Completion) error
	// ActivateCompletion is ONE transaction: validate UID, receipt/finish-key hash,
	// OAuth project, active state and expiry; reserve the global subject; insert
	// the active grant; then consume the completion. An abort, conflict or wrong
	// caller MUST leave the completion intact for retry or expiration cleanup.
	// A still-unexpired completion may retry after the previous owner explicitly
	// disconnects and finishes cleanup; original UID and browser binding remain
	// mandatory. It cannot take over an active or revoking reservation.
	// A committed activation with a lost response remains discoverable via List.
	// A previously consumed receipt returns ErrUnauthorized and cannot re-claim.
	ActivateCompletion(context.Context, string, string, string, string, time.Time) (Grant, error)
	// PurgeExpired destroys expired pending states and sealed completions in a
	// bounded batch. The durable host recovery worker invokes this repeatedly.
	PurgeExpired(context.Context, time.Time, int) error
	GetGrant(context.Context, string, string) (Grant, error)
	List(context.Context, string) (Listing, error)
	GetConnection(context.Context, string, string) (Connection, error)
	CreateConnection(context.Context, Connection) error
	RemoveConnection(context.Context, string, string) error
	BeginDisconnect(context.Context, string, string, time.Time) (Grant, error)
	FinishCleanup(context.Context, string, string, bool) error
	// PendingCleanup returns at most limit revoking records after a durable
	// round-robin cursor, ordered oldest-first within the returned page. A
	// stranded oldest grant must not starve later grants across sweeps.
	PendingCleanup(context.Context, int) ([]Grant, error)
}

type Authorization struct{ State, Nonce, Challenge, RedirectURI string }
type Exchange struct{ Code, Verifier, Nonce, RedirectURI string }

// GoogleIdentity is returned only after issuer, audience, expiry AND nonce
// validation. Email is display-only. Required scopes must have been granted.
type GoogleIdentity struct{ Subject, Email, RefreshToken string }
type OAuth interface {
	AuthorizationURL(Authorization) (string, error)
	Exchange(context.Context, Exchange) (GoogleIdentity, error)
}

type Vault interface {
	Seal(context.Context, Grant, string) ([]byte, error)
}

// Operations is the host's distributed generation fence. Acquire must atomically
// reject inactive grants/views and register a bounded cancellable lease before
// any decrypt, refresh, probe or provider query. Its release is idempotent.
// Cleanup blocks new leases, cancels/drains every refresh/query/revoke job,
// attempts provider revocation under a finite retry deadline and destroys ALL
// stored/cached credentials. It returns nil only after this barrier completes;
// provider-unconfirmed is an explicit terminal outcome, never an early unlock.
// Persist the cleanup outcome by generation before returning; retries after a
// failed FinishCleanup must return that same outcome even after token destruction.
// Never release the global subject reservation while an old job can run.
type Operations interface {
	Acquire(context.Context, Grant, *Connection) (context.Context, func(), error)
	Cleanup(context.Context, Grant) (revocationConfirmed bool, err error)
}

type Query struct {
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`
	Severity      string    `json:"severity,omitempty"`
	CorrelationID string    `json:"correlationId,omitempty"`
	OrderID       string    `json:"orderId,omitempty"`
	Service       string    `json:"service,omitempty"`
	Limit         int       `json:"limit,omitempty"`
}

// Entry mirrors ordinary log presentation. Raw evidence is response-only.
type Entry struct {
	Service       string         `json:"service,omitempty"`
	CorrelationID string         `json:"correlationId,omitempty"`
	OrderID       string         `json:"orderId,omitempty"`
	TraceID       string         `json:"traceId,omitempty"`
	ParseStatus   string         `json:"parseStatus,omitempty"`
	Fields        map[string]any `json:"fields,omitempty"`
	Timestamp     *time.Time     `json:"timestamp,omitempty"`
	Severity      string         `json:"severity"`
	Source        string         `json:"source"`
	Message       string         `json:"message"`
	Raw           any            `json:"raw,omitempty"`
	SourceRef     string         `json:"sourceRef,omitempty"`
}
type Result struct {
	Entries      []Entry `json:"entries"`
	Capped       bool    `json:"capped"`
	MorePossible bool    `json:"morePossible"`
}

// Reader uses only the grant's delegated user token and connection's fixed View;
// never ADC. Enforce MaxPages/MaxResponseBytes/QueryTimeout while scanning (even
// empty pages with continuation tokens). String equality is case-insensitive.
// No cache, persistence, telemetry payloads or automatic AI processing.
type Reader interface {
	Probe(context.Context, Grant, Connection) error
	Query(context.Context, Grant, Connection, Query) (Result, error)
}

type Config struct {
	OAuthProject, RedirectURI string
	Registry                  Registry
	OAuth                     OAuth
	Vault                     Vault
	Operations                Operations
	Reader                    Reader
}

// AuthorizationStart contains no Google credential; FinishKey is the independent
// browser proof kept only in sessionStorage until OAuth completion or failure.
type AuthorizationStart struct {
	AuthorizationURL string `json:"authorizationUrl"`
	FinishKey        string `json:"finishKey"`
}

// Completion is a short-lived server-only sealed grant, not yet authorized for
// reads. ReceiptHash and FinishKeyHash must never appear in registry lists.
type Completion struct {
	ReceiptHash, FinishKeyHash string
	Grant                      Grant
	ExpiresAt                  time.Time
	ActivationEpoch            uint64
}
