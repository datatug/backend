package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

func (f *accessUnitFixture) objectRequest() AccessRequestCommand {
	c := f.requestCommand()
	c.Request.Scope.Objects = []dataaccess.ObjectRef{{Namespace: "main", Name: "customers"}, {Namespace: "main", Name: "orders"}}
	c.Request.Scope.Requires = []string{dataaccess.ObjectsExact}
	return c
}
func checkObjectScope(t *testing.T, scope dataaccess.GrantScope) {
	t.Helper()
	if !reflect.DeepEqual(scope.Objects, []dataaccess.ObjectRef{{Namespace: "main", Name: "customers"}, {Namespace: "main", Name: "orders"}}) || !reflect.DeepEqual(scope.Requires, []string{dataaccess.ObjectsExact}) {
		t.Fatalf("object scope changed: %+v", scope)
	}
}
func TestAccessControlExactObjectsPersistThroughDecisionResolveRevocationExpiry(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	ctx := context.Background()
	c := f.objectRequest()
	requested, e := f.service.RequestAccess(ctx, f.sam, c)
	if e != nil {
		t.Fatal(e)
	}
	checkObjectScope(t, requested.Grant.Scope)
	c.Request.Scope.Objects[0].Name = "outside"
	r, stored := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, requested.Grant.ID)
	if e = f.db.Get(ctx, r); e != nil || stored.DecodeGrant() != nil {
		t.Fatalf("GrantJSON roundtrip %v", e)
	}
	checkObjectScope(t, stored.Grant.Scope)
	refused := f.decide(t, f.owner, requested, dataaccess.Refused)
	checkObjectScope(t, refused.Grant.Scope)
	c = f.objectRequest()
	c.Request.PriorGrant = refused.Grant.ID
	requested, e = f.service.RequestAccess(ctx, f.sam, c)
	if e != nil {
		t.Fatal(e)
	}
	approved := f.decide(t, f.owner, requested, dataaccess.Approved)
	checkObjectScope(t, approved.Grant.Scope)
	resolution, e := f.service.ResolveAccess(ctx, f.sam, f.scope)
	if e != nil || len(resolution.Grants) != 1 || resolution.Grants[0].ID != approved.Grant.ID {
		t.Fatalf("resolve %+v %v", resolution, e)
	}
	checkObjectScope(t, resolution.Grants[0].Scope)
	listed, e := f.service.ListAccessRequests(ctx, f.owner, f.scope)
	if e != nil || len(listed.Grants) != 2 {
		t.Fatalf("list %+v %v", listed, e)
	}
	for _, v := range listed.Grants {
		checkObjectScope(t, v.Grant.Scope)
	}
	revoked := f.decide(t, f.sam, approved, dataaccess.Revoked)
	checkObjectScope(t, revoked.Grant.Scope)
	resolution, e = f.service.ResolveAccess(ctx, f.sam, f.scope)
	if e != nil || len(resolution.Grants) != 0 {
		t.Fatalf("revoke %+v %v", resolution, e)
	}
	c = f.objectRequest()
	c.Request.PriorGrant = revoked.Grant.ID
	requested, e = f.service.RequestAccess(ctx, f.sam, c)
	if e != nil {
		t.Fatal(e)
	}
	approved = f.decide(t, f.owner, requested, dataaccess.Approved)
	checkObjectScope(t, approved.Grant.Scope)
	f.at = f.at.Add(31 * time.Second)
	resolution, e = f.service.ResolveAccess(ctx, f.sam, f.scope)
	if e != nil || len(resolution.Grants) != 0 {
		t.Fatalf("expiry %+v %v", resolution, e)
	}
	listed, e = f.service.ListAccessRequests(ctx, f.sam, f.scope)
	if e != nil {
		t.Fatal(e)
	}
	for _, v := range listed.Grants {
		checkObjectScope(t, v.Grant.Scope)
		if v.Grant.ID == approved.Grant.ID && v.EffectiveState != dataaccess.Expired {
			t.Fatal("expiry not reflected")
		}
	}
}

type objectMutationIDs struct {
	inner  IDGenerator
	mutate func()
}

