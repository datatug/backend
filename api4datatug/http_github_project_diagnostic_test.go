package api4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type githubDiagnosticFailWriter struct{}

func (githubDiagnosticFailWriter) Write([]byte) (int, error) { return 0, errors.New("sink failed") }

type githubDiagnosticCycle struct{}

func (*githubDiagnosticCycle) Error() string   { panic("must not inspect arbitrary message") }
func (e *githubDiagnosticCycle) Unwrap() error { return e }

func TestGitHubProjectCreateDiagnosticPreservesPublicClassificationAndRedactsCauses(t *testing.T) {
	previousVerify, previousWriter := verifyAuthenticatedRequestAndDecodeBody, githubProjectDiagnosticWriter
	t.Cleanup(func() {
		verifyAuthenticatedRequestAndDecodeBody = previousVerify
		githubProjectDiagnosticWriter = previousWriter
	})
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		return githubTestUserContext(r), nil
	}
	t.Setenv("GOOGLE_CLOUD_PROJECT", "sneat-eur3-1")
	secret := "SEED-secret-private-billing"
	transport := &url.Error{Op: "Post", URL: "https://user:" + secret + "@private.example/?token=" + secret, Err: context.DeadlineExceeded}
	for _, test := range []struct {
		name           string
		cause          error
		classification error
		want           int
		code           string
	}{
		{"uncertain keeps precedence over conflict", facade4datatug.ErrGitHubProjectConflict, facade4datatug.ErrGitHubOutcomeUncertain, 409, "outcome_uncertain"},
		{"uncertain keeps precedence over invalid", facade4datatug.ErrGitHubProjectInvalid, facade4datatug.ErrGitHubOutcomeUncertain, 409, "outcome_uncertain"},
		{"source invalid keeps precedence over quota", facade4datatug.ErrProtectedProjectQuota, facade4datatug.ErrGitHubProjectInvalid, 400, "invalid"},
		{"unauthorized keeps precedence", facade4datatug.ErrGitHubProjectInvalid, facade4datatug.ErrSharedProjectUnauthorized, 403, "unauthorized"},
		{"evidence unavailable is retryable and distinct", githubauth4datatug.ErrGitHubRepositoryDenied, contract4paymentus.ErrCurrentSpaceServiceUnavailable, 503, "service_evidence_unavailable"},
		{"classified GitHub failure stays GitHub unavailable", contract4paymentus.ErrCurrentSpaceServiceUnavailable, githubstore4datatug.ErrGitHubCreateProof, 503, "github_unavailable"},
		{"conflict keeps precedence over evidence", contract4paymentus.ErrCurrentSpaceServiceUnavailable, facade4datatug.ErrGitHubProjectConflict, 409, "conflict"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var logs bytes.Buffer
			githubProjectDiagnosticWriter = &logs
			original := errors.Join(test.cause, contract4paymentus.ErrCurrentSpaceServiceUnavailable, &contract4paymentus.CurrentSpaceEvidenceError{Stage: "legacy_refresh", Reason: "provider"}, &contract4paymentus.CurrentEvidenceReadError{Stage: "subscription", Reason: "http_status", HTTPStatus: 429}, transport, status.Error(codes.PermissionDenied, secret), errors.New(secret), &json.SyntaxError{Offset: 47})
			failure := facade4datatug.WrapGitHubProjectCreateError("reservation", facade4datatug.ClassifyGitHubProjectCreateError("current_service", test.classification, original))
			if !errors.Is(failure, original) || !errors.Is(failure, test.cause) {
				t.Fatal("original chain discarded")
			}
			var retained *url.Error
			if !errors.As(failure, &retained) || retained != transport {
				t.Fatal("transport cause discarded")
			}
			options, _, service := routeOptions(t, githubauth4datatug.RepositoryWrite)
			service.errorCreate = failure
			options.AuthorizeRepository = func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error) {
				return &routeCreateRepo{}, nil
			}
			request := httptest.NewRequest(http.MethodPost, "/?store=github.com", strings.NewReader(`{}`))
			request.Header.Set("X-Cloud-Trace-Context", "44e17899ee58351cf053e27b0869ec0b/123;o=1")
			response := httptest.NewRecorder()
			httpPostCreateGitHubProject(options)(response, request)
			if response.Code != test.want || !strings.Contains(response.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			if response.Header().Get("X-DataTug-Correlation-ID") != "44e17899ee58351cf053e27b0869ec0b" {
				t.Fatal("missing correlation")
			}
			if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), "private.example") || strings.Contains(logs.String(), "token=") || strings.Contains(response.Body.String(), "reservation") {
				t.Fatalf("sensitive detail leaked: %s", logs.String())
			}
			var record githubProjectDiagnostic
			decoder := json.NewDecoder(&logs)
			if err := decoder.Decode(&record); err != nil {
				t.Fatal(err)
			}
			if decoder.Decode(new(any)) != io.EOF {
				t.Fatal("must emit one terminal record")
			}
			found := map[string]bool{}
			for _, c := range record.Causes {
				found[c.Reason] = true
				found[c.Stage] = true
				found[c.GRPCCode] = true
				if c.Operation == "post" && c.Timeout {
					found["transport"] = true
				}
				if c.JSONOffset == 47 {
					found["json"] = true
				}
			}
			for _, key := range []string{"reservation", "current_service", "PermissionDenied", "transport", "deadline_exceeded", "redacted", "json", "legacy_refresh", "provider", "subscription", "http_status"} {
				if !found[key] {
					t.Fatalf("missing useful safe cause %s: %+v", key, record)
				}
			}
			if record.Trace != "projects/sneat-eur3-1/traces/44e17899ee58351cf053e27b0869ec0b" {
				t.Fatalf("trace missing %+v", record)
			}
		})
	}
}

