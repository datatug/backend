package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
)

type accessObjectCatalogFunc func(context.Context, AccessConnectionScope, dataaccess.ConnectionRef) (AccessObjectCatalog, error)

func (f accessObjectCatalogFunc) ResolveAccessObjectCatalog(ctx context.Context, scope AccessConnectionScope, current dataaccess.ConnectionRef) (AccessObjectCatalog, error) {
	return f(ctx, scope, current)
}

func TestAccessObjectCatalogAbsentPreservesConnectionWire(t *testing.T) {
	f := newAccessUnitFixture(t)
	for _, port := range []AccessObjectCatalogPort{nil, accessObjectCatalogFunc(nil)} {
		f.service.options.Objects = port
		view, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope)
		if err != nil || view.ObjectScopes != nil || view.Connection.ID == "" {
			t.Fatalf("absent catalog changed connection view: %v", err)
		}
		encoded, err := json.Marshal(view)
		if err != nil || strings.Contains(string(encoded), `"objectScopes"`) {
			t.Fatal("absent catalog changed existing JSON wire")
		}
	}
}

func TestAccessObjectCatalogSelectedScopeUsesNormalDomainJourney(t *testing.T) {
	f := newAccessUnitFixture(t)
	baseline := f.protect(t, 0)
	original := []dataaccess.ObjectRef{{Namespace: "main", Name: "Customers"}, {Namespace: "販売", Name: strings.Repeat("界", 85) + "A"}}
	calls := 0
	f.service.options.Objects = accessObjectCatalogFunc(func(ctx context.Context, scope AccessConnectionScope, current dataaccess.ConnectionRef) (AccessObjectCatalog, error) {
		calls++
		if ctx.Err() != nil || scope != f.scope || current != baseline.Connection {
			t.Fatal("catalog did not receive current resolved connection")
		}
		return AccessObjectCatalog{Connection: baseline.Connection, Objects: original}, nil
	})
	view, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope)
	if err != nil || len(view.ObjectScopes) != 2 {
		t.Fatalf("trusted choices missing: %v", err)
	}
	for i, scope := range view.ObjectScopes {
		if scope.Connection != baseline.Connection.ID || !reflect.DeepEqual(scope.Objects, []dataaccess.ObjectRef{original[i]}) || !reflect.DeepEqual(scope.Requires, []string{dataaccess.ObjectsExact}) || scope.ValidateMVP([]dataaccess.Permission{dataaccess.DataRead}) != nil {
			t.Fatal("choice is not canonical Core exact scope")
		}
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err = json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	var scopes []map[string]json.RawMessage
	if err = json.Unmarshal(wire["objectScopes"], &scopes); err != nil || len(scopes) != 2 || len(scopes[0]) != 3 {
		t.Fatal("choice JSON must contain exactly connection/objects/requires")
	}
	selected := view.ObjectScopes[0]
	view.ObjectScopes[1].Objects[0].Name = "outside"
	view.ObjectScopes[1].Requires[0] = "future"
	fresh, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope)
	if err != nil || fresh.ObjectScopes[1].Objects[0] != original[1] || fresh.ObjectScopes[0].Requires[0] != dataaccess.ObjectsExact || fresh.ObjectScopes[1].Requires[0] != dataaccess.ObjectsExact {
		t.Fatal("returned choices alias host or sibling arrays")
	}
	original[1].Name = "mutated-after-return"
	if fresh.ObjectScopes[1].Objects[0].Name == original[1].Name {
		t.Fatal("response retained the host descriptor array")
	}
	requested, err := f.service.RequestAccess(context.Background(), f.sam, AccessRequestCommand{AccessProjectScope: f.scope.AccessProjectScope, Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: selected, Reason: "Owned selected exact-table scope", ExpiresAt: f.at.Add(30 * time.Second)}})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("presentation catalog was used as request permission authority")
	}
	approved := f.decide(t, f.owner, requested, dataaccess.Approved)
	listed, err := f.service.ListAccessRequests(context.Background(), f.owner, f.scope)
	if err != nil || len(listed.Grants) != 1 || !reflect.DeepEqual(listed.Grants[0].Grant.Scope, selected) || !reflect.DeepEqual(approved.Grant.Scope, selected) {
		t.Fatal("detail/list/decision lost selected canonical scope")
	}
	resolution, err := f.service.ResolveAccess(context.Background(), f.sam, f.scope)
	if err != nil || len(resolution.Grants) != 1 || !reflect.DeepEqual(resolution.Grants[0].Scope, selected) || calls != 2 {
		t.Fatal("normal Core grant resolution changed the selected scope or consulted presentation authority")
	}
}

