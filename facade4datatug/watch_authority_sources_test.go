package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/datatug"
	core "github.com/datatug/datatug-core/pkg/detective"
)

func TestWatchAuthoritySourceCatalogAndConsent(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	sources, e := f.s.Sources(ctx, "actor", f.scope)
	if e != nil || len(sources) == 0 {
		t.Fatal(sources, e)
	}
	for i, source := range sources {
		if len(source.ID) != 64 || i > 0 && sources[i-1].ID >= source.ID {
			t.Fatal("source catalog unstable", sources)
		}
	}
	_, e = f.s.Sources(ctx, "stranger", f.scope)
	requireWatchAuthorityError(t, e, watch.ErrForbidden)
	e = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		requireWatchAuthorityError(t, f.s.authorizeEnrollmentSources(ctx, tx, "actor", f.scope, nil), watch.ErrInvalid)
		requireWatchAuthorityError(t, f.s.authorizeEnrollmentSources(ctx, tx, "actor", f.scope, []string{strings.Repeat("0", 64)}), watch.ErrForbidden)
		return f.s.authorizeEnrollmentSources(ctx, tx, "actor", f.scope, f.sourceIDs)
	})
	if e != nil {
		t.Fatal(e)
	}
}
func TestWatchAuthorityQuerySourceBoundaries(t *testing.T) {
	demo := sharedProjectQueryAccess{Demo: true, TemplateCommit: "fixed-commit"}
	plain := datatug.QueryDefWithFolderPath{}
	pin := &models4datatug.ShippingSourcePin{}
	if sources, e := watchQuerySources(demo, "demo", plain, pin); e != nil || len(sources) != 1 || sources[0].Kind != "native" {
		t.Fatal(sources, e)
	}
	if sources, e := watchQuerySources(demo, "demo", plain, nil); e != nil || len(sources) != 1 || sources[0].Kind != "demo" {
		t.Fatal(sources, e)
	}
	federation := datatug.QueryDefWithFolderPath{}
	federation.Federation = &datatug.QueryFederation{OVDBBaseURL: "https://example.test"}
	_, e := watchQuerySources(sharedProjectQueryAccess{}, "demo", federation, nil)
	requireWatchAuthorityError(t, e, watch.ErrForbidden)
	federation.Federation.OVDBBaseURL = HostedEmbeddedDemoOrigin
	if sources, e := watchQuerySources(demo, "demo", federation, nil); e != nil || len(sources) != 1 || sources[0].Kind != "demo" {
		t.Fatal(sources, e)
	}
	_, e = watchQuerySources(sharedProjectQueryAccess{}, "demo", plain, nil)
	requireWatchAuthorityError(t, e, watch.ErrForbidden)
}
func TestWatchAuthorityRunnerRequiresCurrentEnrollmentAndSources(t *testing.T) {
	for _, mode := range []string{"allowed", "missing", "revoked", "expired", "scope", "wrong-id", "manager", "grant-source", "current-source", "read-failure", "bundle-error", "manager-error", "current-error", "current-denied"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			ctx := newWatchAdmissionContext(context.Background())
			enrolled, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "scoped", SourceIDs: f.sourceIDs})
			if e != nil {
				t.Fatal(e)
			}
			grant := enrolled.Enrollment
			definition := f.definition
			runner := watch.RunnerIdentity{ID: grant.ID, Scope: f.scope.Scope()}
			cached := WatchExecutionBundle{Sources: []WatchSource{{ID: f.sourceIDs[0]}}}
			key := watchHash([]string{definition.Namespace, definition.Project, definition.Environment, definition.Owner, definition.CheckID, definition.CheckVersion})
			watchAdmission(ctx).bundles[key] = cached
			switch mode {
			case "missing":
				runner.ID = "absent"
			case "revoked":
				grant.Revoked = true
			case "expired":
				grant.ExpiresAt = f.s.now()
			case "scope":
				grant.Scope.Environment = "other"
			case "wrong-id":
				grant.ID = "different"
			case "manager":
				grant.OwnerID = "stranger"
				// Sharing permits other owners' runners, but never bypasses
				// the enrollment owner's current project authority.
				definition.Visibility = "shared"
			case "grant-source":
				grant.SourceIDs = []string{strings.Repeat("0", 64)}
			case "current-source":
				cached.Sources = []WatchSource{{ID: strings.Repeat("0", 64)}}
				watchAdmission(ctx).bundles[key] = cached
				grant.SourceIDs = []string{strings.Repeat("0", 64)}
			case "bundle-error":
				delete(watchAdmission(ctx).bundles, key)
				definition.CheckID = "absent-check"
			}
			if mode != "missing" {
				if e = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, record.NewRecordWithData(watchEnrollmentKey(f.scope, runner.ID), &grant))
				}); e != nil {
					t.Fatal(e)
				}
			}
			if mode == "read-failure" {
				f.s.db = watchAuthorityFaultDB{f.s.db, &watchAuthorityFault{kind: "get", table: "watchRunnerEnrollments", at: 1}}
			}
			if mode == "manager-error" || mode == "current-error" || mode == "current-denied" {
				calls := 0
				f.s.identity = func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
					calls++
					if mode == "manager-error" || calls == 2 {
						if mode == "current-denied" {
							return watch.RecipientAuthority{}, watch.ErrForbidden
						}
						return watch.RecipientAuthority{}, errWatchAuthority
					}
					return watch.RecipientAuthority{AccountID: "personal-1"}, nil
				}
			}
			e = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				if mode != "bundle-error" {
					watchAdmission(ctx).bundles[key] = cached
				}
				yes, e := f.s.admittedRunner(ctx, tx, definition, runner)
				if mode == "read-failure" || mode == "manager-error" || mode == "current-error" {
					requireWatchAuthorityError(t, e, errWatchAuthority)
					return nil
				}
				if mode == "bundle-error" {
					if e == nil {
						t.Fatal("invalid bundle admitted")
					}
					return nil
				}
				if e != nil || yes != (mode == "allowed") {
					t.Fatal(mode, yes, e)
				}
				return nil
			})
			if e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestWatchAuthorityPaidProjectSourceCatalog(t *testing.T) {
	ctx := context.Background()
	db, project := sharedProjectQueryServiceFixture(t)
	ref, e := project.Create(ctx, sharedCommand())
	if e != nil {
		t.Fatal(e)
	}
	detective, e := NewDetectiveService(project, nil)
	if e != nil {
		t.Fatal(e)
	}
	binding := HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: "prod", NativeSources: []string{models4datatug.ShippingSourceID}, Sources: []HostedProjectSourceBinding{{Origin: "https://demodb.dev/ovdb", Database: "chinook", Collection: "Customer"}}}
	if e = detective.ConfigurePaidEnvironments(paidEnvironmentFixture{[]HostedProjectEnvironmentBinding{binding}}); e != nil {
		t.Fatal(e)
	}
	s := &CloudWatchService{db: watchAuthorityDB{db}, detective: detective, now: func() time.Time { return sharedTestTime }, identity: func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
		return watch.RecipientAuthority{AccountID: "personal-1"}, nil
	}}
	sources, e := s.Sources(ctx, "actor", WatchCloudScope{ref.SpaceID, ref.ProjectID, "prod"})
	if e != nil || len(sources) != 2 {
		t.Fatal(sources, e)
	}
	federation := datatug.QueryDefWithFolderPath{}
	federation.Federation = &datatug.QueryFederation{OVDBBaseURL: "https://demodb.dev/ovdb", Tables: []datatug.QueryFederationTable{{Database: "chinook", Name: "Customer"}, {Database: "chinook", Name: "Customer"}}}
	if result, e := watchQuerySources(sharedProjectQueryAccess{}, "prod", federation, nil); e != nil || len(result) != 1 {
		t.Fatal(result, e)
	}
}
func TestWatchAuthoritySourceFailureCategories(t *testing.T) {
	for _, tc := range []struct{ in, want error }{{nil, nil}, {record.ErrRecordNotFound, watch.ErrNotFound}, {core.ErrNotFound, watch.ErrNotFound}, {core.ErrInvalid, watch.ErrConflict}, {core.ErrConflict, watch.ErrConflict}, {ErrDetectiveConflict, watch.ErrConflict}, {ErrDetectiveInvalid, watch.ErrConflict}, {watch.ErrInvalid, watch.ErrConflict}, {ErrSharedProjectUnauthorized, watch.ErrForbidden}, {ErrDetectiveUnauthorized, watch.ErrForbidden}, {errWatchAuthority, errWatchAuthority}} {
		if got := cloudWatchSourceError(tc.in); !errors.Is(got, tc.want) {
			t.Fatal(tc.in, got, tc.want)
		}
	}
	f := newWatchAuthorityFixture(t)
	f.s.detective.project.paid = nil
	if _, e := f.s.ForUser(context.Background(), "actor", f.scope); e != nil {
		t.Fatal(e)
	}
}

