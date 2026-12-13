// Copyright 2026 Sneat.co
package checkout4datatug

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/sneat-co/paymentus/backend/subscriptions"
)

const maxProManagementBody = 16 << 10

var (
	proManagementID  = regexp.MustCompile(`^dtpro_[a-f0-9]{64}$`)
	proBillingCursor = regexp.MustCompile(`^billing_[A-Za-z0-9_-]{1,128}$`)
)

// ProManagementAuthorize checks the host's policy for the requested mode and
// verifies the caller's credentials. Return the buyer ID on success or an
// HTTP status and a public error code on refusal.
type ProManagementAuthorize func(*http.Request, subscriptions.Mode) (buyerID string, status int, code string)

// ProManagementRequestMode recognizes a well-formed request to a
// checkout-relative management route. It restores the body for dispatch.
// Hosts can use this parser for mode admission before initializing runtime.
func ProManagementRequestMode(r *http.Request, route string) (subscriptions.Mode, bool) {
	req, code := parseProManagementRequest(r, route)
	return req.mode, code == "" && (req.accountID == "" || proManagementID.MatchString(req.accountID))
}

// Handler serves checkout-relative routes. The host owns the mount prefix,
// origin admission and CORS. Each route calls authorize before storage access.
func (m ProManagement) Handler(authorize ProManagementAuthorize) http.Handler {
	mux := http.NewServeMux()
	handle := func(w http.ResponseWriter, r *http.Request) {
		req, code := parseProManagementRequest(r, r.URL.Path)
		if code != "" {
			writeProManagementError(w, 400, code)
			return
		}
		buyer, ok := authorizeProManagement(w, r, authorize, req.mode)
		if !ok {
			return
		}
		if r.URL.Path == "/subscriptions" {
			m.listHTTP(w, r, buyer, req)
			return
		}
		m.subscriptionHTTP(w, r, buyer, req)
	}
	mux.HandleFunc("GET /subscriptions", handle)
	mux.HandleFunc("GET /subscription", handle)
	mux.HandleFunc("POST /subscription/cancel", handle)
	return mux
}

type proManagementRequest struct {
	mode      subscriptions.Mode
	accountID string
	after     string
}

func parseProManagementRequest(r *http.Request, route string) (req proManagementRequest, code string) {
	var mode string
	switch {
	case route == "/subscriptions" && r.Method == http.MethodGet:
		q, ok := readProManagementQuery(r, "after")
		if !ok || (q.Get("after") != "" && !proBillingCursor.MatchString(q.Get("after"))) {
			return req, "bad_request"
		}
		mode, req.after = q.Get("mode"), q.Get("after")
	case route == "/subscription" && r.Method == http.MethodGet:
		q, ok := readProManagementQuery(r, "account_id")
		if !ok || q.Get("account_id") == "" {
			return req, "bad_request"
		}
		mode, req.accountID = q.Get("mode"), q.Get("account_id")
	case route == "/subscription/cancel" && r.Method == http.MethodPost:
		if r.URL.ForceQuery || r.URL.RawQuery != "" || !decodeProManagementCancel(r, &mode, &req.accountID) {
			return req, "bad_request"
		}
	default:
		return req, "bad_request"
	}
	req.mode = subscriptions.Mode(mode)
	if req.mode != subscriptions.ModeTest && req.mode != subscriptions.ModeLive {
		return req, "unknown_mode"
	}
	return req, ""
}

func readProManagementQuery(r *http.Request, optional string) (url.Values, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(q["mode"]) != 1 {
		return nil, false
	}
	for key, values := range q {
		if (key != "mode" && key != optional) || len(values) != 1 {
			return nil, false
		}
	}
	return q, true
}

func decodeProManagementCancel(r *http.Request, mode, accountID *string) bool {
	original := r.Body
	if original == nil {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(original, maxProManagementBody+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{Reader: io.MultiReader(bytes.NewReader(body), original), Closer: original}
	if err != nil || len(body) > maxProManagementBody {
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return false
	}
	var confirm bool
	fields := map[string]any{"mode": mode, "accountId": accountID, "confirm": &confirm}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return false
		}
		key, _ := token.(string)
		target := fields[key]
		if target == nil || dec.Decode(target) != nil {
			return false
		}
		delete(fields, key)
	}
	closeToken, err := dec.Token()
	return err == nil && closeToken == json.Delim('}') && len(fields) == 0 && *accountID != "" && confirm && dec.Decode(new(any)) == io.EOF
}

func authorizeProManagement(w http.ResponseWriter, r *http.Request, authorize ProManagementAuthorize, mode subscriptions.Mode) (string, bool) {
	if authorize == nil {
		writeProManagementError(w, 503, "not_available")
		return "", false
	}
	buyer, status, code := authorize(r, mode)
	if status != 0 {
		writeProManagementError(w, status, code)
		return "", false
	}
	if strings.TrimSpace(buyer) == "" {
		writeProManagementError(w, 401, "sign_in_required")
		return "", false
	}
	return buyer, true
}

func (m ProManagement) listHTTP(w http.ResponseWriter, r *http.Request, buyer string, req proManagementRequest) {
	items := []proManagedSubscription{}
	// Personal Pro appears only on the first shared settings page.
	if req.after == "" {
		binding, err := m.current(r.Context(), buyer, req.mode, "")
		if err != nil {
			writeProManagementError(w, 503, "not_available")
			return
		}
		if binding.summary.AccountID != "" {
			items = append(items, binding.summary)
		}
	}
	writeProManagementJSON(w, 200, struct {
		Items []proManagedSubscription `json:"items"`
	}{Items: items})
}

func (m ProManagement) subscriptionHTTP(w http.ResponseWriter, r *http.Request, buyer string, req proManagementRequest) {
	if !proManagementID.MatchString(req.accountID) {
		writeProManagementError(w, 404, "not_found")
		return
	}
	binding, err := m.current(r.Context(), buyer, req.mode, req.accountID)
	if err != nil {
		writeProManagementError(w, 503, "not_available")
		return
	}
	if binding.summary.AccountID != req.accountID {
		writeProManagementError(w, 404, "not_found")
		return
	}
	if r.Method == http.MethodGet || binding.summary.Status == "cancellation_scheduled" {
		// G7 has no task receipt for work that was only queued.
		if binding.cancelTask.Exists() {
			binding.summary.CancellationCode = proCancellationResolving
			if binding.cancelTask.Done() {
				binding.summary.CancellationCode = proCancellationTaskCode(binding.cancelTask.Outcome())
			}
		}
		writeProManagementJSON(w, 200, binding.summary)
		return
	}
	if !binding.summary.CanCancel {
		writeProManagementError(w, 409, "cannot_cancel")
		return
	}
	code, err := m.cancel(r.Context(), &binding)
	if err != nil {
		writeProManagementError(w, 503, "not_available")
		return
	}
	// A retry reads the current projection first. Once the G7 task
	// finishes, its receipt explains the conflict until the subscription
	// confirms a schedule. The retry never starts a new cancellation.
	writeProManagementError(w, 409, code)
}

func writeProManagementError(w http.ResponseWriter, status int, code string) {
	writeProManagementJSON(w, status, struct {
		Code string `json:"code"`
	}{Code: code})
}

func writeProManagementJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
