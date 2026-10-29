package facade4datatug

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
)

func TestWatchAuthorityUserAndRunnerJourney(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	h, e := f.s.ForUser(ctx, "actor", f.scope)
	if e != nil {
		t.Fatal(e)
	}
	request := httptest.NewRequest("GET", "https://coordinator/v1/watch/identity", nil)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"hosted":true`) {
		t.Fatal(response.Code, response.Body.String())
	}
	created, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "first", SourceIDs: f.sourceIDs})
	if e != nil {
		t.Fatal(e)
	}
	if created.Token == "" || created.Enrollment.Revision != 1 {
		t.Fatal(created)
	}
	replay, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "first", SourceIDs: f.sourceIDs})
	if e != nil || replay.Token != "" || replay.Enrollment.ID != created.Enrollment.ID {
		t.Fatal(replay, e)
	}
	server, id, e := f.s.ForRunner(ctx, created.Token, f.scope)
	if e != nil {
		t.Fatal(e)
	}
	store := server.Store.(*watch.Store)
	userStore := h.(*watchdaemon.Server).Store.(*watch.Store)
	actor := watch.Actor{ID: "actor", Scope: f.scope.Scope(), AccountID: "personal-1", Email: "actor@example.test", SharedEditor: true}
	f.definition.InitialObservation = "notify"
	d, e := userStore.PutDefinition(ctx, actor, f.definition, "save", 0)
	if e != nil {
		t.Fatal(e)
	}
	if e = userStore.Subscribe(ctx, actor, watch.Subscription{WatchID: d.ID, Channels: []string{"in_app"}}); e != nil {
		t.Fatal(e)
	}
	if e = store.RegisterRunner(ctx, id); e != nil {
		t.Fatal(e)
	}
	if e = userStore.Reconcile(ctx); e != nil {
		t.Fatal(e)
	}
	claim, e := store.ClaimDue(ctx, id)
	if e != nil || claim == nil {
		var sources []WatchSource
		var bundle WatchExecutionBundle
		var allowed bool
		err := f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			var e error
			sources, e = f.s.sourcesInTx(ctx, tx, "actor", f.scope)
			if e != nil {
				return e
			}
			bundle, e = f.s.bundleInTx(ctx, tx, d)
			if e != nil {
				return e
			}
			allowed, e = f.s.admittedRunner(ctx, tx, d, id)
			return e
		})
		t.Fatal("claim", claim, e, "available", sources, "required", bundle.Sources, "allowed", allowed, "diagnostic", err)
	}
	bundle, e := f.s.RunnerBundle(ctx, f.scope, created.Token, WatchBundleRequest{ClaimID: claim.RunID, Fence: claim.Fence})
	if e != nil || bundle.SourceRevision != claim.Definition.SourceRevision {
		t.Fatal(bundle, e)
	}
	if e = store.Heartbeat(ctx, id, claim.RunID, claim.Fence); e != nil {
		t.Fatal(e)
	}
	completion := watch.Completion{ClaimID: claim.RunID, RunID: claim.RunID, Fence: claim.Fence, ExecutionStatus: "completed", Outcome: "pass", SourceFingerprint: "fingerprint", SourceRevision: claim.Definition.SourceRevision}
	if _, e = store.FinishRun(ctx, id, completion); e != nil {
		t.Fatal(e)
	}
	if e = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		inventory, err := readRetainedWatchSources(ctx, tx, userStore, f.scope, &projectUsageReadBudget{Documents: 1000, Bytes: 4 << 20})
		if err != nil {
			return err
		}
		seenEvent, seenRun := false, false
		for _, source := range inventory.Sources {
			if source.Event != nil {
				seenEvent = true
			}
			if source.Run != nil {
				seenRun = true
				if source.Active {
					t.Fatal("completed hosted run remained active")
				}
			}
		}
		if !seenEvent || !seenRun {
			t.Fatal("hosted execution/event history missing from typed source inventory")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	rotated, e := f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: created.Enrollment.ID, ExpectedRevision: 1}, false)
	if e != nil || rotated.Token == "" || rotated.Enrollment.Revision != 2 {
		t.Fatal(rotated, e)
	}
	if e = store.RegisterRunner(ctx, id); e != watch.ErrForbidden {
		t.Fatal("captured server survived rotation", e)
	}
	if _, _, e = f.s.ForRunner(ctx, created.Token, f.scope); e != watch.ErrForbidden {
		t.Fatal("old token survived rotation", e)
	}
	if _, _, e = f.s.ForRunner(ctx, rotated.Token, f.scope); e != nil {
		t.Fatal(e)
	}
	revoked, e := f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: created.Enrollment.ID, ExpectedRevision: 2}, true)
	if e != nil || revoked.Token != "" || !revoked.Enrollment.Revoked {
		t.Fatal(revoked, e)
	}
	if _, _, e = f.s.ForRunner(ctx, rotated.Token, f.scope); e != watch.ErrForbidden {
		t.Fatal("revoked token accepted", e)
	}
	p, e := f.s.ListEnrollments(ctx, "actor", f.scope, "")
	if e != nil || len(p.Enrollments) != 1 {
		t.Fatal(p, e)
	}
	raw, e := json.Marshal(p)
	if e != nil || strings.Contains(string(raw), created.Token) || strings.Contains(string(raw), "tokenHash") {
		t.Fatal("private enrollment credential exposed", string(raw), e)
	}
}

func TestWatchAuthorityConstructorsAndPublicGuards(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	options := CloudWatchOptions{DB: f.s.db, Detective: f.s.detective, Identity: f.s.identity, ProjectUIBase: f.s.projectUIBase, Enqueue: f.s.enqueue}
	for _, edit := range []func(*CloudWatchOptions){func(o *CloudWatchOptions) { o.DB = nil }, func(o *CloudWatchOptions) { o.DB = f.s.detective.project.db }, func(o *CloudWatchOptions) { o.Detective = nil }, func(o *CloudWatchOptions) { o.Detective = &DetectiveService{} }, func(o *CloudWatchOptions) { o.Identity = nil }, func(o *CloudWatchOptions) { o.ProjectUIBase = nil }, func(o *CloudWatchOptions) { o.Enqueue = nil }, func(o *CloudWatchOptions) { o.Limits.EmailPerDay = -1 }} {
		o := options
		edit(&o)
		if _, e := NewCloudWatchService(o); e == nil {
			t.Fatal("unsafe constructor accepted")
		}
	}
	if s, e := NewCloudWatchService(options); e != nil || s.now().IsZero() {
		t.Fatal(s, e)
	}
	var nilService *CloudWatchService
	_, e := nilService.ForUser(ctx, "actor", f.scope)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = f.s.ForUser(ctx, "", f.scope)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = f.s.store(f.scope, nil)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = nilService.store(f.scope, func(context.Context, dal.ReadTransaction) error { return nil })
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, _, e = nilService.ForRunner(ctx, "", f.scope)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = nilService.Sources(ctx, "actor", f.scope)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = nilService.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{})
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = nilService.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{}, false)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = nilService.ListEnrollments(ctx, "actor", f.scope, "")
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = f.s.RunnerBundle(ctx, f.scope, "", WatchBundleRequest{})
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	bad := f.scope
	bad.Environment = "../secret"
	requireWatchAuthorityError(t, bad.Validate(), watch.ErrInvalid)
	w := httptest.NewRecorder()
	r := httptest.NewRequest("OPTIONS", "https://coordinator/v1/watch/identity", nil)
	f.s.Preflight(w, r)
	if w.Code != 204 {
		t.Fatal(w.Code)
	}
}
func TestWatchAuthorityCurrentUserFailuresAreNotCached(t *testing.T) {
	for _, mode := range []string{"identity-error", "missing-account", "wrong-user", "wrong-environment", "paid-outage"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			ctx := context.Background()
			user, scope := "actor", f.scope
			if mode == "identity-error" {
				f.s.identity = func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
					return watch.RecipientAuthority{}, errWatchAuthority
				}
			}
			if mode == "missing-account" {
				f.s.identity = func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
					return watch.RecipientAuthority{}, nil
				}
			}
			if mode == "wrong-user" {
				user = "stranger"
			}
			if mode == "wrong-environment" {
				scope.Environment = "production"
			}
			if mode == "paid-outage" {
				f.s.db = watchAuthorityFaultDB{f.s.db, &watchAuthorityFault{kind: "get", table: "plan", at: 1}}
			}
			_, e := f.s.ForUser(ctx, user, scope)
			if mode == "paid-outage" {
				requireWatchAuthorityError(t, e, errWatchAuthority)
				return
			}
			want := watch.ErrForbidden
			if mode == "identity-error" {
				want = errWatchAuthority
			}
			requireWatchAuthorityError(t, e, want)
		})
	}
}

func TestWatchAuthorityCapturedUserRechecksCurrentIdentityAndRole(t *testing.T) {
	for _, mode := range []string{"identity", "role", "viewer-shared", "viewer-manager"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			ctx := context.Background()
			h, e := f.s.ForUser(ctx, "actor", f.scope)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "identity" {
				f.s.identity = func(context.Context, dal.ReadTransaction, string) (watch.RecipientAuthority, error) {
					return watch.RecipientAuthority{}, errWatchAuthority
				}
			}
			if mode != "identity" {
				role := models4datatug.ProjectRoleViewer
				if mode == "viewer-manager" {
					role = models4datatug.ProjectRoleContributor
				}
				watchAuthoritySetActorRole(t, f, string(role))
			}
			if mode == "viewer-shared" {
				h, e = f.s.ForUser(ctx, "actor", f.scope)
				if e != nil {
					t.Fatal(e)
				}
				d := f.definition
				d.Visibility = "shared"
				s := h.(*watchdaemon.Server).Store.(*watch.Store)
				_, e = s.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, d, "shared-denied", 0)
				requireWatchAuthorityError(t, e, watch.ErrForbidden)
				return
			}
			if mode == "viewer-manager" {
				_, e = f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "denied", SourceIDs: f.sourceIDs})
				requireWatchAuthorityError(t, e, watch.ErrForbidden)
				return
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "https://coordinator/v1/watch/definitions", nil))
			want := 503
			if mode == "role" {
				want = 403
			}
			if w.Code != want || strings.Contains(w.Body.String(), errWatchAuthority.Error()) {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}

func TestWatchAuthorityPaidIdentityIsCurrentProof(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	f.s.now = func() time.Time { return sharedTestTime }
	h, e := f.s.ForUser(context.Background(), "actor", f.scope)
	if e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "https://coordinator/v1/watch/identity", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"tier":"paid"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}
