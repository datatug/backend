package googlecloudlogs4datatug

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/datatug/backend/personalcloudlogs4datatug"
	"google.golang.org/api/idtoken"
)

const (
	authorizeEndpoint = "https://accounts.google.com/o/oauth2/v2/auth"
	exchangeEndpoint  = "https://oauth2.googleapis.com/token"
	revokeEndpoint    = "https://oauth2.googleapis.com/revoke"
	loggingReadScope  = "https://www.googleapis.com/auth/logging.read"
	googleEmailScope  = "https://www.googleapis.com/auth/userinfo.email"
	requiredScopes    = "openid email " + loggingReadScope
	maxOAuthResponse  = 64 << 10
)

// OAuthConfig is supplied only by the server's trusted Cloud Logs web client,
// configured in the shared Google Cloud project used by Sneat authentication.
// ClientSecret must never be returned to a browser or put in a URL.
type OAuthConfig struct {
	ClientID, ClientSecret, RedirectURI string
	HTTPClient                          *http.Client
}

type OAuth struct {
	config    OAuthConfig
	client    *http.Client
	validator *idtoken.Validator
}

var _ personalcloudlogs4datatug.OAuth = (*OAuth)(nil)

func NewOAuth(config OAuthConfig) (*OAuth, error) {
	return newOAuth(config, idtoken.NewValidator)
}

func newOAuth(config OAuthConfig, validatorFactory func(context.Context, ...idtoken.ClientOption) (*idtoken.Validator, error)) (*OAuth, error) {
	u, err := url.Parse(config.RedirectURI)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || config.ClientID == "" || config.ClientSecret == "" {
		return nil, personalcloudlogs4datatug.ErrInvalid
	}
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	strictClient := *client
	strictClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client = &strictClient
	validator, err := validatorFactory(context.Background(), idtoken.WithHTTPClient(client))
	if err != nil {
		return nil, personalcloudlogs4datatug.ErrUnavailable
	}
	return &OAuth{config: config, client: client, validator: validator}, nil
}

