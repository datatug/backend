package api4datatug

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

type NativeSemanticRouteService interface {
	ApplicableNativeSemantic(context.Context, string, models4datatug.NativeSemanticSelectionRequest) (models4datatug.NativeSemanticApplicable, error)
	ReadNativeSemanticSchema(context.Context, string, string, string, string, string) (models4datatug.NativeSemanticSchema, error)
	BrowseNativeSemantic(context.Context, string, models4datatug.NativeSemanticBrowseRequest) (models4datatug.NativeSemanticRows, error)
	ResolveNativeSemantic(context.Context, string, models4datatug.NativeSemanticSelectionRequest) (models4datatug.NativeSemanticResolution, error)
	RelatedNativeSemantic(context.Context, string, models4datatug.NativeSemanticSelectionRequest) (models4datatug.NativeSemanticRelated, error)
	ReadNativeSemanticRelated(context.Context, string, models4datatug.NativeSemanticRelatedReadRequest) (models4datatug.NativeSemanticRows, error)
	AddNativeSemanticMapping(context.Context, string, models4datatug.NativeSemanticMappingRequest) (dto.SaveEntityResponse, error)
}

// NativeSemanticRouteOptions requires explicit host wiring. Source names grant nothing.
type NativeSemanticRouteOptions struct{ Service NativeSemanticRouteService }

func httpGetNativeSemanticSchema(options NativeSemanticRouteOptions) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(q) != 5 || q.Get("storage") != "firestore" || r.ContentLength != 0 {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		for _, key := range []string{"storage", "spaceID", "project", "sourceId", "environment"} {
			if len(q[key]) != 1 || q.Get(key) == "" {
				detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
				return
			}
		}
		ctx, ok := assetVerifiedActor(w, r, verify.NoContentAuthRequired)
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		out, err := options.Service.ReadNativeSemanticSchema(ctx, actor, q.Get("spaceID"), q.Get("project"), q.Get("environment"), q.Get("sourceId"))
		if err != nil {
			assetHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}
func nativeSemanticPost[T any, R any](options NativeSemanticRouteOptions, work func(NativeSemanticRouteService, context.Context, string, T) (R, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if options.Service == nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnavailable)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || r.URL.RawQuery != "" {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		ctx, ok := assetVerifiedActor(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(16384)))
		if !ok {
			return
		}
		actor, err := verifiedFirebaseUID(ctx)
		if err != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveUnauthorized)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16384))
		var request T
		if err != nil || strictNativeSemanticBody(body, &request) != nil {
			detectiveHTTPError(w, facade4datatug.ErrDetectiveInvalid)
			return
		}
		out, err := work(options.Service, ctx, actor, request)
		if err != nil {
			assetHTTPError(w, err)
			return
		}
		writeGitHubJSON(w, http.StatusOK, out)
	}
}

// Exact canonical names at every typed object; DecodeStrict alone permits Go's
// case-insensitive aliases. Unique-member walking also rejects semantic duplicates.
func strictNativeSemanticBody(body []byte, out any) error {
	if validateUniqueJSONMembers(body) != nil || nativeSemanticMembers(body, reflect.TypeOf(out).Elem()) != nil {
		return facade4datatug.ErrDetectiveInvalid
	}
	return apicontract.DecodeStrict(body, out)
}

type nativeSemanticField struct {
	typ      reflect.Type
	optional bool
}

func nativeSemanticFields(t reflect.Type, fields map[string]nativeSemanticField) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous {
			nativeSemanticFields(f.Type, fields)
			continue
		}
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			fields[name] = nativeSemanticField{typ: f.Type, optional: strings.Contains(f.Tag.Get("json"), ",omitempty")}
		}
	}
}
func nativeSemanticMembers(body []byte, t reflect.Type) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		var members map[string]json.RawMessage
		if json.Unmarshal(body, &members) != nil || members == nil {
			return facade4datatug.ErrDetectiveInvalid
		}
		fields := map[string]nativeSemanticField{}
		nativeSemanticFields(t, fields)
		for name, field := range fields {
			if _, ok := members[name]; !ok && !field.optional {
				return facade4datatug.ErrDetectiveInvalid
			}
		}
		for name, raw := range members {
			field, ok := fields[name]
			if !ok || nativeSemanticMembers(raw, field.typ) != nil {
				return facade4datatug.ErrDetectiveInvalid
			}
		}
	case reflect.Slice:
		var values []json.RawMessage
		if json.Unmarshal(body, &values) != nil || values == nil {
			return facade4datatug.ErrDetectiveInvalid
		}
		for _, raw := range values {
			if nativeSemanticMembers(raw, t.Elem()) != nil {
				return facade4datatug.ErrDetectiveInvalid
			}
		}
	default:
		if strings.TrimSpace(string(body)) == "null" {
			return facade4datatug.ErrDetectiveInvalid
		}
	}
	return nil
}
func registerNativeSemanticRoutes(handle func(string, string, http.HandlerFunc), options NativeSemanticRouteOptions) {
	handle(http.MethodPost, "/v0/datatug/semantic/applicable", nativeSemanticPost(options, NativeSemanticRouteService.ApplicableNativeSemantic))
	handle(http.MethodGet, "/v0/datatug/semantic/schema", httpGetNativeSemanticSchema(options))
	handle(http.MethodPost, "/v0/datatug/semantic/browse", nativeSemanticPost(options, NativeSemanticRouteService.BrowseNativeSemantic))
	handle(http.MethodPost, "/v0/datatug/semantic/resolve", nativeSemanticPost(options, NativeSemanticRouteService.ResolveNativeSemantic))
	handle(http.MethodPost, "/v0/datatug/semantic/related", nativeSemanticPost(options, NativeSemanticRouteService.RelatedNativeSemantic))
	handle(http.MethodPost, "/v0/datatug/semantic/related/read", nativeSemanticPost(options, NativeSemanticRouteService.ReadNativeSemanticRelated))
	handle(http.MethodPost, "/v0/datatug/semantic/mappings/add", nativeSemanticPost(options, NativeSemanticRouteService.AddNativeSemanticMapping))
}
