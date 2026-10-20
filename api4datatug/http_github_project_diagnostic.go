package api4datatug

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/backend/githubstore4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"google.golang.org/grpc/status"
)

// One JSON stderr record uses Cloud Run's existing structured-log ingestion.
// logus' current Cloud handler drops Payload/context; no host change is needed.
var githubProjectDiagnosticWriter io.Writer = os.Stderr
var githubProjectTrace = regexp.MustCompile(`^([a-fA-F0-9]{32})(/[0-9]{1,20})?(;o=[01])?$`)
var githubProjectLogProject = regexp.MustCompile(`^[a-z][a-z0-9-]{4,61}[a-z0-9]$`)

type githubProjectCause struct {
	Type       string `json:"type"`
	Reason     string `json:"reason,omitempty"`
	Stage      string `json:"stage,omitempty"`
	HTTPStatus int    `json:"http_status,omitempty"`
	GRPCCode   string `json:"grpc_code,omitempty"`
	Operation  string `json:"operation,omitempty"`
	Timeout    bool   `json:"timeout,omitempty"`
	JSONOffset int64  `json:"json_offset,omitempty"`
}

type githubProjectDiagnostic struct {
	Severity      string               `json:"severity"`
	Event         string               `json:"event"`
	CorrelationID string               `json:"correlation_id"`
	Trace         string               `json:"logging.googleapis.com/trace,omitempty"`
	Stage         string               `json:"stage"`
	Code          string               `json:"code"`
	Status        int                  `json:"status"`
	Causes        []githubProjectCause `json:"causes"`
	Truncated     bool                 `json:"truncated,omitempty"`
}

func githubProjectStage(value string) string {
	switch value {
	case "evidence_authority", "service_evidence", "configuration", "authentication", "repository_authorization", "workflow_preflight", "workflow_authorization", "create", "operation_read", "destination_head", "destination_folder", "service_binding", "quota_prepare", "prepare_authority", "source_read", "source_preflight", "reservation", "current_service", "source_materialize", "setup_pull_request", "setup_validation", "setup_record", "commit_lookup", "commit_head", "commit_recovery", "commit_validation", "finalize", "public_source_read", "source_membership", "source_authorization", "source_snapshot", "source_files", "authority_prepare", "authority_apply", "provider_actor", "provider_repository", "provider_installation", "provider_scopes", "github_request", "github_transport", "github_status", "github_decode", "github_trailing_data", "public_source_http", "public_source_body", "public_source_gzip", "public_source_archive", "public_source_entry", "destination_ref", "destination_commit", "destination_tree", "destination_verify", "setup_read_commit", "setup_read_tree", "setup_recovery", "snapshot_ref", "snapshot_commit", "snapshot_tree", "snapshot_blob":
		return value
	default:
		return "unclassified"
	}
}

// This finite message allowlist is diagnostic-only. It never grants authority,
// changes a status, or emits arbitrary error text. The original errors remain
// intact for errors.Is/As even when an unknown message must be redacted.
func githubProjectFixedReason(value string) string {
	switch value {
	case "account reconciliation superseded":
		return "account_reconciliation_stale"
	case "account subscription has no proved paid service":
		return "paid_service_unproved"
	case "subscriptions: current Space service owner not established":
		return "service_owner_unproved"
	case "GitHub request could not be created":
		return "github_request_invalid"
	case "GitHub authorization check failed":
		return "github_transport_failed"
	case "GitHub authorization check was denied":
		return "github_status_denied"
	case "GitHub authorization response was invalid":
		return "github_response_invalid"
	default:
		return "redacted"
	}
}

