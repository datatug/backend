// Package datatugext exposes the DataTug extension config for the platform host
// to compose. The host supplies the adapter for the domain's IDGenerator port,
// which keeps the domain free of any platform or third-party id library.
package datatugext

import (
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/const4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/extension"
)

// SpaceProfile is DataTug's single Space registration profile: a cloud
// project's dedicated Space is a member-managed group (decision 0006), and a
// create request cannot name another type. Business keeps creating company
// Spaces through checkout.
var SpaceProfile = extension.SpaceRegistrationProfile{SpaceType: coretypes.SpaceTypeGroup}

// Extension returns the DataTug extension config: its module identity, its HTTP
// routes, and the host-supplied IDGenerator adapter.
func Extension(ids facade4datatug.IDGenerator) extension.Config {
	return ExtensionWithPlan(ids, api4datatug.PlanRouteOptions{})
}

// ExtensionWithPlan binds the host's trusted authentication and plan adapters.
func ExtensionWithPlan(ids facade4datatug.IDGenerator, plan api4datatug.PlanRouteOptions) extension.Config {
	registerSpaceDataCleanup()
	return extension.NewExtension(
		const4datatug.ExtensionID,
		extension.RegisterRoutes(func(handle extension.HTTPHandleFunc) {
			api4datatug.RegisterHttpRoutesWithPlan(handle, ids, plan)
		}),
		extension.RegisterSpaceProfile(SpaceProfile),
	)
}

// ExtensionWithOptions is a separate, additive composition surface. Existing
// hosts using ExtensionWithPlan keep shared creation unregistered.
func ExtensionWithOptions(ids facade4datatug.IDGenerator, options api4datatug.RouteOptions) extension.Config {
	registerSpaceDataCleanup()
	return extension.NewExtension(
		const4datatug.ExtensionID,
		extension.RegisterRoutes(func(handle extension.HTTPHandleFunc) {
			api4datatug.RegisterHttpRoutesWithOptions(handle, ids, options)
		}),
		extension.RegisterSpaceProfile(SpaceProfile),
	)
}

// registerSpaceDataCleanup registers DataTug's participant in Core's
// delete_space, which refuses to delete a Space while any loaded module has
// none. Registering again replaces it, so every composition may call it.
func registerSpaceDataCleanup() {
	facade4spaceus.RegisterSpaceDataCleanupParticipant(coretypes.ExtID(const4datatug.ExtensionID), facade4datatug.SpaceDataCleanupParticipant())
}
