package facade4datatug

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	coreSpaceFacade "github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dbo4userus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type evidenceEnsurerFunc func(context.Context, contract4paymentus.ServicePurchaseScope) error

func (f evidenceEnsurerFunc) EnsureCurrentSpaceEvidence(ctx context.Context, scope contract4paymentus.ServicePurchaseScope) error {
	return f(ctx, scope)
}

// The first transaction is authority-only: ANY attempted write panics through
// the absent WriteSession, including an accidental Apply of Core's plan.
type evidencePreflightDB struct {
	dal.DB
	active       bool
	transactions int
}
type evidenceReadOnlyPlanTx struct {
	dal.ReadTransaction
	dal.WriteSession
	id string
}

func (tx evidenceReadOnlyPlanTx) ID() string { return tx.id }
func (db *evidencePreflightDB) RunReadwriteTransaction(ctx context.Context, fn dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		db.transactions++
		db.active = true
		defer func() { db.active = false }()
		if db.transactions == 1 {
			return fn(ctx, evidenceReadOnlyPlanTx{ReadTransaction: tx, id: tx.ID()})
		}
		return fn(ctx, tx)
	}, opts...)
}

func TestBusinessEvidenceRefreshCreateAuthorityAndFinalRecheck(t *testing.T) {
	for _, native := range []bool{false, true} {
		for _, github := range []bool{false, true} {
			for _, state := range []string{"fresh", "stale", "role denied", "contact denied", "provider failure", "revoked after refresh"} {
				name := state
				if native {
					name += "/native"
				} else {
					name += "/prepared"
				}
				if github {
					name += "/github"
				} else {
					name += "/project"
				}
				t.Run(name, func(t *testing.T) {
					raw := sneatcoretesting.NewMemoryDB()
					const space = "genericbusinessspace"
					seedPaidOwnerContact(t, raw, space)
					role := const4contactus.SpaceMemberRoleOwner
					if state == "role denied" {
						role = "member"
					}
					seedCoreSpaceWithRole(t, raw, space, "actor", role)
					if state == "contact denied" {
						r, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(space, "owner-contact"))
						paidUpdate(t, raw, r.Key(), "active", false)
					}
					db := &evidencePreflightDB{DB: raw}
					access := validPaymentusBusinessAccess(sharedTestTime)
					access.Scope.SpaceID = space
					access.PayerSpaceID = space
					reader := &businessCurrentServiceReader{access: access}
					if state == "stale" {
						reader.err = contract4paymentus.ErrCurrentSpaceServiceUnavailable
					}
					authority := &sharedAuthority{}
					if state == "role denied" {
						authority.check = func(context.Context, dal.ReadwriteTransaction, SharedProjectCreateBinding, time.Time) error {
							return ErrSharedProjectUnauthorized
						}
					}
					calls := 0
					providerErr := errors.New("provider unavailable")
					ensurer := evidenceEnsurerFunc(func(ctx context.Context, scope contract4paymentus.ServicePurchaseScope) error {
						calls++
						if db.active || dal.GetTransaction(ctx) != nil {
							t.Fatal("provider capability called inside DAL transaction")
						}
						if scope != access.Scope {
							t.Fatalf("scope=%+v want=%+v", scope, access.Scope)
						}
						if state == "provider failure" {
							return providerErr
						}
						reader.err = nil
						if state == "revoked after refresh" {
							if native {
								user := dbo4userus.NewUserEntry("actor")
								if err := raw.Get(context.Background(), user.Record); err != nil {
									t.Fatal(err)
								}
								user.Data.Spaces[space].Roles = []string{const4contactus.SpaceMemberRoleMember}
								if err := raw.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, user.Record) }); err != nil {
									t.Fatal(err)
								}
							} else {
								authority.check = func(context.Context, dal.ReadwriteTransaction, SharedProjectCreateBinding, time.Time) error {
									return ErrSharedProjectUnauthorized
								}
							}
						}
						return nil
					})
					options := BusinessSharedProjectOptions{AccessPolicy: BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: subscriptions.ModeLive}, ServiceReader: reader, EvidenceEnsurer: ensurer, ContactLinks: paidFixtureOwnerLinks()}
					var service *SharedProjectService
					var err error
					if native {
						service, err = NewActivatingBusinessSharedProjectService(db, &sharedCounterIDs{}, advancingBusinessClock(), options, SharedProjectActivationOptions{Activator: coreSpaceFacade.NewCapabilityAuthority(), RequiredRoles: []string{const4contactus.SpaceMemberRoleOwner}})
					} else {
						service, err = NewBusinessSharedProjectService(db, &sharedCounterIDs{}, authority, advancingBusinessClock(), options)
					}

					if err != nil {
						t.Fatal(err)
					}
					ctx := facade.NewContextWithUserID(context.Background(), "actor")
					repo := githubRepo()
					var first string
					if github {
						command := githubCommand()
						command.SpaceID = space
						got, e := service.CreateGitHubProject(ctx, command, repo)
						err = e
						first = got.SharedProjectID
					} else {
						command := sharedCommand()
						command.SpaceID = space
						got, e := service.Create(ctx, command)
						err = e
						first = got.ProjectID
					}
					switch state {
					case "role denied", "contact denied":
						if err == nil || calls != 0 || reader.calls != 0 {
							t.Fatalf("unauthorized read provider: err=%v ensure=%d reads=%d", err, calls, reader.calls)
						}
					case "provider failure":
						if !errors.Is(err, providerErr) || calls != 1 || reader.calls != 0 {
							t.Fatalf("failure lost or proceeded: %v calls=%d reads=%d", err, calls, reader.calls)
						}
					case "revoked after refresh":
						if err == nil || calls != 1 {
							t.Fatalf("revocation accepted: %v calls=%d", err, calls)
						}
					default:
						if err != nil || calls != 1 || first == "" {
							t.Fatalf("creation: %v ensure=%d id=%s", err, calls, first)
						}
						// The same immutable command can be replayed after another evidence age.
						reader.err = contract4paymentus.ErrCurrentSpaceServiceUnavailable
						var second string
						if github {
							command := githubCommand()
							command.SpaceID = space
							got, e := service.CreateGitHubProject(ctx, command, repo)
							err = e
							second = got.SharedProjectID
						} else {
							command := sharedCommand()
							command.SpaceID = space
							got, e := service.Create(ctx, command)
							err = e
							second = got.ProjectID
						}
						if err != nil || second != first || calls != 2 {
							t.Fatalf("replay: %v id=%s/%s ensure=%d", err, first, second, calls)
						}
					}
					if err != nil && repo.commitCount != 0 {
						t.Fatal("denied command wrote GitHub")
					}
				})
			}
		}
	}
}