func TestGitHubProjectDiagnosticBoundsAndSinkFailure(t *testing.T) {
	previous := githubProjectDiagnosticWriter
	t.Cleanup(func() { githubProjectDiagnosticWriter = previous })
	t.Setenv("GOOGLE_CLOUD_PROJECT", "unsafe/project?secret")
	var logs bytes.Buffer
	githubProjectDiagnosticWriter = &logs
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set("X-Cloud-Trace-Context", "bad-token\nsecret")
	w := httptest.NewRecorder()
	reportGitHubProjectCreateError(w, r, "private secret stage", 503, "github_unavailable", &githubDiagnosticCycle{})
	var record githubProjectDiagnostic
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if !record.Truncated || len(record.Causes) != 24 || record.Stage != "unclassified" || record.Trace != "" || record.CorrelationID == "" {
		t.Fatalf("bad bounded record: %+v", record)
	}
	logs.Reset()
	many := make([]error, 30)
	for i := range many {
		many[i] = errors.New("private")
	}
	reportGitHubProjectCreateError(w, r, "create", 503, "github_unavailable", errors.Join(many...))
	if !strings.Contains(logs.String(), `"truncated":true`) {
		t.Fatal("wide join unbounded")
	}
	for _, reason := range []struct {
		err  error
		want string
	}{
		{context.Canceled, "context_canceled"}, {io.EOF, "eof"}, {io.ErrUnexpectedEOF, "unexpected_eof"},
		{errors.New("account reconciliation superseded"), "account_reconciliation_stale"},
		{errors.New("account subscription has no proved paid service"), "paid_service_unproved"},
		{errors.New("subscriptions: current Space service owner not established"), "service_owner_unproved"},
	} {
		if got := githubProjectSafeCause(reason.err).Reason; got != reason.want {
			t.Fatalf("reason=%q want=%q", got, reason.want)
		}
	}
	if got := githubProjectSafeCause(&json.UnmarshalTypeError{Offset: 9}); got.JSONOffset != 9 || got.Reason != "json_type" {
		t.Fatal(got)
	}
	if got := githubProjectSafeCause(&url.Error{Op: "private token", Err: errors.New("private")}); got.Operation != "request" {
		t.Fatal(got)
	}
	githubProjectDiagnosticWriter = githubDiagnosticFailWriter{}
	// Sink failure does not touch the native response body or status.
	reportGitHubProjectCreateError(w, r, "create", 503, "github_unavailable", fmt.Errorf("private: %w", context.Canceled))
	sharedProjectError(w, 503, "github_unavailable")
	if w.Code != 503 || !strings.Contains(w.Body.String(), "github_unavailable") {
		t.Fatalf("sink changed response: %d %s", w.Code, w.Body.String())
	}
}

