package facade4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-go-core/facade"
)

// ensureBusinessCreateEvidence authorizes the actor before allowing provider
// reads. Core planning binds the exact snapshot but is not applied here. The
// ordinary create transaction still repeats authority and current-service checks.
func (s *SharedProjectService) ensureBusinessCreateEvidence(ctx context.Context, binding SharedProjectCreateBinding, prepared PreparedSharedProjectCreate, at time.Time, userCtx facade.ContextWithUser) error {
	if !isBusinessProjectBinding(binding) || sharedProjectPortAbsent(s.businessEvidence) {
		return nil
	}
	if s.business == nil || binding.Mode != string(s.business.Mode()) {
		return ErrSharedProjectUnauthorized
	}
	err := s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if s.activation != nil {
			request, err := s.explicitCreateRoleRequest(userCtx, tx, binding, at)
			if err != nil {
				return err
			}
			plan, err := s.activation.activator.PlanRoleCapabilityActivationInTransaction(userCtx, tx, request, at)
			if err != nil {
				return ClassifyGitHubProjectCreateError("evidence_authority", ErrSharedProjectUnauthorized, err)
			}
			if sharedProjectPortAbsent(plan) {
				return ErrSharedProjectUnauthorized
			}
		} else if err := s.validatePreparedCreateInTransaction(txCtx, tx, binding, prepared, at); err != nil {
			return err
		}
		_, _, _, err := s.readCurrentProjectOwnerContact(txCtx, tx, binding)
		return err
	})
	if err != nil {
		return WrapGitHubProjectCreateError("evidence_authority", err)
	}
	// No DAL transaction is active while the trusted capability checks freshness
	// and, only when needed, reads the provider and persists fenced evidence.
	scope := contract4paymentus.ServicePurchaseScope{Mode: s.business.Mode(), SpaceID: binding.SpaceID, ServiceID: BusinessProjectServiceID}
	if err := s.businessEvidence.EnsureCurrentSpaceEvidence(ctx, scope); err != nil {
		return WrapGitHubProjectCreateError("service_evidence", err)
	}
	return nil
}
