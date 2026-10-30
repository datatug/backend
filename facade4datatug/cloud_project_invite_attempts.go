// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

// Invite pins are 4 digits, so answers that tell a right pin from a wrong one
// are limited per caller and invite. A caller gets this many attempts in a
// window that starts at their first attempt: about 1 chance in 2,000 a day.
const (
	cloudInviteAttemptLimit  = 5
	cloudInviteAttemptWindow = 24 * time.Hour
)

// verifyCloudInvitePinAttempt is verifyCloudInvitePin for an answer that
// discloses whether the pin is right. The attempt is counted before the pin is
// compared, so parallel guesses cannot pass together, and once the attempts are
// used up even the right pin is refused, so the refusal says nothing about it.
// A valid pin clears the count. Other callers have their own count, so nobody
// can lock the invited friend out.
func (s *SharedProjectService) verifyCloudInvitePinAttempt(ctx context.Context, actorID, contactID string, command CloudProjectJoinCommand, at time.Time) (claimed bool, err error) {
	state, err := s.sharing.invites.ReadInvite(ctx, command.SpaceID, command.InviteID)
	if err != nil || command.Pin == "" {
		// Nothing was compared: an outage or a missing pin uses up no attempt.
		return false, ErrCloudProjectInviteInvalid
	}
	if err = s.countCloudInvitePinAttempt(ctx, actorID, command, at); err != nil {
		return false, err
	}
	if claimed, err = checkCloudInvitePin(state, command.Pin, actorID, contactID, at); err != nil {
		return false, err
	}
	// Best effort: a failure only leaves the count until its window ends.
	_ = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		attemptsRecord, _ := models4datatug.NewCloudInviteAttemptsRecord(command.SpaceID, command.ProjectID, actorID, command.InviteID)
		return tx.Delete(txCtx, attemptsRecord.Key())
	})
	return claimed, nil
}

// countCloudInvitePinAttempt spends one attempt in a transaction, or refuses
// when none is left. A store fault refuses too, as the guess must not run
// uncounted.
func (s *SharedProjectService) countCloudInvitePinAttempt(ctx context.Context, actorID string, command CloudProjectJoinCommand, at time.Time) error {
	return s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		attemptsRecord, attempts := models4datatug.NewCloudInviteAttemptsRecord(command.SpaceID, command.ProjectID, actorID, command.InviteID)
		if err := tx.Get(txCtx, attemptsRecord); err != nil && !record.IsNotFound(err) {
			return err
		}
		if attempts.Count == 0 || !at.Before(attempts.WindowStartUTC.Add(cloudInviteAttemptWindow)) {
			attempts.Count, attempts.WindowStartUTC = 0, at
		}
		if attempts.Count >= cloudInviteAttemptLimit {
			return ErrCloudProjectInviteAttemptsExceeded
		}
		attempts.Count++
		return tx.Set(txCtx, attemptsRecord)
	})
}