func TestGitHubProjectDiagnosticKnownReasonsAndProviderStatus(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{facade4datatug.ErrGitHubSourceTooLarge, "source_too_large"},
		{githubstore4datatug.ErrGitHubCreateProof, "github_create_proof_unavailable"},
		{githubstore4datatug.ErrInvalidProjectSnapshot, "invalid_source_snapshot"},
		{facade4datatug.ErrSharedProjectConflict, "shared_project_conflict"},
		{facade4datatug.ErrSharedProjectUnavailable, "project_unavailable"},
		{facade4datatug.ErrBusinessServiceUnproved, "business_service_unproved"},
		{facade4datatug.ErrBusinessServiceEnded, "business_service_ended"},
		{contract4paymentus.ErrCurrentSpaceServiceUnavailable, "service_evidence_unavailable"},
		{githubauth4datatug.ErrGitHubPermissionDenied, "permission_denied"},
		{githubauth4datatug.ErrGitHubRepositoryDenied, "repository_denied"},
		{githubauth4datatug.ErrGitHubActorMismatch, "actor_mismatch"},
		{githubauth4datatug.ErrGitHubScopesDenied, "scopes_denied"},
		{githubauth4datatug.ErrCredentialMissing, "credential_missing"},
		{githubauth4datatug.ErrReauthorizationRequired, "reauthorization_required"},
		{errors.New("GitHub request could not be created"), "github_request_invalid"},
		{errors.New("GitHub authorization check failed"), "github_transport_failed"},
		{errors.New("GitHub authorization check was denied"), "github_status_denied"},
		{errors.New("GitHub authorization response was invalid"), "github_response_invalid"},
		{gzip.ErrHeader, "gzip_header"}, {gzip.ErrChecksum, "gzip_checksum"}, {tar.ErrHeader, "tar_header"},
	} {
		if got := githubProjectSafeCause(tc.err).Reason; got != tc.reason {
			t.Fatalf("reason=%q want=%q", got, tc.reason)
		}
	}
	for _, code := range []int{429, 0, 999} {
		got := githubProjectSafeCause(&githubauth4datatug.RequestFailure{Stage: "github_status", Status: code, Cause: errors.New("private")})
		if got.Stage != "github_status" || (code == 429 && got.HTTPStatus != 429) || (code != 429 && got.HTTPStatus != 0) {
			t.Fatal(got)
		}
	}
	prior := githubProjectDiagnosticWriter
	t.Cleanup(func() { githubProjectDiagnosticWriter = prior })
	var logs bytes.Buffer
	githubProjectDiagnosticWriter = &logs
	reportGitHubProjectCreateError(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), "create", 503, "github_unavailable", nil)
	if !strings.Contains(logs.String(), `"causes":null`) {
		t.Fatal("nil error produced invented causes")
	}
}

type diagnosticRoundTripper func(*http.Request) (*http.Response, error)

