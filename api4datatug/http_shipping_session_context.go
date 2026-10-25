package api4datatug

import (
	"context"
	"errors"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// WithHostedShippingSessionContext adds native authoring and evidence capture to
// an already authorized project catalog. The base must resolve successfully;
// failures are never converted into an empty, apparently available catalog.
// Explicit invoice/alternate Native dispatch ports are preserved unchanged.
func WithHostedShippingSessionContext(options SessionContextRouteOptions, mounted sessioncontext.MountedDatabase, detective *facade4datatug.DetectiveService, activeAccount func(context.Context, string) error) (SessionContextRouteOptions, error) {
	resolve := options.Resolve
	if resolve == nil {
		return options, facade4datatug.ErrDetectiveUnavailable
	}
	native, err := facade4datatug.NewHostedSessionDetectiveService(facade4datatug.HostedSessionDetectiveOptions{
		Mounted: mounted, Detective: detective, ActiveAccount: activeAccount, Enabled: true,
		AuthorizeContent: shippingSessionAuthorizer(resolve, detective),
	})
	if err != nil {
		return options, err
	}
	// Bind the native account reader to this exact owned project DB port.
	if err = detective.ConfigureShippingSessionContext(native); err != nil {
		return options, err
	}
	options.Resolve = func(ctx context.Context, actor string, selected SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error) {
		original, principal, caps, err := resolve(ctx, actor, selected)
		if err != nil {
			return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, shippingSessionContextError(err)
		}
		if selected.Storage != models4datatug.FirestoreStoreID {
			return original, principal, caps, nil
		}
		if caps.OperationScope == nil {
			return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, sessioncontext.ErrForbidden
		}
		scope := *caps.OperationScope
		actual, err := facade4datatug.SessionOperationScopeFor(mounted, selected.Storage, selected.Project, selected.SpaceID, selected.Project)
		if err != nil || actual != scope || principal.Actor != actor || principal.DatabaseID != scope.DatabaseID || principal.ProjectID != scope.ProjectID {
			return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, sessioncontext.ErrForbidden
		}
		// Explicit absence/disabled metadata is the only catalog omission path.
		// Provider, current-rights, source and storage errors propagate unchanged.
		environments := append([]SessionContextEnvironment(nil), caps.Environments...)
		visited := map[string]bool{}
		for _, env := range caps.Environments {
			if visited[env.EnvironmentID] {
				continue
			}
			visited[env.EnvironmentID] = true
			shipping, subject, available, e := detective.ShippingSessionCatalog(ctx, actor, scope.SpaceID, scope.ProjectID, env.EnvironmentID)
			if e != nil {
				return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, shippingSessionContextError(e)
			}
			if !available {
				continue
			}

			disabled := false
			entry := SessionContextEnvironment{EnvironmentID: shipping.EnvironmentID, IdentityDomain: shipping.IdentityDomain, Title: "Shipping orders", NativeDetective: &disabled, Subjects: []SessionContextSubject{{ID: "shipping-order-id", Label: "Order ID", Subject: subject, Type: apicontract.ValueTypeInteger, Shape: "scalar", Scope: shipping}}}
			environments = append(environments, entry)
			caps.Subjects = append(append([]SessionContextSubject(nil), caps.Subjects...), entry.Subjects...)
		}
		service, principal, err := native.AuthoringService(ctx, actor, scope)
		if err != nil {
			return nil, sessioncontext.Principal{}, SessionContextCapabilities{}, shippingSessionContextError(err)
		}
		caps.Environments = environments
		return service, principal, caps, nil
	}
	options.refreshWorkService()
	return options, nil
}

func shippingSessionContextError(err error) error {
	if errors.Is(err, facade4datatug.ErrDetectiveUnauthorized) || errors.Is(err, facade4datatug.ErrSharedProjectUnauthorized) {
		return sessioncontext.ErrForbidden
	}
	return err
}

// The delegate compares the complete native namespace to freshly admitted
// base metadata before allowing any content scope, including legacy scopes.
func shippingSessionAuthorizer(resolve func(context.Context, string, SessionContextProject) (*sessioncontext.Service, sessioncontext.Principal, SessionContextCapabilities, error), detective *facade4datatug.DetectiveService) func(context.Context, string, facade4datatug.SessionOperationScope, *sessioncontext.Scope) error {
	return func(ctx context.Context, actor string, scope facade4datatug.SessionOperationScope, selected *sessioncontext.Scope) error {
		_, _, caps, err := resolve(ctx, actor, SessionContextProject{Storage: scope.Storage, Project: scope.Project, SpaceID: scope.SpaceID})
		if err != nil {
			return shippingSessionContextError(err)
		}
		if caps.OperationScope == nil || *caps.OperationScope != scope {
			return sessioncontext.ErrForbidden
		}
		if selected == nil {
			return nil
		}
		for _, env := range caps.Environments {
			if env.EnvironmentID == selected.EnvironmentID && env.IdentityDomain == selected.IdentityDomain {
				return nil
			}
		}
		if scope.Storage != models4datatug.FirestoreStoreID {
			return sessioncontext.ErrForbidden
		}
		return shippingSessionContextError(detective.AuthorizeShippingSessionScope(ctx, actor, scope.SpaceID, scope.ProjectID, *selected))
	}
}
