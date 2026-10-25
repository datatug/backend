package api4datatug

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type httpRunFake struct {
	got  facade4datatug.HTTPRunRequest
	resp *facade4datatug.HTTPRunResponse
	err  error
	n    int
}

func (f *httpRunFake) Run(_ context.Context, r facade4datatug.HTTPRunRequest) (*facade4datatug.HTTPRunResponse, error) {
	f.n++
	f.got = r
	return f.resp, f.err
}

func stubHTTPRunAuth(t *testing.T, user facade.UserContext, fail bool) {
	t.Helper()
	before := verifyAuthenticatedRequest
	t.Cleanup(func() { verifyAuthenticatedRequest = before })
	verifyAuthenticatedRequest = func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
		if fail {
			w.WriteHeader(http.StatusUnauthorized)
			return nil, errors.New("no token")
		}
		return facade.NewContextWithUser(context.Background(), user), nil
	}
}

func postHTTPRun(h http.HandlerFunc, contentType, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v0/datatug/http/run", strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestHTTPRunRoute_Success(t *testing.T) {
	stubHTTPRunAuth(t, facade.NewUserContext("u1"), false)
	fake := &httpRunFake{resp: &facade4datatug.HTTPRunResponse{Status: 200, StatusText: "OK", BodyEncoding: "utf8", Body: "x"}}
	w := postHTTPRun(httpPostHTTPRun(HTTPRunRouteOptions{Runner: fake}), "application/json; charset=utf-8",
		`{"method":"POST","url":"https://api.example.com/x","headers":[{"name":"Authorization","value":"Bearer s3cret"}],"body":"{}"}`)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), `"statusText":"OK"`) {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if fake.got.Method != "POST" || fake.got.URL != "https://api.example.com/x" || fake.got.Headers[0].Value != "Bearer s3cret" || fake.got.Body != "{}" {
		t.Errorf("request not passed through: %+v", fake.got)
	}
}

func TestHTTPRunRoute_Rejections(t *testing.T) {
	fake := &httpRunFake{}
	h := httpPostHTTPRun(HTTPRunRouteOptions{Runner: fake})

	stubHTTPRunAuth(t, facade.NewUserContext("u1"), false)
	for _, tc := range []struct {
		name, ct, body string
		status         int
	}{
		{"no content type", "", `{}`, http.StatusUnsupportedMediaType},
		{"wrong content type", "text/plain", `{}`, http.StatusUnsupportedMediaType},
		{"too large", "application/json", strings.Repeat("a", httpRunBodyLimit+1), http.StatusRequestEntityTooLarge},
		{"malformed", "application/json", `{`, http.StatusBadRequest},
		{"unknown field", "application/json", `{"url":"https://a.example","extra":1}`, http.StatusBadRequest},
		{"trailing", "application/json", `{"url":"https://a.example"} {}`, http.StatusBadRequest},
	} {
		if w := postHTTPRun(h, tc.ct, tc.body); w.Code != tc.status {
			t.Errorf("%s: status=%d body=%s", tc.name, w.Code, w.Body.String())
		}
	}
	if fake.n != 0 {
		t.Fatalf("runner reached %d times for rejected requests", fake.n)
	}

	// Unreadable body.
	r := httptest.NewRequest(http.MethodPost, "/", failingReader{})
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h(w, r)
	if w.Code != http.StatusBadRequest {
		t.Errorf("read error: %d", w.Code)
	}

	// Verification failure answers for itself and the runner stays untouched.
	stubHTTPRunAuth(t, nil, true)
	if w := postHTTPRun(h, "application/json", `{"url":"https://a.example"}`); w.Code != http.StatusUnauthorized || fake.n != 0 {
		t.Errorf("unauthenticated: status=%d runs=%d", w.Code, fake.n)
	}
	// A verified context without a user is still refused.
	stubHTTPRunAuth(t, nil, false)
	if w := postHTTPRun(h, "application/json", `{"url":"https://a.example"}`); w.Code != http.StatusUnauthorized || fake.n != 0 {
		t.Errorf("no user: status=%d runs=%d", w.Code, fake.n)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestHTTPRunRoute_ErrorMapping(t *testing.T) {
	stubHTTPRunAuth(t, facade.NewUserContext("u1"), false)
	for _, tc := range []struct {
		err    error
		status int
		code   string
		msg    string
	}{
		{fmt.Errorf("%w: blocked target: private address", facade4datatug.ErrHTTPRunInvalid), 400, "invalid_http_run", "blocked target: private address"},
		{fmt.Errorf("%w: the upstream request timed out", facade4datatug.ErrHTTPRunUpstream), 502, "http_run_upstream", "the upstream request timed out"},
		{errors.New("internal detail Bearer s3cret"), 503, "unavailable", "unavailable"},
	} {
		h := httpPostHTTPRun(HTTPRunRouteOptions{Runner: &httpRunFake{err: tc.err}})
		w := postHTTPRun(h, "application/json", `{"url":"https://a.example"}`)
		body := w.Body.String()
		if w.Code != tc.status || !strings.Contains(body, tc.code) || !strings.Contains(body, tc.msg) || strings.Contains(body, "s3cret") {
			t.Errorf("%v: status=%d body=%s", tc.err, w.Code, body)
		}
	}
}

func TestHTTPRunRoute_DefaultRunnerBlocksPrivateTargets(t *testing.T) {
	stubHTTPRunAuth(t, facade.NewUserContext("u1"), false)
	h := httpPostHTTPRun(HTTPRunRouteOptions{})
	w := postHTTPRun(h, "application/json", `{"url":"http://169.254.169.254/latest/meta-data/"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "blocked target") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestHTTPRunRoute_IsRegistered(t *testing.T) {
	var got []string
	RegisterHttpRoutesWithOptions(func(method, path string, _ http.HandlerFunc) { got = append(got, method+" "+path) }, nil, RouteOptions{})
	for _, r := range got {
		if r == "POST /v0/datatug/http/run" {
			return
		}
	}
	t.Fatal("POST /v0/datatug/http/run is not registered")
}

func TestHTTPRunRoute_TemplateMode(t *testing.T) {
	stubHTTPRunAuth(t, facade.NewUserContext("u1"), false)
	fake := &httpRunFake{resp: &facade4datatug.HTTPRunResponse{Status: 200}}
	h := httpPostHTTPRun(HTTPRunRouteOptions{Runner: fake})
	if w := postHTTPRun(h, "application/json", `{"url":"https://a.example/r?u={u}","parameters":[]}`); w.Code != 200 || fake.got.Parameters == nil || len(*fake.got.Parameters) != 0 {
		t.Fatalf("empty parameters must select template mode: %d %+v", w.Code, fake.got)
	}
	if w := postHTTPRun(h, "application/json", `{"url":"https://a.example/r?u={u}"}`); w.Code != 200 || fake.got.Parameters != nil {
		t.Fatalf("no parameters must stay literal: %d %+v", w.Code, fake.got)
	}
	// The default runner substitutes, then names the host position in a 400.
	w := postHTTPRun(httpPostHTTPRun(HTTPRunRouteOptions{}), "application/json",
		`{"url":"http://{host}/","parameters":[{"id":"host","type":"string","value":"169.254.169.254"}]}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"position":"host"`) || !strings.Contains(w.Body.String(), `"templateCode":"forbidden-position"`) || !strings.Contains(w.Body.String(), `"code":"http_template"`) || strings.Contains(w.Body.String(), "169.254") {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}
