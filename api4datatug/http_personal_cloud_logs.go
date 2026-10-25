package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"

	logs "github.com/datatug/backend/personalcloudlogs4datatug"
	"github.com/sneat-co/sneat-go-core/extension"
)

const PersonalCloudLogConnectionsPath = "/v0/datatug/me/log-connections"
const PersonalCloudLogGrantPath = "/v0/datatug/me/google-log-grants"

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
	Receipt      string `json:"receipt,omitempty"`
	FinishKey    string `json:"finishKey,omitempty"`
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
	handle(http.MethodPost, PersonalCloudLogGrantPath+"/oauth/callback", options.callback)
	handle(http.MethodPost, PersonalCloudLogGrantPath+"/oauth/finish", options.handler("finish", true))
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
	}{{logs.ErrInvalid, 400}, {logs.ErrUnauthorized, 401}, {logs.ErrNotFound, 404}, {logs.ErrConflict, 409}, {logs.ErrExpired, 401}, {logs.ErrDenied, 403}, {logs.ErrThrottled, 429}, {logs.ErrUnsupported, 422}} {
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
			result, err = o.Service.Begin(r.Context(), id)
		case "finish":
			result, err = o.Service.Finish(r.Context(), id, request.Receipt, request.FinishKey)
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
	if action != "finish" && (r.Receipt != "" || r.FinishKey != "") {
		return false
	}
	switch action {
	case "finish":
		return r.Receipt != "" && r.FinishKey != "" && r.GrantID == "" && r.ConnectionID == "" && r.ProjectID == "" && r.LogViewID == "" && !r.Confirm && emptyQuery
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
	receipt := ""
	if form, ok := personalCloudLogCallbackForm(w, r); ok {
		var err error
		receipt, err = o.Service.Complete(r.Context(), form.Get("state"), form.Get("code"))
		if err == nil {
			status = "complete"
		}
	}
	target := o.FrontendURL + "?googleLogs=" + status
	if status == "complete" {
		target += "&receipt=" + url.QueryEscape(receipt)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// Parse only the bounded POST body. URL queries are forbidden because infrastructure
// request logs can retain them. Never merge query values via Request.ParseForm.
func personalCloudLogCallbackForm(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.URL.ForceQuery {
		return nil, false
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/x-www-form-urlencoded" || len(params) != 0 {
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		return nil, false
	}
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return nil, false
	}
	for _, values := range form {
		if len(values) != 1 {
			return nil, false
		}
	}
	if len(form["state"]) != 1 || form.Get("state") == "" || len(form["code"]) != 1 || form.Get("code") == "" || len(form["error"]) != 0 {
		return nil, false
	}
	// Google OIDC code responses always identify this issuer.
	if form.Get("iss") != "https://accounts.google.com" {
		return nil, false
	}
	return form, true
}
