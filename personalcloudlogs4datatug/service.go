package personalcloudlogs4datatug

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type Service struct {
	config Config
	now    func() time.Time
}

func New(config Config) (*Service, error) {
	redirect, err := url.Parse(config.RedirectURI)
	if err != nil || redirect.Scheme != "https" || redirect.Host == "" || redirect.User != nil || redirect.RawQuery != "" || redirect.Fragment != "" || config.OAuthProject == "" || config.Registry == nil || config.OAuth == nil || config.Vault == nil || config.Operations == nil || config.Reader == nil {
		return nil, ErrInvalid
	}
	return &Service{config: config, now: time.Now}, nil
}

func randomID() string  { return base64.RawURLEncoding.EncodeToString(randBytes()) }
func randBytes() []byte { b := make([]byte, 32); _, _ = rand.Read(b); return b }
func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
func browser(id Identity) error {
	if id.UID == "" || !id.Browser {
		return ErrUnauthorized
	}
	return nil
}

// Begin requests separate explicit consent for openid email logging.read with
// offline access. OAuth must use exactly this configured redirect and S256 PKCE.
func (s *Service) Begin(ctx context.Context, id Identity) (string, error) {
	if err := browser(id); err != nil {
		return "", err
	}
	if id.Session == "" {
		return "", ErrUnauthorized
	}
	state, verifier, nonce := randomID(), randomID(), randomID()
	authorizationURL, err := s.config.OAuth.AuthorizationURL(Authorization{State: state, Nonce: nonce, Challenge: digest(verifier), RedirectURI: s.config.RedirectURI})
	if err != nil {
		return "", ErrUnavailable
	}
	if err = s.config.Registry.SavePending(ctx, Pending{StateHash: digest(state), UID: id.UID, Session: id.Session, Verifier: verifier, Nonce: nonce, ExpiresAt: s.now().Add(10 * time.Minute)}); err != nil {
		return "", ErrUnavailable
	}
	return authorizationURL, nil
}

// Complete accepts only the server callback's code and unpredictable one-time
// state. Its authenticated identity comes from the stored start record. The
// browser must present the server-set HttpOnly SameSite=Lax session cookie.
// State is stored hashed; no request-provided UID, session or redirect is used.
func (s *Service) Complete(ctx context.Context, state, code, session string) (GrantInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	if len(state) != 43 || session == "" || code == "" || len(code) > 8192 {
		return GrantInfo{}, ErrInvalid
	}
	pending, err := s.config.Registry.ConsumePending(ctx, digest(state), session, s.now())
	if err != nil || pending.UID == "" || pending.Session != session || !pending.ExpiresAt.After(s.now()) {
		return GrantInfo{}, ErrUnauthorized
	}
	identity, err := s.config.OAuth.Exchange(ctx, Exchange{Code: code, Verifier: pending.Verifier, Nonce: pending.Nonce, RedirectURI: s.config.RedirectURI})
	if err != nil {
		return GrantInfo{}, ErrUnavailable
	}
	if identity.Subject == "" || identity.RefreshToken == "" {
		return GrantInfo{}, ErrExpired
	}
	grant := Grant{ID: randomID(), UID: pending.UID, OAuthProject: s.config.OAuthProject, Subject: identity.Subject, Email: identity.Email, Generation: randomID(), State: Active, CreatedAt: s.now()}
	grant.Ciphertext, err = s.config.Vault.Seal(ctx, grant, identity.RefreshToken)
	if err != nil || len(grant.Ciphertext) == 0 {
		return GrantInfo{}, ErrUnavailable
	}
	if err = s.config.Registry.ClaimGrant(ctx, grant); err != nil {
		return GrantInfo{}, err
	}
	return GrantInfo{ID: grant.ID, Email: grant.Email, State: grant.State}, nil
}

