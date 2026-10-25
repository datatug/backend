package api4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type summaryHTTPFixture struct {
	shippingRouteFixture
	response models4datatug.CheckSummary
	request  models4datatug.CheckSummaryRequest
	scope    []string
	deadline bool
}

func (f *summaryHTTPFixture) ReportCheckSummary(ctx context.Context, actor string, r models4datatug.CheckSummaryRequest) (models4datatug.CheckSummary, error) {
	f.calls++
	f.actor = actor
	f.request = r
	d, ok := ctx.Deadline()
	f.deadline = ok && time.Until(d) > 0 && time.Until(d) <= 15*time.Second
	return f.response, f.err
}
func (f *summaryHTTPFixture) ReadCheckSummary(ctx context.Context, actor, space, project, env, id string) (models4datatug.CheckSummary, error) {
	f.calls++
	f.actor = actor
	f.scope = []string{space, project, env, id}
	d, ok := ctx.Deadline()
	f.deadline = ok && time.Until(d) > 0 && time.Until(d) <= 15*time.Second
	return f.response, f.err
}

func summaryWireFixture(t *testing.T) (string, models4datatug.CheckSummary) {
	t.Helper()
	b, e := os.ReadFile("testdata/check-summary-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var f struct {
		Request  json.RawMessage             `json:"request"`
		Response models4datatug.CheckSummary `json:"response"`
	}
	if e = json.Unmarshal(b, &f); e != nil {
		t.Fatal(e)
	}
	return string(f.Request), f.Response
}

