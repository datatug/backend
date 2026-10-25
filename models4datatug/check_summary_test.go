package models4datatug

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func summaryModelRequest() (CheckSummaryRequest, time.Time) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	var id uuid.UUID
	binary.BigEndian.PutUint64(id[:8], uint64(now.UnixMilli())<<16)
	id[6], id[8] = 0x70, 0x80
	return CheckSummaryRequest{SchemaVersion: CheckSummarySchema, SpaceID: "space", Project: "project", Environment: "prod", OperationID: id.String(), ExecutedAt: now, Checks: []ReportedCheckResult{{CheckID: "check", CheckVersion: 1, ExecutionStatus: "completed", Outcome: "pass"}}}, now
}

func TestCheckSummaryRequestValidation(t *testing.T) {
	r, now := summaryModelRequest()
	if r.Validate(now) != nil {
		t.Fatal("valid request rejected")
	}
	for _, change := range []func(*CheckSummaryRequest){
		func(r *CheckSummaryRequest) { r.OperationID = "bad" },
		func(r *CheckSummaryRequest) { r.OperationID = "00000000-0000-4000-8000-000000000000" },
		func(r *CheckSummaryRequest) { r.OperationID = "00000000-0000-7000-0000-000000000000" },
		func(r *CheckSummaryRequest) { r.OperationID = "00000000-0000-7000-8000-000000000001" },
		func(r *CheckSummaryRequest) { r.OperationID = strings.ToUpper(r.OperationID) },
		func(r *CheckSummaryRequest) { r.ExecutedAt = time.Time{} },
		func(r *CheckSummaryRequest) { r.ExecutedAt = now.Add(-25 * time.Hour) },
		func(r *CheckSummaryRequest) { r.ExecutedAt = now.Add(6 * time.Minute) },
		func(r *CheckSummaryRequest) { r.SchemaVersion = "bad" },
		func(r *CheckSummaryRequest) { r.SpaceID = "/" },
		func(r *CheckSummaryRequest) { r.Project = "/" },
		func(r *CheckSummaryRequest) { r.Environment = "/" },
		func(r *CheckSummaryRequest) { r.Checks = nil },
		func(r *CheckSummaryRequest) { r.Checks = make([]ReportedCheckResult, 101) },
		func(r *CheckSummaryRequest) { r.Checks[0].CheckID = "/" },
		func(r *CheckSummaryRequest) { r.Checks[0].CheckVersion = 0 },
		func(r *CheckSummaryRequest) { r.Checks[0].DurationMs = -1 },
		func(r *CheckSummaryRequest) { r.Checks[0].DurationMs = 3600001 },
		func(r *CheckSummaryRequest) { r.Checks = append(r.Checks, r.Checks[0]); r.Checks[1].CheckVersion = 2 },
		func(r *CheckSummaryRequest) { r.Checks[0].ExecutionStatus = "running" },
		func(r *CheckSummaryRequest) { r.Checks[0].Outcome = "bad" },
		func(r *CheckSummaryRequest) { r.Checks[0].ExecutionStatus = "error" },
		func(r *CheckSummaryRequest) { r.Checks[0].Severity = "SQL secret" },
	} {
		candidate, _ := summaryModelRequest()
		change(&candidate)
		if candidate.Validate(now) == nil {
			t.Fatalf("invalid request admitted: %+v", candidate)
		}
	}
	if r.Validate(time.Time{}) == nil || r.Validate(now.Add(25*time.Hour)) == nil {
		t.Fatal("stale operation admitted")
	}
	for _, status := range []string{"completed", "error", "skipped"} {
		for _, severity := range []string{"", "critical", "error", "warning", "info"} {
			candidate, _ := summaryModelRequest()
			candidate.Checks[0].ExecutionStatus = status
			candidate.Checks[0].Outcome = "unknown"
			candidate.Checks[0].Severity = severity
			candidate.Checks = append(candidate.Checks, candidate.Checks[0])
			candidate.Checks[1].DurationMs = 3600000
			if candidate.Validate(now) != nil {
				t.Fatal("closed valid value rejected")
			}
		}
	}
}

func TestCheckSummaryStoredValidationAndOpaqueID(t *testing.T) {
	r, now := summaryModelRequest()
	id := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	s := CheckSummary{SchemaVersion: r.SchemaVersion, SummaryID: id, SpaceID: r.SpaceID, Project: r.Project, Environment: r.Environment, ExecutedAt: now, CreatedAt: now, ExpiresAt: now.Add(CheckSummaryRetention), Provenance: "client-reported", Checks: r.Checks}
	if s.Validate(r.SpaceID, r.Project, r.Environment, id, now) != nil {
		t.Fatal("valid summary rejected")
	}
	for _, invalid := range []string{"bad", id + "=", "!", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAB"} {
		if ValidCheckSummaryID(invalid) {
			t.Fatal("invalid opaque ID accepted")
		}
	}
	for _, change := range []func(*CheckSummary){
		func(s *CheckSummary) { s.SpaceID = "other" }, func(s *CheckSummary) { s.Project = "other" }, func(s *CheckSummary) { s.Environment = "other" }, func(s *CheckSummary) { s.SummaryID = "other" }, func(s *CheckSummary) { s.Provenance = "server-attested" }, func(s *CheckSummary) { s.CreatedAt = time.Time{} }, func(s *CheckSummary) { s.CreatedAt = now.Add(time.Hour) }, func(s *CheckSummary) { s.ExpiresAt = now.Add(time.Hour) }, func(s *CheckSummary) { s.ExecutedAt = now.Add(-25 * time.Hour) }, func(s *CheckSummary) { s.Checks = nil },
	} {
		candidate := s
		change(&candidate)
		if candidate.Validate(r.SpaceID, r.Project, r.Environment, id, now) == nil {
			t.Fatal("corrupt summary admitted")
		}
	}
	if s.Validate(r.SpaceID, r.Project, r.Environment, id, s.ExpiresAt) == nil {
		t.Fatal("expiry boundary admitted")
	}
}

func TestCheckSummaryLargestClosedDTOFitsWireBudget(t *testing.T) {
	r, now := summaryModelRequest()
	r.SpaceID, r.Project, r.Environment = strings.Repeat("x", 128), strings.Repeat("x", 128), strings.Repeat("x", 128)
	entry := ReportedCheckResult{CheckID: strings.Repeat("x", 128), CheckVersion: math.MaxInt64, ExecutionStatus: "completed", Outcome: "unknown", Severity: "critical", DurationMs: 3600000}
	r.Checks = make([]ReportedCheckResult, 100)
	for i := range r.Checks {
		r.Checks[i] = entry
	}
	if r.Validate(now) != nil {
		t.Fatal("maximum valid request rejected")
	}
	s := CheckSummary{SchemaVersion: r.SchemaVersion, SummaryID: strings.Repeat("A", 43), SpaceID: r.SpaceID, Project: r.Project, Environment: r.Environment, ExecutedAt: now, CreatedAt: now, ExpiresAt: now.Add(CheckSummaryRetention), Provenance: "client-reported", Checks: r.Checks}
	for _, dto := range []any{r, s} {
		b, err := json.Marshal(dto)
		if err != nil || len(b) > CheckSummaryMaxBytes {
			t.Fatalf("closed DTO exceeded wire budget: %d %v", len(b), err)
		}
	}
}
