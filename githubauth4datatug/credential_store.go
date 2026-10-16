package githubauth4datatug

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

const (
	credentialCipherPurpose = "datatug/github-app-user-credentials/v1" // #nosec G101 -- domain-separation purpose string, not a credential.
	stateCipherPurpose      = "datatug/github-app-oauth-state/v1"
	refreshStateIdle        = "idle"
	refreshStatePending     = "pending"
	refreshStateReconnect   = "reconnect_required"
)

var (
	ErrCredentialMissing       = errors.New("GitHub connection is missing")
	ErrCredentialChanged       = errors.New("GitHub connection changed during refresh")
	ErrRefreshInProgress       = errors.New("GitHub token refresh is in progress")
	ErrReauthorizationRequired = errors.New("GitHub connection must be reauthorized")
	ErrOAuthStateInvalid       = errors.New("GitHub OAuth state is invalid or expired")
)

// OAuthTokens exists only in memory. Its string representations and default
// JSON representation intentionally omit token material.
type OAuthTokens struct {
	accessToken      string
	refreshToken     string
	accessExpiresAt  time.Time
	refreshExpiresAt time.Time
}

func newOAuthTokens(accessToken, refreshToken string, accessExpiresAt, refreshExpiresAt time.Time) (OAuthTokens, error) {
	tokens := OAuthTokens{
		accessToken: accessToken, refreshToken: refreshToken,
		accessExpiresAt: accessExpiresAt, refreshExpiresAt: refreshExpiresAt,
	}
	if err := tokens.validate(); err != nil {
		return OAuthTokens{}, err
	}
	return tokens, nil
}

func newOAuthAppTokens(accessToken, refreshToken string, accessExpiresAt, refreshExpiresAt time.Time) (OAuthTokens, error) {
	tokens := OAuthTokens{accessToken: accessToken, refreshToken: refreshToken, accessExpiresAt: accessExpiresAt, refreshExpiresAt: refreshExpiresAt}
	if err := tokens.validateOAuthApp(); err != nil {
		return OAuthTokens{}, err
	}
	return tokens, nil
}

func (OAuthTokens) String() string   { return "GitHub OAuth tokens [redacted]" }
func (OAuthTokens) GoString() string { return "GitHub OAuth tokens [redacted]" }
func (OAuthTokens) MarshalJSON() ([]byte, error) {
	return []byte(`{"redacted":true}`), nil
}

func (t OAuthTokens) validate() error {
	if t.accessToken == "" || t.refreshToken == "" || t.accessExpiresAt.IsZero() || t.refreshExpiresAt.IsZero() {
		return errors.New("GitHub App must return expiring access and refresh tokens")
	}
	if !t.refreshExpiresAt.After(t.accessExpiresAt) {
		return errors.New("GitHub refresh token expires before access token")
	}
	return nil
}

func (t OAuthTokens) validateOAuthApp() error {
	if strings.TrimSpace(t.accessToken) == "" {
		return errors.New("GitHub OAuth App returned no access token")
	}
	if (t.refreshToken == "") != t.refreshExpiresAt.IsZero() {
		return errors.New("GitHub OAuth App refresh token metadata is incomplete")
	}
	if t.refreshToken != "" && (t.accessExpiresAt.IsZero() || !t.refreshExpiresAt.After(t.accessExpiresAt)) {
		return errors.New("GitHub OAuth App token expiry metadata is invalid")
	}
	if t.refreshToken == "" && !t.accessExpiresAt.IsZero() {
		return errors.New("GitHub OAuth App access expiry has no refresh token")
	}
	return nil
}

type tokenEnvelope struct {
	AccessToken      string    `json:"access_token"`
	RefreshToken     string    `json:"refresh_token"`
	AccessExpiresAt  time.Time `json:"access_expires_at"`
	RefreshExpiresAt time.Time `json:"refresh_expires_at"`
	ProviderMode     string    `json:"provider_mode,omitempty"`
	ClientID         string    `json:"client_id,omitempty"`
}

