package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// CloudProjectCloneSource records the immutable source used for a cloud copy.
// Version is repository/project release metadata, never a schema version.
type CloudProjectCloneSource struct {
	RepositoryID  int64  `json:"repositoryID" firestore:"repositoryID"`
	Owner         string `json:"owner" firestore:"owner"`
	Name          string `json:"name" firestore:"name"`
	Folder        string `json:"folder" firestore:"folder"`
	Branch        string `json:"branch" firestore:"branch"`
	Commit        string `json:"commit" firestore:"commit"`
	Tree          string `json:"tree" firestore:"tree"`
	Version       string `json:"version" firestore:"version"`
	VersionStatus string `json:"versionStatus" firestore:"versionStatus"`
}

var cloudCloneOID = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)

func (s CloudProjectCloneSource) Validate() error {
	if s.RepositoryID != 330379815 || s.Owner != "datatug" || s.Name != "datatug-demo-project" || s.Folder != "demo-project-1" || s.Branch == "" || len(s.Branch) > 256 || strings.TrimSpace(s.Branch) != s.Branch || strings.ContainsAny(s.Branch, "\x00\r\n") || !cloudCloneOID.MatchString(s.Commit) || !cloudCloneOID.MatchString(s.Tree) {
		return fmt.Errorf("invalid cloud clone source")
	}
	if s.VersionStatus == "unavailable" && s.Version == "" {
		return nil
	}
	if s.VersionStatus != "declared" || ValidateSharedProjectTitle(s.Version) != nil {
		return fmt.Errorf("invalid cloud clone version")
	}
	return nil
}

func CloudProjectCloneCreateDigest(actor, space, command, title string, source CloudProjectCloneSource) string {
	b, _ := json.Marshal(struct {
		Domain, Actor, Space, Command, Title string
		Source                               CloudProjectCloneSource
	}{"cloud-project-clone/1", actor, space, command, title, source})
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}