func (f diagnosticRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type diagnosticHeadService struct{ routeService }

func (s *diagnosticHeadService) CreateGitHubProject(ctx context.Context, _ facade4datatug.GitHubProjectCreateCommand, repo facade4datatug.GitHubCreateRepository) (facade4datatug.GitHubProjectCreateResult, error) {
	_, err := repo.CurrentHead(ctx, "main")
	return facade4datatug.GitHubProjectCreateResult{}, facade4datatug.WrapGitHubProjectCreateError("destination_head", err)
}

func TestActualCreateRepositoryHTTPStatusReachesTerminalDiagnostic(t *testing.T) {
	priorTransport, priorDecode, priorWriter := http.DefaultTransport, verifyAuthenticatedRequestAndDecodeBody, githubProjectDiagnosticWriter
	t.Cleanup(func() {
		http.DefaultTransport = priorTransport
		verifyAuthenticatedRequestAndDecodeBody = priorDecode
		githubProjectDiagnosticWriter = priorWriter
	})
	var logs bytes.Buffer
	githubProjectDiagnosticWriter = &logs
	verifyAuthenticatedRequestAndDecodeBody = func(_ http.ResponseWriter, r *http.Request, _ verify.RequestOptions, _ facade.Request) (facade.ContextWithUser, error) {
		return githubTestUserContext(r), nil
	}
	calls := 0
	http.DefaultTransport = diagnosticRoundTripper(func(r *http.Request) (*http.Response, error) {
		body := ""
		code := 200
		switch r.URL.Host + r.URL.Path {
		case "github.com/login/oauth/access_token":
			body = `{"access_token":"synthetic-test-token","token_type":"bearer"}`
		case "api.github.com/user":
			body = `{"id":17,"login":"owner"}`
		case "api.github.com/repos/owner/repo":
			body = `{"id":91,"node_id":"R_test","owner":{"login":"owner"},"name":"repo","full_name":"owner/repo","default_branch":"main","permissions":{"pull":true,"push":true}}`
		case "api.github.com/repos/owner/repo/git/ref/heads/main":
			calls++
			code = 429
			body = `{"message":"private-provider-body-token"}`
		default:
			t.Fatalf("unexpected offline request: %s", r.URL.Host+r.URL.Path)
		}
		h := make(http.Header)
		h.Set("X-OAuth-Scopes", "repo, workflow")
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: h, Request: r}, nil
	})
	provider, err := githubauth4datatug.NewOAuthAppProvider(sneatcoretesting.NewMemoryDB(), githubauth4datatug.GitHubOAuthAppConfig{ClientID: "synthetic-client", ClientSecret: "synthetic-secret", CallbackURL: "https://datatug.app/github/callback"}, bytes.Repeat([]byte{7}, 32), githubauth4datatug.ProviderOptions{})
	if err != nil {
		t.Fatal(err)
	}
	authorization, err := provider.BeginAuthorization(context.Background(), "firebase-actor")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(authorization)
	if err != nil {
		t.Fatal(err)
	}
	if err = provider.CompleteAuthorization(context.Background(), "firebase-actor", parsed.Query().Get("state"), "synthetic-code"); err != nil {
		t.Fatal(err)
	}
	repo, err := githubstore4datatug.AuthorizeCreateRepository(context.Background(), provider, "firebase-actor", 91, "owner", "repo")
	if err != nil {
		t.Fatal(err)
	}
	options := GitHubProjectRouteOptions{serviceOverride: &diagnosticHeadService{}, AuthorizeRepository: func(context.Context, string, int64, string, string) (facade4datatug.GitHubCreateRepository, error) {
		return repo, nil
	}}
	response := httptest.NewRecorder()
	httpPostCreateGitHubProject(options)(response, httptest.NewRequest(http.MethodPost, "/?store=github.com", strings.NewReader(`{}`)))
	if calls != 1 || response.Code != 503 || !strings.Contains(response.Body.String(), `"code":"github_unavailable"`) {
		t.Fatalf("actual adapter response=%d calls=%d body=%s", response.Code, calls, response.Body.String())
	}
	var entry githubProjectDiagnostic
	if err = json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	stages := map[string]bool{}
	foundStatus := false
	for _, cause := range entry.Causes {
		stages[cause.Stage] = true
		if cause.HTTPStatus == 429 {
			foundStatus = true
		}
	}
	if !stages["destination_head"] || !stages["destination_ref"] || !stages["github_status"] || !foundStatus || strings.Contains(logs.String(), "private-provider-body-token") {
		t.Fatalf("actual typedcause missing/leaked: %s", logs.String())
	}
}