type sealedValue struct {
	Nonce      []byte `json:"nonce" firestore:"nonce"`
	Ciphertext []byte `json:"ciphertext" firestore:"ciphertext"`
}

type credentialRecord struct {
	ProviderMode     string      `json:"provider_mode,omitempty" firestore:"provider_mode,omitempty"`
	ClientID         string      `json:"client_id,omitempty" firestore:"client_id,omitempty"`
	ActorID          int64       `json:"actor_id" firestore:"actor_id"`
	ActorLogin       string      `json:"actor_login" firestore:"actor_login"`
	Token            sealedValue `json:"token" firestore:"token"`
	AccessExpiresAt  time.Time   `json:"access_expires_at" firestore:"access_expires_at"`
	RefreshExpiresAt time.Time   `json:"refresh_expires_at" firestore:"refresh_expires_at"`
	Revision         int64       `json:"revision" firestore:"revision"`
	RefreshState     string      `json:"refresh_state" firestore:"refresh_state"`
	RefreshAttemptID string      `json:"refresh_attempt_id,omitempty" firestore:"refresh_attempt_id,omitempty"`
	RefreshStartedAt time.Time   `json:"refresh_started_at,omitempty" firestore:"refresh_started_at,omitempty"`
}

type oauthStateRecord struct {
	ProviderMode string        `json:"provider_mode" firestore:"provider_mode"`
	ClientID     string        `json:"client_id" firestore:"client_id"`
	Scopes       []string      `json:"scopes,omitempty" firestore:"scopes,omitempty"`
	OperationID  string        `json:"operation_id,omitempty" firestore:"operation_id,omitempty"`
	Verifier     sealedValue   `json:"verifier" firestore:"verifier"`
	Repository   RepositoryRef `json:"repository" firestore:"repository"`
	ExpiresAt    time.Time     `json:"expires_at" firestore:"expires_at"`
}

type credentialSnapshot struct {
	ActorID        int64
	ActorLogin     string
	Tokens         OAuthTokens
	Revision       int64
	RefreshState   string
	RefreshAttempt string
	RefreshStarted time.Time
}

type credentialCipher struct {
	aead    cipher.AEAD
	purpose string
}

