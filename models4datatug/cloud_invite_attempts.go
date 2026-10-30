// Copyright 2026 Sneat.co
package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/dal-go/record"
)

// CloudInviteAttemptsCollection holds pin attempts below the project's
// detectiveProjects root, which Firestore rules keep from every client and the
// project purge removes.
const CloudInviteAttemptsCollection = "cloudInviteAttempts"

// CloudInviteAttempts counts one caller's unsettled pin attempts on one invite
// in the window that starts at WindowStartUTC.
type CloudInviteAttempts struct {
	Count          int64     `json:"count" firestore:"count"`
	WindowStartUTC time.Time `json:"windowStartUTC" firestore:"windowStartUTC"`
}

// NewCloudInviteAttemptsRecord keys the record by a hash, so its path names
// neither the caller nor the invite.
func NewCloudInviteAttemptsRecord(spaceID, projectID, actorID, inviteID string) (record.Record, *CloudInviteAttempts) {
	sum := sha256.Sum256([]byte(actorID + "\x00" + inviteID))
	attempts := new(CloudInviteAttempts)
	key := NewDetectiveDocumentKey(spaceID, projectID, CloudInviteAttemptsCollection, hex.EncodeToString(sum[:]))
	return record.NewRecordWithData(key, attempts), attempts
}