func TestAccessObjectCatalogInvalidDescriptorsFailClosed(t *testing.T) {
	for _, name := range []string{"space", "id", "fingerprint", "nil", "empty", "too-many", "duplicate", "glob", "missing-name", "long-name", "bad-utf8", "control", "padding", "bad-namespace", "upstream"} {
		t.Run(name, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			connection := f.protect(t, 0).Connection
			descriptor := AccessObjectCatalog{Connection: connection, Objects: []dataaccess.ObjectRef{{Namespace: "main", Name: "Customers"}}}
			want := ErrAccessControlUnavailable
			switch name {
			case "space":
				descriptor.Connection.Space = "other"
				want = ErrAccessControlDenied
			case "id":
				descriptor.Connection.ID = "other"
				want = ErrAccessControlDenied
			case "fingerprint":
				descriptor.Connection.Fingerprint.EngineIdentity = "replaced"
				want = ErrAccessControlDenied
			case "nil":
				descriptor.Objects = nil
			case "empty":
				descriptor.Objects = []dataaccess.ObjectRef{}
			case "too-many":
				descriptor.Objects = make([]dataaccess.ObjectRef, 129)
			case "duplicate":
				descriptor.Objects = append(descriptor.Objects, descriptor.Objects[0])
			case "glob":
				descriptor.Objects[0].Name = "Customers*"
			case "missing-name":
				descriptor.Objects[0].Name = ""
			case "long-name":
				descriptor.Objects[0].Name = strings.Repeat("x", 257)
			case "bad-utf8":
				descriptor.Objects[0].Name = string([]byte{255})
			case "control":
				descriptor.Objects[0].Name = "Customers\x00"
			case "padding":
				descriptor.Objects[0].Name = " Customers"
			case "bad-namespace":
				descriptor.Objects[0].Namespace = "main?"
			}
			rawErr := errors.New("private upstream error must not escape")
			f.service.options.Objects = accessObjectCatalogFunc(func(context.Context, AccessConnectionScope, dataaccess.ConnectionRef) (AccessObjectCatalog, error) {
				if name == "upstream" {
					return descriptor, rawErr
				}
				return descriptor, nil
			})
			view, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope)
			if !errors.Is(err, want) || errors.Is(err, rawErr) || view.ObjectScopes != nil || view.Connection.ID != "" {
				t.Fatalf("invalid catalog published partial choices: %v", err)
			}
		})
	}
}

func TestAccessObjectCatalogBoundAndCoreNamespaceGrammar(t *testing.T) {
	f := newAccessUnitFixture(t)
	connection := f.protect(t, 0).Connection
	objects := make([]dataaccess.ObjectRef, 128)
	for i := range objects {
		objects[i] = dataaccess.ObjectRef{Name: fmt.Sprintf("table-%d", i)}
	}
	f.service.options.Objects = accessObjectCatalogFunc(func(context.Context, AccessConnectionScope, dataaccess.ConnectionRef) (AccessObjectCatalog, error) {
		return AccessObjectCatalog{Connection: connection, Objects: objects}, nil
	})
	view, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope)
	if err != nil || len(view.ObjectScopes) != 128 || view.ObjectScopes[127].Objects[0] != objects[127] {
		t.Fatal("bounded catalog narrowed valid Core canonical names or empty namespace")
	}
}

func TestAccessObjectCatalogAdmissionAndFreshLifetime(t *testing.T) {
	for _, name := range []string{"foreign", "lost-membership", "agent", "expired", "binding", "changed-source", "cancel-during-port", "expire-during-port"} {
		t.Run(name, func(t *testing.T) {
			f := newAccessUnitFixture(t)
			connection := f.protect(t, 0).Connection
			actor := f.sam
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			f.service.options.Objects = accessObjectCatalogFunc(func(context.Context, AccessConnectionScope, dataaccess.ConnectionRef) (AccessObjectCatalog, error) {
				calls++
				if name == "cancel-during-port" {
					cancel()
				}
				if name == "expire-during-port" {
					f.at = actor.ValidUntil
				}
				return AccessObjectCatalog{Connection: connection, Objects: []dataaccess.ObjectRef{{Namespace: "main", Name: "Customers"}}}, nil
			})
			expectedCalls := 0
			switch name {
			case "foreign":
				actor.Subject.ID = "unlinked"
			case "lost-membership":
				key, _ := models4datatug.NewProjectContactLinkageRecord(contactFixtureRef(f.scope.SpaceID, "sam-contact"))
				value := new(projectContactFixture)
				r := record.NewRecordWithData(key.Key(), value)
				if err := f.db.Get(ctx, r); err != nil {
					t.Fatal(err)
				}
				value.Active = false
				if err := f.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Set(ctx, r) }); err != nil {
					t.Fatal(err)
				}
			case "agent":
				actor.Subject.Kind = dataaccess.Agent
			case "expired":
				actor.ValidUntil = f.at
			case "binding":
				f.connections.err = errors.New("unavailable native identity")
			case "changed-source":
				f.connections.fingerprint.EngineIdentity = "replacement"
			default:
				expectedCalls = 1
			}
			view, err := f.service.ReadAccessProtection(ctx, actor, f.scope)
			if err == nil || view.ObjectScopes != nil || calls != expectedCalls {
				t.Fatalf("%s published stale/unlinked choices: calls%d err%v", name, calls, err)
			}
		})
	}
}

func TestAccessObjectCatalogReturnsScopeForCurrentProtectionIDOnly(t *testing.T) {
	f := newAccessUnitFixture(t)
	connection := dataaccess.ConnectionRef{Space: f.scope.SpaceID, ID: models4datatug.AccessProtectionID(f.scope.ProjectID, f.scope.ConnectionID), Fingerprint: f.connections.fingerprint}
	f.service.options.Objects = accessObjectCatalogFunc(func(context.Context, AccessConnectionScope, dataaccess.ConnectionRef) (AccessObjectCatalog, error) {
		return AccessObjectCatalog{Connection: connection, Objects: []dataaccess.ObjectRef{{Namespace: "main", Name: "Customers"}}}, nil
	})
	view, err := f.service.ReadAccessProtection(context.Background(), f.sam, f.scope)
	if err != nil || len(view.ObjectScopes) != 1 || view.ObjectScopes[0].Connection != connection.ID || view.CanRequest {
		t.Fatal("bootstrap metadata implied a grant or used client catalog ID as Core connection")
	}
}
