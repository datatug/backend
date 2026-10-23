package api4datatug

import (
	"encoding/json"
	"testing"
)

func TestChinookCatalogAcceptsOnlyReviewedFixtureURLs(t *testing.T) {
	body, err := sharedPublicConnectionCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		url   string
		valid bool
	}{
		{"https://chinook.demodb.dev/data/chinook.sqlite", true},
		{"/assets/showcase/chinook.sqlite", true},
		{"https://foreign.example/chinook.sqlite", false},
		{"/assets/showcase/other.sqlite", false},
		{"assets/showcase/chinook.sqlite", false},
		{"/assets/showcase/../chinook.sqlite", false},
		{"/assets/showcase/chinook.sqlite?source=other", false},
		{"https://chinook.demodb.dev/data/chinook.sqlite#other", false},
	} {
		t.Run(tc.url, func(t *testing.T) {
			var catalog map[string]any
			if err := json.Unmarshal(body, &catalog); err != nil {
				t.Fatal(err)
			}
			for _, item := range catalog["connections"].([]any) {
				c := item.(map[string]any)
				if c["id"] == "chinook-sqlite" {
					c["browserFixture"].(map[string]any)["url"] = tc.url
				}
			}
			changed, err := json.Marshal(catalog)
			if err != nil {
				t.Fatal(err)
			}
			if admittedChinookCatalog(changed) != tc.valid {
				t.Fatalf("reviewed URL admission mismatch: %s", tc.url)
			}
		})
	}
}
