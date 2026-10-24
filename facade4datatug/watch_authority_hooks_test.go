package facade4datatug

import (
	"context"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchAuthorityDefinitionHookNeverTrustsRequestScopeOrPin(t *testing.T) {
	for _, mode := range []string{"canonical", "scope", "owner", "shared-save", "budget-save", "budget-claim"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			d := f.definition
			d.SourceRevision = "untrusted-request-pin"
			want := error(nil)
			switch mode {
			case "scope":
				d.Namespace = "foreign"
				want = watch.ErrForbidden
			case "owner":
				d.Owner = "stranger"
				want = watch.ErrForbidden
			case "shared-save":
				d.Visibility = "shared"
				watchAuthoritySetActorRole(t, f, string(models4datatug.ProjectRoleViewer))
				want = watch.ErrForbidden
			case "budget-save", "budget-claim":
				f.s.db = watchAuthorityFaultDB{f.s.db, &watchAuthorityFault{kind: "get", table: models4datatug.DetectiveChecksCollection, at: 1, err: errWatchSourceBudget}}
				want = watch.ErrCapacity
				if mode == "budget-claim" {
					want = watch.ErrForbidden
				}
			}
			operation := "save"
			if mode == "budget-claim" {
				operation = "claim"
			}
			e := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				revision, e := f.s.admitWatchDefinition(ctx, tx, f.scope, d, operation)
				if want == nil {
					if e != nil || revision == "" || revision == d.SourceRevision {
						t.Fatal("request pin became authority", revision, e)
					}
				} else {
					requireWatchAuthorityError(t, e, want)
				}
				return nil
			})
			if e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestWatchAuthorityRecipientHookUsesCurrentScopeAndOwner(t *testing.T) {
	for _, mode := range []string{"canonical", "scope", "privacy", "shared-current-denied"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			d := f.definition
			user := "actor"
			want := error(nil)
			switch mode {
			case "scope":
				d.Project = "foreign"
				want = watch.ErrForbidden
			case "privacy":
				user = "stranger"
				want = watch.ErrForbidden
			case "shared-current-denied":
				d.Visibility = "shared"
				user = "stranger"
				want = watch.ErrForbidden
			}
			e := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				authority, e := f.s.admitWatchRecipient(ctx, tx, f.scope, d, user)
				if want != nil {
					requireWatchAuthorityError(t, e, want)
				} else if e != nil || authority.Email != "actor@example.test" || authority.AccountID != "personal-1" {
					t.Fatal(authority, e)
				}
				return nil
			})
			if e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestWatchAuthorityClaimBundleRejectsStaleOrUnreadableProof(t *testing.T) {
	for _, mode := range []string{"missing-check", "stale-revision", "artifact-outage", "valid"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			d := f.definition
			if mode == "missing-check" {
				d.CheckID = "missing"
			}

			e := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				if mode != "missing-check" {
					bundle, e := f.s.bundleInTx(ctx, tx, d)
					if e != nil {
						return e
					}
					d.SourceRevision = bundle.SourceRevision
				}
				if mode == "stale-revision" {
					d.SourceRevision = "stale"
				}
				if mode == "artifact-outage" {
					tx = watchAuthorityFaultRead{tx, &watchAuthorityFault{kind: "get", table: models4datatug.ShippingBlobCollection, at: 1}}
				}
				bundle, e := f.s.watchBundleForClaim(ctx, tx, watch.Claim{Definition: d})
				switch mode {
				case "missing-check":
					if e == nil {
						t.Fatal("missing Check admitted")
					}
				case "stale-revision":
					requireWatchAuthorityError(t, e, watch.ErrConflict)
				case "artifact-outage":
					requireWatchAuthorityError(t, e, errWatchAuthority)
				case "valid":
					if e != nil || bundle.SourceRevision != d.SourceRevision || len(bundle.Artifacts) == 0 {
						t.Fatal(bundle, e)
					}
				}
				return nil
			})
			if e != nil {
				t.Fatal(e)
			}
		})
	}
}
