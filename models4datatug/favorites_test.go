package models4datatug

import (
	"strings"
	"testing"
)

func TestFavoriteReferencesAndIdentity(t *testing.T) {
	p := FavoriteProject{StoreID: "github.com", ProjectID: "repo@owner@project"}
	for _, store := range []string{"github", "github.com", "firestore"} {
		v := p
		v.StoreID = store
		if err := v.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	for i, change := range []func(*FavoriteProject){
		func(v *FavoriteProject) { v.ProjectID = "" }, func(v *FavoriteProject) { v.StoreID = "agent" }, func(v *FavoriteProject) { v.ProjectAPI = "local" },
		func(v *FavoriteProject) { v.SpaceID = strings.Repeat("x", 129) }, func(v *FavoriteProject) { v.Branch = "bad\nbranch" }, func(v *FavoriteProject) { v.ProjectID = " trailing " },
	} {
		bad := p
		change(&bad)
		if bad.Validate() == nil {
			t.Errorf("invalid reference %d accepted", i)
		}
	}
	changed := p
	changed.Branch = "other"
	if p.Key() == changed.Key() {
		t.Fatal("branch identity collision")
	}
	changed = p
	changed.ProjectAPI = "cloud"
	if p.Key() == changed.Key() {
		t.Fatal("authority identity collision")
	}
	f := Favorite{Type: "board", ID: "northwind"}
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	sameID := f
	sameID.Type = "query"
	if f.Key() == sameID.Key() {
		t.Fatal("item type collision")
	}
	bad := f
	bad.ID = ""
	if bad.Validate() == nil {
		t.Fatal("empty id accepted")
	}
	bad = f
	bad.Type = "unknown"
	if bad.Validate() == nil {
		t.Fatal("unknown item type accepted")
	}
	r, data := NewFavoritesRecord("alice", p)
	if data.Project != p || len(data.Items) != 0 || r.Key().Collection() != "favorites" || r.Key().ID != p.Key() {
		t.Fatal("wrong owner collection or initial favorite state")
	}
}

func TestFavoritesRetainedReferenceIndexAcceptsLegacyAndRejectsPartialUpgrade(t *testing.T) {
	favorite := Favorite{Type: "query", ID: "reports/customers"}
	doc := Favorites{Project: FavoriteProject{StoreID: "firestore", ProjectID: "project", SpaceID: "space"}, Items: map[string]Favorite{favorite.Key(): favorite}}
	if err := doc.ValidateReferenceIndex(); err != nil {
		t.Fatalf("legacy reference disappeared: %v", err)
	}
	doc.RefreshReferenceIndex()
	if err := doc.ValidateReferenceIndex(); err != nil {
		t.Fatalf("fresh reference index invalid: %v", err)
	}
	doc.ReferenceVersion = 2
	if doc.ValidateReferenceIndex() == nil {
		t.Fatal("unknown reference index version accepted")
	}
	doc.ReferenceVersion = 1
	doc.ReferenceKeys = nil
	if doc.ValidateReferenceIndex() == nil {
		t.Fatal("partial reference index accepted")
	}
}
