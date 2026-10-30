package backfill4datatug

import (
	"reflect"
	"testing"

	"github.com/datatug/backend/models4datatug"
)

func TestProjectStorage(t *testing.T) {
	for name, test := range map[string]struct {
		data map[string]any
		want string
	}{
		"already set": {map[string]any{"storage": "github.com"}, ""},
		"bound":       {map[string]any{"github": map[string]any{"owner": "o"}}, models4datatug.GithubStoreID},
		"cloud":       {map[string]any{"title": "t"}, models4datatug.FirestoreStoreID},
	} {
		if got := ProjectStorage(test.data); got != test.want {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
}

func TestBriefStorage(t *testing.T) {
	got := BriefStorage(map[string]any{"stores": map[string]any{
		"firestore": map[string]any{"projects": map[string]any{
			"missing": map[string]any{"title": "a"},
			"set":     map[string]any{"storage": "firestore"},
			"bad":     "not a brief",
		}},
		"github.com": map[string]any{"projects": map[string]any{"g": map[string]any{}}},
		"empty":      map[string]any{},
		"bad":        "not a store",
	}})
	want := map[[2]string]string{{"firestore", "missing"}: "firestore", {"github.com", "g"}: "github.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := BriefStorage(map[string]any{}); len(got) != 0 {
		t.Fatalf("no stores: %v", got)
	}
}