// AuthorizationURL accepts only the server-generated state, nonce and S256 challenge.
func (o *OAuth) AuthorizationURL(a personalcloudlogs4datatug.Authorization) (string, error) {
	if o == nil || a.RedirectURI != o.config.RedirectURI || len(a.State) != 43 || len(a.Nonce) != 43 || len(a.Challenge) != 43 {
		return "", personalcloudlogs4datatug.ErrInvalid
	}
	for _, value := range []string{a.State, a.Nonce, a.Challenge} {
		for _, c := range value {
			if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
				continue
			}
			return "", personalcloudlogs4datatug.ErrInvalid
		}
	}
	v := url.Values{
		"client_id": {o.config.ClientID}, "redirect_uri": {o.config.RedirectURI},
		"response_type": {"code"}, "response_mode": {"form_post"}, "scope": {requiredScopes}, "state": {a.State},
		"nonce": {a.Nonce}, "code_challenge": {a.Challenge}, "code_challenge_method": {"S256"},
		"access_type": {"offline"}, "prompt": {"consent"}, "include_granted_scopes": {"false"},
	}
	return authorizeEndpoint + "?" + v.Encode(), nil
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	Scope        string `json:"scope"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
}

func hasRequiredScopes(scopes string) bool {
	set := make(map[string]bool)
	for _, s := range strings.Fields(scopes) {
		set[s] = true
	}
	return set["openid"] && (set["email"] || set[googleEmailScope]) && set[loggingReadScope]
}

func (o *OAuth) post(ctx context.Context, endpoint string, values url.Values, dst *tokenResponse) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := o.client.Do(req)
	if err != nil {
		return personalcloudlogs4datatug.ErrUnavailable
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		if response.StatusCode == http.StatusTooManyRequests {
			return personalcloudlogs4datatug.ErrThrottled
		}
		if response.StatusCode != http.StatusBadRequest {
			return personalcloudlogs4datatug.ErrUnavailable
		}
		data, err := io.ReadAll(io.LimitReader(response.Body, maxOAuthResponse+1))
		if err != nil || len(data) > maxOAuthResponse {
			return personalcloudlogs4datatug.ErrUnavailable
		}
		var providerError struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &providerError) == nil && providerError.Error == "invalid_grant" {
			return personalcloudlogs4datatug.ErrExpired
		}
		return personalcloudlogs4datatug.ErrUnavailable
	}
	if dst == nil {
		return nil
	}
	limited := io.LimitReader(response.Body, maxOAuthResponse+1)
	data, err := io.ReadAll(limited)
	if err != nil || len(data) > maxOAuthResponse || json.Unmarshal(data, dst) != nil {
		return personalcloudlogs4datatug.ErrUnavailable
	}
	return nil
}

// Exchange performs the code exchange on the server and verifies the signed ID
// token before any Google subject is exposed to the service.
func (o *OAuth) Exchange(ctx context.Context, e personalcloudlogs4datatug.Exchange) (personalcloudlogs4datatug.GoogleIdentity, error) {
	if o == nil || e.RedirectURI != o.config.RedirectURI || e.Code == "" || len(e.Code) > 8192 || len(e.Verifier) != 43 || len(e.Nonce) != 43 {
		return personalcloudlogs4datatug.GoogleIdentity{}, personalcloudlogs4datatug.ErrInvalid
	}
	v := url.Values{"client_id": {o.config.ClientID}, "client_secret": {o.config.ClientSecret}, "code": {e.Code}, "code_verifier": {e.Verifier}, "redirect_uri": {o.config.RedirectURI}, "grant_type": {"authorization_code"}}
	var token tokenResponse
	if err := o.post(ctx, exchangeEndpoint, v, &token); err != nil {
		return personalcloudlogs4datatug.GoogleIdentity{}, err
	}
	if token.RefreshToken == "" || token.IDToken == "" || token.AccessToken == "" || !strings.EqualFold(token.TokenType, "Bearer") || !hasRequiredScopes(token.Scope) {
		return personalcloudlogs4datatug.GoogleIdentity{}, personalcloudlogs4datatug.ErrExpired
	}
	payload, err := o.validator.Validate(ctx, token.IDToken, o.config.ClientID)
	if err != nil || payload == nil || (payload.Issuer != "https://accounts.google.com" && payload.Issuer != "accounts.google.com") || payload.Expires <= time.Now().Unix() || payload.Subject == "" || payload.Claims["nonce"] != e.Nonce {
		return personalcloudlogs4datatug.GoogleIdentity{}, personalcloudlogs4datatug.ErrUnauthorized
	}
	email, _ := payload.Claims["email"].(string)
	return personalcloudlogs4datatug.GoogleIdentity{Subject: payload.Subject, Email: email, RefreshToken: token.RefreshToken}, nil
}

// Refresh uses only the delegated refresh token. Callers keep the returned access
// token in bounded server memory and fence the grant generation before use.
func (o *OAuth) Refresh(ctx context.Context, refreshToken string) (string, time.Time, error) {
	if o == nil || refreshToken == "" {
		return "", time.Time{}, personalcloudlogs4datatug.ErrExpired
	}
	v := url.Values{"client_id": {o.config.ClientID}, "client_secret": {o.config.ClientSecret}, "refresh_token": {refreshToken}, "grant_type": {"refresh_token"}}
	var token tokenResponse
	if err := o.post(ctx, exchangeEndpoint, v, &token); err != nil {
		return "", time.Time{}, err
	}
	if token.AccessToken == "" || !strings.EqualFold(token.TokenType, "Bearer") || !hasRequiredScopes(token.Scope) || token.ExpiresIn <= 0 || token.ExpiresIn > 86400 {
		return "", time.Time{}, personalcloudlogs4datatug.ErrExpired
	}
	return token.AccessToken, time.Now().Add(time.Duration(token.ExpiresIn) * time.Second), nil
}

// Revoke sends a bounded provider request. Google can revoke this account's
// permissions for the shared Sneat app, which may require consent again in
// other Sneat or DataTug clients; the caller owns cleanup and its fence.
func (o *OAuth) Revoke(ctx context.Context, refreshToken string) error {
	if o == nil || refreshToken == "" {
		return personalcloudlogs4datatug.ErrInvalid
	}
	err := o.post(ctx, revokeEndpoint, url.Values{"token": {refreshToken}}, nil)
	if errors.Is(err, personalcloudlogs4datatug.ErrExpired) {
		return personalcloudlogs4datatug.ErrUnavailable
	}
	return err
}