var viewPattern = regexp.MustCompile(`^projects/([a-z][a-z0-9-]{4,28}[a-z0-9])/locations/([a-zA-Z0-9_-]+)/buckets/([a-zA-Z0-9_.-]+)/views/([a-zA-Z0-9_.-]+)$`)

func ValidateView(project, view string) error {
	parts := viewPattern.FindStringSubmatch(view)
	if len(view) > 1024 || len(parts) != 5 || parts[1] != project {
		return ErrInvalid
	}
	return nil
}

func (s *Service) activeGrant(ctx context.Context, uid, grantID string) (Grant, error) {
	if uid == "" {
		return Grant{}, ErrUnauthorized
	}
	grant, err := s.config.Registry.GetGrant(ctx, uid, grantID)
	if err != nil {
		return Grant{}, err
	}
	if grant.UID != uid || grant.ID != grantID {
		return Grant{}, ErrNotFound
	}
	if grant.State != Active {
		return Grant{}, ErrExpired
	}
	return grant, nil
}

func (s *Service) Create(ctx context.Context, id Identity, grantID, project, view string) (Connection, error) {
	if err := browser(id); err != nil {
		return Connection{}, err
	}
	if err := ValidateView(project, view); err != nil {
		return Connection{}, err
	}
	grant, err := s.activeGrant(ctx, id.UID, grantID)
	if err != nil {
		return Connection{}, err
	}
	conn := Connection{ID: randomID(), GrantID: grant.ID, UID: id.UID, Generation: grant.Generation, Project: project, View: view, Active: true}
	lease, release, err := s.config.Operations.Acquire(ctx, grant, nil)
	if err != nil {
		return Connection{}, err
	}
	defer release()
	bounded, cancel := context.WithTimeout(lease, QueryTimeout)
	defer cancel()
	if err = s.config.Reader.Probe(bounded, grant, conn); err != nil {
		return Connection{}, err
	}
	if err = bounded.Err(); err != nil {
		return Connection{}, ErrUnavailable
	}
	if err = s.config.Registry.CreateConnection(bounded, conn); err != nil {
		return Connection{}, err
	}
	return conn, nil
}

func (s *Service) List(ctx context.Context, id Identity) (Listing, error) {
	if err := browser(id); err != nil {
		return Listing{}, err
	}
	return s.config.Registry.List(ctx, id.UID)
}
func (s *Service) Remove(ctx context.Context, id Identity, connectionID string) error {
	if err := browser(id); err != nil {
		return err
	}
	return s.config.Registry.RemoveConnection(ctx, id.UID, connectionID)
}

func ValidateQuery(q Query) (Query, error) {
	if q.From.IsZero() || q.To.IsZero() || q.To.Before(q.From) || q.To.Sub(q.From) > MaxWindow {
		return Query{}, ErrInvalid
	}
	_, fromOffset := q.From.Zone()
	_, toOffset := q.To.Zone()
	if fromOffset != 0 || toOffset != 0 {
		return Query{}, ErrInvalid
	}
	if q.Limit == 0 {
		q.Limit = MaxEntries
	}
	if q.Limit < 1 || q.Limit > MaxEntries {
		return Query{}, ErrInvalid
	}
	switch q.Severity {
	case "", "DEFAULT", "DEBUG", "INFO", "NOTICE", "WARNING", "ERROR", "CRITICAL", "ALERT", "EMERGENCY":
	default:
		return Query{}, ErrInvalid
	}
	for _, value := range []string{q.CorrelationID, q.OrderID, q.Service} {
		if len(value) > 256 || strings.ContainsAny(value, "\x00\r\n") {
			return Query{}, ErrInvalid
		}
	}
	return q, nil
}
func (s *Service) authorizedConnection(ctx context.Context, uid, connectionID string) (Connection, Grant, error) {
	if uid == "" {
		return Connection{}, Grant{}, ErrUnauthorized
	}
	conn, err := s.config.Registry.GetConnection(ctx, uid, connectionID)
	if err != nil {
		return Connection{}, Grant{}, err
	}
	if conn.UID != uid || conn.ID != connectionID || !conn.Active {
		return Connection{}, Grant{}, ErrNotFound
	}
	grant, err := s.activeGrant(ctx, uid, conn.GrantID)
	if err != nil {
		return Connection{}, Grant{}, err
	}
	if grant.Generation != conn.Generation {
		return Connection{}, Grant{}, ErrExpired
	}
	if err = ValidateView(conn.Project, conn.View); err != nil {
		return Connection{}, Grant{}, ErrUnavailable
	}
	return conn, grant, nil
}

