package api4datatug

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	logs "github.com/datatug/backend/personalcloudlogs4datatug"
	"github.com/sneat-co/sneat-go-core/extension"
)

const PersonalCloudLogConnectionsPath = "/v0/datatug/me/log-connections"
const PersonalCloudLogGrantPath = "/v0/datatug/me/google-log-grants"
const personalCloudLogCookie = "__Host-datatug-google-logs"

// PersonalCloudLogVerifier must verify Firebase identity for management, rejecting
// DataTug OAuth/CLI credentials there. Query permits the active DataTug read grant.
// No caller-supplied UID/header is an authentication source.
type PersonalCloudLogVerifier interface {
	VerifyPersonalCloudLogCaller(context.Context, *http.Request, bool) (logs.Identity, error)
}

type PersonalCloudLogRouteOptions struct {
	Service  *logs.Service
	Verifier PersonalCloudLogVerifier
	// MutationAllowed enforces the exact allowed browser Origin, including start.
	MutationAllowed func(*http.Request) bool
	// Admit enforces finite per-UID rate/concurrency. Release must be idempotent.
	Admit func(context.Context, string) (func(), error)
	// FrontendURL is a deployment-configured HTTPS My connections URL, never input.
	FrontendURL string
}

type personalCloudLogRequest struct {
	GrantID      string `json:"grantId,omitempty"`
	ConnectionID string `json:"connectionId,omitempty"`
	ProjectID    string `json:"projectId,omitempty"`
	LogViewID    string `json:"logViewId,omitempty"`
	Confirm      bool   `json:"confirm,omitempty"`
	logs.Query
}

// RegisterPersonalCloudLogRoutes is opt-in: the host must explicitly bind every
// security dependency. Existing registration APIs and OVDB are unchanged.
func RegisterPersonalCloudLogRoutes(handle extension.HTTPHandleFunc, options PersonalCloudLogRouteOptions) {
	handle(http.MethodPost, PersonalCloudLogGrantPath+"/oauth/start", options.handler("start", true))
	handle(http.MethodGet, PersonalCloudLogGrantPath+"/oauth/callback", options.callback)
	handle(http.MethodGet, PersonalCloudLogConnectionsPath, options.handler("list", true))
	handle(http.MethodPost, PersonalCloudLogConnectionsPath, options.handler("create", true))
	handle(http.MethodPost, PersonalCloudLogConnectionsPath+"/remove", options.handler("remove", true))
	handle(http.MethodPost, PersonalCloudLogConnectionsPath+"/query", options.handler("query", false))
	handle(http.MethodPost, PersonalCloudLogGrantPath+"/disconnect", options.handler("disconnect", true))
}

func (o PersonalCloudLogRouteOptions) ready() bool {
	target, err := url.Parse(o.FrontendURL)
	return o.Service != nil && o.Verifier != nil && o.MutationAllowed != nil && o.Admit != nil && err == nil && target.Scheme == "https" && target.Host != "" && target.User == nil && target.RawQuery == "" && target.Fragment == ""
}

func personalCloudLogWrite(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func personalCloudLogError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "unavailable"
	for _, item := range []struct {
		err    error
		status int
	}{{logs.ErrInvalid, 400}, {logs.ErrUnauthorized, 401}, {logs.ErrNotFound, 404}, {logs.ErrConflict, 409}, {logs.ErrExpired, 401}, {logs.ErrDenied, 403}, {logs.ErrThrottled, 429}} {
		if errors.Is(err, item.err) {
			status, code = item.status, item.err.Error()
			break
		}
	}
	personalCloudLogWrite(w, status, map[string]string{"error": code})
}