func newCredentialCipher(platformCryptoRoot []byte, purpose string) (*credentialCipher, error) {
	if len(platformCryptoRoot) != 32 {
		return nil, errors.New("platform crypto root must be 32 bytes")
	}
	key, err := hkdf.Key(sha256.New, platformCryptoRoot, nil, purpose, 32)
	if err != nil {
		return nil, fmt.Errorf("derive DataTug GitHub encryption key: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("create DataTug GitHub encryption cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("create DataTug GitHub authenticated cipher: %w", err)
	}
	return &credentialCipher{aead: aead, purpose: purpose}, nil
}

func (c *credentialCipher) seal(userID string, plaintext []byte) (sealedValue, error) {
	return c.sealBound(userID, "", plaintext)
}

func (c *credentialCipher) sealBound(userID, binding string, plaintext []byte) (sealedValue, error) {
	if userID == "" || len(plaintext) == 0 {
		return sealedValue{}, errors.New("cannot encrypt empty GitHub credential data")
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return sealedValue{}, errors.New("cannot create GitHub credential nonce")
	}
	return sealedValue{
		Nonce:      nonce,
		Ciphertext: c.aead.Seal(nil, nonce, plaintext, credentialAAD(c.purpose, userID, binding)),
	}, nil
}

func (c *credentialCipher) open(userID string, value sealedValue) ([]byte, error) {
	return c.openBound(userID, "", value)
}

func (c *credentialCipher) openBound(userID, binding string, value sealedValue) ([]byte, error) {
	if userID == "" || len(value.Nonce) != c.aead.NonceSize() || len(value.Ciphertext) == 0 {
		return nil, ErrReauthorizationRequired
	}
	plaintext, err := c.aead.Open(nil, value.Nonce, value.Ciphertext, credentialAAD(c.purpose, userID, binding))
	if err != nil {
		return nil, ErrReauthorizationRequired
	}
	return plaintext, nil
}

func credentialAAD(purpose, userID string, binding ...string) []byte {
	value := purpose + "\x00" + userID
	if len(binding) > 0 {
		value += "\x00" + binding[0]
	}
	return []byte(value)
}

// CredentialStore persists only purpose-encrypted GitHub tokens. Refresh state
// is updated in DAL transactions so concurrent Cloud API instances cannot both
// consume the same rotating refresh token.
type CredentialStore struct {
	db           dal.DB
	tokenCipher  *credentialCipher
	stateCipher  *credentialCipher
	now          func() time.Time
	refreshLease time.Duration
}

func NewCredentialStore(db dal.DB, platformCryptoRoot []byte, now func() time.Time, refreshLease time.Duration) (*CredentialStore, error) {
	if db == nil {
		return nil, errors.New("DataTug GitHub credential database is required")
	}
	tokenCipher, err := newCredentialCipher(platformCryptoRoot, credentialCipherPurpose)
	if err != nil {
		return nil, err
	}
	stateCipher, err := newCredentialCipher(platformCryptoRoot, stateCipherPurpose)
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	if refreshLease <= 0 {
		refreshLease = 30 * time.Second
	}
	return &CredentialStore{db: db, tokenCipher: tokenCipher, stateCipher: stateCipher, now: now, refreshLease: refreshLease}, nil
}

func (s *CredentialStore) saveOAuthState(ctx context.Context, userID, state, verifier string, repo RepositoryRef, expiresAt time.Time) error {
	return s.saveOAuthStateMode(ctx, userID, state, verifier, repo, expiresAt, providerModeGitHubApp, "", nil, "")
}

func (s *CredentialStore) saveOAuthStateMode(ctx context.Context, userID, state, verifier string, repo RepositoryRef, expiresAt time.Time, mode, clientID string, scopes []string, operationID string) error {
	if userID == "" || state == "" || verifier == "" || !expiresAt.After(s.now()) || (mode != providerModeGitHubApp && mode != providerModeOAuthApp) {
		return ErrOAuthStateInvalid
	}
	sealed, err := s.stateCipher.sealBound(userID, oauthStateBinding(mode, clientID, operationID, scopes), []byte(verifier))
	if err != nil {
		return err
	}
	key := models4datatug.NewGithubOAuthStateKey(userID, stateDigest(state))
	value := &oauthStateRecord{Verifier: sealed, Repository: repo, ExpiresAt: expiresAt, ProviderMode: mode, ClientID: clientID, Scopes: append([]string(nil), scopes...), OperationID: operationID}
	return s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(ctx, record.NewRecordWithData(key, value))
	})
}

func (s *CredentialStore) consumeOAuthState(ctx context.Context, userID, state string) (repo RepositoryRef, verifier string, err error) {
	repo, verifier, _, _, err = s.consumeOAuthStateMode(ctx, userID, state, providerModeGitHubApp, "")
	return repo, verifier, err
}

func (s *CredentialStore) consumeOAuthStateMode(ctx context.Context, userID, state, mode, clientID string) (repo RepositoryRef, verifier string, scopes []string, operationID string, err error) {
	if userID == "" || state == "" {
		return RepositoryRef{}, "", nil, "", ErrOAuthStateInvalid
	}
	key := models4datatug.NewGithubOAuthStateKey(userID, stateDigest(state))
	var expired bool
	err = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value := new(oauthStateRecord)
		rec := record.NewRecordWithData(key, value)
		if getErr := tx.Get(ctx, rec); getErr != nil {
			return ErrOAuthStateInvalid
		}
		if !value.ExpiresAt.After(s.now()) || value.ProviderMode != mode || value.ClientID != clientID {
			expired = true
		}
		var plaintext []byte
		if !expired {
			var openErr error
			plaintext, openErr = s.stateCipher.openBound(userID, oauthStateBinding(value.ProviderMode, value.ClientID, value.OperationID, value.Scopes), value.Verifier)
			if openErr != nil {
				return ErrOAuthStateInvalid
			}
		}
		if deleteErr := tx.Delete(ctx, key); deleteErr != nil {
			return deleteErr
		}
		repo = value.Repository
		verifier = string(plaintext)
		scopes = append([]string(nil), value.Scopes...)
		operationID = value.OperationID
		return nil
	})
	if err != nil || expired {
		return RepositoryRef{}, "", nil, "", ErrOAuthStateInvalid
	}
	return repo, verifier, scopes, operationID, nil
}