func TestEnsureBusinessCreateEvidence_MoreBranches(t *testing.T) {
	ctx := context.Background()
	userCtx := facade.NewContextWithUserID(ctx, "actor")
	at := time.Now().UTC()
	binding := SharedProjectCreateBinding{
		Mode:          "live",
		SpaceID:       "space1",
		ActorID:       "actor",
		PayerID:       "space1",
		Product:       BusinessProjectProductID,
		RequestDigest: strings.Repeat("0", 64),
	}
	prepared := PreparedSharedProjectCreate{Binding: binding}

	// 1. s.business == nil
	s1 := &SharedProjectService{businessEvidence: evidenceEnsurerFunc(func(context.Context, contract4paymentus.ServicePurchaseScope) error { return nil })}
	if err := s1.ensureBusinessCreateEvidence(ctx, binding, prepared, at, userCtx); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on nil business, got %v", err)
	}

	// 2. binding.Mode != string(s.business.Mode())
	raw := sneatcoretesting.NewMemoryDB()
	s2 := &SharedProjectService{
		db:               raw,
		businessEvidence: evidenceEnsurerFunc(func(context.Context, contract4paymentus.ServicePurchaseScope) error { return nil }),
		business:         &BusinessProjectAccessVerifier{mode: subscriptions.ModeTest},
	}
	if err := s2.ensureBusinessCreateEvidence(ctx, binding, prepared, at, userCtx); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on mode mismatch, got %v", err)
	}

	// 3. explicitCreateRoleRequest error (userCtx == nil triggers ErrSharedProjectActivationUnavailable at line 25-26)
	s3 := &SharedProjectService{
		db:               raw,
		businessEvidence: evidenceEnsurerFunc(func(context.Context, contract4paymentus.ServicePurchaseScope) error { return nil }),
		business:         &BusinessProjectAccessVerifier{mode: subscriptions.ModeLive},
		activation:       &sharedProjectActivation{},
	}
	err3 := s3.ensureBusinessCreateEvidence(ctx, binding, prepared, at, nil)
	if !errors.Is(err3, ErrSharedProjectActivationUnavailable) {
		t.Fatalf("expected ErrSharedProjectActivationUnavailable on nil userCtx, got %v", err3)
	}

	// 4. sharedProjectPortAbsent(plan) (line 32-33)
	fakeActivator := &transactionalActivatorProbe{plan: nil, err: nil}
	s4 := &SharedProjectService{
		db:               raw,
		businessEvidence: evidenceEnsurerFunc(func(context.Context, contract4paymentus.ServicePurchaseScope) error { return nil }),
		business:         &BusinessProjectAccessVerifier{mode: subscriptions.ModeLive},
		activation:       &sharedProjectActivation{activator: fakeActivator},
	}
	err4 := s4.ensureBusinessCreateEvidence(ctx, binding, prepared, at, userCtx)
	if !errors.Is(err4, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on nil plan, got %v", err4)
	}
}
