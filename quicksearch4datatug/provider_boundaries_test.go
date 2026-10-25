package quicksearch4datatug

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("broken-body") }
func (failingBody) Close() error             { return nil }
func testTypesenseResponse(t *testing.T, fn roundTripFunc) *Typesense {
	t.Helper()
	p, e := NewTypesense(TypesenseOptions{Origin: "https://engine.test/prefix", APIKey: "scoped", CollectionPrefix: "datatug_project_", CredentialGeneration: "g1", HTTPClient: &http.Client{Transport: fn}})
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func TestQuickSearchProviderTransportAndResponseBoundaries(t *testing.T) {
	ctx := context.Background()
	collection := strings.Repeat("a", 64) + "_" + strings.Repeat("b", 32)
	p, _ := NewTypesense(TypesenseOptions{Origin: "https://engine.test", APIKey: "key", CollectionPrefix: "datatug_project_"})
	if p.CredentialGeneration() != "" || p.client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirect policy")
	}
	if _, e := p.Read(ctx, "other"); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if e := p.Delete(ctx, "other"); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if e := p.Replace(ctx, "other", nil); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	if e := p.Replace(ctx, collection, make([]ProviderDocument, MaxDocuments+1)); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	for _, code := range []int{200, 404, 500} {
		p = testTypesenseResponse(t, func(*http.Request) (*http.Response, error) { return response(code, "{}"), nil })
		e := p.Delete(ctx, collection)
		if (e == nil) != (code != 500) {
			t.Fatal(code, e)
		}
	}
	for _, body := range []string{"broken", `{"id":"a","key":"b"}`, `{"id":"a","key":"a","objectId":"x","sql":"secret"}`, strings.Repeat("x", 65<<10)} {
		p = testTypesenseResponse(t, func(*http.Request) (*http.Response, error) { return response(200, body), nil })
		if _, e := p.Read(ctx, collection); !errors.Is(e, ErrProvider) {
			t.Fatal(body[:min(30, len(body))], e)
		}
	}
	p = testTypesenseResponse(t, func(*http.Request) (*http.Response, error) { return response(503, "secret"), nil })
	if _, e := p.Read(ctx, collection); e != ErrProvider {
		t.Fatal(e)
	}
	if e := p.Replace(ctx, collection, nil); e != ErrProvider {
		t.Fatal(e)
	}
	p = testTypesenseResponse(t, func(*http.Request) (*http.Response, error) { return nil, errors.New("network-secret") })
	if e := p.Replace(ctx, collection, nil); e != ErrProviderUnknown {
		t.Fatal(e)
	}
	if e := p.Delete(ctx, collection); e != ErrProvider {
		t.Fatal(e)
	}
	p = testTypesenseResponse(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: failingBody{}}, nil
	})
	if _, _, e := p.request(ctx, "GET", "/collections", nil); e != ErrProviderUnknown {
		t.Fatal(e)
	}
	p.origin = "://invalid"
	if _, _, e := p.request(ctx, "GET", "/collections", nil); e != ErrProvider {
		t.Fatal(e)
	}
	ctx = context.WithValue(ctx, writerFenceKey{}, func() error { return ErrConflict })
	if _, _, e := p.request(ctx, "GET", "/collections", nil); e != ErrConflict {
		t.Fatal(e)
	}
}
func TestQuickSearchProviderImportsRequireEveryCompletedRow(t *testing.T) {
	ctx := context.Background()
	collection := strings.Repeat("a", 64) + "_" + strings.Repeat("b", 32)
	for _, body := range []string{"", `{"success":true}` + "\n" + `{"success":true}`, strings.Repeat("x", 65<<10)} {
		calls := 0
		p := testTypesenseResponse(t, func(*http.Request) (*http.Response, error) {
			calls++
			if calls == 1 {
				return response(201, "{}"), nil
			}
			return response(200, body), nil
		})
		if e := p.Replace(ctx, collection, []ProviderDocument{{Document: snapshot("Customers").Documents[0]}}); e != ErrProvider {
			t.Fatal(e)
		}
	}
	p := testTypesenseResponse(t, func(*http.Request) (*http.Response, error) { return response(201, "{}"), nil })
	if e := p.Replace(ctx, collection, nil); e != nil {
		t.Fatal(e)
	}
	calls := 0
	p = testTypesenseResponse(t, func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return response(201, "{}"), nil
		}
		return nil, errors.New("late provider")
	})
	if e := p.Replace(ctx, collection, []ProviderDocument{{Document: snapshot("Customers").Documents[0]}}); e != ErrProviderUnknown {
		t.Fatal(e)
	}
	calls = 0
	p = testTypesenseResponse(t, func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return response(201, "{}"), nil
		}
		return response(503, "{}"), nil
	})
	if e := p.Replace(ctx, collection, []ProviderDocument{{Document: snapshot("Customers").Documents[0]}}); e != ErrProvider {
		t.Fatal(e)
	}
}
func TestQuickSearchProviderRejectsUnboundedExport(t *testing.T) {
	p := testTypesenseResponse(t, func(*http.Request) (*http.Response, error) {
		return response(200, strings.Repeat(`{"id":"a","key":"a","objectId":"x"}`+"\n", MaxDocuments+1)), nil
	})
	if _, e := p.Read(context.Background(), strings.Repeat("a", 64)+"_"+strings.Repeat("b", 32)); e != ErrProvider {
		t.Fatal(e)
	}
}