func oauthStateBinding(mode, clientID, operationID string, scopes []string) string {
	return mode + "\x00" + clientID + "\x00" + operationID + "\x00" + strings.Join(scopes, " ")
}

func (s *CredentialStore) saveOAuthTokens(ctx context.Context, userID string, actor GitHubActor, tokens OAuthTokens) error {
	return s.saveOAuthTokensMode(ctx, userID, actor, tokens, providerModeGitHubApp, "")
}

func (s *CredentialStore) saveOAuthTokensMode(ctx context.Context, userID string, actor GitHubActor, tokens OAuthTokens, mode, clientID string) error {
	if userID == "" || actor.ID <= 0 || strings.TrimSpace(actor.Login) == "" {
		return ErrGitHubActorMismatch
	}
	if mode == providerModeOAuthApp {
		if err := tokens.validateOAuthApp(); err != nil {
			return err
		}
	} else if err := tokens.validate(); err != nil {
		return err
	}
	sealed, err := s.sealTokensModeBound(userID, tokens, mode, clientID)
	if err != nil {
		return err
	}
	key := credentialKeyFor(userID, mode)
	return s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value := new(credentialRecord)
		err := tx.Get(ctx, record.NewRecordWithData(key, value))
		if err != nil && !errors.Is(err, record.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			value.Revision++
		} else {
			value.Revision = 1
		}
		value.ActorID = actor.ID
		value.ActorLogin = actor.Login
		value.ProviderMode = mode
		value.ClientID = clientID
		value.Token = sealed
		value.AccessExpiresAt = tokens.accessExpiresAt
		value.RefreshExpiresAt = tokens.refreshExpiresAt
		value.RefreshState = refreshStateIdle
		value.RefreshAttemptID = ""
		value.RefreshStartedAt = time.Time{}
		return tx.Set(ctx, record.NewRecordWithData(key, value))
	})
}

func (s *CredentialStore) loadCredentials(ctx context.Context, userID string) (credentialSnapshot, error) {
	return s.loadCredentialsMode(ctx, userID, providerModeGitHubApp, "")
}

func (s *CredentialStore) loadCredentialsMode(ctx context.Context, userID, mode, clientID string) (credentialSnapshot, error) {
	if userID == "" {
		return credentialSnapshot{}, ErrCredentialMissing
	}
	value := new(credentialRecord)
	key := credentialKeyFor(userID, mode)
	if err := s.db.Get(ctx, record.NewRecordWithData(key, value)); err != nil {
		if errors.Is(err, record.ErrRecordNotFound) {
			return credentialSnapshot{}, ErrCredentialMissing
		}
		return credentialSnapshot{}, err
	}
	if value.RefreshState == refreshStateReconnect {
		return credentialSnapshot{}, ErrReauthorizationRequired
	}
	if value.ProviderMode == "" {
		if mode != providerModeGitHubApp {
			return credentialSnapshot{}, ErrReauthorizationRequired
		}
	} else if value.ProviderMode != mode || value.ClientID != clientID {
		return credentialSnapshot{}, ErrReauthorizationRequired
	}
	binding := mode + "\x00" + clientID
	plaintext, err := s.tokenCipher.openBound(userID, binding, value.Token)
	legacyEnvelope := false
	if err != nil && mode == providerModeGitHubApp {
		plaintext, err = s.tokenCipher.open(userID, value.Token)
		legacyEnvelope = err == nil
	}
	if err != nil {
		return credentialSnapshot{}, ErrReauthorizationRequired
	}
	var envelope tokenEnvelope
	if json.Unmarshal(plaintext, &envelope) != nil {
		return credentialSnapshot{}, ErrReauthorizationRequired
	}
	if (!legacyEnvelope && (envelope.ProviderMode != mode || envelope.ClientID != clientID)) || (legacyEnvelope && mode != providerModeGitHubApp) {
		return credentialSnapshot{}, ErrReauthorizationRequired
	}
	var tokens OAuthTokens
	if mode == providerModeOAuthApp {
		tokens, err = newOAuthAppTokens(envelope.AccessToken, envelope.RefreshToken, envelope.AccessExpiresAt, envelope.RefreshExpiresAt)
	} else {
		tokens, err = newOAuthTokens(envelope.AccessToken, envelope.RefreshToken, envelope.AccessExpiresAt, envelope.RefreshExpiresAt)
	}
	if err != nil {
		return credentialSnapshot{}, ErrReauthorizationRequired
	}
	return credentialSnapshot{
		ActorID: value.ActorID, ActorLogin: value.ActorLogin, Tokens: tokens,
		Revision: value.Revision, RefreshState: value.RefreshState,
		RefreshAttempt: value.RefreshAttemptID, RefreshStarted: value.RefreshStartedAt,
	}, nil
}

