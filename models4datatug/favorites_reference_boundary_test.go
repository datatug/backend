package models4datatug

import "testing"

func TestFavoriteReferenceIndexCannotHideItemIdentity(t *testing.T) {
	var absent *Favorites
	if absent.ValidateReferenceIndex() == nil {
		t.Fatal("nil private favorite document validated")
	}
	project := FavoriteProject{StoreID: FirestoreStoreID, SpaceID: "space", ProjectID: "project"}
	item := Favorite{Type: "query", ID: "q"}
	doc := Favorites{Project: project, Items: map[string]Favorite{"wrong": item}}
	if doc.ValidateReferenceIndex() == nil {
		t.Fatal("mismatched favorite item key validated")
	}
	doc.Items = map[string]Favorite{item.Key(): item}
	doc.RefreshReferenceIndex()
	doc.ReferenceKeys[0] = "other"
	if doc.ValidateReferenceIndex() == nil {
		t.Fatal("private index hid actual navigation reference")
	}
}
