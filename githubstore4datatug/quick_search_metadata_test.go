package githubstore4datatug

import "testing"

func TestQuickSearchUsesServingAssetValidation(t *testing.T) {
	for _, kind := range []string{"dashboard", "entity"} {
		for _, body := range []string{`{"title":"Customers"}`, `{`, `{"id":"wrong"}`} {
			err := ValidateQuickSearchAsset(kind, "customers", []byte(body))
			if (err == nil) != (body == `{"title":"Customers"}`) {
				t.Fatalf("%s %s: %v", kind, body, err)
			}
		}
	}
	if err := ValidateQuickSearchAsset("query", "query", []byte(`{`)); err != nil {
		t.Fatal(err)
	}
}
