// Copyright 2026 Sneat.co
package host4datatug

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"strconv"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	"github.com/sneat-co/sneat-core-modules/auth/facade4auth"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"github.com/sneat-co/sneat-core-modules/userus/dal4userus"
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
		title = personalAccountTitle
	}
	return facade4datatug.PersonalAccount{ID: string(id), Title: title}, nil
}

// personalAccountTitle labels an account read inside a transaction. It is a
// display label only; gates use the account ID.
const personalAccountTitle = "Personal account"

// ReadPersonalAccountInTransaction reads the user's one existing personal
// space through tx and verifies it as Core's resolver does. It never creates
// a user or a space: a user without one holds no personal plan
// (ErrPersonalAccountUnavailable). A storage failure is returned as is.
func ReadPersonalAccountInTransaction(ctx context.Context, tx dal.ReadTransaction, userID string) (facade4datatug.PersonalAccount, error) {
	if tx == nil || userID == "" {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrPersonalAccountUnavailable
	}
	user, err := dal4userus.GetUserByID(ctx, tx, userID)
	if record.IsNotFound(err) {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrPersonalAccountUnavailable
	}
	if err != nil {
		return facade4datatug.PersonalAccount{}, err
	}
	// Validate before scanning the briefs: stored data may hold a nil brief
	// (spaces: {id: null}), which the scan would dereference. Core's owner
	// check refuses an invalid user anyway.
	if user.Data == nil || user.Data.Validate() != nil {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrPersonalAccountUnavailable
	}
	personal := user.Data.GetSpaceBriefsByType(coretypes.SpaceTypePersonal)
	if len(personal) != 1 {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrPersonalAccountUnavailable
	}
	var spaceID string
	for id := range personal {
		spaceID = id
	}
	err = facade4spaceus.VerifyPersonalSpaceOwner(ctx, tx, userID, coretypes.SpaceID(spaceID))
	if errors.Is(err, facade.ErrUnauthorized) {
		return facade4datatug.PersonalAccount{}, facade4datatug.ErrPersonalAccountUnavailable
	}
	if err != nil {
		return facade4datatug.PersonalAccount{}, err
	}
	return facade4datatug.PersonalAccount{ID: spaceID, Title: personalAccountTitle}, nil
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

var durationUnmarshalers = json.WithUnmarshalers(json.UnmarshalFunc(func(b []byte, d *time.Duration) error {
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return err
	}
	*d = time.Duration(n)
	return nil
}))

func ReadPlanSettings() (PlanSettings, error) {
	var settings PlanSettings
	value := os.Getenv(PlanSettingsEnv)
	if value == "" {
		return settings, errors.New("DataTug personal plan settings are unavailable")
	}
	if err := json.Unmarshal([]byte(value), &settings, durationUnmarshalers); err != nil {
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
