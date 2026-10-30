// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
)

// An invite into a gated Space has an 18-digit pin since sneat-core-modules
// v0.107.2, but one minted earlier may still have 4 digits, so answers that
// tell a right pin from a wrong one are limited per caller and invite. A caller
// gets this many attempts in a window that starts at their first attempt: about
// 1 chance in 2,000 a day against a 4-digit pin.
const (
	cloudInviteAttemptLimit  = 5
	cloudInviteAttemptWindow = 24 * time.Hour
)

// verifyCloudInvitePinAttempt is verifyCloudInvitePin for an answer that
// discloses whether the pin is right. One transaction reads the caller's count,
// refuses at the limit, compares the pin, and then writes the count up on a
// wrong pin or deletes it on a valid one. Parallel guesses therefore cannot
// pass together, a store fault fails the whole attempt, and a valid pin leaves
// nothing behind. Once the attempts are used up even the right pin is refused,
// so the refusal says nothing about it. Other callers have their own count, so
// nobody can lock the invited friend out. The invite is read before the
// transaction, as invitus reads it with its own database handle.
func (s *SharedProjectService) verifyCloudInvitePinAttempt(ctx context.Context, actorID, contactID string, command CloudProjectJoinCommand, at time.Time) (claimed bool, err error) {
	state, err := s.sharing.invites.ReadInvite(ctx, command.SpaceID, command.InviteID)
	if err != nil || command.Pin == "" {
		// Nothing was compared: an outage or a missing pin uses up no attempt.
		return false, ErrCloudProjectInviteInvalid
	}
	var verdict error
	err = s.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		attemptsRecord, attempts := models4datatug.NewCloudInviteAttemptsRecord(command.SpaceID, command.ProjectID, actorID, command.InviteID)
		getErr := tx.Get(txCtx, attemptsRecord)
		if getErr != nil && !record.IsNotFound(getErr) {
			return getErr
		}
		if attempts.Count == 0 || !at.Before(attempts.WindowStartUTC.Add(cloudInviteAttemptWindow)) {
			attempts.Count, attempts.WindowStartUTC = 0, at
		}
		if attempts.Count >= cloudInviteAttemptLimit {
			return ErrCloudProjectInviteAttemptsExceeded
		}
		claimed, verdict = checkCloudInvitePin(state, command.Pin, actorID, contactID, at)
		if verdict != nil {
			attempts.Count++
			return tx.Set(txCtx, attemptsRecord)
		}
		if getErr != nil {
			return nil // A valid pin with no count to clear writes nothing.
		}
		return tx.Delete(txCtx, attemptsRecord.Key())
	})
	if err != nil {
		return false, err
	}
	return claimed, verdict
}
