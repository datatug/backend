package facade4datatug

import (
	"context"
	"encoding/base64"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchAuthorityEnrollmentLifecycleAndScope(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	request := WatchEnrollmentRequest{OperationID: "enroll", SourceIDs: f.sourceIDs, Capabilities: []string{"sql"}, TelegramBotID: "123"}
	first, e := f.s.EnrollRunner(ctx, "actor", f.scope, request)
	if e != nil {
		t.Fatal(e)
	}
	changed := request
	changed.TelegramBotID = "456"
	_, e = f.s.EnrollRunner(ctx, "actor", f.scope, changed)
	requireWatchAuthorityError(t, e, watch.ErrConflict)
	_, e = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: first.Enrollment.ID, ExpectedRevision: 2}, false)
	requireWatchAuthorityError(t, e, watch.ErrConflict)
	_, e = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: "missing", ExpectedRevision: 1}, false)
	requireWatchAuthorityError(t, e, watch.ErrNotFound)
	rotated, e := f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: first.Enrollment.ID, ExpectedRevision: 1}, false)
	if e != nil || rotated.Token == "" || rotated.Enrollment.Revision != 2 {
		t.Fatal(rotated, e)
	}
	_, _, e = f.s.ForRunner(ctx, first.Token, f.scope)
	requireWatchAuthorityError(t, e, watch.ErrForbidden)
	server, id, e := f.s.ForRunner(ctx, rotated.Token, f.scope)
	if e != nil || id.ID != first.Enrollment.ID {
		t.Fatal(id, e)
	}
	if _, e = server.ResolveCredential(nil, "user"); e != watch.ErrForbidden {
		t.Fatal("runner credential promoted", e)
	}
	revoked, e := f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: first.Enrollment.ID, ExpectedRevision: 2}, true)
	if e != nil || revoked.Token != "" || !revoked.Enrollment.Revoked {
		t.Fatal(revoked, e)
	}
	if e = server.Store.RegisterRunner(ctx, id); e != watch.ErrForbidden {
		t.Fatal("captured runner survived revoke", e)
	}
	revived, e := f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: first.Enrollment.ID, ExpectedRevision: 3}, false)
	if e != nil || revived.Enrollment.Revoked || revived.Token == "" {
		t.Fatal(revived, e)
	}
	foreign := f.scope
	foreign.Environment = "training"
	_, _, e = f.s.ForRunner(ctx, revived.Token, foreign)
	requireWatchAuthorityError(t, e, watch.ErrForbidden)
	before := revived.Enrollment
	before.ExpiresAt = f.s.now().Add(-time.Second)
	if e = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Set(ctx, recordForWatchEnrollment(f.scope, before.ID, &before))
	}); e != nil {
		t.Fatal(e)
	}
	_, _, e = f.s.ForRunner(ctx, revived.Token, f.scope)
	requireWatchAuthorityError(t, e, watch.ErrForbidden)
}
func TestWatchAuthorityEnrollmentInputValidation(t *testing.T) {
	valid := WatchEnrollmentRequest{OperationID: "valid", SourceIDs: []string{strings.Repeat("a", 64)}}
	for _, edit := range []func(*WatchEnrollmentRequest){
		func(r *WatchEnrollmentRequest) { r.OperationID = "" }, func(r *WatchEnrollmentRequest) { r.SourceIDs = nil }, func(r *WatchEnrollmentRequest) { r.SourceIDs = []string{"short"} }, func(r *WatchEnrollmentRequest) { r.SourceIDs = []string{strings.Repeat("g", 64)} }, func(r *WatchEnrollmentRequest) { r.SourceIDs = append(r.SourceIDs, r.SourceIDs[0]) }, func(r *WatchEnrollmentRequest) { r.SourceIDs = make([]string, 51) },
		func(r *WatchEnrollmentRequest) { r.Capabilities = make([]string, 33) }, func(r *WatchEnrollmentRequest) { r.Capabilities = []string{"../secret"} }, func(r *WatchEnrollmentRequest) { r.Capabilities = []string{"sql", "sql"} }, func(r *WatchEnrollmentRequest) { r.TelegramBotID = strings.Repeat("1", 21) }, func(r *WatchEnrollmentRequest) { r.TelegramBotID = "12x" }, func(r *WatchEnrollmentRequest) { r.TelegramBotID = "0123" },
	} {
		r := valid
		edit(&r)
		if validEnrollmentRequest(r) {
			t.Fatal("invalid enrollment accepted", r)
		}
	}
	for _, id := range []string{strings.Repeat("0", 64), strings.Repeat("f", 64)} {
		if !watchSourceIDsValid([]string{id}) {
			t.Fatal(id)
		}
	}
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	_, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{})
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{}, false)
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	_, e = f.s.ListEnrollments(ctx, "actor", f.scope, "../bad")
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
	for _, token := range []string{"", "a", "id.bad", "../id." + base64.RawURLEncoding.EncodeToString(make([]byte, 32)), "id." + base64.RawURLEncoding.EncodeToString(make([]byte, 31)), "id." + base64.StdEncoding.EncodeToString(make([]byte, 32)), "missing." + base64.RawURLEncoding.EncodeToString(make([]byte, 32))} {
		_, _, e = f.s.ForRunner(ctx, token, f.scope)
		requireWatchAuthorityError(t, e, watch.ErrForbidden)
	}
}
func TestWatchAuthorityEnrollmentCapacityAndPagination(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		if _, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: fmt.Sprint("op", i), SourceIDs: f.sourceIDs}); e != nil {
			t.Fatal(i, e)
		}
	}
	_, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "overflow", SourceIDs: f.sourceIDs})
	requireWatchAuthorityError(t, e, watch.ErrCapacity)
	page, e := f.s.ListEnrollments(ctx, "actor", f.scope, "")
	if e != nil || len(page.Enrollments) != 20 || page.Next != "" {
		t.Fatal(page, e)
	}
	old := page.Enrollments[0]
	if _, e = f.s.ChangeEnrollment(ctx, "actor", f.scope, WatchEnrollmentMutation{ID: old.ID, ExpectedRevision: old.Revision}, true); e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "after-revoke", SourceIDs: f.sourceIDs}); e != nil {
		t.Fatal("revoked history exhausted capacity", e)
	}
	page, e = f.s.ListEnrollments(ctx, "actor", f.scope, "")
	if e != nil || len(page.Enrollments) != 20 || page.Next == "" {
		t.Fatal(page, e)
	}
	rest, e := f.s.ListEnrollments(ctx, "actor", f.scope, page.Next)
	if e != nil || len(rest.Enrollments) != 1 {
		t.Fatal(rest, e)
	}
}
func TestWatchAuthorityEnrollmentFailuresDoNotPartiallyCommit(t *testing.T) {
	for _, phase := range []string{"enroll", "rotate", "revoke"} {
		for _, kind := range []string{"get", "query", "next", "set", "insert"} {
			t.Run(phase+"/"+kind, func(t *testing.T) {
				// Locate every physical adapter boundary of this kind with a successful
				// attempt, then fail each one in a fresh strict snapshot.
				makeAction := func() (*CloudWatchService, WatchCloudScope, *WatchRunnerEnrollment, func() error) {
					f := newWatchAuthorityFixture(t)
					request := WatchEnrollmentRequest{OperationID: "fault", SourceIDs: f.sourceIDs}
					if phase == "enroll" {
						return f.s, f.scope, nil, func() error { _, e := f.s.EnrollRunner(context.Background(), "actor", f.scope, request); return e }
					}
					r, e := f.s.EnrollRunner(context.Background(), "actor", f.scope, request)
					if e != nil {
						t.Fatal(e)
					}
					return f.s, f.scope, &r.Enrollment, func() error {
						_, e := f.s.ChangeEnrollment(context.Background(), "actor", f.scope, WatchEnrollmentMutation{ID: r.Enrollment.ID, ExpectedRevision: 1}, phase == "revoke")
						return e
					}
				}
				s, _, _, action := makeAction()
				raw := s.db
				trace := &watchAuthorityFault{kind: kind}
				s.db = watchAuthorityFaultDB{raw, trace}
				if e := action(); e != nil {
					t.Fatal("successful trace", e)
				}
				for n := 1; n <= trace.calls; n++ {
					s, scope, before, action := makeAction()
					raw = s.db
					fault := &watchAuthorityFault{kind: kind, at: n}
					s.db = watchAuthorityFaultDB{raw, fault}
					e := action()
					if !fault.triggered || e == nil {
						t.Fatal("adapter failure swallowed", kind, n, e)
					}
					s.db = raw
					if before != nil {
						var after WatchRunnerEnrollment
						if e = raw.Get(context.Background(), recordForWatchEnrollment(scope, before.ID, &after)); e != nil {
							t.Fatal(e)
						}
						if !reflect.DeepEqual(*before, after) {
							t.Fatal("partial enrollment mutation", kind, n)
						}
					} else {
						page, e := s.ListEnrollments(context.Background(), "actor", scope, "")
						if e != nil || len(page.Enrollments) != 0 {
							t.Fatal("partial enrollment creation", page, e)
						}
					}
				}
			})
		}
	}
}

