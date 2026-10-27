package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/dal-go/record"
)

const (
	GithubAppCredentialsCollection      = "githubAppCredentials"      // #nosec G101 -- private record collection name, not a credential value.
	GithubOAuthAppCredentialsCollection = "githubOAuthAppCredentials" // #nosec G101 -- private record collection name, not a credential value.
	GithubOAuthStatesCollection         = "githubOAuthStates"
)

// NewGithubAppCredentialKey addresses a private extension record for one
// Firebase user. It deliberately lives outside users/{uid}, whose recursive
// client-read rule would otherwise expose even encrypted credential metadata.
func NewGithubAppCredentialKey(userID string) *record.Key {
	return record.NewKeyWithParentAndID(GlobalExtensionKey(), GithubAppCredentialsCollection, userRecordID(userID))
}

// NewGithubOAuthAppCredentialKey keeps classic OAuth App credentials isolated
// from legacy GitHub App user credentials.
func NewGithubOAuthAppCredentialKey(userID string) *record.Key {
	return record.NewKeyWithParentAndID(GlobalExtensionKey(), GithubOAuthAppCredentialsCollection, userRecordID(userID))
}

// NewGithubOAuthStateKey addresses a single-use state in the private extension
// collection. The id contains hashes of both the Firebase UID and OAuth state.
func NewGithubOAuthStateKey(userID, stateDigest string) *record.Key {
	return record.NewKeyWithParentAndID(GlobalExtensionKey(), GithubOAuthStatesCollection, userRecordID(userID)+"-"+stateDigest)
}

func userRecordID(userID string) string {
	sum := sha256.Sum256([]byte(userID))
	return hex.EncodeToString(sum[:])
}
