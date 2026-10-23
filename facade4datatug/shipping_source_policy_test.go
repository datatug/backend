package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"testing"
	"time"
)

func TestShippingSourceConfigurationAndNativeEnvironmentDenyUnprovenAuthority(t *testing.T) {
	var absent *DetectiveService
	assetAssert.ErrorIs(t, absent.ConfigureShippingSQL(), ErrDetectiveUnavailable)
	assetAssert.ErrorIs(t, (&DetectiveService{}).ConfigureShippingSQL(), ErrDetectiveUnavailable)
	for _, body := range []string{`{`, `{"type":"SQL","connectionId":"arbitrary"}`} {
		_, _, err := shippingQuery([]byte(body))
		assetAssert.Error(t, err)
	}
	for _, access := range []sharedProjectQueryAccess{
		{}, {CanRun: true, Environments: []string{"other"}},
		{CanRun: true, Environments: []string{"training"}},
		{CanRun: true, Environments: []string{"training"}, NativeSources: map[string][]string{"training": {"unknown"}}},
	} {
		if shippingNativeEnvironment(access, "training") {
			t.Fatal("unproven source admitted")
		}
	}
	s, a, _ := shippingPublishedFixture(t)
	_, err := s.executeHostedQuery(context.Background(), HostedSavedQueryExecution{QueryJSON: []byte(`{`)})
	assetAssert.Error(t, err)
	q := shippingSQLDefinition("SELECT count(*) AS n FROM requests WHERE order_id=@order_id")
	body, err := detectiveJSON(q)
	assetAssert.NoError(t, err)
	_, err = s.executeHostedQuery(context.Background(), HostedSavedQueryExecution{ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryJSON: body})
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	_, err = s.PublishShippingSource(context.Background(), "actor", models4datatug.ShippingPublicationRequest{})
	assetAssert.Error(t, err)
}

func TestShippingPublicationStorageFailuresNeverPublishSuccess(t *testing.T) {
	for _, collection := range []string{"shippingPublications", "shippingPublicationReceipts", "shippingSources", "shippingRevisions", models4datatug.ShippingBlobCollection} {
		t.Run(collection, func(t *testing.T) {
			s, a, p := shippingPublishedFixture(t)
			seen := 0
			s.project.db = shippingReadFaultDB{DB: s.project.db, collection: collection, nth: 1, seen: &seen}
			_, err := s.PublishShippingSource(context.Background(), "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "next-publication", ExpectedRevision: p.Revision, Enabled: true})
			assetAssert.Error(t, err)
			if seen != 1 {
				t.Fatal("publication failed without reading expected storage boundary")
			}
		})
	}
	for _, collection := range []string{"shippingPublications", "shippingPublicationReceipts"} {
		t.Run("write-"+collection, func(t *testing.T) {
			s, a, p := shippingPublishedFixture(t)
			base := s.project.db
			s.project.db = shippingFaultDB{DB: base, fail: collection}
			request := models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "failed-publication", ExpectedRevision: p.Revision, Enabled: false}
			_, err := s.PublishShippingSource(context.Background(), "actor", request)
			assetAssert.Error(t, err)
			s.project.db = base
			published, err := s.PublishShippingSource(context.Background(), "actor", request)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, p.Revision+1, published.Revision)
		})
	}
}

func TestShippingAcceptedSourcePinCannotCrossScopeOrRevision(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	ctx := context.Background()
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	opened, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
	assetAssert.NoError(t, err)
	for _, mutate := range []func(*models4datatug.ShippingSourcePin){
		func(p *models4datatug.ShippingSourcePin) { p.SpaceID = "foreign" },
		func(p *models4datatug.ShippingSourcePin) { p.ProjectID = "foreign" },
		func(p *models4datatug.ShippingSourcePin) { p.SourceID = "foreign" },
		func(p *models4datatug.ShippingSourcePin) { p.Environment = "other" },
		func(p *models4datatug.ShippingSourcePin) { p.BindingRevision++ },
		func(p *models4datatug.ShippingSourcePin) { p.Revision.SHA256 = "invalid" },
		func(p *models4datatug.ShippingSourcePin) { p.Revision.Configuration++ },
	} {
		pin := opened.SourcePin
		mutate(&pin)
		_, err = s.executeHostedQuery(ctx, HostedSavedQueryExecution{ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryID: request.QueryID, QueryJSON: opened.SavedQuery, Inputs: request.Inputs, SourcePin: &pin})
		assetAssert.Error(t, err)
	}
}