func credentialKeyFor(userID, mode string) *record.Key {
	if mode == providerModeOAuthApp {
		return models4datatug.NewGithubOAuthAppCredentialKey(userID)
	}
	return models4datatug.NewGithubAppCredentialKey(userID)
}

func (s *CredentialStore) beginRefresh(ctx context.Context, userID string, revision int64, attemptID string) (bool, error) {
	return s.beginRefreshMode(ctx, userID, revision, attemptID, providerModeGitHubApp)
}

func (s *CredentialStore) beginRefreshMode(ctx context.Context, userID string, revision int64, attemptID, mode string) (bool, error) {
	if userID == "" || attemptID == "" {
		return false, ErrCredentialMissing
	}
	key := credentialKeyFor(userID, mode)
	var busy, changed, reconnect bool
	err := s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value := new(credentialRecord)
		if err := tx.Get(ctx, record.NewRecordWithData(key, value)); err != nil {
			return ErrCredentialMissing
		}
		if value.RefreshState == refreshStateReconnect {
			reconnect = true
			return nil
		}
		if value.Revision != revision {
			changed = true
			return nil
		}
		now := s.now()
		if value.RefreshState == refreshStatePending {
			if now.Sub(value.RefreshStartedAt) <= s.refreshLease {
				busy = true
				return nil
			}
			value.RefreshState = refreshStateReconnect
			value.RefreshAttemptID = ""
			if err := tx.Set(ctx, record.NewRecordWithData(key, value)); err != nil {
				return err
			}
			reconnect = true
			return nil
		}
		value.RefreshState = refreshStatePending
		value.RefreshAttemptID = attemptID
		value.RefreshStartedAt = now
		if err := tx.Set(ctx, record.NewRecordWithData(key, value)); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	switch {
	case reconnect:
		return false, ErrReauthorizationRequired
	case busy:
		return false, ErrRefreshInProgress
	case changed:
		return false, ErrCredentialChanged
	default:
		return true, nil
	}
}

func (s *CredentialStore) completeRefresh(ctx context.Context, userID, attemptID string, revision int64, tokens OAuthTokens) error {
	return s.completeRefreshMode(ctx, userID, attemptID, revision, tokens, providerModeGitHubApp, "")
}

func (s *CredentialStore) completeRefreshMode(ctx context.Context, userID, attemptID string, revision int64, tokens OAuthTokens, mode, clientID string) error {
	if mode == providerModeOAuthApp {
		if err := tokens.validateOAuthApp(); err != nil {
			return err
		}
	} else if err := tokens.validate(); err != nil {
		return err
	}
	sealed, err := s.sealTokensModeBound(userID, tokens, mode, clientID)
	if err != nil {
		return err
	}
	key := credentialKeyFor(userID, mode)
	return s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value := new(credentialRecord)
		if err := tx.Get(ctx, record.NewRecordWithData(key, value)); err != nil {
			return ErrReauthorizationRequired
		}
		if value.Revision != revision || value.RefreshState != refreshStatePending || value.RefreshAttemptID != attemptID {
			return ErrCredentialChanged
		}
		value.Token = sealed
		value.ProviderMode = mode
		value.AccessExpiresAt = tokens.accessExpiresAt
		value.RefreshExpiresAt = tokens.refreshExpiresAt
		value.Revision++
		value.RefreshState = refreshStateIdle
		value.RefreshAttemptID = ""
		value.RefreshStartedAt = time.Time{}
		return tx.Set(ctx, record.NewRecordWithData(key, value))
	})
}

