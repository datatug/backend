package api4datatug

import (
	"context"
	"errors"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
	"testing"
	"time"
)

func TestShippingSessionHelperPreservesAlternatePortsAndRejectsForgedIdentity(t *testing.T) {
	ctx := context.Background()
	mount := sessionContextUnitMount{db: sneatcoretesting.NewMemoryDB(), id: "mounted", engine: "firestore"}
	ports := deniedSessionContactPorts{}
	project, err := facade4datatug.NewDetectiveSharedProjectService(mount.db, fakeIDs{}, time.Now, &facade4datatug.PaidProjectOwnerLinksOptions{Roles: facade4datatug.ProjectRoleCatalog{Version: "test", Roles: []string{"owner"}, OwnerRole: "owner"}, Owner: ports, Contacts: ports})
	if err != nil {
		t.Fatal(err)
	}
	detective, err := facade4datatug.NewDetectiveService(project, neverSessionQueryExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	active := func(context.Context, string) error { return nil }
	if _, e := WithHostedShippingSessionContext(SessionContextRouteOptions{}, mount, detective, active); e == nil {
		t.Fatal("missing base accepted")
	}
	empty := SessionContextRouteOptions{Resolve: func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, nil
	}}
	if _, e := WithHostedShippingSessionContext(empty, nil, detective, active); e == nil {
		t.Fatal("missing mount accepted")
	}
	if _, e := WithHostedShippingSessionContext(empty, mount, nil, active); e == nil {
		t.Fatal("missing detective accepted")
	}
	if _, e := WithHostedShippingSessionContext(empty, mount, detective, nil); e == nil {
		t.Fatal("missing account provider accepted")
	}
	scope, e := facade4datatug.SessionOperationScopeFor(mount, "firestore", "p", "s", "p")
	if e != nil {
		t.Fatal(e)
	}
	originalNative, e := facade4datatug.NewHostedSessionDetectiveService(facade4datatug.HostedSessionDetectiveOptions{Mounted: mount, Detective: detective, ActiveAccount: active, AuthorizeContent: func(context.Context, string, facade4datatug.SessionOperationScope, *sessioncontext.Scope) error {
		return nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	selected := SessionContextProject{Storage: "firestore", SpaceID: "s", Project: "p"}
	for _, tc := range []string{"base-denied", "base-unavailable", "nil-scope", "foreign-namespace", "foreign-actor", "foreign-db", "foreign-project", "invalid-locator", "github"} {
		t.Run(tc, func(t *testing.T) {
			principal := sessioncontext.Principal{Actor: "actor", DatabaseID: scope.DatabaseID, ProjectID: scope.ProjectID}
			caps := SessionContextCapabilities{OperationScope: &scope}
			var failure error
			chosen := selected
			switch tc {
			case "base-denied":
				failure = facade4datatug.ErrDetectiveUnauthorized
			case "base-unavailable":
				failure = facade4datatug.ErrDetectiveUnavailable
			case "nil-scope":
				caps.OperationScope = nil
			case "foreign-namespace":
				changed := scope
				changed.NamespaceID = "foreign"
				caps.OperationScope = &changed
			case "foreign-actor":
				principal.Actor = "foreign"
			case "foreign-db":
				principal.DatabaseID = "foreign"
			case "foreign-project":
				principal.ProjectID = "foreign"
			case "invalid-locator":
				chosen.Project = "../bad"
			case "github":
				chosen.Storage = "github.com"
			}
			base := SessionContextRouteOptions{Native: originalNative, Resolve: func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
				return nil, principal, caps, failure
			}}
			options, e := WithHostedShippingSessionContext(base, mount, detective, active)
			if e != nil {
				t.Fatal(e)
			}
			if options.Native != originalNative {
				t.Fatal("explicit Native port replaced")
			}
			_, gotPrincipal, got, e := options.Resolve(ctx, "actor", chosen)
			if tc == "github" {
				if e != nil || gotPrincipal != principal || got.OperationScope != caps.OperationScope {
					t.Fatal("alternate GitHub resolver changed")
				}
				return
			}
			if e == nil {
				t.Fatal("unproven authority accepted")
			}
			if tc == "base-denied" && !errors.Is(e, sessioncontext.ErrForbidden) {
				t.Fatal(e)
			}
			if tc == "base-unavailable" && !errors.Is(e, facade4datatug.ErrDetectiveUnavailable) {
				t.Fatal(e)
			}
			if gotPrincipal != (sessioncontext.Principal{}) || got.OperationScope != nil {
				t.Fatal("error leaked metadata")
			}
		})
	}
}
func TestShippingSessionAuthorizerRechecksExactScopeAndDelegate(t *testing.T) {
	ctx := context.Background()
	scope := facade4datatug.SessionOperationScope{Storage: "firestore", Project: "p", SpaceID: "s", ProjectID: "p", DatabaseID: "d", NamespaceID: "n"}
	chosen := sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "invoice"}
	caps := SessionContextCapabilities{OperationScope: &scope, Environments: []SessionContextEnvironment{{EnvironmentID: chosen.EnvironmentID, IdentityDomain: chosen.IdentityDomain}}}
	var failure error
	delegate := func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		return nil, sessioncontext.Principal{}, caps, failure
	}
	authorize := shippingSessionAuthorizer(delegate, &facade4datatug.DetectiveService{})
	if e := authorize(ctx, "actor", scope, nil); e != nil {
		t.Fatal(e)
	}
	if e := authorize(ctx, "actor", scope, &chosen); e != nil {
		t.Fatal(e)
	}
	wrong := scope
	wrong.NamespaceID = "wrong"
	if e := authorize(ctx, "actor", wrong, &chosen); !errors.Is(e, sessioncontext.ErrForbidden) {
		t.Fatal(e)
	}
	caps.OperationScope = nil
	if e := authorize(ctx, "actor", scope, nil); !errors.Is(e, sessioncontext.ErrForbidden) {
		t.Fatal(e)
	}
	caps.OperationScope = &scope
	failure = facade4datatug.ErrSharedProjectUnauthorized
	if e := authorize(ctx, "actor", scope, nil); !errors.Is(e, sessioncontext.ErrForbidden) {
		t.Fatal(e)
	}
	failure = nil
	foreign := sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "not-admitted"}
	github := scope
	github.Storage = "github.com"
	caps.OperationScope = &github
	if e := authorize(ctx, "actor", github, &foreign); !errors.Is(e, sessioncontext.ErrForbidden) {
		t.Fatal(e)
	}
}
