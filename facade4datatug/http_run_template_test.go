package facade4datatug

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
)

func params(p ...datatug.Parameter) *[]datatug.Parameter { return &p }

func TestHTTPRunner_TemplateMode(t *testing.T) {
	var hits atomic.Int32
	var gotURI, gotHeader, gotBody atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/private" {
			http.Redirect(w, r, "http://10.0.0.1/secret", http.StatusFound)
			return
		}
		b, _ := io.ReadAll(r.Body)
		gotURI.Store(r.RequestURI)
		gotHeader.Store(r.Header.Get("X-Ref"))
		gotBody.Store(string(b))
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	r := testRunner(HTTPRunPolicy{LookupIP: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.9.9.9")}, nil
	}})

	t.Run("substitutes URL, headers and JSON body on the server", func(t *testing.T) {
		resp, err := run(t, r, HTTPRunRequest{
			Method: "POST",
			URL:    srv.URL + "/v1/bookings/{id}?request_id={request_id}",
			Headers: []datatug.HTTPHeaderItem{
				{Name: "Content-Type", Value: "application/json"},
				{Name: "X-Ref", Value: "ref-{request_id}"},
			},
			Body: `{"ref":"{request_id}","qty":{qty}}`,
			Parameters: params(
				datatug.Parameter{ID: "id", Type: "string", Value: "a/b"},
				datatug.Parameter{ID: "request_id", Type: "string", Value: `r 1"`},
				datatug.Parameter{ID: "qty", Type: "integer", Value: float64(3)},
			),
		})
		if err != nil || resp.Status != 200 {
			t.Fatalf("run: %v %+v", err, resp)
		}
		if got := gotURI.Load(); got != "/v1/bookings/a%2Fb?request_id=r+1%22" {
			t.Errorf("uri %v", got)
		}
		if got := gotHeader.Load(); got != `ref-r 1"` {
			t.Errorf("header %v", got)
		}
		if got := gotBody.Load(); got != `{"ref":"r 1\"","qty":3}` {
			t.Errorf("body %v", got)
		}
	})

	t.Run("literal request without parameters sends braces as they are", func(t *testing.T) {
		if _, err := run(t, r, HTTPRunRequest{URL: srv.URL + "/lit?x={x}"}); err != nil {
			t.Fatal(err)
		}
		if got := gotURI.Load(); got != "/lit?x={x}" {
			t.Errorf("uri %v", got)
		}
	})

	t.Run("the SSRF guard evaluates the final URL", func(t *testing.T) {
		before := hits.Load()
		_, err := run(t, r, HTTPRunRequest{URL: srv.URL + "/{p}", Parameters: params(datatug.Parameter{ID: "p", Type: "string", Value: "private"})})
		_, literalErr := run(t, r, HTTPRunRequest{URL: srv.URL + "/private"})
		if !errors.Is(err, ErrHTTPRunInvalid) || !errors.Is(literalErr, ErrHTTPRunInvalid) || err.Error() != literalErr.Error() {
			t.Fatalf("template %v, literal %v", err, literalErr)
		}
		if hits.Load()-before != 2 {
			t.Fatalf("expected only the two first hops, got %d", hits.Load()-before)
		}
	})

	for name, req := range map[string]HTTPRunRequest{
		"host placeholder":    {URL: "http://{host}/", Parameters: params(datatug.Parameter{ID: "host", Type: "string", Value: "127.0.0.1"})},
		"missing value":       {URL: srv.URL + "/r?u={u}", Parameters: params()},
		"supplied but unused": {URL: srv.URL + "/r?u={u}", Parameters: params(datatug.Parameter{ID: "u", Type: "string", Value: "1"}, datatug.Parameter{ID: "v", Type: "string", Value: "2"})},
		"invalid type":        {URL: srv.URL + "/r?u={u}", Parameters: params(datatug.Parameter{ID: "u", Type: "uuid", Value: "1"})},
		"value not of type":   {URL: srv.URL + "/r?u={u}", Parameters: params(datatug.Parameter{ID: "u", Type: "integer", Value: "x"})},
		"header line break":   {URL: srv.URL + "/", Headers: []datatug.HTTPHeaderItem{{Name: "X-Ref", Value: "{v}"}}, Parameters: params(datatug.Parameter{ID: "v", Type: "string", Value: "a\r\nX-Evil: 1"})},
		"body over the limit": {Method: "POST", URL: srv.URL + "/", Body: strings.Repeat("{a}", 1000), Parameters: params(datatug.Parameter{ID: "a", Type: "string", Value: strings.Repeat("x", 300)})},
		"too many parameters": {URL: srv.URL + "/", Parameters: func() *[]datatug.Parameter { p := make([]datatug.Parameter, httpRunMaxParameters+1); return &p }()},
	} {
		t.Run(name+" is a 400 with no outbound request", func(t *testing.T) {
			before := hits.Load()
			_, err := run(t, r, req)
			if !errors.Is(err, ErrHTTPRunInvalid) {
				t.Fatalf("want invalid, got %v", err)
			}
			if strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "X-Evil") {
				t.Fatalf("error echoes a value: %v", err)
			}
			if hits.Load() != before {
				t.Fatal("an outbound request was made")
			}
		})
	}
}

func TestHTTPRunner_TemplateErrorIsStructured(t *testing.T) {
	r := testRunner(HTTPRunPolicy{})
	_, err := r.Run(context.Background(), HTTPRunRequest{
		URL:        "https://a.example/r",
		Headers:    []datatug.HTTPHeaderItem{{Name: "X-Ok", Value: "{p}"}},
		Parameters: params(datatug.Parameter{ID: "p", Type: "string", Value: "v"}, datatug.Parameter{ID: "<bad id>", Type: "string", Value: "v"}),
	})
	var te *HTTPRunTemplateError
	if !errors.Is(err, ErrHTTPRunInvalid) || !errors.As(err, &te) {
		t.Fatalf("want a structured invalid-run error, got %v", err)
	}
	code, parameter, _, header := te.Sanitised()
	if code != "invalid-declaration" || parameter != "" || header != "" {
		t.Errorf("sanitised %q %q %q", code, parameter, header)
	}
	if strings.Contains(err.Error(), "bad id") {
		t.Errorf("error text echoes the id: %v", err)
	}
	te2 := &HTTPRunTemplateError{Template: &datatug.HTTPTemplateError{Code: datatug.HTTPErrCredential, Parameter: "token", Header: "Authorization", Position: datatug.HTTPPositionHeader}}
	if _, p, pos, h := te2.Sanitised(); p != "token" || h != "Authorization" || pos != "header" {
		t.Errorf("plain names must pass: %q %q %q", p, pos, h)
	}
}
