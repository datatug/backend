package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

type accessVerifierFunc func(context.Context, string, bool) (facade4datatug.AccessActor, error)

func (f accessVerifierFunc) VerifyAccessActor(ctx context.Context, b string, d bool) (facade4datatug.AccessActor, error) {
	return f(ctx, b, d)
}

type accessRouteRecorder struct {
	calls    int
	action   string
	actor    facade4datatug.AccessActor
	deadline time.Time
	err      error
	command  any
}

func (s *accessRouteRecorder) called(ctx context.Context, a facade4datatug.AccessActor, action string, command any) error {
	s.calls++
	s.actor = a
	s.action = action
	s.command = command
	s.deadline, _ = ctx.Deadline()
	return s.err
}
func (s *accessRouteRecorder) ReadAccessProtection(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessConnectionScope) (facade4datatug.AccessProtectionView, error) {
	return facade4datatug.AccessProtectionView{}, s.called(ctx, a, "read-protection", c)
}
func (s *accessRouteRecorder) SetAccessProtection(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessProtectionCommand) (facade4datatug.AccessProtectionView, error) {
	return facade4datatug.AccessProtectionView{}, s.called(ctx, a, "protection", c)
}
func (s *accessRouteRecorder) ListAccessRequests(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessConnectionScope) (facade4datatug.AccessGrantList, error) {
	return facade4datatug.AccessGrantList{}, s.called(ctx, a, "list", c)
}
func (s *accessRouteRecorder) RequestAccess(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessRequestCommand) (facade4datatug.AccessGrantView, error) {
	return facade4datatug.AccessGrantView{}, s.called(ctx, a, "request", c)
}
func (s *accessRouteRecorder) DecideAccess(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessDecisionCommand, state dataaccess.GrantState) (facade4datatug.AccessGrantView, error) {
	return facade4datatug.AccessGrantView{}, s.called(ctx, a, string(state), c)
}
func (s *accessRouteRecorder) ResolveAccess(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessConnectionScope) (dataaccess.Resolution, error) {
	return dataaccess.Resolution{}, s.called(ctx, a, "resolve", c)
}

func accessRouteTestOptions(s *accessRouteRecorder) AccessControlRouteOptions {
	return AccessControlRouteOptions{Service: s, Verifier: accessVerifierFunc(func(_ context.Context, bearer string, decision bool) (facade4datatug.AccessActor, error) {
		if bearer != "verified" {
			return facade4datatug.AccessActor{}, facade4datatug.ErrAccessControlDenied
		}
		a := facade4datatug.AccessActor{Subject: dataaccess.Subject{Realm: "host", Kind: dataaccess.User, ID: "uid"}, CredentialFamily: facade4datatug.AccessCredentialFirebase, ValidUntil: time.Now().Add(time.Hour)}
		if decision {
			a.Decision = &facade4datatug.AccessDecisionProof{AuthTime: time.Now(), ValidUntil: time.Now().Add(time.Minute), BindingID: "pin", BindingRevision: 1}
		}
		return a, nil
	})}
}

func accessTestHTTP(t *testing.T, options AccessControlRouteOptions, action, path, body string, change func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer verified")
	if change != nil {
		change(r)
	}
	w := httptest.NewRecorder()
	accessControlHandler(options, action)(w, r)
	return w
}

func TestAccessControlHTTPPreservesHostFactsAndClosedRoutes(t *testing.T) {
	for _, tc := range []struct {
		action, path, body string
		decision           bool
	}{
		{"read-protection", "/v0/datatug/access/protection?spaceID=s&projectId=p&connectionId=c", "", false},
		{"list", "/v0/datatug/access/requests?spaceID=s&projectId=p&connectionId=c", "", false},
		{"protection", "/v0/datatug/access/protection", `{"spaceID":"s","projectId":"p","connectionId":"c","readPosture":"none","maxReadSeconds":60,"delegations":[]}`, true},
		{"resolve", "/v0/datatug/access/resolve", `{"spaceID":"s","projectId":"p","connectionId":"c"}`, false},
		{"request", "/v0/datatug/access/requests", `{"spaceID":"s","projectId":"p","request":{"permissions":["data.read"],"scope":{"connection":"ap-id","requires":[]},"reason":"investigate","expiresAt":"2027-01-01T00:00:00Z"}}`, false},
		{"approve", "/v0/datatug/access/grants/g/approve", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, true},
		{"refuse", "/v0/datatug/access/grants/g/refuse", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, true},
		{"revoke", "/v0/datatug/access/grants/g/revoke", `{"spaceID":"s","projectId":"p","expectedRevision":1}`, false},
	} {
		t.Run(tc.action, func(t *testing.T) {
			s := new(accessRouteRecorder)
			w := accessTestHTTP(t, accessRouteTestOptions(s), tc.action, tc.path, tc.body, nil)
			if w.Code != 200 || s.calls != 1 || s.actor.Subject.ID != "uid" || s.actor.CredentialFamily != facade4datatug.AccessCredentialFirebase || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("response %d %s calls=%d", w.Code, w.Body, s.calls)
			}
			expected := s.actor.ValidUntil
			if tc.decision {
				expected = s.actor.Decision.ValidUntil
			}
			if !s.deadline.Equal(expected) {
				t.Fatalf("request did not inherit verified expiry: %v expected %v", s.deadline, expected)
			}
			if tc.action == "approve" || tc.action == "refuse" || tc.action == "revoke" {
				if s.command.(facade4datatug.AccessDecisionCommand).GrantID != "g" {
					t.Fatal("grant ID was decoded from body")
				}
			}
		})
	}
}

