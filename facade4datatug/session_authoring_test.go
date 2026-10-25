package facade4datatug

import (
	"context"
	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/facade"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"testing"
)

func TestNativeAuthoringUsesSameRepositoryWithoutExecutorAuthority(t *testing.T) {
	s, a, request, _, _ := shippingEvidenceFixtureWithCase(t, false)
	host := s.shippingSessions
	ctx := context.Background()
	scope, err := SessionOperationScopeFor(host.options.Mounted, "firestore", a.ProjectID, a.SpaceID, a.ProjectID)
	assetAssert.NoError(t, err)
	service, p, err := host.AuthoringService(ctx, "actor", scope)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, false, p.Executor)
	snap, err := service.GetSnapshot(ctx, p, request.Evidence.Context.SessionID)
	assetAssert.NoError(t, err)
	assetAssert.Equal(t, request.Evidence.Context.ExpectedSessionVersion, snap.Session.Version)
	foreign := p
	foreign.Actor = "foreign"
	_, err = service.GetSnapshot(ctx, foreign, snap.Session.ID)
	assetAssert.ErrorIs(t, err, sessioncontext.ErrForbidden)
	executor := p
	executor.Executor = true
	_, err = service.GetSnapshot(ctx, executor, snap.Session.ID)
	assetAssert.ErrorIs(t, err, sessioncontext.ErrForbidden)
	invalid := scope
	invalid.NamespaceID = "wrong"
	_, zero, err := host.AuthoringService(ctx, "actor", invalid)
	assetAssert.Error(t, err)
	assetAssert.Empty(t, zero)
	host.options.ActiveAccount = func(context.Context, string) error { return ErrDetectiveUnauthorized }
	_, err = service.GetSnapshot(ctx, p, snap.Session.ID)
	assetAssert.ErrorIs(t, err, sessioncontext.ErrForbidden)
	_, zero, err = host.AuthoringService(ctx, "actor", scope)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnauthorized)
	assetAssert.Empty(t, zero)
}

func TestNativeSessionAccountReaderRequiresExactPrivateOwner(t *testing.T) {
	f := newHostedSessionFixture(t)
	repo, _, _, principal, err := f.bridge.owner(f.ctx, "actor", f.scope)
	assetAssert.NoError(t, err)
	execution := sessionNativeExecution{repo: repo, principal: principal}
	foreign := sneatcoretesting.NewMemoryDB()
	assetAssert.Equal(t, f.db.ID(), foreign.ID())
	assetAssert.NoError(t, f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		ambient := dal.NewContextWithTransaction(ctx, tx)
		_, ok := NativeSessionAccountReader(ambient, "actor", f.db)
		assetAssert.Equal(t, false, ok)
		bound := execution.fenceContext(ctx, tx, f.db)
		actual, ok := NativeSessionAccountReader(bound, "actor", f.db)
		assetAssert.Equal(t, true, ok)
		if !sameNativePort(tx, actual.(*nativeSessionAccountReadTransaction).ReadTransaction) {
			t.Fatal("exact owner reader changed")
		}
		assetAssert.Equal(t, "actor", facade.GetUserContext(bound).GetUserID())
		for _, actor := range []string{"", "foreign"} {
			_, ok = NativeSessionAccountReader(bound, actor, f.db)
			assetAssert.Equal(t, false, ok)
		}
		_, ok = NativeSessionAccountReader(bound, "actor", foreign)
		assetAssert.Equal(t, false, ok)
		noReader := context.WithValue(ctx, sessionNativeAuthorizationKey{}, sessionNativeAuthorization{Actor: "actor", Database: f.db})
		_, ok = NativeSessionAccountReader(noReader, "actor", f.db)
		assetAssert.Equal(t, false, ok)

		replaced := dal.NewContextWithTransaction(bound, &nativeSessionAccountReadTransaction{ReadTransaction: tx})
		_, ok = NativeSessionAccountReader(replaced, "actor", f.db)
		assetAssert.Equal(t, false, ok)
		typednil := dal.NewContextWithTransaction(bound, (*nativeSessionAccountReadTransaction)(nil))
		_, ok = NativeSessionAccountReader(typednil, "actor", f.db)
		assetAssert.Equal(t, false, ok)
		underlying := nonComparableNativeReader{ReadTransaction: tx, values: []string{"noncomparable-driver"}}
		wrapped := execution.fenceContext(ctx, underlying, f.db)
		reusable, ok := NativeSessionAccountReader(wrapped, "actor", f.db)
		assetAssert.Equal(t, true, ok)
		// Actual read must still delegate to the supplied underlying reader.
		project, _ := models4datatug.NewSharedProjectRecord(f.scope.SpaceID, f.scope.ProjectID)
		assetAssert.NoError(t, reusable.Get(wrapped, project))
		changed := dal.NewContextWithTransaction(bound, nonComparableNativeReader{ReadTransaction: tx, values: []string{"foreign"}})
		_, ok = NativeSessionAccountReader(changed, "actor", f.db)
		assetAssert.Equal(t, false, ok)
		return nil
	}))
	assetAssert.Equal(t, false, sameNativePort(nil, nil))
	assetAssert.Equal(t, false, sameNativePort([]int{1}, []int{1}))
}

type nonComparableNativeReader struct {
	dal.ReadTransaction
	values []string
}
