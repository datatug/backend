package api4datatug

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
)

type nativeSemanticHTTPFixture struct {
	NativeSemanticRouteService
	calls int
	err   error
}

func (f *nativeSemanticHTTPFixture) ReadNativeSemanticSchema(_ context.Context, actor, space, project, environment, source string) (models4datatug.NativeSemanticSchema, error) {
	f.calls++
	if actor != "actual-actor" || space != "s" || project != "p" || environment != "demo" || source != "shipping-working-copy" {
		return models4datatug.NativeSemanticSchema{}, facade4datatug.ErrDetectiveInvalid
	}
	return models4datatug.NativeSemanticSchema{SchemaToken: "protected-schema"}, f.err
}
func TestNativeSemanticStrictActualHTTPEnvelope(t *testing.T) {
	shippingRealHTTPToken(t)
	body := `{"spaceID":"s","projectId":"p","environment":"demo","sourceId":"shipping-working-copy","evidence":{"retention":"project-pinned","incidentRef":"incident","context":{"sessionId":"session","expectedSessionVersion":1,"expectedContextSetId":"set","scope":{"environmentId":"demo","identityDomain":"shipping"},"bindings":[{"inputName":"order_id","entryId":"entry","revisionId":"revision"}]}},"schemaToken":"schema","collection":"requests"}`
	for _, tc := range []struct {
		name, body, url, content string
		length                   int64
		auth                     bool
		want                     int
	}{
		{"valid", body, "/", "application/json", int64(len(body)), true, 200}, {"unknown-length", body, "/", "application/json", -1, true, 200}, {"signed-out", body, "/", "application/json", -1, false, 401},
		{"casealias", strings.Replace(body, `"spaceID"`, `"SpaceID"`, 1), "/", "application/json", -1, true, 400},
		{"nestedalias", strings.Replace(body, `"entryId"`, `"EntryId"`, 1), "/", "application/json", -1, true, 400},
		{"semanticduplicate", strings.Replace(body, `"spaceID":"s"`, `"spaceID":"s","SpaceID":"other"`, 1), "/", "application/json", -1, true, 400},
		{"duplicate", strings.Replace(body, `"spaceID":"s"`, `"spaceID":"s","spaceID":"other"`, 1), "/", "application/json", -1, true, 400},
		{"unknown", strings.Replace(body, `"spaceID":"s"`, `"spaceID":"s","actor":"forged"`, 1), "/", "application/json", -1, true, 400},
		{"missing", strings.Replace(body, `"collection":"requests"`, `"other":"requests"`, 1), "/", "application/json", -1, true, 400},
		{"nestedmissing", strings.Replace(body, `"revisionId":"revision"`, `"entryId":"revision"`, 1), "/", "application/json", -1, true, 400},
		{"null", strings.Replace(body, `"collection":"requests"`, `"collection": null`, 1), "/", "application/json", -1, true, 400},
		{"null-bindings", strings.Replace(body, `[{"inputName":"order_id","entryId":"entry","revisionId":"revision"}]`, `null`, 1), "/", "application/json", -1, true, 400},
		{"wronginteger", strings.Replace(body, `"expectedSessionVersion":1`, `"expectedSessionVersion":1.5`, 1), "/", "application/json", -1, true, 400},
		{"trailing", body + `{}`, "/", "application/json", -1, true, 400}, {"empty", "", "/", "application/json", 0, true, 400}, {"rootnull", "null", "/", "application/json", -1, true, 400},
		{"query", body, "/?storage=firestore", "application/json", -1, true, 400}, {"content", body, "/", "text/plain", -1, true, 400},
		{"declaredlimit", body, "/", "application/json", 16385, true, 400}, {"actual-limit", strings.Repeat("x", 16385), "/", "application/json", -1, true, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &nativeSemanticHTTPFixture{}
			calls := 0
			handler := nativeSemanticPost(NativeSemanticRouteOptions{Service: fixture}, func(_ NativeSemanticRouteService, _ context.Context, actor string, request models4datatug.NativeSemanticBrowseRequest) (map[string]string, error) {
				calls++
				if actor != "actual-actor" || request.Collection != "requests" || request.Evidence.Context.Bindings[0].RevisionID != "revision" {
					t.Fatal("canonical request or principal lost")
				}
				return map[string]string{"result": "ok"}, nil
			})
			r := httptest.NewRequest("POST", tc.url, strings.NewReader(tc.body))
			r.ContentLength = tc.length
			r.Header.Set("Content-Type", tc.content)
			if tc.auth {
				r.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != tc.want {
				t.Fatalf("HTTP%d %s", w.Code, w.Body)
			}
			if (tc.want == 200) != (calls == 1) {
				t.Fatal("closed envelope reached semantic operation")
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("cacheable context metadata")
			}
		})
	}
	// Provider errors with populated outputs must never serialize those outputs.
	f := &nativeSemanticHTTPFixture{}
	handler := nativeSemanticPost(NativeSemanticRouteOptions{Service: f}, func(NativeSemanticRouteService, context.Context, string, models4datatug.NativeSemanticBrowseRequest) (map[string]string, error) {
		return map[string]string{"private": "secret"}, facade4datatug.ErrDetectiveUnauthorized
	})
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer verified")
	w := httptest.NewRecorder()
	handler(w, r)
	if w.Code != 403 || strings.Contains(w.Body.String(), "secret") {
		t.Fatal("protected error output leaked")
	}
}

