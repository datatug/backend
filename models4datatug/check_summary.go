package models4datatug

import (
	"encoding/base64"
	"errors"
	"time"

	"github.com/google/uuid"
)

const (
	CheckSummarySchema             = "datatug.check-summary/v1"
	CheckSummaryMaxBytes           = 32 << 10
	CheckSummaryRetention          = 7 * 24 * time.Hour
	CheckSummariesCollection       = "checkSummaries"
	CheckSummaryReceiptsCollection = "checkSummaryReceipts"
	CheckSummaryQuotaCollection    = "checkSummaryQuotas"
)

var ErrInvalidCheckSummary = errors.New("invalid check summary")

// ReportedCheckResult intentionally has no definitions, inputs, rows or errors.
// These values are reported by a client and never constitute execution proof.
type ReportedCheckResult struct {
	CheckID         string `json:"checkId" firestore:"checkId"`
	CheckVersion    int64  `json:"checkVersion" firestore:"checkVersion"`
	ExecutionStatus string `json:"executionStatus" firestore:"executionStatus"`
	Outcome         string `json:"outcome" firestore:"outcome"`
	Severity        string `json:"severity" firestore:"severity"`
	DurationMs      int64  `json:"durationMs" firestore:"durationMs"`
}

type CheckSummaryRequest struct {
	SchemaVersion string                `json:"schemaVersion"`
	SpaceID       string                `json:"spaceID"`
	Project       string                `json:"project"`
	Environment   string                `json:"environment"`
	OperationID   string                `json:"operationId"`
	ExecutedAt    time.Time             `json:"executedAt"`
	Checks        []ReportedCheckResult `json:"checks"`
}

// CheckSummary is the entire durable/public summary. Actor identity and the
// operation receipt are private technical metadata stored separately.
type CheckSummary struct {
	SchemaVersion string                `json:"schemaVersion" firestore:"schemaVersion"`
	SummaryID     string                `json:"summaryId" firestore:"summaryId"`
	SpaceID       string                `json:"spaceID" firestore:"spaceID"`
	Project       string                `json:"project" firestore:"project"`
	Environment   string                `json:"environment" firestore:"environment"`
	ExecutedAt    time.Time             `json:"executedAt" firestore:"executedAt"`
	CreatedAt     time.Time             `json:"createdAt" firestore:"createdAt"`
	ExpiresAt     time.Time             `json:"expiresAt" firestore:"expiresAt"`
	Provenance    string                `json:"provenance" firestore:"provenance"`
	Checks        []ReportedCheckResult `json:"checks" firestore:"checks"`
}

func validSummaryTime(at, now time.Time) bool {
	return !at.IsZero() && !at.Before(now.Add(-24*time.Hour)) && !at.After(now.Add(5*time.Minute))
}

func (r CheckSummaryRequest) Validate(now time.Time) error {
	id, err := uuid.Parse(r.OperationID)
	if err != nil || id.Version() != 7 || id.Variant() != uuid.RFC4122 || id.String() != r.OperationID {
		return ErrInvalidCheckSummary
	}
	sec, nano := id.Time().UnixTime()
	if now.IsZero() || !validSummaryTime(time.Unix(sec, nano), now) || !validSummaryTime(r.ExecutedAt, now) {
		return ErrInvalidCheckSummary
	}
	return validateCheckSummaryFields(r.SchemaVersion, r.SpaceID, r.Project, r.Environment, r.Checks)
}

func validateCheckSummaryFields(schema, space, project, environment string, checks []ReportedCheckResult) error {
	if schema != CheckSummarySchema || ValidateSharedProjectIdentifier(space) != nil || ValidateSharedProjectIdentifier(project) != nil || ValidateSharedProjectIdentifier(environment) != nil || len(checks) < 1 || len(checks) > 100 {
		return ErrInvalidCheckSummary
	}
	versions := make(map[string]int64, len(checks))
	for _, c := range checks {
		if ValidateSharedProjectIdentifier(c.CheckID) != nil || c.CheckVersion < 1 || c.DurationMs < 0 || c.DurationMs > 3600000 {
			return ErrInvalidCheckSummary
		}
		if old, found := versions[c.CheckID]; found && old != c.CheckVersion {
			return ErrInvalidCheckSummary
		}
		versions[c.CheckID] = c.CheckVersion
		if c.ExecutionStatus != "completed" && c.ExecutionStatus != "error" && c.ExecutionStatus != "skipped" || c.Outcome != "pass" && c.Outcome != "fail" && c.Outcome != "unknown" || c.ExecutionStatus != "completed" && c.Outcome != "unknown" {
			return ErrInvalidCheckSummary
		}
		if c.Severity != "" && c.Severity != "critical" && c.Severity != "error" && c.Severity != "warning" && c.Severity != "info" {
			return ErrInvalidCheckSummary
		}
	}
	return nil
}

func ValidCheckSummaryID(id string) bool {
	b, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == id
}

func (s CheckSummary) Validate(space, project, environment, id string, now time.Time) error {
	if s.SpaceID != space || s.Project != project || s.Environment != environment || s.SummaryID != id || !ValidCheckSummaryID(id) || s.Provenance != "client-reported" || s.CreatedAt.IsZero() || s.CreatedAt.After(now) || !s.ExpiresAt.Equal(s.CreatedAt.Add(CheckSummaryRetention)) || !now.Before(s.ExpiresAt) || !validSummaryTime(s.ExecutedAt, s.CreatedAt) {
		return ErrInvalidCheckSummary
	}
	return validateCheckSummaryFields(s.SchemaVersion, space, project, environment, s.Checks)
}
