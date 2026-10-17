// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-core-modules/auth/facade4auth"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-go-core/coretypes"
	"github.com/sneat-co/sneat-go-core/facade"
)

// PersonalAccountForCheckout uses only an auth-account already verified by
// Firebase Admin for the signed-in buyer. The core resolver performs its own
// fresh provider match before creating a missing user.
func PersonalAccountForCheckout(ctx context.Context, db dal.DB, userID string, bootstrap *facade4auth.VerifiedPersonalBootstrap) (facade4datatug.PersonalAccount, error) {
	if db == nil || userID == "" {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrPersonalAccountUnavailable
	}
	userCtx := facade.NewContextWithUserID(facade.WithSneatDB(ctx, db), userID)
	id, err := facade4auth.ResolvePersonalSpace(userCtx, bootstrap)
	if err != nil {
		return facade4datatug.PersonalAccount{}, err
	}
	space, err := facade4spaceus.GetSpaceByID(ctx, db, id)
	if err != nil || space.Data == nil {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrPersonalAccountUnavailable
	}
	title := space.Data.Title
	if title == "" {
		// The core signup path may create an untitled personal space. This
		// display label is not used as authority or a persisted plan fact.
		title = "Personal account"
	}
	return facade4datatug.PersonalAccount{ID: string(id), Title: title}, nil
}

// PersonalOwner verifies current ownership inside the caller's transaction.
func PersonalOwner() facade4datatug.PersonalPlanOwnerPort { return personalOwner{} }

type personalOwner struct{}

func (personalOwner) VerifyPersonalOwner(ctx context.Context, tx dal.ReadTransaction, buyerID, accountID string) error {
	return facade4spaceus.VerifyPersonalSpaceOwner(ctx, tx, buyerID, coretypes.SpaceID(accountID))
}

// The reviewed deployment configuration is versioned and must supply every
// allowance and model choice. An absent or malformed value closes plan reads
// and new paid effects; it never invents an allowance.
const PlanSettingsEnv = "DATATUG_PERSONAL_PLAN_SETTINGS_JSON"

type PlanSettings struct {
	Version            string                    `json:"version"`
	ProjectGuestsKnown bool                      `json:"projectGuestsKnown"`
	Config             facade4datatug.PlanConfig `json:"config"`
}

func ReadPlanSettings() (PlanSettings, error) {
	var settings PlanSettings
	value := os.Getenv(PlanSettingsEnv)
	if value == "" {
		return settings, errors.New("DataTug personal plan settings are unavailable")
	}
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return PlanSettings{}, errors.New("DataTug personal plan settings are invalid")
	}
	if settings.Version == "" || !settings.ProjectGuestsKnown {
		return PlanSettings{}, errors.New("DataTug personal plan settings are unversioned")
	}
	return settings, nil
}

type configuredPlan struct{}

func PlanConfiguration() facade4datatug.PlanConfigReader { return configuredPlan{} }

func (configuredPlan) ReadPlanConfig(context.Context, string, time.Time) (facade4datatug.PlanConfig, error) {
	settings, err := ReadPlanSettings()
	return settings.Config, err
}