func TestGitHubProjectDiagnosticEvidenceEnumsAreExplicitlyAllowlisted(t *testing.T) {
	for _, stage := range []string{"current_read", "legacy_refresh", "account_expiry_recovery"} {
		for _, reason := range []string{"configuration", "clock", "namespace", "owner", "first_proof", "first_source", "first_ticket", "proof", "resolution", "epochs", "source", "ticket", "pending", "refresh_fact", "freshness", "test_clock", "capture", "provider", "normalization", "write", "conflict"} {
			err := &contract4paymentus.CurrentSpaceEvidenceError{Stage: contract4paymentus.CurrentSpaceEvidenceStage(stage), Reason: contract4paymentus.CurrentSpaceEvidenceReason(reason)}
			got := githubProjectSafeCause(err)
			if got.Stage != stage || got.Reason != reason {
				t.Fatalf("safe metadata missing: %+v", got)
			}
		}
	}
	for _, stage := range []string{"request", "account", "subscription", "customer", "test_clock", "price", "invoices", "payment", "charge", "associations", "refunds", "disputes"} {
		for _, reason := range []string{"shape", "read", "request", "transport", "http_status", "decode"} {
			got := githubProjectSafeCause(&contract4paymentus.CurrentEvidenceReadError{Stage: contract4paymentus.CurrentEvidenceReadStage(stage), Reason: contract4paymentus.CurrentEvidenceReadReason(reason)})
			if got.Stage != stage || got.Reason != reason {
				t.Fatalf("safe provider metadata missing: %+v", got)
			}
		}
	}
	for _, code := range []int{-1, 0, 99, 100, 429, 599, 600} {
		got := githubProjectSafeCause(&contract4paymentus.CurrentEvidenceReadError{HTTPStatus: code})
		want := 0
		if code >= 100 && code <= 599 {
			want = code
		}
		if got.HTTPStatus != want {
			t.Fatalf("status %d became %d", code, got.HTTPStatus)
		}
	}
	previous := githubProjectDiagnosticWriter
	t.Cleanup(func() { githubProjectDiagnosticWriter = previous })
	var logs bytes.Buffer
	githubProjectDiagnosticWriter = &logs
	secret := "https://private.example/account?token=SEED_SECRET"
	space := &contract4paymentus.CurrentSpaceEvidenceError{Stage: contract4paymentus.CurrentSpaceEvidenceStage(secret), Reason: contract4paymentus.CurrentSpaceEvidenceReason(secret)}
	provider := &contract4paymentus.CurrentEvidenceReadError{Stage: contract4paymentus.CurrentEvidenceReadStage(secret), Reason: contract4paymentus.CurrentEvidenceReadReason(secret), HTTPStatus: 999}
	failure := errors.Join(contract4paymentus.ErrCurrentSpaceServiceUnavailable, space, provider, &githubDiagnosticCycle{})
	reportGitHubProjectCreateError(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil), "service_evidence", 503, "github_unavailable", failure)
	if strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), "SEED_SECRET") {
		t.Fatal("untrusted evidence metadata leaked")
	}
	var record githubProjectDiagnostic
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	evidenceTypes := make(map[string]bool)
	for _, c := range record.Causes {
		if c.Type == "*subscriptions.CurrentSpaceEvidenceError" || c.Type == "*stripeplumbing.CurrentEvidenceReadError" {
			evidenceTypes[c.Type] = true
			if c.Stage != "unclassified" || c.Reason != "redacted" || c.HTTPStatus != 0 {
				t.Fatalf("untrusted metadata accepted: %+v", c)
			}
		}
	}
	if len(evidenceTypes) != 2 {
		t.Fatalf("both concrete evidence causes must be observed: %v", evidenceTypes)
	}
	var retained *contract4paymentus.CurrentEvidenceReadError
	if !errors.Is(failure, contract4paymentus.ErrCurrentSpaceServiceUnavailable) || !errors.As(failure, &retained) || retained != provider {
		t.Fatal("diagnostics changed original error chain")
	}
}