func TestWatchAuthorityInventoryAndCapturedGrantFaults(t *testing.T) {
	for _, mode := range []string{"inventory-query", "inventory-next", "inventory-corrupt", "runner-read", "runner-owner", "runner-revision", "store-config", "user-config"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			ctx := context.Background()
			enrolled, e := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "inventory", SourceIDs: f.sourceIDs})
			if e != nil {
				t.Fatal(e)
			}
			switch mode {
			case "inventory-query", "inventory-next":
				kind := "query"
				if mode == "inventory-next" {
					kind = "next"
				}
				f.s.db = watchAuthorityFaultDB{f.s.db, &watchAuthorityFault{kind: kind, table: "watchRunnerEnrollments", at: 1}}
				_, e = f.s.ListEnrollments(ctx, "actor", f.scope, "")
				requireWatchAuthorityError(t, e, errWatchAuthority)
			case "inventory-corrupt":
				g := enrolled.Enrollment
				g.Scope.Project = "foreign"
				if e = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, recordForWatchEnrollment(f.scope, g.ID, &g))
				}); e != nil {
					t.Fatal(e)
				}
				_, e = f.s.ListEnrollments(ctx, "actor", f.scope, "")
				requireWatchAuthorityError(t, e, watch.ErrInvalid)
			case "runner-read":
				f.s.db = watchAuthorityFaultDB{f.s.db, &watchAuthorityFault{kind: "get", table: "watchRunnerEnrollments", at: 1}}
				_, _, e = f.s.ForRunner(ctx, enrolled.Token, f.scope)
				requireWatchAuthorityError(t, e, errWatchAuthority)
			case "runner-owner":
				watchAuthoritySetActorRole(t, f, string(models4datatug.ProjectRoleViewer))
				_, _, e = f.s.ForRunner(ctx, enrolled.Token, f.scope)
				requireWatchAuthorityError(t, e, watch.ErrForbidden)
				_, e = f.s.ListEnrollments(ctx, "actor", f.scope, "")
				requireWatchAuthorityError(t, e, watch.ErrForbidden)
			case "runner-revision":
				server, r, e := f.s.ForRunner(ctx, enrolled.Token, f.scope)
				if e != nil {
					t.Fatal(e)
				}
				g := enrolled.Enrollment
				g.Revision++
				if e = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, recordForWatchEnrollment(f.scope, g.ID, &g))
				}); e != nil {
					t.Fatal(e)
				}
				requireWatchAuthorityError(t, server.Store.RegisterRunner(ctx, r), watch.ErrForbidden)
			case "store-config":
				f.s.limits.MinIntervalSeconds = 1
				_, _, e = f.s.ForRunner(ctx, enrolled.Token, f.scope)
				requireWatchAuthorityError(t, e, watch.ErrInvalid)
			case "user-config":
				f.s.limits.MinIntervalSeconds = 1
				_, e = f.s.ForUser(ctx, "actor", f.scope)
				requireWatchAuthorityError(t, e, watch.ErrInvalid)

			}
		})
	}
	_, e := (&CloudWatchService{}).RunnerBundle(context.Background(), WatchCloudScope{}, "", WatchBundleRequest{ClaimID: "valid-id", Fence: 1})
	requireWatchAuthorityError(t, e, watch.ErrInvalid)
}

type watchAuthorityCapacityTx struct{ dal.ReadTransaction }

func (tx watchAuthorityCapacityTx) Get(ctx context.Context, r record.Record) error {
	if r.Key().Collection() == "watchRunnerCapacity" {
		reflect.ValueOf(r.Data()).Elem().FieldByName("Revision").SetInt(int64(^uint64(0) >> 1))
		r.SetError(nil)
		return nil
	}
	return tx.ReadTransaction.Get(ctx, r)
}
func TestWatchAuthorityCapacityRevisionCannotOverflow(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	e := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := f.s.runnerCapacity(ctx, watchAuthorityCapacityTx{tx}, f.scope, false)
		return e
	})
	requireWatchAuthorityError(t, e, watch.ErrCapacity)
}
