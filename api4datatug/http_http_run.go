package api4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
)

// httpRunBodyLimit bounds the JSON envelope: the 256 KiB request body plus
// headers and JSON escaping overhead.
const httpRunBodyLimit = 2 * facade4datatug.HTTPRunMaxRequestBodyBytes

// HTTPRunService executes one proxied HTTP request.
type HTTPRunService interface {
	Run(context.Context, facade4datatug.HTTPRunRequest) (*facade4datatug.HTTPRunResponse, error)
}

// HTTPRunRouteOptions binds the HTTP run proxy. A nil Runner uses the
// production SSRF-guarded runner.
type HTTPRunRouteOptions struct {
	Runner HTTPRunService
}

// httpPostHTTPRun serves POST /v0/datatug/http/run for an authenticated
// Firebase user. It never logs, and never echoes, request headers or bodies.
func httpPostHTTPRun(options HTTPRunRouteOptions) http.HandlerFunc {
	runner := options.Runner
	if runner == nil {
		runner = facade4datatug.NewHTTPRunner(facade4datatug.HTTPRunPolicy{})
	}
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || contentType != "application/json" {
			httpRunError(w, http.StatusUnsupportedMediaType, "json_required", "Content-Type must be application/json.")
			return
		}
		ctx, err := verifyAuthenticatedRequest(w, r, verify.Request(verify.AuthenticationRequired(true), verify.MaximumContentLength(-1)))
		if err != nil {
			return
		}
		if _, err = verifiedFirebaseUID(ctx); err != nil {
			httpRunError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to run HTTP requests.")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, httpRunBodyLimit))
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				httpRunError(w, http.StatusRequestEntityTooLarge, "request_too_large", "The request is too large.")
			} else {
				httpRunError(w, http.StatusBadRequest, "invalid_http_run", "The request body could not be read.")
			}
			return
		}
		var request facade4datatug.HTTPRunRequest
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&request) != nil || ensureJSONEnd(decoder) != nil {
			httpRunError(w, http.StatusBadRequest, "invalid_http_run", "The request is not valid JSON of the expected shape.")
			return
		}
		result, err := runner.Run(ctx, request)
		switch {
		case err == nil:
			writeGitHubJSON(w, http.StatusOK, result)
		case isTemplateError(err):
			writeHTTPTemplateError(w, err)
		case errors.Is(err, facade4datatug.ErrHTTPRunInvalid):
			httpRunError(w, http.StatusBadRequest, "invalid_http_run", runErrorMessage(err, facade4datatug.ErrHTTPRunInvalid))
		case errors.Is(err, facade4datatug.ErrHTTPRunUpstream):
			httpRunError(w, http.StatusBadGateway, "http_run_upstream", runErrorMessage(err, facade4datatug.ErrHTTPRunUpstream))
		default:
			httpRunError(w, http.StatusServiceUnavailable, "unavailable", "The HTTP run service is unavailable.")
		}
	}
}

// runErrorMessage is the human message after the sentinel's prefix. Except for
// template errors (answered by writeHTTPTemplateError, which sanitises the
// caller-chosen names), the facade builds every message from fixed text.
func runErrorMessage(err, sentinel error) string {
	return strings.TrimPrefix(err.Error(), sentinel.Error()+": ")
}

func httpRunError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func isTemplateError(err error) bool {
	var te *facade4datatug.HTTPRunTemplateError
	return errors.As(err, &te)
}

// writeHTTPTemplateError answers a template failure with its structure, so the
// web app can write its own message: the template error code, and the
// parameter, position and header when they are plain.
func writeHTTPTemplateError(w http.ResponseWriter, err error) {
	var te *facade4datatug.HTTPRunTemplateError
	_ = errors.As(err, &te)
	code, parameter, position, header := te.Sanitised()
	body := map[string]string{
		"code":         "http_template",
		"message":      "The request template is not valid.",
		"templateCode": code,
	}
	for k, v := range map[string]string{"parameter": parameter, "position": position, "header": header} {
		if v != "" {
			body[k] = v
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": body})
}