func TestCheckSummaryHTTPStrictBodyAndContract(t *testing.T) {
	shippingRealHTTPToken(t)
	body, response := summaryWireFixture(t)
	for _, tc := range []struct {
		name, body, url, content string
		length                   int64
		auth                     bool
		want                     int
	}{
		{"valid", body, "/", "application/json", int64(len(body)), true, 200}, {"unknown-length", body, "/", "application/json", -1, true, 200}, {"anonymous", body, "/", "application/json", -1, false, 401},
		{"declared-excess", body, "/", "application/json", 32769, true, 400}, {"actual-excess", strings.Repeat("x", 32769), "/", "application/json", -1, true, 400}, {"unknown", strings.Replace(body, `"spaceID":`, `"sql":"SELECT secret","spaceID":`, 1), "/", "application/json", -1, true, 400},
		{"alias", strings.Replace(body, `"spaceID":`, `"SpaceID":`, 1), "/", "application/json", -1, true, 400}, {"duplicate", strings.Replace(body, `"spaceID":`, `"spaceID":"other","spaceID":`, 1), "/", "application/json", -1, true, 400},
		{"nested-alias", strings.Replace(body, `"checkId":`, `"CheckId":`, 1), "/", "application/json", -1, true, 400}, {"nested-unknown", strings.Replace(body, `"checkId":`, `"rows":[],"checkId":`, 1), "/", "application/json", -1, true, 400},
		{"null-member", strings.Replace(body, `"severity": ""`, `"severity": null`, 1), "/", "application/json", -1, true, 400}, {"empty-checks", strings.Replace(body, `"checks": [`, `"checks": null,"unused": [`, 1), "/", "application/json", -1, true, 400},
		{"fractional", strings.Replace(body, `"durationMs": 123`, `"durationMs": 1.5`, 1), "/", "application/json", -1, true, 400}, {"trailing", body + `{}`, "/", "application/json", -1, true, 400}, {"null", "null", "/", "application/json", -1, true, 400}, {"empty", "", "/", "application/json", 0, true, 400},
		{"query", body, "/?actor=other", "application/json", -1, true, 400}, {"content", body, "/", "text/plain", -1, true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &summaryHTTPFixture{response: response}
			r := httptest.NewRequest("POST", tc.url, strings.NewReader(tc.body))
			r.ContentLength = tc.length
			r.Header.Set("Content-Type", tc.content)
			if tc.auth {
				r.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			httpCheckSummary(ShippingRouteOptions{Service: f}, CheckSummaryRouteOptions{Enabled: true}, true)(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			if tc.want == 200 {
				if f.actor != "actual-actor" || f.calls != 1 || !f.deadline || f.request.SchemaVersion != models4datatug.CheckSummarySchema {
					t.Fatal("identity or deadline lost")
				}
				var out models4datatug.CheckSummary
				if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil || out.SummaryID != response.SummaryID || strings.Contains(w.Body.String(), "operationId") {
					t.Fatal("wire contract changed")
				}
			} else if f.calls != 0 {
				t.Fatal("rejected body reached service")
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("cacheable")
			}
		})
	}
}

func TestCheckSummaryHTTPReadErrorsAndDisabledRoutes(t *testing.T) {
	shippingRealHTTPToken(t)
	body, response := summaryWireFixture(t)
	base := "/?spaceID=space&project=project&environment=demo&summaryId=" + response.SummaryID
	for _, tc := range []struct {
		url  string
		want int
	}{{base, 200}, {base + "&project=other", 400}, {base + "&actor=other", 400}, {"/?%", 400}, {strings.Replace(base, "spaceID=space", "SpaceID=space", 1), 400}, {strings.Replace(base, "environment=demo", "environment=", 1), 400}} {
		f := &summaryHTTPFixture{response: response}
		r := httptest.NewRequest("GET", tc.url, nil)
		r.Header.Set("Authorization", "Bearer verified")
		w := httptest.NewRecorder()
		httpCheckSummary(ShippingRouteOptions{Service: f}, CheckSummaryRouteOptions{Enabled: true}, false)(w, r)
		if w.Code != tc.want {
			t.Fatalf("status %d: %s", w.Code, w.Body)
		}
		if tc.want == 200 && (!f.deadline || f.actor != "actual-actor" || strings.Join(f.scope, ",") != "space,project,demo,"+response.SummaryID) {
			t.Fatal("scope lost")
		}
	}
	for _, tc := range []struct {
		err  error
		want int
		code string
	}{{facade4datatug.ErrDetectiveInvalid, 400, "invalid_summary_request"}, {models4datatug.ErrInvalidCheckSummary, 400, "invalid_summary_request"}, {facade4datatug.ErrDetectiveUnauthorized, 403, "summary_unavailable"}, {facade4datatug.ErrSharedProjectUnauthorized, 403, "summary_unavailable"}, {facade4datatug.ErrDetectiveConflict, 409, "summary_conflict"}, {facade4datatug.ErrDetectiveCapacity, 429, "summary_capacity"}, {context.Canceled, 408, "summary_unavailable"}, {context.DeadlineExceeded, 408, "summary_unavailable"}, {errors.New("raw credential error"), 503, "summary_unavailable"}} {
		f := &summaryHTTPFixture{response: response}
		f.err = tc.err
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer verified")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		httpCheckSummary(ShippingRouteOptions{Service: f}, CheckSummaryRouteOptions{Enabled: true}, true)(w, r)
		if w.Code != tc.want || !strings.Contains(w.Body.String(), tc.code) || strings.Contains(w.Body.String(), "credential") {
			t.Fatalf("unsafe error %d %s", w.Code, w.Body)
		}
	}
	for _, post := range []bool{true, false} {
		for _, enabled := range []bool{true, false} {
			w := httptest.NewRecorder()
			httpCheckSummary(ShippingRouteOptions{}, CheckSummaryRouteOptions{Enabled: enabled}, post)(w, httptest.NewRequest("GET", "/", nil))
			if w.Code != 503 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("disabled service became available")
			}
		}
	}
	for _, mutate := range []func(*models4datatug.CheckSummary){func(s *models4datatug.CheckSummary) { s.Checks = make([]models4datatug.ReportedCheckResult, 1000) }, func(s *models4datatug.CheckSummary) { s.CreatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }} {
		f := &summaryHTTPFixture{response: response}
		mutate(&f.response)
		r := httptest.NewRequest("GET", base, nil)
		r.Header.Set("Authorization", "Bearer verified")
		w := httptest.NewRecorder()
		httpCheckSummary(ShippingRouteOptions{Service: f}, CheckSummaryRouteOptions{Enabled: true}, false)(w, r)
		if w.Code != 503 || strings.Contains(w.Body.String(), "checkId") {
			t.Fatal("invalid response escaped")
		}
	}
	// Registering a Shipping service cannot implicitly activate either route.
	handlers := map[string]http.HandlerFunc{}
	RegisterHttpRoutesWithOptions(func(method, path string, h http.HandlerFunc) { handlers[method+" "+path] = h }, nil, RouteOptions{Shipping: ShippingRouteOptions{Service: &summaryHTTPFixture{}}})
	for _, method := range []string{"GET", "POST"} {
		w := httptest.NewRecorder()
		handlers[method+" /v0/datatug/shipping/check-summary"](w, httptest.NewRequest(method, "/", nil))
		if w.Code != 503 {
			t.Fatal("dependency upgrade enabled route")
		}
	}
}

func TestCheckSummaryHTTPMissingVerifiedIdentity(t *testing.T) {
	setQueryActivityVerifier(t, func(http.ResponseWriter, *http.Request, verify.RequestOptions) (facade.ContextWithUser, error) {
		return nil, nil
	})
	f := &summaryHTTPFixture{}
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	httpCheckSummary(ShippingRouteOptions{Service: f}, CheckSummaryRouteOptions{Enabled: true}, true)(w, r)
	if w.Code != 403 || f.calls != 0 {
		t.Fatal("unverified identity reached service")
	}
}

func TestCheckSummaryDecoderRequiresBoundedCheckArray(t *testing.T) {
	body, _ := summaryWireFixture(t)
	for _, raw := range []string{`null`, `[]`, `[null]`, `{}`, strings.Repeat(`[`, 100)} {
		var members map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &members); err != nil {
			t.Fatal(err)
		}
		members["checks"] = json.RawMessage(raw)
		encoded, err := json.Marshal(members)
		if err != nil {
			continue
		}
		if decodeCheckSummary(encoded, new(models4datatug.CheckSummaryRequest)) == nil {
			t.Fatal("invalid array admitted")
		}
	}
}