func (s *Service) Query(ctx context.Context, id Identity, connectionID string, q Query) (Result, error) {
	q, err := ValidateQuery(q)
	if err != nil {
		return Result{}, err
	}
	conn, grant, err := s.authorizedConnection(ctx, id.UID, connectionID)
	if err != nil {
		return Result{}, err
	}
	lease, release, err := s.config.Operations.Acquire(ctx, grant, &conn)
	if err != nil {
		return Result{}, err
	}
	defer release()
	bounded, cancel := context.WithTimeout(lease, QueryTimeout)
	defer cancel()
	result, err := s.config.Reader.Query(bounded, grant, conn, q)
	if err != nil {
		return Result{}, err
	}
	if bounded.Err() != nil {
		return Result{}, ErrUnavailable
	}
	// Re-authorize after the provider returns: removal/disconnect cannot publish
	// a result from an already-running query, even when a provider ignores cancel.
	current, currentGrant, err := s.authorizedConnection(bounded, id.UID, connectionID)
	if err != nil {
		return Result{}, err
	}
	if current.Generation != conn.Generation || currentGrant.Generation != grant.Generation {
		return Result{}, ErrExpired
	}
	if len(result.Entries) > q.Limit {
		return Result{}, ErrUnavailable
	}
	encoded, err := json.Marshal(result)
	if err != nil || len(encoded) > MaxResponseBytes {
		return Result{}, ErrUnavailable
	}
	return result, nil
}

func (s *Service) Disconnect(ctx context.Context, id Identity, grantID string, confirm bool) error {
	if err := browser(id); err != nil {
		return err
	}
	if !confirm {
		return ErrInvalid
	}
	_, err := s.config.Registry.BeginDisconnect(ctx, id.UID, grantID, s.now())
	return err
}

// Cleanup is invoked by the host's bounded retry worker, never by the browser.
// A failed cleanup preserves the global reservation. Only the Operations barrier
// can permit credential-free retirement and a subsequent fresh OAuth claim.
func (s *Service) Cleanup(ctx context.Context, uid, grantID string) (bool, error) {
	grant, err := s.config.Registry.GetGrant(ctx, uid, grantID)
	if err != nil {
		return false, err
	}
	if grant.UID != uid || grant.ID != grantID || grant.State != Revoking {
		return false, ErrConflict
	}
	confirmed, err := s.config.Operations.Cleanup(ctx, grant)
	if err != nil {
		return false, err
	}
	if err = s.config.Registry.FinishCleanup(ctx, grant.ID, grant.Generation); err != nil {
		return false, err
	}
	return confirmed, nil
}

// CleanupPending recovers interrupted disconnects. The host schedules this bounded
// sweep at startup and periodically, owns its lifecycle, and supplies a deadline.
func (s *Service) CleanupPending(ctx context.Context, limit int) error {
	if limit < 1 || limit > 100 {
		return ErrInvalid
	}
	grants, err := s.config.Registry.PendingCleanup(ctx, limit)
	if err != nil {
		return err
	}
	if len(grants) > limit {
		return ErrUnavailable
	}
	var failures []error
	for _, grant := range grants {
		if err = ctx.Err(); err != nil {
			return err
		}
		if _, err = s.Cleanup(ctx, grant.UID, grant.ID); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