func (s *CredentialStore) requireReconnect(ctx context.Context, userID, attemptID string, revision int64) {
	s.requireReconnectMode(ctx, userID, attemptID, revision, providerModeGitHubApp)
}

func (s *CredentialStore) requireReconnectMode(ctx context.Context, userID, attemptID string, revision int64, mode string) {
	key := credentialKeyFor(userID, mode)
	_ = s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		value := new(credentialRecord)
		if err := tx.Get(ctx, record.NewRecordWithData(key, value)); err != nil {
			return err
		}
		if value.Revision != revision || value.RefreshState != refreshStatePending || value.RefreshAttemptID != attemptID {
			return nil
		}
		value.RefreshState = refreshStateReconnect
		value.RefreshAttemptID = ""
		return tx.Set(ctx, record.NewRecordWithData(key, value))
	})
}

func (s *CredentialStore) sealTokens(userID string, tokens OAuthTokens) (sealedValue, error) {
	if err := tokens.validate(); err != nil {
		return sealedValue{}, err
	}
	// #nosec G117 -- token fields are marshaled in memory immediately before authenticated encryption.
	plaintext, err := json.Marshal(tokenEnvelope{
		AccessToken: tokens.accessToken, RefreshToken: tokens.refreshToken,
		AccessExpiresAt: tokens.accessExpiresAt, RefreshExpiresAt: tokens.refreshExpiresAt,
	})
	if err != nil {
		return sealedValue{}, errors.New("cannot encode GitHub credentials")
	}
	return s.tokenCipher.seal(userID, plaintext)
}

func (s *CredentialStore) sealTokensMode(userID string, tokens OAuthTokens, mode string) (sealedValue, error) {
	return s.sealTokensModeBound(userID, tokens, mode, "")
}

func (s *CredentialStore) sealTokensModeBound(userID string, tokens OAuthTokens, mode, clientID string) (sealedValue, error) {
	if mode == providerModeOAuthApp {
		if err := tokens.validateOAuthApp(); err != nil {
			return sealedValue{}, err
		}
		plaintext, err := json.Marshal(tokenEnvelope{AccessToken: tokens.accessToken, RefreshToken: tokens.refreshToken, AccessExpiresAt: tokens.accessExpiresAt, RefreshExpiresAt: tokens.refreshExpiresAt, ProviderMode: mode, ClientID: clientID})
		if err != nil {
			return sealedValue{}, errors.New("cannot encode GitHub credentials")
		}
		return s.tokenCipher.sealBound(userID, mode+"\x00"+clientID, plaintext)
	}
	if err := tokens.validate(); err != nil {
		return sealedValue{}, err
	}
	plaintext, err := json.Marshal(tokenEnvelope{AccessToken: tokens.accessToken, RefreshToken: tokens.refreshToken, AccessExpiresAt: tokens.accessExpiresAt, RefreshExpiresAt: tokens.refreshExpiresAt, ProviderMode: mode, ClientID: clientID})
	if err != nil {
		return sealedValue{}, errors.New("cannot encode GitHub credentials")
	}
	return s.tokenCipher.sealBound(userID, mode+"\x00"+clientID, plaintext)
}

func stateDigest(state string) string {
	sum := sha256.Sum256([]byte(state))
	return hex.EncodeToString(sum[:])
}

func validateUserID(userID string) error {
	if strings.TrimSpace(userID) == "" {
		return ErrCredentialMissing
	}
	return nil
}