func githubProjectSafeCause(err error) githubProjectCause {
	c := githubProjectCause{Type: fmt.Sprintf("%T", err)}
	switch err {
	case context.Canceled:
		c.Reason = "context_canceled"
	case context.DeadlineExceeded:
		c.Reason = "deadline_exceeded"
	case gzip.ErrHeader:
		c.Reason = "gzip_header"
	case gzip.ErrChecksum:
		c.Reason = "gzip_checksum"
	case tar.ErrHeader:
		c.Reason = "tar_header"
	case io.EOF:
		c.Reason = "eof"
	case io.ErrUnexpectedEOF:
		c.Reason = "unexpected_eof"
	case githubstore4datatug.ErrGitHubCreateProof:
		c.Reason = "github_create_proof_unavailable"
	case githubstore4datatug.ErrInvalidProjectSnapshot:
		c.Reason = "invalid_source_snapshot"
	case facade4datatug.ErrGitHubOutcomeUncertain:
		c.Reason = "outcome_uncertain"
	case facade4datatug.ErrGitHubProjectInvalid:
		c.Reason = "invalid_project"
	case facade4datatug.ErrGitHubSourceTooLarge:
		c.Reason = "source_too_large"
	case facade4datatug.ErrGitHubProjectConflict:
		c.Reason = "project_conflict"
	case facade4datatug.ErrSharedProjectConflict:
		c.Reason = "shared_project_conflict"
	case facade4datatug.ErrSharedProjectUnauthorized:
		c.Reason = "project_unauthorized"
	case facade4datatug.ErrSharedProjectUnavailable:
		c.Reason = "project_unavailable"
	case facade4datatug.ErrBusinessServiceUnproved:
		c.Reason = "business_service_unproved"
	case facade4datatug.ErrBusinessServiceEnded:
		c.Reason = "business_service_ended"
	case contract4paymentus.ErrCurrentSpaceServiceUnavailable:
		c.Reason = "service_evidence_unavailable"
	case githubauth4datatug.ErrGitHubRepositoryDenied:
		c.Reason = "repository_denied"
	case githubauth4datatug.ErrGitHubPermissionDenied:
		c.Reason = "permission_denied"
	case githubauth4datatug.ErrGitHubActorMismatch:
		c.Reason = "actor_mismatch"
	case githubauth4datatug.ErrGitHubScopesDenied:
		c.Reason = "scopes_denied"
	case githubauth4datatug.ErrCredentialMissing:
		c.Reason = "credential_missing"
	case githubauth4datatug.ErrReauthorizationRequired:
		c.Reason = "reauthorization_required"
	}
	switch e := err.(type) {
	case *facade4datatug.GitHubProjectCreateStageError:
		c.Stage = githubProjectStage(e.Stage)
	case *githubauth4datatug.RequestFailure:
		c.Stage = githubProjectStage(e.Stage)
		if e.Status >= 100 && e.Status <= 599 {
			c.HTTPStatus = e.Status
		}
	case *contract4paymentus.CurrentSpaceEvidenceError:
		// Concrete provider metadata is diagnostic-only; never trust arbitrary
		// enum text or call Error to obtain a diagnostic label.
		c.Stage, c.Reason = "unclassified", "redacted"
		switch e.Stage {
		case "current_read", "legacy_refresh", "account_expiry_recovery":
			c.Stage = string(e.Stage)
		}
		switch e.Reason {
		case "configuration", "clock", "namespace", "owner", "first_proof", "first_source", "first_ticket", "proof", "resolution", "epochs", "source", "ticket", "pending", "refresh_fact", "freshness", "test_clock", "capture", "provider", "normalization", "write", "conflict":
			c.Reason = string(e.Reason)
		}
	case *contract4paymentus.CurrentEvidenceReadError:
		c.Stage, c.Reason = "unclassified", "redacted"
		switch e.Stage {
		case "request", "account", "subscription", "customer", "test_clock", "price", "invoices", "payment", "charge", "associations", "refunds", "disputes":
			c.Stage = string(e.Stage)
		}
		switch e.Reason {
		case "shape", "read", "request", "transport", "http_status", "decode":
			c.Reason = string(e.Reason)
		}
		if e.HTTPStatus >= 100 && e.HTTPStatus <= 599 {
			c.HTTPStatus = e.HTTPStatus
		}
	case *url.Error:
		switch strings.ToLower(e.Op) {
		case "get", "post", "put", "patch", "delete", "head":
			c.Operation = strings.ToLower(e.Op)
		default:
			c.Operation = "request"
		}
	case *json.SyntaxError:
		c.Reason = "json_syntax"
		c.JSONOffset = e.Offset
	case *json.UnmarshalTypeError:
		c.Reason = "json_type"
		c.JSONOffset = e.Offset
	}
	if e, ok := err.(interface{ GRPCStatus() *status.Status }); ok {
		if s := e.GRPCStatus(); s != nil {
			c.GRPCCode = s.Code().String()
		}
	}
	if e, ok := err.(net.Error); ok {
		c.Timeout = e.Timeout()
	}
	// Only Go's immutable plain error strings may use exact-message recognition;
	// arbitrary Error implementations are never evaluated by the logger.
	if c.Reason == "" && c.Type == "*errors.errorString" {
		c.Reason = githubProjectFixedReason(err.Error())
	}
	return c
}

func reportGitHubProjectCreateError(w http.ResponseWriter, r *http.Request, stage string, httpStatus int, code string, err error) {
	id := rand.Text()
	trace := ""
	if match := githubProjectTrace.FindStringSubmatch(r.Header.Get("X-Cloud-Trace-Context")); match != nil && match[1] != strings.Repeat("0", 32) {
		id = strings.ToLower(match[1])
		if project := os.Getenv("GOOGLE_CLOUD_PROJECT"); githubProjectLogProject.MatchString(project) {
			trace = "projects/" + project + "/traces/" + id
		}
	}
	w.Header().Set("X-DataTug-Correlation-ID", id)
	entry := githubProjectDiagnostic{Severity: "ERROR", Event: "datatug.project_create_failed", CorrelationID: id, Trace: trace, Stage: githubProjectStage(stage), Code: code, Status: httpStatus}
	// Bounded traversal supports joins and pathological/cyclic custom errors.
	// Unknown messages stay redacted; the in-memory chain is never modified.
	queue := []error{err}
	for len(queue) > 0 && len(entry.Causes) < 24 {
		current := queue[0]
		queue = queue[1:]
		if current == nil {
			continue
		}
		entry.Causes = append(entry.Causes, githubProjectSafeCause(current))
		switch e := current.(type) {
		case interface{ Unwrap() []error }:
			queue = append(queue, e.Unwrap()...)
		case interface{ Unwrap() error }:
			queue = append(queue, e.Unwrap())
		}
		// Limit both retained nodes and work, even for a malicious wide join.
		if len(queue) > 24 {
			queue = queue[:24]
			entry.Truncated = true
		}
	}
	entry.Truncated = entry.Truncated || len(queue) > 0
	// Log sink failure must not alter native status, retry policy or error body.
	_ = json.NewEncoder(githubProjectDiagnosticWriter).Encode(entry)
}