func TestAccessControlHTTPRejectsClientIdentityMalformedAndUnsupportedInput(t *testing.T) {
	for _, tc := range []struct {
		action, path, body string
		change             func(*http.Request)
	}{
		{action: "resolve", path: "/", body: `{}`, change: func(r *http.Request) { r.Header.Del("Authorization") }},
		{action: "resolve", path: "/", body: `{}`, change: func(r *http.Request) { r.Header.Add("Authorization", "Bearer verified") }},
		{action: "resolve", path: "/", body: `{}`, change: func(r *http.Request) { r.Header.Set("Authorization", "Basic verified") }},
		{action: "resolve", path: "/", body: `{}`, change: func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") }},
		{action: "resolve", path: "/", body: `{}`, change: func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
		{action: "resolve", path: "/?unexpected=1", body: `{}`},
		{action: "resolve", path: "/?", body: `{}`},
		{action: "resolve", path: "/", body: `{"spaceID":"s","subject":{"id":"owner"}}`},
		{action: "resolve", path: "/", body: `{"spaceID":"s","spaceID":"other"}`},
		{action: "resolve", path: "/", body: strings.Repeat(" ", 65537)},
		{action: "resolve", path: "/", body: `{} {}`},
		{action: "resolve", path: "/", body: `{}`, change: func(r *http.Request) { r.Body = accessBadBody{} }},
		{action: "protection", path: "/", body: `{"allowBypass":true}`},
		{action: "request", path: "/", body: `{"request":{"subject":{"id":"owner"}}}`},
		{action: "request", path: "/", body: `{"request":{"permissions":["data.write"],"scope":{"connection":"ap","requires":[]},"reason":"x","expiresAt":"2027-01-01T00:00:00Z"}}`},
		{action: "request", path: "/", body: `{"request":{"scope":{"connection":"ap","schemas":null}}}`},
		{action: "request", path: "/", body: `{"request":null}`},
		{action: "request", path: "/", body: `{"unexpected":1}`},
		{action: "request", path: "/", body: `{"request":{"permissions":["data.read"],"scope":{"connection":"ap","requires":[]},"expiresAt":"2027-01-01T00:00:00Z"}}`},
		{action: "read-protection", path: "/?spaceID=s&projectId=p&connectionId=c&actor=owner"},
		{action: "read-protection", path: "/?spaceID=s&projectId=p&connectionId=c&connectionId=other"},
		{action: "list", path: "/?spaceID=s&projectId=p"},
		{action: "approve", path: "/v0/datatug/access/grants/g/approve", body: `{"subject":{},"expectedRevision":1}`},
		{action: "approve", path: "/v0/datatug/access/grants/../approve", body: `{}`},
		{action: "approve", path: "/v0/datatug/access/grants/g/approve", body: `{}`, change: func(r *http.Request) { r.URL.RawPath = "/v0/datatug/access/grants/%67/approve" }},
		{action: "unknown", path: "/v0/datatug/access/grants/g/unknown", body: `{}`},
	} {
		s := new(accessRouteRecorder)
		w := accessTestHTTP(t, accessRouteTestOptions(s), tc.action, tc.path, tc.body, tc.change)
		if w.Code < 400 || w.Code >= 500 || s.calls != 0 {
			t.Fatalf("%s %s accepted %d calls=%d body=%s", tc.action, tc.path, w.Code, s.calls, w.Body)
		}
	}
}

type accessRecordReadFunc func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessRecordReadCommand) (facade4datatug.AccessRecordReadResult, error)

func (f accessRecordReadFunc) ReadAccessRecord(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessRecordReadCommand) (facade4datatug.AccessRecordReadResult, error) {
	return f(ctx, a, c)
}

func TestAccessControlHTTPRecordReadOnlyPassesVerifiedActorAndIDs(t *testing.T) {
	options := accessRouteTestOptions(new(accessRouteRecorder))
	calls := 0
	options.RecordReader = accessRecordReadFunc(func(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessRecordReadCommand) (facade4datatug.AccessRecordReadResult, error) {
		calls++
		deadline, _ := ctx.Deadline()
		if a.Subject.ID != "uid" || a.Decision != nil || !deadline.Equal(a.ValidUntil) || c.ID != "42" || c.Collection != "customers" || c.ConnectionID != "catalog" {
			t.Fatalf("mutated reader facts actor=%+v cmd=%+v deadline=%v", a, c, deadline)
		}
		return facade4datatug.AccessRecordReadResult{Record: map[string]any{"name": "controlled"}}, nil
	})
	body := `{"spaceID":"s","projectId":"p","connectionId":"catalog","collection":"customers","id":"42"}`
	w := accessTestHTTP(t, options, "read", "/v0/datatug/access/read", body, nil)
	if w.Code != 200 || calls != 1 || !strings.Contains(w.Body.String(), `"record":{"name":"controlled"}`) {
		t.Fatalf("read response %d %s calls=%d", w.Code, w.Body, calls)
	}
	for _, invalid := range []string{`{}`, `{"spaceID":"s","projectId":"p","connectionId":"catalog","collection":"../customers","id":"42"}`, `{"spaceID":"s","projectId":"p","connectionId":"catalog","collection":"customers","id":"42","subject":{"id":"owner"}}`} {
		w = accessTestHTTP(t, options, "read", "/v0/datatug/access/read", invalid, nil)
		if w.Code != 400 || calls != 1 {
			t.Fatalf("invalid record selector reached port: %d calls=%d", w.Code, calls)
		}
	}
	options.RecordReader = accessRecordReadFunc(func(context.Context, facade4datatug.AccessActor, facade4datatug.AccessRecordReadCommand) (facade4datatug.AccessRecordReadResult, error) {
		return facade4datatug.AccessRecordReadResult{Record: map[string]any{"secret": "partial"}}, facade4datatug.ErrAccessControlDenied
	})
	w = accessTestHTTP(t, options, "read", "/v0/datatug/access/read", body, nil)
	if w.Code != 403 || strings.Contains(w.Body.String(), "partial") {
		t.Fatalf("partial data on denial: %d %s", w.Code, w.Body)
	}
	options.RecordReader = nil
	w = accessTestHTTP(t, options, "read", "/v0/datatug/access/read", body, nil)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}

type accessBadBody struct{}

func (accessBadBody) Read([]byte) (int, error) { return 0, errors.New("read error") }
func (accessBadBody) Close() error             { return nil }

func TestAccessControlHTTPNilPortsSafeErrorsAndNoLeaks(t *testing.T) {
	if !accessRouteAbsent((*accessRouteRecorder)(nil)) || !accessRouteAbsent(nil) || accessRouteAbsent(12) {
		t.Fatal("typed nil detection failed")
	}
	options := accessRouteTestOptions(new(accessRouteRecorder))
	options.Service = (*accessRouteRecorder)(nil)
	w := accessTestHTTP(t, options, "resolve", "/", `{}`, nil)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{facade4datatug.ErrAccessControlInvalid, 400, "INVALID_REQUEST"},
		{facade4datatug.ErrAccessControlDenied, 403, "ACCESS_DENIED"},
		{facade4datatug.ErrAccessControlConflict, 409, "REVISION_CONFLICT"},
		{&dataaccess.Denial{Code: "UNSUPPORTED_SCOPE"}, 400, "UNSUPPORTED_SCOPE"},
		{errors.New("secret database URI"), 503, "ACCESS_CONTROL_UNAVAILABLE"},
	} {
		s := &accessRouteRecorder{err: tc.err}
		w = accessTestHTTP(t, accessRouteTestOptions(s), "resolve", "/", `{}`, nil)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("error response %d %s", w.Code, w.Body)
		}
	}
	w = accessTestHTTP(t, accessRouteTestOptions(new(accessRouteRecorder)), "resolve", "/", `{}`, func(r *http.Request) { r.Header.Set("Authorization", "Bearer unknown") })
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	// Known future scope presence retains the shared unsupported-scope code.
	w = accessTestHTTP(t, accessRouteTestOptions(new(accessRouteRecorder)), "request", "/", `{"request":{"scope":{"schemas":null}}}`, nil)
	var wire map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	if w.Code != 400 || !strings.Contains(w.Body.String(), "UNSUPPORTED_SCOPE") {
		t.Fatalf("future scope response: %d %s", w.Code, w.Body)
	}
	var _ io.ReadCloser = accessBadBody{}
}
