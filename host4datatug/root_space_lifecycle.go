// Copyright 2026 Sneat.co
package host4datatug

import (
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
)

// RootSpaceLifecycle returns Core's typed native root Space lifecycle
// authority. DataTug product code consumes the contract; epoch minting and
// archive/restore status policy stay in Core.
func RootSpaceLifecycle() contract4spaceus.RootSpaceLifecycleAuthority {
	return facade4spaceus.NewRootSpaceLifecycleAuthority()
}
