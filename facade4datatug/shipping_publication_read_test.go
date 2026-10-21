package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"testing"
)

func TestShippingCurrentPublicationIsNotAnOldReceipt(t *testing.T) {
	ctx := context.Background()
	s, a, p := shippingPublishedFixture(t)
	read := func() models4datatug.ShippingPublicationState {
		state, err := s.ReadShippingPublication(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
		assetAssert.NoError(t, err)
		return state
	}
	assetAssert.Equal(t, models4datatug.ShippingPublicationState{Exists: true, Publication: &models4datatug.ShippingPublicationStatus{Revision: p.Revision, Enabled: true}}, read())
	request := models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "publish", Enabled: true}
	_, err := s.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: a.SpaceID, ProjectID: a.ProjectID, SourceID: a.SourceID, Environment: "demo", OperationID: "disable", ExpectedRevision: 1, Enabled: false})
	assetAssert.NoError(t, err)
	retry, err := s.PublishShippingSource(ctx, "actor", request)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, p, retry)
	assetAssert.Equal(t, models4datatug.ShippingPublicationState{Exists: true, Publication: &models4datatug.ShippingPublicationStatus{Revision: 2, Enabled: false}}, read())
	scope, subject, available, err := s.ShippingSessionCatalog(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, false, available)
	assetAssert.Empty(t, scope)
	assetAssert.Empty(t, subject)
	for _, actor := range []string{"", "stranger"} {
		denied, err := s.ReadShippingPublication(ctx, actor, a.SpaceID, a.ProjectID, a.SourceID, "demo")
		assetAssert.Error(t, err)
		assetAssert.Equal(t, models4datatug.ShippingPublicationState{}, denied)
	}
	base := s.project.db
	failure := errors.New("transaction completion")
	s.project.db = shippingCompletionFailureDB{DB: base, failure: failure}
	state, err := s.ReadShippingPublication(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.ErrorIs(t, err, failure)
	assetAssert.Equal(t, models4datatug.ShippingPublicationState{}, state)
	s.project.db = base
	assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(ctx, shippingKey(a.SpaceID, a.ProjectID, "shippingPublications", "demo"))
	}))
	assetAssert.Equal(t, models4datatug.ShippingPublicationState{}, read())
	scope, subject, available, err = s.ShippingSessionCatalog(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, false, available)
	assetAssert.Empty(t, scope)
	assetAssert.Empty(t, subject)
}
func TestShippingPublicationReadAndCatalogFailuresAreNotAbsence(t *testing.T) {
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	for _, kind := range []string{"foreign", "storage", "corrupt", "completion"} {
		t.Run(kind, func(t *testing.T) {
			base := s.project.db
			defer func() { s.project.db = base }()
			actor := "actor"
			switch kind {
			case "foreign":
				actor = "stranger"
			case "storage":
				seen := 0
				s.project.db = shippingReadFaultDB{DB: base, collection: "shippingPublications", nth: 1, seen: &seen}
			case "corrupt":
				assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					var pub models4datatug.ShippingPublication
					r, e := shippingGet(ctx, tx, shippingKey(a.SpaceID, a.ProjectID, "shippingPublications", "demo"), &pub)
					if e != nil {
						return e
					}
					pub.Revision = 0
					return tx.Set(ctx, r)
				}))
			case "completion":
				s.project.db = shippingCompletionFailureDB{DB: base, failure: errors.New("late failure")}
			}
			state, e := s.ReadShippingPublication(ctx, actor, a.SpaceID, a.ProjectID, a.SourceID, "demo")
			assetAssert.Error(t, e)
			assetAssert.Equal(t, models4datatug.ShippingPublicationState{}, state)
			if kind == "storage" {
				seen := 0
				s.project.db = shippingReadFaultDB{DB: base, collection: "shippingPublications", nth: 1, seen: &seen}
			}
			scope, subject, ok, e := s.ShippingSessionCatalog(ctx, actor, a.SpaceID, a.ProjectID, "demo")
			assetAssert.Error(t, e)
			assetAssert.Equal(t, false, ok)
			assetAssert.Empty(t, scope)
			assetAssert.Empty(t, subject)
		})
	}
}

func TestShippingCatalogCurrentSourceAndReadGates(t *testing.T) {
	ctx := context.Background()
	s, a, _ := shippingPublishedFixture(t)
	scope, subject, ok, err := s.ShippingSessionCatalog(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, true, ok)
	expected, expectedSubject, err := s.ShippingContextScope(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, expected, scope)
	assetAssert.Equal(t, expectedSubject, subject)
	_, _, _, err = s.ShippingSessionCatalog(ctx, "actor", a.SpaceID, a.ProjectID, "")
	assetAssert.Error(t, err)
	_, _, _, err = s.ShippingSessionCatalog(ctx, "actor", a.SpaceID, a.ProjectID, "foreign")
	assetAssert.Error(t, err)
	_, err = s.ReadShippingPublication(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "foreign")
	assetAssert.Error(t, err)
	base := s.project.db
	seen := 0
	s.project.db = shippingReadFaultDB{DB: base, collection: "shippingSources", nth: 1, seen: &seen}
	_, _, ok, err = s.ShippingSessionCatalog(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.Error(t, err)
	assetAssert.Equal(t, false, ok)
	s.project.db = base
	r, admission := models4datatug.NewDetectiveDemoAdmissionRecord(a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, base.Get(ctx, r))
	admission.TemplateCommit = "wrong-pinned-template"
	assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }))
	_, err = s.ReadShippingPublication(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.Error(t, err)
	admission.TemplateCommit = template4datatug.DemoProjectCommit
	assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }))
}
func TestShippingCatalogOmitsOnlyExplicitlyUndeclaredNativeBinding(t *testing.T) {
	ctx := context.Background()
	_, project := sharedProjectQueryServiceFixture(t)
	created, err := project.Create(ctx, sharedCommand())
	assetAssert.NoError(t, err)
	s, err := NewDetectiveService(project, nil)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	binding := HostedProjectEnvironmentBinding{SpaceID: created.SpaceID, ProjectID: created.ProjectID, Name: "training", Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "chinook", Collection: "Customer"}}}
	assetAssert.NoError(t, s.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}))
	_, _, ok, err := s.ShippingSessionCatalog(ctx, "actor", created.SpaceID, created.ProjectID, "training")
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, false, ok)
}

func TestShippingPublicationMetadataConfigurationIsUnavailable(t *testing.T) {
	ctx := context.Background()
	s, a := shippingTestFixture(t)
	state, err := s.ReadShippingPublication(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	assetAssert.Empty(t, state)
	_, _, _, err = s.ShippingSessionCatalog(ctx, "actor", a.SpaceID, a.ProjectID, "demo")
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	_, _, _, err = s.ShippingSessionCatalog(ctx, "", a.SpaceID, a.ProjectID, "demo")
	assetAssert.Error(t, err)
	assetAssert.NoError(t, s.ConfigureShippingSQL())
	_, err = s.ReadShippingPublication(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "")
	assetAssert.ErrorIs(t, err, ErrDetectiveInvalid)
}
