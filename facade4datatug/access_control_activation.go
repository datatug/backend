package facade4datatug

import (
	"context"
	"errors"
	"math"
	"slices"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/models/dbmodels"
)

type AccessDecisionActivationCommand struct {
	SpaceID          string `json:"spaceID"`
	Enabled          bool   `json:"enabled"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

type AccessDecisionActivationView struct {
	SpaceID string `json:"spaceID"`
	contract4spaceus.DataAccessDecisionState
}

func snapshotDecisionOperators(values map[string][]dataaccess.Subject, realm string) (map[string][]dataaccess.Subject, error) {
	result := make(map[string][]dataaccess.Subject, len(values))
	for space, actors := range values {
		if models4datatug.ValidateSharedProjectIdentifier(space) != nil || len(actors) == 0 {
			return nil, ErrAccessControlInvalid
		}
		for _, actor := range actors {
			if actor.Validate() != nil || actor.Kind != dataaccess.User || actor.Realm != realm {
				return nil, ErrAccessControlInvalid
			}
		}
		result[space] = slices.Clone(actors)
	}
	return result, nil
}

// spaceDecisionsEnabled reads current metadata and native lifecycle on the
// business transaction. This bounded composition supports qualified roots only;
// child authority requires its own native contract and is unavailable here.
func (s *AccessControlService) spaceDecisionsEnabled(ctx context.Context, tx dal.ReadSession, space string) (bool, error) {
	if !s.options.DecisionsEnabled || sharedProjectPortAbsent(s.options.SpaceDecisions) || sharedProjectPortAbsent(s.options.Project.rootLifecycle) {
		return false, nil
	}
	state, err := s.options.SpaceDecisions.ReadInSession(ctx, tx, coretypes.SpaceID(space))
	if err != nil {
		return false, err
	}
	if !state.Enabled || state.Revision < 1 {
		return false, nil
	}
	native, err := s.options.Project.rootLifecycle.ReadRootSpaceLifecycleInSession(ctx, tx, coretypes.SpaceID(space))
	if err != nil {
		return false, err
	}
	return ctx.Err() == nil && native.Validate() == nil && string(native.SpaceID) == space && native.ParentSpaceID == "" && native.Status == dbmodels.StatusActive, nil
}

func (s *AccessControlService) admitDecisionOperator(ctx context.Context, actor AccessActor, space string) error {
	if s == nil || sharedProjectPortAbsent(ctx) || sharedProjectPortAbsent(s.options.SpaceDecisions) {
		return ErrAccessControlUnavailable
	}
	if models4datatug.ValidateSharedProjectIdentifier(space) != nil {
		return ErrAccessControlInvalid
	}
	if !s.options.DecisionsEnabled || actor.Subject.Validate() != nil || actor.Subject.Kind != dataaccess.User || actor.Subject.Realm != s.options.Realm || !slices.Contains(s.decisionOperators[space], actor.Subject) || s.currentActor(actor, true) != nil {
		return ErrAccessControlDenied
	}
	return ctx.Err()
}

func (s *AccessControlService) ReadAccessDecisionActivation(ctx context.Context, actor AccessActor, space string) (AccessDecisionActivationView, error) {
	actor = snapshotAccessActor(actor)
	var result AccessDecisionActivationView
	if err := s.admitDecisionOperator(ctx, actor, space); err != nil {
		return result, err
	}
	ctx, cancel := s.actorContext(ctx, actor, true)
	defer cancel()
	err := s.options.Project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := s.admitDecisionOperator(ctx, actor, space); err != nil {
			return err
		}
		state, err := s.options.SpaceDecisions.ReadInSession(ctx, tx, coretypes.SpaceID(space))
		if err != nil {
			return err
		}
		result = AccessDecisionActivationView{SpaceID: space, DataAccessDecisionState: state}
		return s.currentActor(actor, true)
	})
	if err == nil {
		err = s.admitDecisionOperator(ctx, actor, space)
	}
	if err != nil {
		return AccessDecisionActivationView{}, err
	}
	return result, nil
}

func (s *AccessControlService) SetAccessDecisionActivation(ctx context.Context, actor AccessActor, command AccessDecisionActivationCommand) (AccessDecisionActivationView, error) {
	actor = snapshotAccessActor(actor)
	var result AccessDecisionActivationView
	if err := s.admitDecisionOperator(ctx, actor, command.SpaceID); err != nil {
		return result, err
	}
	if command.ExpectedRevision < 0 || command.ExpectedRevision >= math.MaxInt64-1 {
		return result, ErrAccessControlInvalid
	}
	ctx, cancel := s.actorContext(ctx, actor, true)
	defer cancel()
	id, err := s.newID(ctx)
	if err != nil {
		return result, err
	}
	err = s.options.Project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := s.admitDecisionOperator(ctx, actor, command.SpaceID); err != nil {
			return err
		}
		state, err := s.options.SpaceDecisions.CompareAndSetInSession(ctx, tx, coretypes.SpaceID(command.SpaceID), command.ExpectedRevision, command.Enabled, actor.Subject.ID, s.options.Project.now().UTC())
		if errors.Is(err, contract4spaceus.ErrDataAccessDecisionsConflict) {
			return ErrAccessControlConflict
		}
		if err != nil {
			return err
		}
		action := "access.decisions.disabled"
		if state.Enabled {
			action = "access.decisions.enabled"
		}
		if err = s.event(ctx, tx, command.SpaceID, id, "", "", "", action, actor, state.Revision, s.options.Project.now().UTC()); err != nil {
			return err
		}
		result = AccessDecisionActivationView{SpaceID: command.SpaceID, DataAccessDecisionState: state}
		return s.admitDecisionOperator(ctx, actor, command.SpaceID)
	})
	if err == nil {
		err = s.admitDecisionOperator(ctx, actor, command.SpaceID)
	}
	if err != nil {
		return AccessDecisionActivationView{}, err
	}
	return result, nil
}