func TestWatchAuthorityNativePublicationRevokesExistingRunnerSourceGrant(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	h, e := f.s.ForUser(ctx, "actor", f.scope)
	if e != nil {
		t.Fatal(e)
	}
	s := h.(*watchdaemon.Server).Store.(*watch.Store)
	d, e := s.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "source-revoke", 0)
	if e != nil {
		t.Fatal(e)
	}
	enrolled, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "published", SourceIDs: f.sourceIDs})
	if e != nil {
		t.Fatal(e)
	}
	server, r, e := f.s.ForRunner(ctx, enrolled.Token, f.scope)
	if e != nil {
		t.Fatal(e)
	}
	runnerStore := server.Store.(*watch.Store)
	if e = runnerStore.RegisterRunner(ctx, r); e != nil {
		t.Fatal(e)
	}
	if e = s.Reconcile(ctx); e != nil {
		t.Fatal(e)
	}
	cl, e := runnerStore.ClaimDue(ctx, r)
	if e != nil || cl == nil {
		t.Fatal(cl, e)
	}
	_, e = f.s.detective.PublishShippingSource(ctx, "actor", models4datatug.ShippingPublicationRequest{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID, SourceID: models4datatug.ShippingSourceID, Environment: f.scope.Environment, OperationID: "unpublish-watch", ExpectedRevision: 1, Enabled: false})
	if e != nil {
		t.Fatal(e)
	}
	if e = runnerStore.Heartbeat(ctx, r, cl.RunID, cl.Fence); e == nil {
		t.Fatal("old source grant survived unpublish")
	}
	if _, e = f.s.RunnerBundle(ctx, f.scope, enrolled.Token, WatchBundleRequest{ClaimID: cl.RunID, Fence: cl.Fence}); e == nil {
		t.Fatal("revoked publication disclosed bundle")
	}
	if e = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		yes, e := f.s.admittedRunner(ctx, tx, d, r)
		if e == nil && yes {
			t.Fatal("old source grant remains eligible")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
}
func TestWatchAuthorityNativePublicationOutageIsRetryable(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	raw := f.s.db
	fault := &watchAuthorityFault{kind: "get", table: "shippingPublications", at: 1}
	f.s.db = watchAuthorityFaultDB{raw, fault}
	_, e := f.s.Sources(context.Background(), "actor", f.scope)
	if !fault.triggered {
		t.Fatal("publication read not observed")
	}
	requireWatchAuthorityError(t, e, errWatchAuthority)
	f.s.db = raw
	sources, e := f.s.Sources(context.Background(), "actor", f.scope)
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, s := range sources {
		found = found || s.Kind == "native" && s.SourceID == models4datatug.ShippingSourceID
	}
	if !found {
		t.Fatal("transient outage revoked source")
	}
}

func TestWatchAuthoritySourceCatalogRejectsBrokenTemplate(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	original := demoProjectFiles
	t.Cleanup(func() { demoProjectFiles = original })
	demoProjectFiles = func(string) (map[string][]byte, error) { return nil, errWatchAuthority }
	_, e := f.s.Sources(context.Background(), "actor", f.scope)
	requireWatchAuthorityError(t, e, ErrDetectiveUnavailable)
}

func TestWatchAuthoritySourceCatalogRejectsUnroutableAdmittedQuery(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	original := demoProjectFiles
	t.Cleanup(func() { demoProjectFiles = original })
	query := embeddedDemoQueries()[0].QueryDef
	query.ID = "empty"
	query.Federation.OVDBBaseURL = "https://demodb.dev/ovdb"
	query.Federation.Tables = nil
	data, e := json.Marshal(query)
	if e != nil {
		t.Fatal(e)
	}
	demoProjectFiles = func(string) (map[string][]byte, error) {
		return map[string][]byte{"datatug/queries/empty.query.json": data, "datatug/queries/empty.query.tugql": []byte("select 1")}, nil
	}
	_, e = f.s.Sources(context.Background(), "actor", f.scope)
	requireWatchAuthorityError(t, e, watch.ErrForbidden)
}