func TestNativeSemanticClosedProviderAndMemberShapes(t *testing.T) {
	shippingRealHTTPToken(t)
	handler := nativeSemanticPost[models4datatug.NativeSemanticBrowseRequest, models4datatug.NativeSemanticRows](NativeSemanticRouteOptions{}, func(NativeSemanticRouteService, context.Context, string, models4datatug.NativeSemanticBrowseRequest) (models4datatug.NativeSemanticRows, error) {
		t.Fatal("unbound provider reached work")
		return models4datatug.NativeSemanticRows{}, nil
	})
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer verified")
	w := httptest.NewRecorder()
	handler(w, r)
	if w.Code != 503 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unbound provider response: HTTP%d %s", w.Code, w.Body)
	}

	type pointerEnvelope struct {
		Value **string `json:"value"`
	}
	for _, body := range []string{`{`, `[]`} {
		if err := nativeSemanticMembers([]byte(body), reflect.TypeOf(pointerEnvelope{})); err == nil {
			t.Fatalf("invalid pointer envelope accepted: %s", body)
		}
	}
	if err := nativeSemanticMembers([]byte(`{"value":"ok"}`), reflect.TypeOf(pointerEnvelope{})); err != nil {
		t.Fatalf("valid pointer envelope rejected: %v", err)
	}
}
func TestNativeSemanticSchemaHTTPCurrentScopeAndUnavailable(t *testing.T) {
	shippingRealHTTPToken(t)
	url := "/?storage=firestore&spaceID=s&project=p&environment=demo&sourceId=shipping-working-copy"
	for _, tc := range []struct {
		name, url string
		auth      bool
		service   bool
		err       error
		want      int
	}{
		{"current", url, true, true, nil, 200}, {"unbound", url, true, false, nil, 503}, {"signed-out", url, false, true, nil, 401}, {"denied", url, true, true, facade4datatug.ErrDetectiveUnauthorized, 403}, {"unavailable", url, true, true, facade4datatug.ErrDetectiveUnavailable, 503},
		{"missing", "/?storage=firestore", true, true, nil, 400}, {"duplicate", url + "&project=p", true, true, nil, 400}, {"unknown", url + "&actor=forged", true, true, nil, 400}, {"malformed", url + ";", true, true, nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &nativeSemanticHTTPFixture{err: tc.err}
			options := NativeSemanticRouteOptions{}
			if tc.service {
				options.Service = f
			}
			r := httptest.NewRequest("GET", tc.url, nil)
			if tc.auth {
				r.Header.Set("Authorization", "Bearer verified")
			}
			w := httptest.NewRecorder()
			httpGetNativeSemanticSchema(options)(w, r)
			if w.Code != tc.want {
				t.Fatalf("HTTP%d %s", w.Code, w.Body)
			}
			if tc.want != 200 && strings.Contains(w.Body.String(), "protected-schema") {
				t.Fatal("schema error leaked")
			}
			if tc.want == 200 {
				var result models4datatug.NativeSemanticSchema
				if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.SchemaToken != "protected-schema" {
					t.Fatal("schema lost")
				}
			}
		})
	}
}