func TestShippingPublicationRefusesCorruptReceiptsConditionsAndMissingSource(t *testing.T) {
	for _, mode := range []string{"invalid-prior", "invalid-receipt", "stale-condition", "zero-audit-time", "missing-source", "missing-revision"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s, a, p := shippingPublishedFixture(t)
			request := models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "next", ExpectedRevision: p.Revision, Enabled: true}
			switch mode {
			case "invalid-prior":
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					var prior models4datatug.ShippingPublication
					r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingPublications", "demo"), &prior)
					if e != nil {
						return e
					}
					prior.Version = 0
					return tx.Set(ctx, r)
				}))
			case "invalid-receipt":
				request.OperationID = "publish"
				request.ExpectedRevision = 0
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					var receipt models4datatug.ShippingPublicationReceipt
					r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingPublicationReceipts", shippingHash([]byte("actor\x00publish"))), &receipt)
					if e != nil {
						return e
					}
					receipt.Publication.ActorID = "foreign"
					return tx.Set(ctx, r)
				}))
			case "stale-condition":
				request.ExpectedRevision = 0
			case "zero-audit-time":
				s.now = func() time.Time { return time.Time{} }
			case "missing-source":
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Delete(ctx, shippingKey(a.SpaceID, a.ProjectID, "shippingSources", models4datatug.ShippingSourceID))
				}))
			case "missing-revision":
				meta, _, e := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
				assetAssert.NoError(t, e)
				assetAssert.NoError(t, s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Delete(ctx, shippingRevisionKey(a.SpaceID, a.ProjectID, meta.Generation, "shippingRevisions", meta.Revision))
				}))
			}
			_, err := s.PublishShippingSource(ctx, "actor", request)
			assetAssert.Error(t, err)
			if mode == "missing-source" || mode == "missing-revision" {
				_, _, scopeErr := s.ShippingContextScope(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
				assetAssert.Error(t, scopeErr)
			}
		})
	}
}

func TestShippingPublicationCapacityIsBoundedAndLastReceiptStillReplays(t *testing.T) {
	s, a, p := shippingPublishedFixture(t)
	ctx := context.Background()
	request := models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", Enabled: true}
	for next := 2; next <= 32; next++ {
		request.OperationID = fmt.Sprintf("publication-%d", next)
		request.ExpectedRevision = p.Revision
		var err error
		p, err = s.PublishShippingSource(ctx, "actor", request)
		assetAssert.NoError(t, err)
	}
	retry, err := s.PublishShippingSource(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, p, retry)
	request.OperationID = "over-capacity"
	request.ExpectedRevision = p.Revision
	_, err = s.PublishShippingSource(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, ErrDetectiveCapacity)
}

func TestShippingNativeEnvironmentDeclarationRequiresExactCurrentGrant(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(ctx, sharedCommand())
	assetAssert.NoError(t, err)
	s, err := NewDetectiveService(project, nil)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	binding := HostedProjectEnvironmentBinding{SpaceID: created.SpaceID, ProjectID: created.ProjectID, Name: "training", NativeSources: []string{models4datatug.ShippingSourceID}}
	assetAssert.NoError(t, s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}))
	action := models4datatug.ShippingAction{SpaceID: created.SpaceID, ProjectID: created.ProjectID, SourceID: models4datatug.ShippingSourceID, OperationID: "native-policy-initialize", Action: "initialize"}
	_, err = s.ShippingAction(ctx, "actor", action)
	assetAssert.NoError(t, err)
	publication := models4datatug.ShippingPublicationRequest{SpaceID: created.SpaceID, ProjectID: created.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: "training", OperationID: "native-policy-publish", Enabled: true}
	for _, ids := range [][]string{nil, {""}, {"*"}, {"unknown"}, {models4datatug.ShippingSourceID, models4datatug.ShippingSourceID}} {
		binding.NativeSources = ids
		assetAssert.NoError(t, s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}))
		_, err = s.PublishShippingSource(ctx, "actor", publication)
		assetAssert.Error(t, err)
	}
	binding.NativeSources = []string{models4datatug.ShippingSourceID}
	binding.Name = "another-environment"
	assetAssert.NoError(t, s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}))
	_, err = s.PublishShippingSource(ctx, "actor", publication)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	expected := errors.New("configured native environment provider unavailable")
	assetAssert.NoError(t, s.ConfigurePaidEnvironments(mockHostedProjectEnvironmentProvider{fn: func(context.Context, dal.ReadTransaction, string, string) ([]HostedProjectEnvironmentBinding, error) {
		return nil, expected
	}}))
	_, err = s.PublishShippingSource(ctx, "actor", publication)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}