func (p *objectMutationIDs) NewID(ctx context.Context) (string, error) {
	if p.mutate != nil {
		f := p.mutate
		p.mutate = nil
		f()
	}
	return p.inner.NewID(ctx)
}
func TestAccessControlObjectScopeFrozenBeforeIDGeneratorIO(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	c := f.objectRequest()
	f.service.options.IDs = &objectMutationIDs{inner: f.service.options.IDs, mutate: func() {
		c.Request.Scope.Objects[0].Name = "outside"
		c.Request.Scope.Requires[0] = "future"
		c.Request.Permissions[0] = dataaccess.DataWrite
	}}
	requested, e := f.service.RequestAccess(context.Background(), f.sam, c)
	if e != nil {
		t.Fatal(e)
	}
	checkObjectScope(t, requested.Grant.Scope)
	if !reflect.DeepEqual(requested.Grant.Permissions, []dataaccess.Permission{dataaccess.DataRead}) {
		t.Fatal("permissions aliased")
	}
	r, stored := models4datatug.NewAccessGrantRecord(f.scope.SpaceID, requested.Grant.ID)
	if e = f.db.Get(context.Background(), r); e != nil || stored.DecodeGrant() != nil {
		t.Fatalf("stored grant %v", e)
	}
	checkObjectScope(t, stored.Grant.Scope)
}
func TestAccessControlObjectScopeUnsupportedShapesStillRefused(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	for _, edit := range []func(*dataaccess.AccessRequest){
		func(r *dataaccess.AccessRequest) { r.Permissions = []dataaccess.Permission{dataaccess.DataWrite} },
		func(r *dataaccess.AccessRequest) { r.Permissions = []dataaccess.Permission{dataaccess.QueryRaw} },
		func(r *dataaccess.AccessRequest) { r.Scope.Requires = nil },
		func(r *dataaccess.AccessRequest) { r.Scope.Requires = []string{"future"} },
		func(r *dataaccess.AccessRequest) { r.Scope.Objects = append(r.Scope.Objects, r.Scope.Objects[0]) },
		func(r *dataaccess.AccessRequest) { r.Scope.Objects[0].Name = "customer*" },
		func(r *dataaccess.AccessRequest) { r.Scope.Objects[0].Namespace = "main?" },
		func(r *dataaccess.AccessRequest) {
			r.Scope.Schemas = []dataaccess.Selector{{Kind: "exact", Value: "main"}}
		},
		func(r *dataaccess.AccessRequest) { r.Scope.Records = &dataaccess.RecordScope{} },
		func(r *dataaccess.AccessRequest) { r.Scope.Fields = &dataaccess.FieldScope{} },
	} {
		c := f.objectRequest()
		edit(&c.Request)
		if _, e := f.service.RequestAccess(context.Background(), f.sam, c); e == nil {
			t.Fatalf("unsupported accepted: %+v", c.Request.Scope)
		}
	}
	list, e := f.service.ListAccessRequests(context.Background(), f.sam, f.scope)
	if e != nil || len(list.Grants) != 0 {
		t.Fatal("unsupported scope persisted", e)
	}
}
func TestAccessControlObjectGrantCannotRescueConnectionWidePointResult(t *testing.T) {
	f := newAccessUnitFixture(t)
	f.protect(t, 0)
	requested, e := f.service.RequestAccess(context.Background(), f.sam, f.objectRequest())
	if e != nil {
		t.Fatal(e)
	}
	f.decide(t, f.owner, requested, dataaccess.Approved)
	resolution, e := f.service.ResolveAccess(context.Background(), f.sam, f.scope)
	if e != nil {
		t.Fatal(e)
	}
	authority, e := dataaccess.NewAuthority(f.sam.Subject, resolution.Connection, func(context.Context, dataaccess.ResolveRequest) (dataaccess.Resolution, error) {
		return resolution, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	calls := 0
	result, e := authority.CaptureResult(context.Background(), dataaccess.ResultRequest{Nonce: "controlled-nonce-16", RequestSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}, func(context.Context) ([]byte, error) { calls++; return []byte(`{"record":{"value":"secret"}}`), nil })
	if result != nil {
		result.Close()
	}
	if e == nil || calls != 0 {
		t.Fatal("object grant widened connection capture")
	}
	// Existing fingerprint mismatch remains fail closed with persisted objects.
	f.connections.fingerprint.EngineIdentity = "replaced"
	if _, e = f.service.ResolveAccess(context.Background(), f.sam, f.scope); !errors.Is(e, ErrAccessControlDenied) {
		t.Fatalf("changed source accepted: %v", e)
	}
}