func (o PersonalCloudLogRouteOptions) handler(action string, management bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if !o.ready() {
			personalCloudLogError(w, logs.ErrUnavailable)
			return
		}
		if (action == "list" && r.Method != http.MethodGet) || (action != "list" && r.Method != http.MethodPost) {
			personalCloudLogError(w, logs.ErrInvalid)
			return
		}
		id, err := o.Verifier.VerifyPersonalCloudLogCaller(r.Context(), r, management)
		if err != nil || id.UID == "" || (management && !id.Browser) {
			personalCloudLogError(w, logs.ErrUnauthorized)
			return
		}
		if r.Method == http.MethodPost && (management || id.Browser) && !o.MutationAllowed(r) {
			personalCloudLogError(w, logs.ErrDenied)
			return
		}
		release, err := o.Admit(r.Context(), id.UID)
		if err != nil {
			personalCloudLogError(w, err)
			return
		}
		defer release()
		var request personalCloudLogRequest
		if r.Method == http.MethodPost {
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
			decoder.DisallowUnknownFields()
			if err = decoder.Decode(&request); err != nil {
				personalCloudLogError(w, logs.ErrInvalid)
				return
			}
			var trailing any
			if err = decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
				personalCloudLogError(w, logs.ErrInvalid)
				return
			}
			if !request.validFor(action) {
				personalCloudLogError(w, logs.ErrInvalid)
				return
			}
		}
		var result any
		switch action {
		case "start":
			session := make([]byte, 32)
			_, _ = rand.Read(session)
			id.Session = base64.RawURLEncoding.EncodeToString(session)
			var authorizationURL string
			authorizationURL, err = o.Service.Begin(r.Context(), id)
			if err == nil {
				http.SetCookie(w, &http.Cookie{Name: personalCloudLogCookie, Value: id.Session, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
				result = map[string]string{"authorizationUrl": authorizationURL}
			}
		case "list":
			result, err = o.Service.List(r.Context(), id)
		case "create":
			result, err = o.Service.Create(r.Context(), id, request.GrantID, request.ProjectID, request.LogViewID)
		case "remove":
			err = o.Service.Remove(r.Context(), id, request.ConnectionID)
			result = map[string]bool{"removed": true}
		case "query":
			result, err = o.Service.Query(r.Context(), id, request.ConnectionID, request.Query)
		case "disconnect":
			err = o.Service.Disconnect(r.Context(), id, request.GrantID, request.Confirm)
			result = map[string]any{"state": logs.Revoking}
			if err == nil {
				cleanupCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				confirmed, cleanupErr := o.Service.Cleanup(cleanupCtx, id.UID, request.GrantID)
				cancel()
				if cleanupErr == nil {
					result = map[string]any{"state": logs.Retired, "revocationConfirmed": confirmed}
				}
			}
		}
		if err != nil {
			personalCloudLogError(w, err)
			return
		}
		personalCloudLogWrite(w, http.StatusOK, result)
	}
}

// Reject known-but-inapplicable fields as well as unknown JSON fields: a query
// can never supply a project/view/token or management payload to override state.
func (r personalCloudLogRequest) validFor(action string) bool {
	emptyQuery := r.Query == (logs.Query{})
	switch action {
	case "start":
		return r.GrantID == "" && r.ConnectionID == "" && r.ProjectID == "" && r.LogViewID == "" && !r.Confirm && emptyQuery
	case "create":
		return r.GrantID != "" && r.ProjectID != "" && r.LogViewID != "" && r.ConnectionID == "" && !r.Confirm && emptyQuery
	case "remove":
		return r.ConnectionID != "" && r.GrantID == "" && r.ProjectID == "" && r.LogViewID == "" && !r.Confirm && emptyQuery
	case "query":
		return r.ConnectionID != "" && r.GrantID == "" && r.ProjectID == "" && r.LogViewID == "" && !r.Confirm
	case "disconnect":
		return r.GrantID != "" && r.Confirm && r.ConnectionID == "" && r.ProjectID == "" && r.LogViewID == "" && emptyQuery
	}
	return false
}

func (o PersonalCloudLogRouteOptions) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !o.ready() {
		personalCloudLogError(w, logs.ErrUnavailable)
		return
	}
	status := "failed"
	cookie, err := r.Cookie(personalCloudLogCookie)
	if err == nil && r.Method == http.MethodGet && len(r.URL.Query()["state"]) == 1 && len(r.URL.Query()["code"]) == 1 {
		_, err = o.Service.Complete(r.Context(), r.URL.Query().Get("state"), r.URL.Query().Get("code"), cookie.Value)
		if err == nil {
			status = "connected"
		}
	}
	http.SetCookie(w, &http.Cookie{Name: personalCloudLogCookie, Value: "", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	http.Redirect(w, r, o.FrontendURL+"?googleLogs="+status, http.StatusSeeOther)
}
