package facade4datatug

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/google/uuid"
)

func summaryOperation(at time.Time, n byte) string {
	var id uuid.UUID
	binary.BigEndian.PutUint64(id[:8], uint64(at.UnixMilli())<<16)
	id[6], id[8], id[15] = 0x70, 0x80, n
	return id.String()
}

func summaryFixture(t *testing.T) (*DetectiveService, models4datatug.CheckSummaryRequest) {
	t.Helper()
	s, a, _ := shippingPublishedFixture(t)
	installed, err := s.InstallShippingComponent(context.Background(), "actor", componentRequest(a))
	assetAssert.NoError(t, err)
	now := s.now().UTC()
	return s, models4datatug.CheckSummaryRequest{SchemaVersion: models4datatug.CheckSummarySchema, SpaceID: a.SpaceID, Project: a.ProjectID, Environment: "demo", OperationID: summaryOperation(now, 1), ExecutedAt: now, Checks: []models4datatug.ReportedCheckResult{{CheckID: installed.CheckIDs[0], CheckVersion: 1, ExecutionStatus: "completed", Outcome: "pass", DurationMs: 123}}}
}

func summaryRead(ctx context.Context, s *DetectiveService, r models4datatug.CheckSummaryRequest, id string) (models4datatug.CheckSummary, error) {
	return s.ReadCheckSummary(ctx, "actor", r.SpaceID, r.Project, r.Environment, id)
}

func TestCheckSummaryDurabilityReplayVersionEditAndExpiry(t *testing.T) {
	ctx := context.Background()
	s, r := summaryFixture(t)
	r.Checks = append(r.Checks, r.Checks[0])
	r.Checks[1].Outcome = "fail"
	first, err := s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.NoError(t, err)
	if !models4datatug.ValidCheckSummaryID(first.SummaryID) || first.Provenance != "client-reported" || first.ExpiresAt.Sub(first.CreatedAt) != 7*24*time.Hour || !reflect.DeepEqual(first.Checks, r.Checks) {
		t.Fatalf("wrong summary: %+v", first)
	}
	reopened, err := NewDetectiveService(s.project, nil)
	assetAssert.NoError(t, err)
	reopened.now = s.now
	got, err := summaryRead(ctx, reopened, r, first.SummaryID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, got)
	s.now = func() time.Time { return first.CreatedAt.Add(time.Minute) }
	retry, err := s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, retry)
	r.Checks[0].Outcome = "fail"
	_, err = s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
	r.Checks[0].Outcome = "pass"
	// Legitimate definition edits preserve the historical reported version on reads.
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		rec, doc, e := readDetectiveDocument(ctx, tx, r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, r.Checks[0].CheckID)
		if e != nil {
			return e
		}
		var c detective.Check
		if e = json.Unmarshal(doc.Payload, &c); e != nil {
			return e
		}
		c.Version = 2
		return writeDetectiveDocument(ctx, tx, rec, doc, r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, c.ID, 2, c, s.now().UTC())
	}))
	got, err = summaryRead(ctx, s, r, first.SummaryID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, int64(1), got.Checks[0].CheckVersion)
	_, err = s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	s.now = func() time.Time { return first.ExpiresAt }
	_, err = summaryRead(ctx, s, r, first.SummaryID)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	n, err := s.DeleteExpiredCheckSummaries(ctx, "actor", r.SpaceID, r.Project, 1)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, 1, n)
	n, err = s.DeleteExpiredCheckSummaries(ctx, "actor", r.SpaceID, r.Project, 100)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, 2, n)
	n, err = s.DeleteExpiredCheckSummaries(ctx, "actor", r.SpaceID, r.Project, 100)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, 0, n)
	// Physical receipt deletion plus fresh payload/time cannot reuse an old UUID.
	r.ExecutedAt = first.ExpiresAt
	r.Checks[0].CheckVersion = 2
	r.Checks[1].CheckVersion = 2
	_, err = s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	_, err = summaryRead(ctx, s, r, first.SummaryID)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}