func TestShippingCentralAdmissionRejectsUnsafeSavedSQLAndUnprovenExecutor(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	ctx := context.Background()
	produced, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	opened, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *produced.Result.Execution)
	assetAssert.NoError(t, err)
	_, err = s.executeHostedQuery(ctx, HostedSavedQueryExecution{ActorID: "foreign", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryID: request.QueryID, QueryJSON: opened.SavedQuery, SourcePin: &opened.SourcePin, Inputs: request.Inputs})
	assetAssert.Error(t, err)
	_, err = s.executeHostedQuery(ctx, HostedSavedQueryExecution{ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryID: request.QueryID, QueryJSON: opened.SavedQuery, SourcePin: &opened.SourcePin, Inputs: request.Inputs, shippingManifest: &opened.Manifest})
	assetAssert.ErrorIs(t, err, ErrDetectiveConflict)
	bad := shippingSQLDefinition("DELETE FROM requests WHERE order_id=@order_id")
	shippingSaveTestQuery(t, s, a, bad)
	request.OperationID = "unsafe-saved-query"
	_, err = s.RunSavedQuery(ctx, "actor", request)
	assetAssert.Error(t, err)
	legacy := bad
	legacy.Type = datatug.QueryTypeTugQL
	legacy.ConnectionID = ""
	body, e := json.Marshal(legacy)
	assetAssert.NoError(t, e)
	_, err = s.executeHostedQuery(ctx, HostedSavedQueryExecution{QueryJSON: body, SourcePin: &opened.SourcePin})
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
}

func TestShippingRepeatedAuthorityAndByteReadsFailClosed(t *testing.T) {
	ctx := context.Background()
	t.Run("publication-native-write-policy", func(t *testing.T) {
		s, a, p := shippingPublishedFixture(t)
		seen := 0
		s.project.db = shippingReadFaultDB{DB: s.project.db, collection: models4datatug.DetectiveDemoCollection, nth: 2, seen: &seen}
		_, err := s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "write-policy-fault", ExpectedRevision: p.Revision, Enabled: true})
		assetAssert.Error(t, err)
		assetAssert.Equal(t, 2, seen)
	})
	t.Run("execution-immutable-bytes-after-admission", func(t *testing.T) {
		s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
		first, err := s.RunSavedQuery(ctx, "actor", request)
		assetAssert.NoError(t, err)
		held, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
		assetAssert.NoError(t, err)
		seen := 0
		s.project.db = shippingReadFaultDB{DB: s.project.db, collection: models4datatug.ShippingBlobCollection, nth: 2, seen: &seen}
		_, err = s.executeHostedQuery(ctx, HostedSavedQueryExecution{ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryID: request.QueryID, QueryJSON: held.SavedQuery, Inputs: request.Inputs, SourcePin: &held.SourcePin})
		assetAssert.Error(t, err)
		assetAssert.Equal(t, 2, seen)
	})
}
func TestShippingAcceptedExecutionRechecksNativeEvidenceDependency(t *testing.T) {
	ctx := context.Background()
	s, a, request, _, _ := shippingEvidenceFixture(t)
	first, err := s.RunSavedQuery(ctx, "actor", request)
	assetAssert.NoError(t, err)
	held, err := s.ReadShippingExecution(ctx, "actor", a.SpaceID, a.ProjectID, "demo", *first.Result.Execution)
	assetAssert.NoError(t, err)
	execution := HostedSavedQueryExecution{ActorID: "actor", SpaceID: a.SpaceID, ProjectID: a.ProjectID, Environment: "demo", QueryID: request.QueryID, QueryJSON: held.SavedQuery, Inputs: request.Inputs, SourcePin: &held.SourcePin, shippingEvidence: request.Evidence, shippingManifest: &held.Manifest}
	invalid := *request.Evidence
	invalid.Retention = "unsupported"
	execution.shippingEvidence = &invalid
	_, err = s.executeHostedQuery(ctx, execution)
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
	var selected detective.Case
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return readDetectiveTyped(ctx, tx, a.SpaceID, a.ProjectID, models4datatug.DetectiveCasesCollection, request.Evidence.CaseID, &selected)
	}))
	selected.Status = "closed"
	selected.ClosureReason = "Closed during accepted execution"
	_, err = s.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: a.SpaceID, OperationID: "close-before-execute", IfMatch: selected.Version, ActionRequest: detective.ActionRequest{Type: "update-case", Project: a.ProjectID, Case: &selected}})
	assetAssert.NoError(t, err)
	execution.shippingEvidence = request.Evidence
	_, err = s.executeHostedQuery(ctx, execution)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
}
