package models4datatug

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/dal-go/record"
)

// FavoriteProject is a target selector, never evidence of project access.
// Branch and transport are part of identity: a favorite cannot cross authorities.
type FavoriteProject struct {
	StoreID    string `json:"storeId" firestore:"storeId"`
	ProjectID  string `json:"projectId" firestore:"projectId"`
	SpaceID    string `json:"spaceID,omitempty" firestore:"spaceID,omitempty"`
	ProjectAPI string `json:"projectApi,omitempty" firestore:"projectApi,omitempty"`
	Branch     string `json:"branch,omitempty" firestore:"branch,omitempty"`
}

func (p FavoriteProject) Validate() error {
	if !favoriteText(p.StoreID, 128) || !favoriteText(p.ProjectID, 512) || len(p.SpaceID) > 128 || len(p.Branch) > 256 || strings.IndexFunc(p.SpaceID+p.Branch, unicode.IsControl) >= 0 {
		return errors.New("invalid favorite project reference")
	}
	if p.StoreID != "github" && p.StoreID != "github.com" && p.StoreID != "firestore" {
		return errors.New("favorites require a supported project store")
	}
	if p.ProjectAPI != "" && p.ProjectAPI != "cloud" {
		return errors.New("invalid favorite project authority")
	}
	return nil
}

func favoriteText(value string, max int) bool {
	return strings.TrimSpace(value) == value && value != "" && len(value) <= max && strings.IndexFunc(value, unicode.IsControl) < 0
}
func favoriteDigest(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (p FavoriteProject) Key() string { return favoriteDigest(p) }

type Favorite struct {
	Type      string    `json:"type" firestore:"type"`
	ID        string    `json:"id" firestore:"id"`
	CreatedAt time.Time `json:"createdAt" firestore:"createdAt"`
}

func (f Favorite) Validate() error {
	if !favoriteText(f.ID, 256) {
		return errors.New("invalid favorite item ID")
	}
	switch f.Type {
	case "board", "query", "card", "meaning", "database":
		return nil
	}
	return errors.New("invalid favorite item type")
}
func (f Favorite) Key() string { return favoriteDigest([]string{f.Type, f.ID}) }

// Favorites groups one user's bookmarks for one exact project in the single
// users/{uid}/ext/datatug/favorites collection. A bounded document permits an
// atomic set/remove without an index, scan, or update to the shared user index.
type Favorites struct {
	Project FavoriteProject     `json:"project" firestore:"project"`
	Items   map[string]Favorite `json:"items" firestore:"items"`
	// This index stays in the existing owner-only document. It is never part
	// of a public response or proof of target authority. Readers still inspect
	// Items, including legacy documents that predate the index.
	ReferenceVersion int      `json:"referenceVersion,omitempty" firestore:"referenceVersion,omitempty"`
	ReferenceKeys    []string `json:"referenceKeys,omitempty" firestore:"referenceKeys,omitempty"`
}

func (f *Favorites) ValidateReferenceIndex() error {
	if f == nil || f.Project.Validate() != nil || len(f.Items) > 500 {
		return errors.New("invalid favorites document")
	}
	keys := make([]string, 0, len(f.Items))
	for key, item := range f.Items {
		if item.Validate() != nil || key != item.Key() {
			return errors.New("invalid favorite reference")
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if f.ReferenceVersion == 0 && len(f.ReferenceKeys) == 0 {
		return nil // legacy references must still be inventoried
	}
	if f.ReferenceVersion != 1 || len(keys) != len(f.ReferenceKeys) {
		return errors.New("invalid favorites reference index")
	}
	for i, key := range keys {
		if f.ReferenceKeys[i] != key {
			return errors.New("favorites reference index disagrees with items")
		}
	}
	return nil
}

func (f *Favorites) RefreshReferenceIndex() {
	f.ReferenceVersion = 1
	f.ReferenceKeys = make([]string, 0, len(f.Items))
	for key := range f.Items {
		f.ReferenceKeys = append(f.ReferenceKeys, key)
	}
	sort.Strings(f.ReferenceKeys)
}

func NewFavoritesRecord(userID string, project FavoriteProject) (record.Record, *Favorites) {
	data := &Favorites{Project: project, Items: map[string]Favorite{}}
	parent := NewUserExtKey(userID, "datatug")
	return record.NewRecordWithData(record.NewKeyWithParentAndID(parent, "favorites", project.Key()), data), data
}