func TestCheckSummaryQuotaAndCurrentAuthority(t *testing.T) {
	ctx := context.Background()
	s, r := summaryFixture(t)
	first, err := s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.NoError(t, err)
	for i := 2; i <= 100; i++ {
		r.OperationID = summaryOperation(s.now(), byte(i))
		_, err = s.ReportCheckSummary(ctx, "actor", r)
		assetAssert.NoError(t, err)
	}
	_, err = s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.NoError(t, err)
	r.OperationID = summaryOperation(s.now(), 101)
	_, err = s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
	// Daily capacity rolls over in UTC, while yesterday's retry stays free and
	// retains its original reference and expiry.
	nextDay := first.CreatedAt.Add(13 * time.Hour)
	s.now = func() time.Time { return nextDay }
	r.OperationID = summaryOperation(nextDay, 1)
	_, err = s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.NoError(t, err)
	r.OperationID = summaryOperation(first.CreatedAt, 1)
	retry, err := s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, first, retry)
	for _, actor := range []string{"other", ""} {
		_, err = s.ReportCheckSummary(ctx, actor, r)
		assetAssert.Error(t, err)
		_, err = s.ReadCheckSummary(ctx, actor, r.SpaceID, r.Project, r.Environment, first.SummaryID)
		assetAssert.Error(t, err)
	}
	for _, change := range []func(*models4datatug.CheckSummaryRequest){func(r *models4datatug.CheckSummaryRequest) { r.SpaceID = "other" }, func(r *models4datatug.CheckSummaryRequest) { r.Project = "other" }, func(r *models4datatug.CheckSummaryRequest) { r.Environment = "other" }, func(r *models4datatug.CheckSummaryRequest) { r.Checks[0].CheckID = "other" }, func(r *models4datatug.CheckSummaryRequest) { r.Checks[0].CheckVersion = 2 }} {
		candidate := r
		candidate.Checks = append([]models4datatug.ReportedCheckResult(nil), r.Checks...)
		change(&candidate)
		_, err = s.ReportCheckSummary(ctx, "actor", candidate)
		assetAssert.Error(t, err)
		_, err = summaryRead(ctx, s, candidate, first.SummaryID)
		if candidate.Checks[0].CheckID == r.Checks[0].CheckID && candidate.SpaceID == r.SpaceID && candidate.Project == r.Project && candidate.Environment == r.Environment {
			assetAssert.NoError(t, err)
		} else if candidate.Checks[0].CheckID == "other" {
			assetAssert.NoError(t, err)
		} else {
			assetAssert.Error(t, err)
		}
	}
	// Removing an admitted current Check revokes the historical summary too.
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, models4datatug.NewDetectiveDocumentKey(r.SpaceID, r.Project, models4datatug.DetectiveChecksCollection, r.Checks[0].CheckID))
	}))
	_, err = summaryRead(ctx, s, r, first.SummaryID)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}

type summaryFailReader struct{}

func (summaryFailReader) Read([]byte) (int, error) { return 0, errors.New("entropy failed") }

func TestCheckSummaryInvalidServiceAndEntropy(t *testing.T) {
	ctx := context.Background()
	s, r := summaryFixture(t)
	var absent *DetectiveService
	_, err := absent.ReportCheckSummary(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	_, err = absent.ReadCheckSummary(ctx, "actor", r.SpaceID, r.Project, r.Environment, "bad")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	_, err = absent.DeleteExpiredCheckSummaries(ctx, "actor", r.SpaceID, r.Project, 1)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	_, err = s.ReadCheckSummary(ctx, "actor", r.SpaceID, r.Project, "/", "bad")
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	_, err = s.DeleteExpiredCheckSummaries(ctx, "actor", r.SpaceID, r.Project, 0)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	reader := rand.Reader
	rand.Reader = summaryFailReader{}
	defer func() { rand.Reader = reader }()
	_, err = s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}

func TestCheckSummaryNativeProtectedProjectViewerAndGrantRevocation(t *testing.T) {
	ctx := context.Background()
	s, space, project := metadataPaidFixture(t)
	assetAssert.NoError(t, s.ConfigurePaidEnvironments(paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "prod", NativeSources: []string{models4datatug.ShippingSourceID}}}}))
	now := s.now().UTC()
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, d := models4datatug.NewDetectiveDocumentRecord(space, project, models4datatug.DetectiveChecksCollection, "check")
		return writeDetectiveDocument(ctx, tx, r, d, space, project, models4datatug.DetectiveChecksCollection, "check", 1, detective.Check{ID: "check", Version: 1}, now)
	}))
	r := models4datatug.CheckSummaryRequest{SchemaVersion: models4datatug.CheckSummarySchema, SpaceID: space, Project: project, Environment: "prod", OperationID: summaryOperation(now, 1), ExecutedAt: now, Checks: []models4datatug.ReportedCheckResult{{CheckID: "check", CheckVersion: 1, ExecutionStatus: "completed", Outcome: "pass"}}}
	first, e := s.ReportCheckSummary(ctx, "actor", r)
	assetAssert.NoError(t, e)
	_, e = s.ReadCheckSummary(ctx, "reader", space, project, "prod", first.SummaryID)
	assetAssert.NoError(t, e)
	_, e = s.ReportCheckSummary(ctx, "reader", r)
	assetAssert.ErrorIs(t, e, ErrDetectiveUnauthorized)
	// Removal of the configured current environment also revokes old references.
	s.paidEnvironments = paidEnvironmentFixture{}
	_, e = s.ReadCheckSummary(ctx, "reader", space, project, "prod", first.SummaryID)
	assetAssert.ErrorIs(t, e, ErrDetectiveUnauthorized)
	s.paidEnvironments = paidEnvironmentFixture{bindings: []HostedProjectEnvironmentBinding{{SpaceID: space, ProjectID: project, Name: "prod", NativeSources: []string{models4datatug.ShippingSourceID}}}}
	// Disable the real contact, preserving its linkage graph. Current reads must
	// fail without granting access from a previously valid opaque reference.
	assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		ref := contactFixtureRef(space, "preview-reader")
		rec, _ := models4datatug.NewProjectContactLinkageRecord(ref)
		v := new(projectContactFixture)
		record := record.NewRecordWithData(rec.Key(), v)
		if err := tx.Get(ctx, record); err != nil {
			return err
		}
		v.Active = false
		return tx.Set(ctx, record)
	}))
	_, e = s.ReadCheckSummary(ctx, "reader", space, project, "prod", first.SummaryID)
	assetAssert.ErrorIs(t, e, ErrDetectiveUnauthorized)
}
