package personalcloudlogs4datatug

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type Service struct {
	config  Config
	now     func() time.Time
	entropy io.Reader
}

func New(config Config) (*Service, error) {
	redirect, err := url.Parse(config.RedirectURI)
	if err != nil || redirect.Scheme != "https" || redirect.Host == "" || redirect.User != nil || redirect.RawQuery != "" || redirect.Fragment != "" || config.OAuthProject == "" || config.Registry == nil || config.OAuth == nil || config.Vault == nil || config.Operations == nil || config.Reader == nil {
		return nil, ErrInvalid
	}
	return &Service{config: config, now: time.Now, entropy: rand.Reader}, nil
}

func randomID(reader io.Reader) (string, error) {
	b := make([]byte, 32)
	if _, err := io.ReadFull(reader, b); err != nil {
		return "", ErrUnavailable
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
func (s *Service) newIDs(count int) ([]string, error) {
	result := make([]string, count)
	for i := range result {
		value, err := randomID(s.entropy)
		if err != nil {
			return nil, err
		}
		result[i] = value
	}
	return result, nil
}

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
func (s *Service) Begin(ctx context.Context, id Identity) (AuthorizationStart, error) {
	if err := browser(id); err != nil {
		return AuthorizationStart{}, err
	}
	ids, err := s.newIDs(4)
	if err != nil {
		return AuthorizationStart{}, err
	}
	state, verifier, nonce, finishKey := ids[0], ids[1], ids[2], ids[3]
	authorizationURL, err := s.config.OAuth.AuthorizationURL(Authorization{State: state, Nonce: nonce, Challenge: digest(verifier), RedirectURI: s.config.RedirectURI})
	if err != nil {
		return AuthorizationStart{}, ErrUnavailable
	}
	if err = s.config.Registry.SavePending(ctx, Pending{StateHash: digest(state), UID: id.UID, FinishKeyHash: digest(finishKey), Verifier: verifier, Nonce: nonce, ExpiresAt: s.now().Add(10 * time.Minute)}); err != nil {
		return AuthorizationStart{}, ErrUnavailable
	}
	return AuthorizationStart{AuthorizationURL: authorizationURL, FinishKey: finishKey}, nil
}

// Complete consumes server-owned OAuth state and seals a short-lived completion.
// It does NOT claim a grant. The browser must finish with verified Firebase UID
// and the independent secret retained in its sessionStorage before redirect.
// This works across app/API sites without depending on third-party cookies.
func (s *Service) Complete(ctx context.Context, state, code string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, QueryTimeout)
	defer cancel()
	if len(state) != 43 || code == "" || len(code) > 8192 {
		return "", ErrInvalid
	}
	pending, err := s.config.Registry.ConsumePending(ctx, digest(state), s.now())
	if err != nil || pending.UID == "" || pending.FinishKeyHash == "" || !pending.ExpiresAt.After(s.now()) {
		return "", ErrUnauthorized
	}
	identity, err := s.config.OAuth.Exchange(ctx, Exchange{Code: code, Verifier: pending.Verifier, Nonce: pending.Nonce, RedirectURI: s.config.RedirectURI})
	if err != nil {
		return "", ErrUnavailable
	}
	if identity.Subject == "" || identity.RefreshToken == "" {
		return "", ErrExpired
	}
	ids, err := s.newIDs(3)
	if err != nil {
		return "", err
	}
	grant := Grant{ID: ids[0], UID: pending.UID, OAuthProject: s.config.OAuthProject, Subject: identity.Subject, Email: identity.Email, Generation: ids[1], State: Active, CreatedAt: s.now()}
	grant.Ciphertext, err = s.config.Vault.Seal(ctx, grant, identity.RefreshToken)
	if err != nil || len(grant.Ciphertext) == 0 {
		return "", ErrUnavailable
	}
	receipt := ids[2]
	if err = s.config.Registry.SaveCompletion(ctx, Completion{ReceiptHash: digest(receipt), FinishKeyHash: pending.FinishKeyHash, Grant: grant, ExpiresAt: s.now().Add(10 * time.Minute), ActivationEpoch: pending.ActivationEpoch}); err != nil {
		return "", ErrUnavailable
	}
	return receipt, nil
}

// Finish atomically activates a sealed completion and claims its Google subject
// with the original Firebase UID and browser proof. Transaction failure never
// revokes Google tokens because another owner may currently use that subject.
func (s *Service) Finish(ctx context.Context, id Identity, receipt, finishKey string) (GrantInfo, error) {
	if err := browser(id); err != nil {
		return GrantInfo{}, err
	}
	if len(receipt) != 43 || len(finishKey) != 43 {
		return GrantInfo{}, ErrInvalid
	}
	grant, err := s.config.Registry.ActivateCompletion(ctx, id.UID, digest(receipt), digest(finishKey), s.config.OAuthProject, s.now())
	if err != nil {
		return GrantInfo{}, err
	}
	if grant.UID != id.UID || grant.State != Active || grant.OAuthProject != s.config.OAuthProject {
		return GrantInfo{}, ErrUnauthorized
	}
	return grant.Info(), nil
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
	ids, err := s.newIDs(1)
	if err != nil {
		return Connection{}, err
	}
	conn := Connection{ID: ids[0], GrantID: grant.ID, UID: id.UID, Generation: grant.Generation, Project: project, View: view, Active: true}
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
	if err = s.config.Registry.FinishCleanup(ctx, grant.ID, grant.Generation, confirmed); err != nil {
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
	if err := s.config.Registry.PurgeExpired(ctx, s.now(), limit); err != nil {
		return err
	}
	var failures []error
	seen := make(map[string]bool, limit)
	for range limit {
		if err := ctx.Err(); err != nil {
			return err
		}
		grants, err := s.config.Registry.PendingCleanup(ctx, 1)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		if len(grants) > 1 {
			return errors.Join(append(failures, ErrUnavailable)...)
		}
		if len(grants) == 0 || seen[grants[0].ID] {
			break
		}
		grant := grants[0]
		seen[grant.ID] = true
		attempt, cancel := context.WithTimeout(ctx, QueryTimeout)
		_, err = s.Cleanup(attempt, grant.UID, grant.ID)
		cancel()
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Info returns only browser-safe grant metadata, including durable revocation
// warnings. Tokens, owner UID, Google subject and generation are never exposed.
func (g Grant) Info() GrantInfo {
	return GrantInfo{ID: g.ID, Email: g.Email, State: g.State, RevocationConfirmed: g.RevocationConfirmed, PreviousRevocationUnconfirmed: g.PreviousRevocationUnconfirmed}
}
