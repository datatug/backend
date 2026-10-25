package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/datatug/backend/githubauth4datatug"
)

func addSnapshotFile(t *testing.T, fake *snapshotFake, name, body string) {
	t.Helper()
	if !strings.HasPrefix(name, "demo-project-1/") {
		name = "demo-project-1/" + name
	}
	content := []byte(body)
	oid := testGitBlobOID(content)
	fake.files[oid] = content
	fake.tree = append(fake.tree, githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", OID: oid, Mode: "100644", Size: int64(len(content))})
}

func openAssetSnapshot(t *testing.T) (*snapshotFake, *ProjectSnapshot) {
	t.Helper()
	fake := newSnapshotFake(t)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	return fake, snapshot
}

func TestSnapshotProjectAssetsSupportCurrentNestedLayouts(t *testing.T) {
	fake, snapshot := openAssetSnapshot(t)
	boards, err := snapshot.Boards(context.Background())
	if err != nil || len(boards) == 0 || boards[0].ID != "board1" {
		t.Fatalf("boards=%+v err=%v", boards, err)
	}
	board, err := snapshot.Board(context.Background(), "board1")
	if err != nil || board.ID != "board1" || board.Title == "" {
		t.Fatalf("board=%+v err=%v", board, err)
	}
	entities, err := snapshot.Entities(context.Background())
	if err != nil || len(entities) == 0 || entities[0].ID == "" {
		t.Fatalf("entities=%+v err=%v", entities, err)
	}
	entity, err := snapshot.Entity(context.Background(), entities[0].ID)
	var entityDocument map[string]any
	if err != nil || json.Unmarshal(entity, &entityDocument) != nil || entityDocument["id"] != entities[0].ID {
		t.Fatalf("entity=%+v err=%v", entity, err)
	}
	environments, err := snapshot.SafeEnvironments(context.Background())
	if err != nil || len(environments) == 0 {
		t.Fatalf("environments=%+v err=%v", environments, err)
	}
	if fake.refReads != 1 {
		t.Fatalf("ref reads=%d, want one immutable head", fake.refReads)
	}
}

func TestSnapshotSafeEnvironmentProjectionPreservesPresentationOnly(t *testing.T) {
	fake := newSnapshotFake(t)
	addSnapshotFile(t, fake, "environments/staging/staging.env.json", `{"id":"staging","title":"Staging","userIds":["private-user"],"access":"private","dbServers":[{"driver":"sqlite3","password":"sensitive"}],"editionConnections":["secret"],"vars":{"TOKEN":"secret"},"connections":{"primary":{"host":"secret"}},"presentation":{"label":" Preview ","icon":"flask-outline","tone":"warning","extra":"discard"}}`)
	addSnapshotFile(t, fake, "environments/staging/environment-summary.json", `{"id":"staging","title":"Legacy summary","dbServers":[{"driver":"different"}]}`)
	addSnapshotFile(t, fake, "environments/qa/catalogs/source.json", `{"tables":[]}`)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	environments, err := snapshot.SafeEnvironments(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var staging *SafeEnvironment
	for i := range environments {
		if environments[i].ID == "staging" {
			staging = &environments[i]
		}
	}
	if staging == nil || staging.Presentation == nil || staging.Presentation.Label != "Preview" || staging.Presentation.Icon != "flask-outline" || staging.Presentation.Tone != "warning" {
		t.Fatalf("staging projection=%+v", staging)
	}
	var qa *SafeEnvironment
	for i := range environments {
		if environments[i].ID == "qa" {
			qa = &environments[i]
		}
	}
	if qa == nil || qa.Title != "qa" || qa.Presentation != nil {
		t.Fatalf("metadata-free environment folder projection=%+v", qa)
	}
	encoded, _ := json.Marshal(staging)
	for _, secret := range []string{"private-user", "sensitive", "secret", "TOKEN", "dbServers", "editionConnections", "connections", "vars", "access", "userIds"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("safe projection leaked %q: %s", secret, encoded)
		}
	}
}

func TestSnapshotProjectAssetsRejectMalformedIDsAndMissingFiles(t *testing.T) {
	_, snapshot := openAssetSnapshot(t)
	for _, id := range []string{"", "../x", "nested/id", "bad\\id", ".", ".."} {
		if _, err := snapshot.Board(context.Background(), id); err != ErrInvalidProjectSnapshot {
			t.Errorf("Board(%q) error=%v", id, err)
		}
	}
	if _, err := snapshot.Board(context.Background(), "missing"); err != ErrProjectFileMissing {
		t.Fatalf("missing board error=%v", err)
	}
	if _, err := snapshot.Entity(context.Background(), "missing"); err != ErrProjectFileMissing {
		t.Fatalf("missing entity error=%v", err)
	}
}

func TestSnapshotProjectAssetCountAndFileBounds(t *testing.T) {
	fake := newSnapshotFake(t)
	for i := 0; i <= maxProjectAssets; i++ {
		addSnapshotFile(t, fake, "entities/extra"+strconv.Itoa(i)+".entity.json", `{"id":"extra`+strconv.Itoa(i)+`"}`)
	}
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Entities(context.Background()); err != ErrInvalidProjectSnapshot {
		t.Fatalf("over count error=%v", err)
	}
}

func TestSnapshotProjectAssetsReconcileFlatAndNestedLayouts(t *testing.T) {
	fake := newSnapshotFake(t)
	copyFile := func(source, target string) []byte {
		t.Helper()
		for _, entry := range fake.tree {
			if entry.Path == "demo-project-1/"+source {
				content := fake.files[entry.OID]
				addSnapshotFile(t, fake, target, string(content))
				return content
			}
		}
		t.Fatalf("missing source asset %s", source)
		return nil
	}
	copyFile("boards/board1/board.json", "boards/board1.board.json")
	copyFile("entities/Artist/Artist.entity.json", "entities/Artist.entity.json")
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Boards(context.Background()); err != nil {
		t.Fatalf("matching dual board layout: %v", err)
	}
	if _, err := snapshot.Entities(context.Background()); err != nil {
		t.Fatalf("matching dual entity layout: %v", err)
	}

	fake = newSnapshotFake(t)
	addSnapshotFile(t, fake, "boards/board1.board.json", `{"title":"different copy"}`)
	snapshot, err = OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Boards(context.Background()); err != ErrInvalidProjectSnapshot {
		t.Fatalf("conflicting dual board layout error=%v", err)
	}
}

func TestSnapshotBoardDetailRejectsInvalidModelAndConflictingLayouts(t *testing.T) {
	for _, tc := range []struct {
		name string
		flat string
		nest string
	}{
		{name: "invalid model", nest: `{"id":"board-check","title":""}`},
		{name: "mismatched stored id", nest: `{"id":"other","title":"Board"}`},
		{name: "conflicting layouts", flat: `{"id":"board-check","title":"Flat"}`, nest: `{"id":"board-check","title":"Nested"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newSnapshotFake(t)
			if tc.flat != "" {
				addSnapshotFile(t, fake, "boards/board-check.board.json", tc.flat)
			}
			addSnapshotFile(t, fake, "boards/board-check/board.json", tc.nest)
			snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := snapshot.Board(context.Background(), "board-check"); err != ErrInvalidProjectSnapshot {
				t.Fatalf("invalid board detail error=%v", err)
			}
		})
	}
}

func TestSnapshotBoardDetailValidatesLinkedComparisonChart(t *testing.T) {
	const boardJSON = `{"id":"comparison","title":"Comparison","rows":[{"cards":[{"id":"countries","widget":{"name":"chart","data":{"sources":[{"id":"comparison","queryId":"country-comparison"}],"chart":{"type":"bar","categoryColumn":"country","unit":"customer records","series":[{"id":"northwind","title":"Northwind","valueColumn":"northwindCustomers"},{"id":"chinook","title":"Chinook","valueColumn":"chinookCustomers"}],"selectionId":"country"}}}},{"id":"orders","widget":{"name":"SQL","data":{"sql":{"queryId":"northwind-orders","presentationFilter":{"selectionId":"country","column":"ShipCountry"}}}}}]}]}`
	for _, tc := range []struct {
		name, content string
		valid         bool
	}{
		{"linked chart and detail", boardJSON, true},
		{"case alias cannot hide legacy measure", strings.Replace(boardJSON, `"series":`, `"ValueColumn":null,"series":`, 1), false},
		{"unresolved linked selection", strings.Replace(boardJSON, `"presentationFilter":{"selectionId":"country"`, `"presentationFilter":{"selectionId":"unknown"`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newSnapshotFake(t)
			addSnapshotFile(t, fake, "boards/comparison/board.json", tc.content)
			snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			board, err := snapshot.Board(context.Background(), "comparison")
			if !tc.valid {
				if err != ErrInvalidProjectSnapshot {
					t.Fatalf("invalid board error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(board)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(encoded), `"series":[`) || !strings.Contains(string(encoded), `"presentationFilter":`) {
				t.Fatalf("board lost chart or presentation filter: %s", encoded)
			}
		})
	}
}

// Exercise the hosted snapshot boundary with JSON-decoded Core defaults, not
// programmatic Go ints, and ensure malformed card data returns an error.
func TestSnapshotBoardCorePatchCompatibility(t *testing.T) {
	const chart = `{"id":"chart","title":"","widget":{"name":"chart","data":{"parameters":[PARAMETER],"sources":[{"id":"q","queryId":"q"}],"chart":{"type":"bar","categoryColumn":"country","valueColumn":"count"}}}}`
	for _, tc := range []struct {
		name, cards string
		valid       bool
	}{
		{"null card", `null`, false},
		{"missing widget", `{"id":"empty"}`, false},
		{"integer default", strings.Replace(chart, "PARAMETER", `{"id":"n","type":"integer","defaultValue":42}`, 1), true},
		{"safe maximum", strings.Replace(chart, "PARAMETER", `{"id":"n","type":"integer","defaultValue":9007199254740991}`, 1), true},
		{"safe negative bit", strings.Replace(chart, "PARAMETER", `{"id":"n","type":"bit","defaultValue":-9007199254740991}`, 1), true},
		{"fractional integer", strings.Replace(chart, "PARAMETER", `{"id":"n","type":"integer","defaultValue":1.5}`, 1), false},
		{"unsafe integer", strings.Replace(chart, "PARAMETER", `{"id":"n","type":"integer","defaultValue":9007199254740992}`, 1), false},
		{"unsafe negative bit", strings.Replace(chart, "PARAMETER", `{"id":"n","type":"bit","defaultValue":-9007199254740992}`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newSnapshotFake(t)
			addSnapshotFile(t, fake, "boards/core-patch/board.json", `{"id":"core-patch","title":"Core patch","rows":[{"cards":[`+tc.cards+`]}]}`)
			snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			board, err := snapshot.Board(context.Background(), "core-patch")
			if !tc.valid {
				if err != ErrInvalidProjectSnapshot {
					t.Fatalf("detail error=%v", err)
				}
				if _, err = snapshot.Boards(context.Background()); err != ErrInvalidProjectSnapshot {
					t.Fatalf("list error=%v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(board)
			if err != nil {
				t.Fatal(err)
			}
			// Preserve the exact numeric token through read and marshal.
			var expected, actual any
			if err = json.Unmarshal([]byte(tc.cards), &expected); err != nil {
				t.Fatal(err)
			}
			var document struct {
				Rows []struct{ Cards []json.RawMessage }
			}
			if err = json.Unmarshal(encoded, &document); err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(document.Rows[0].Cards[0], &actual); err != nil {
				t.Fatal(err)
			}
			expectedJSON, _ := json.Marshal(expected)
			actualJSON, _ := json.Marshal(actual)
			if string(expectedJSON) != string(actualJSON) {
				t.Fatalf("card changed: %s != %s", expectedJSON, actualJSON)
			}
			boards, err := snapshot.Boards(context.Background())
			found := false
			for _, item := range boards {
				found = found || item.ID == "core-patch"
			}
			if err != nil || !found {
				t.Fatalf("list boards=%v error=%v", boards, err)
			}
		})
	}
}

func TestSnapshotProjectAssetRejectsOversizedAsset(t *testing.T) {
	fake := newSnapshotFake(t)
	addSnapshotFile(t, fake, "boards/oversized.board.json", `{"title":"`+strings.Repeat("x", maxProjectAssetBytes)+`"}`)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Board(context.Background(), "oversized"); err != ErrInvalidProjectSnapshot {
		t.Fatalf("oversized asset error=%v", err)
	}
}

func TestSnapshotProjectAssetsRejectInvalidIDsAndMalformedDocuments(t *testing.T) {
	t.Run("invalid board id in tree", func(t *testing.T) {
		fake := newSnapshotFake(t)
		addSnapshotFile(t, fake, "boards/bad@id.board.json", `{"id":"bad@id","title":"Bad"}`)
		snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Boards(context.Background()); err != ErrInvalidProjectSnapshot {
			t.Fatalf("invalid board id error=%v", err)
		}
	})
	t.Run("invalid entity id in nested tree", func(t *testing.T) {
		fake := newSnapshotFake(t)
		addSnapshotFile(t, fake, "entities/bad@id/bad@id.entity.json", `{"id":"bad@id","fields":[]}`)
		snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Entities(context.Background()); err != ErrInvalidProjectSnapshot {
			t.Fatalf("invalid nested entity id error=%v", err)
		}
	})
	t.Run("valid JSON with invalid board model", func(t *testing.T) {
		fake := newSnapshotFake(t)
		addSnapshotFile(t, fake, "boards/incomplete.board.json", `{"id":"incomplete","title":""}`)
		snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Boards(context.Background()); err != ErrInvalidProjectSnapshot {
			t.Fatalf("invalid board model error=%v", err)
		}
	})
	t.Run("invalid entity web metadata", func(t *testing.T) {
		for name, body := range map[string]string{
			"extends":               `{"fields":[],"extends":{"def":"  "}}`,
			"source of record":      `{"fields":[],"sourceOfRecord":{"db":"chinook","objType":"view","objName":"Country"}}`,
			"options":               `{"fields":[],"options":{"sources":[{"contentType":"yaml","url":"https://example.test/data","source":"data"}]}}`,
			"empty mapping key":     `{"fields":[],"options":{"sources":[{"contentType":"json","url":"https://example.test/data","source":"data","mapping":{" ":"Name"}}]}}`,
			"field check":           `{"fields":[{"id":"Name","type":"string","checks":[{"type":"unknown","value":"x"}]}]}`,
			"name pattern":          `{"fields":[{"id":"Name","type":"string","namePattern":{"unknown":"x"}}]}`,
			"empty regexp pattern":  `{"fields":[{"id":"Name","type":"string","namePattern":{"regexp":" "}}]}`,
			"malformed core fields": `{"fields":"not-an-array"}`,
		} {
			t.Run(name, func(t *testing.T) {
				fake := newSnapshotFake(t)
				addSnapshotFile(t, fake, "entities/Entity/Entity.entity.json", body)
				snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := snapshot.Entity(context.Background(), "Entity"); err != ErrInvalidProjectSnapshot {
					t.Fatalf("invalid metadata error=%v", err)
				}
			})
		}
	})
	t.Run("malformed blob JSON", func(t *testing.T) {
		fake := newSnapshotFake(t)
		addSnapshotFile(t, fake, "boards/malformed.board.json", `{"id":`)
		snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Boards(context.Background()); err != ErrInvalidProjectSnapshot {
			t.Fatalf("malformed board error=%v", err)
		}
	})
}

func TestSnapshotSafeEnvironmentLegacyFileAndMalformedMetadata(t *testing.T) {
	fake := newSnapshotFake(t)
	addSnapshotFile(t, fake, "environments/legacy/environment-summary.json", `{"id":"legacy","title":"Legacy title","presentation":{"label":"Legacy","tone":"success"}}`)
	addSnapshotFile(t, fake, "environments/no-presentation/no-presentation.env.json", `{"id":"no-presentation","title":"No presentation","presentation":{"label":7}}`)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	environments, err := snapshot.SafeEnvironments(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var legacy *SafeEnvironment
	for i := range environments {
		if environments[i].ID == "legacy" {
			legacy = &environments[i]
		}
	}
	if legacy == nil || legacy.Title != "Legacy title" || legacy.Presentation == nil || legacy.Presentation.Label != "Legacy" {
		t.Fatalf("legacy environment projection=%+v", legacy)
	}
	for _, env := range environments {
		if env.ID == "no-presentation" && env.Presentation != nil {
			t.Fatalf("malformed presentation was exposed: %+v", env)
		}
	}

	fake = newSnapshotFake(t)
	addSnapshotFile(t, fake, "environments/bad@id/data.json", `{}`)
	snapshot, err = OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.SafeEnvironments(context.Background()); err != ErrInvalidProjectSnapshot {
		t.Fatalf("invalid environment folder id error=%v", err)
	}

	fake = newSnapshotFake(t)
	addSnapshotFile(t, fake, "environments/project-only/project-only.env.json", `{"id":"wrong","title":"Local"}`)
	snapshot, err = OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.SafeEnvironments(context.Background()); err != ErrInvalidProjectSnapshot {
		t.Fatalf("mismatched environment id error=%v", err)
	}

	fake = newSnapshotFake(t)
	addSnapshotFile(t, fake, "environments/broken/broken.env.json", `{"id":"broken","title":"Broken","dbServers":[{"driver":"unsupported"}]}`)
	snapshot, err = OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.SafeEnvironments(context.Background()); err != ErrInvalidProjectSnapshot {
		t.Fatalf("invalid environment model error=%v", err)
	}
}

func TestSnapshotEntitiesRejectInvalidModelsAndFullLayoutDisagreement(t *testing.T) {
	t.Run("invalid model", func(t *testing.T) {
		fake := newSnapshotFake(t)
		addSnapshotFile(t, fake, "entities/Broken.entity.json", `{"fields":[{"id":"","type":"string"}]}`)
		snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Entities(context.Background()); err != ErrInvalidProjectSnapshot {
			t.Fatalf("invalid entity model error=%v", err)
		}
	})
	t.Run("web-only metadata differs across layouts", func(t *testing.T) {
		fake := newSnapshotFake(t)
		addSnapshotFile(t, fake, "entities/Artist.entity.json", `{"id":"Artist","title":"Artist","fields":[],"extends":{"def":"https://example.test/artist.json"}}`)
		snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Entities(context.Background()); err != ErrInvalidProjectSnapshot {
			t.Fatalf("full entity document mismatch error=%v", err)
		}
	})
}

func TestSnapshotEntityMetadataSourceAndMappingLimits(t *testing.T) {
	sources := make([]map[string]any, maxProjectAssets+1)
	for i := range sources {
		sources[i] = map[string]any{"contentType": "json", "url": "https://example.test/data", "source": "data"}
	}
	tooManySources, err := json.Marshal(map[string]any{"fields": []any{}, "options": map[string]any{"sources": sources}})
	if err != nil {
		t.Fatal(err)
	}
	mapping := make(map[string]string, 1001)
	for i := 0; i <= 1000; i++ {
		mapping["source"+strconv.Itoa(i)] = "field"
	}
	tooManyMappings, err := json.Marshal(map[string]any{"fields": []any{}, "options": map[string]any{"sources": []any{map[string]any{"contentType": "json", "url": "https://example.test/data", "source": "data", "mapping": mapping}}}})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"too many sources": tooManySources, "too many mappings": tooManyMappings} {
		t.Run(name, func(t *testing.T) {
			fake := newSnapshotFake(t)
			addSnapshotFile(t, fake, "entities/Entity/Entity.entity.json", string(body))
			snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := snapshot.Entity(context.Background(), "Entity"); err != ErrInvalidProjectSnapshot {
				t.Fatalf("metadata boundary error=%v", err)
			}
		})
	}
}

func TestSnapshotEntityDetailPreservesValidatedWebMetadata(t *testing.T) {
	fake := newSnapshotFake(t)
	body := `{"id":"CountryWeb","extends":{"def":"https://example.test/country.json"},"fields":[{"id":"Code","type":"string","namePatterns":[{"type":"exact","value":"Code"}],"namePattern":{"wildcard":"*_CODE"},"isKeyField":true,"checks":[{"type":"regexp","value":"^[A-Z]+$"},{"type":"enum","value":["US","IE"]},{"type":"ref","value":"country-code"}]}],"sourceOfRecord":{"db":"chinook","objType":"table","objName":"Country"},"options":{"sources":[{"contentType":"json","url":"https://example.test/countries.json","source":"countries","mapping":{"country_code":"Code"}}]}}`
	addSnapshotFile(t, fake, "entities/CountryWeb/CountryWeb.entity.json", body)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	document, err := snapshot.Entity(context.Background(), "CountryWeb")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(document, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"extends", "sourceOfRecord", "options"} {
		if _, ok := got[key]; !ok {
			t.Errorf("entity response stripped %q: %s", key, document)
		}
	}
	field := got["fields"].([]any)[0].(map[string]any)
	if _, ok := field["isKeyField"]; !ok {
		t.Errorf("entity response stripped isKeyField: %s", document)
	}
	checks := field["checks"].([]any)
	if len(checks) != 3 {
		t.Fatalf("field checks=%v; response=%s", checks, document)
	}
}

func TestSnapshotEntityDualLayoutComparesFullDocumentAndValidatesID(t *testing.T) {
	fake := newSnapshotFake(t)
	addSnapshotFile(t, fake, "entities/CountryWeb/CountryWeb.entity.json", `{"id":"CountryWeb","extends":{"def":"https://example.test/a"},"fields":[{"id":"Name","type":"string"}]}`)
	addSnapshotFile(t, fake, "entities/CountryWeb.entity.json", `{"id":"CountryWeb","extends":{"def":"https://example.test/b"},"fields":[{"id":"Name","type":"string"}]}`)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Entity(context.Background(), "CountryWeb"); err != ErrInvalidProjectSnapshot {
		t.Fatalf("dual full-document mismatch error=%v", err)
	}

	for _, body := range []string{`{"id":42,"fields":[]}`, `{"id":"Other","fields":[]}`} {
		fake = newSnapshotFake(t)
		addSnapshotFile(t, fake, "entities/CountryWeb/CountryWeb.entity.json", body)
		snapshot, err = OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Entity(context.Background(), "CountryWeb"); err != ErrInvalidProjectSnapshot {
			t.Errorf("invalid id body %s error=%v", body, err)
		}
	}

	fake = newSnapshotFake(t)
	addSnapshotFile(t, fake, "entities/CountryWeb/CountryWeb.entity.json", `{"fields":[{"id":"Name","type":"string"}]}`)
	snapshot, err = OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	document, err := snapshot.Entity(context.Background(), "CountryWeb")
	if err != nil {
		t.Fatal(err)
	}
	var canonical map[string]any
	if json.Unmarshal(document, &canonical) != nil || canonical["id"] != "CountryWeb" {
		t.Fatalf("canonical identity missing: %s", document)
	}
}

const cardTestJSON = `{"title":"%TITLE%","display":"panel","parameters":[{"id":"customerId","type":"string","isRequired":true,"match":[{"column":"CustomerID"}]}],"widget":{"name":"text","data":{"markdown":"x"}}}`

func cardJSON(title string) string { return strings.Replace(cardTestJSON, "%TITLE%", title, 1) }

func openCardAssetSnapshot(t *testing.T) (*snapshotFake, *ProjectSnapshot) {
	t.Helper()
	fake := newSnapshotFake(t)
	tree := fake.tree[:0]
	for _, entry := range fake.tree {
		if !strings.HasPrefix(entry.Path, "demo-project-1/cards/") {
			tree = append(tree, entry)
		}
	}
	fake.tree = tree
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	return fake, snapshot
}

func TestSnapshotCardsListReadAndFolderFormWins(t *testing.T) {
	fake, _ := openCardAssetSnapshot(t)
	addSnapshotFile(t, fake, "cards/customer/card.json", cardJSON("Customer"))
	addSnapshotFile(t, fake, "cards/flat.card.json", cardJSON("Flat"))
	addSnapshotFile(t, fake, "cards/both/card.json", cardJSON("Folder"))
	addSnapshotFile(t, fake, "cards/both.card.json", cardJSON("Flat loses"))
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	cards, err := snapshot.Cards(context.Background())
	if err != nil || len(cards) != 3 || cards[0].ID != "both" || cards[1].ID != "customer" || cards[2].ID != "flat" {
		t.Fatalf("cards=%+v err=%v", cards, err)
	}
	if cards[0].Title != "Folder" || !cards[1].Parameters[0].IsRequired || cards[1].Parameters[0].Match[0].Column != "CustomerID" {
		t.Fatalf("briefs=%+v", cards)
	}
	card, err := snapshot.Card(context.Background(), "flat")
	if err != nil || card.ID != "flat" || card.Title != "Flat" {
		t.Fatalf("card=%+v err=%v", card, err)
	}
	card, err = snapshot.Card(context.Background(), "both")
	if err != nil || card.Title != "Folder" {
		t.Fatalf("card=%+v err=%v", card, err)
	}
	if _, err = snapshot.Card(context.Background(), "missing"); !errors.Is(err, ErrProjectFileMissing) {
		t.Fatalf("missing: %v", err)
	}
	for _, id := range []string{"", "../x", "a.b", "a b"} {
		if _, err = snapshot.Card(context.Background(), id); !errors.Is(err, ErrInvalidProjectSnapshot) {
			t.Fatalf("id %q: %v", id, err)
		}
	}
}

func TestSnapshotCardsSkipStrayAndInvalidFilesButSingleReadFailsClosed(t *testing.T) {
	for name, tc := range map[string]struct{ file, body string }{
		"broken json":        {"cards/bad/card.json", `{not json`},
		"id mismatch":        {"cards/bad/card.json", `{"id":"other","title":"T","widget":{"name":"text"}}`},
		"unknown key":        {"cards/bad/card.json", `{"title":"T","unknown":1,"widget":{"name":"text"}}`},
		"ref inside a card":  {"cards/bad/card.json", `{"title":"T","ref":{"cardId":"x"},"widget":{"name":"text"}}`},
		"invalid card":       {"cards/bad/card.json", `{"title":"","widget":{"name":"text"}}`},
		"unsafe file id":     {"cards/bad@id.card.json", `{}`},
		"id with a dot":      {"cards/a.b.card.json", cardJSON("T")},
		"unsafe folder name": {"cards/bad@id/card.json", `{}`},
		"unrelated file":     {"cards/readme.md", `x`},
		"nested too deep":    {"cards/a/b/card.json", `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			fake, _ := openCardAssetSnapshot(t)
			addSnapshotFile(t, fake, "cards/good/card.json", cardJSON("Good"))
			addSnapshotFile(t, fake, tc.file, tc.body)
			snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
			if err != nil {
				t.Fatal(err)
			}
			cards, err := snapshot.Cards(context.Background())
			if err != nil || len(cards) != 1 || cards[0].ID != "good" {
				t.Fatalf("list keeps the valid cards: %+v %v", cards, err)
			}
			if strings.HasPrefix(tc.file, "cards/bad/") {
				if _, err = snapshot.Card(context.Background(), "bad"); !errors.Is(err, ErrInvalidProjectSnapshot) {
					t.Fatalf("detail: %v", err)
				}
			}
		})
	}
}

// A card with a malformed match rule is valid: TypeScript admits it on purpose.
func TestSnapshotCardWithMalformedMatchRuleIsListed(t *testing.T) {
	fake, _ := openCardAssetSnapshot(t)
	addSnapshotFile(t, fake, "cards/odd/card.json", `{"title":"Odd","parameters":[{"id":"p","type":"string","match":[{"table":"Orders"},{}]}],"widget":{"name":"text","data":{"markdown":"x"}}}`)
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	cards, err := snapshot.Cards(context.Background())
	if err != nil || len(cards) != 1 || len(cards[0].Parameters[0].Match) != 2 {
		t.Fatalf("cards=%+v err=%v", cards, err)
	}
}

func TestSnapshotCardsBoundsAndEmpty(t *testing.T) {
	fake, snapshot := openCardAssetSnapshot(t)
	cards, err := snapshot.Cards(context.Background())
	if err != nil || len(cards) != 0 {
		t.Fatalf("no cards folder: %+v %v", cards, err)
	}
	// The list is bounded by maxProjectAssetListLen.
	previous := maxProjectAssetListLen
	maxProjectAssetListLen = 10
	t.Cleanup(func() { maxProjectAssetListLen = previous })
	addSnapshotFile(t, fake, "cards/c1/card.json", cardJSON("One"))
	snapshot, err = OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = snapshot.Cards(context.Background()); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("oversized list: %v", err)
	}
	// Too many cards.
	maxProjectAssetListLen = previous
	previousMax := maxProjectAssets
	maxProjectAssets = 0
	t.Cleanup(func() { maxProjectAssets = previousMax })
	if _, err = snapshot.Cards(context.Background()); !errors.Is(err, ErrInvalidProjectSnapshot) {
		t.Fatalf("too many: %v", err)
	}
}

// A card file that cannot be read is a read failure, not a bad card: the list
// and the single read fail instead of serving a partial result.
func TestSnapshotCardsPropagateReadFailures(t *testing.T) {
	fake, _ := openCardAssetSnapshot(t)
	addSnapshotFile(t, fake, "cards/good/card.json", cardJSON("Good"))
	addSnapshotFile(t, fake, "cards/lost/card.json", cardJSON("Lost"))
	for oid, content := range fake.files {
		if strings.Contains(string(content), `"Lost"`) {
			delete(fake.files, oid) // the blob can no longer be fetched
		}
	}
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	cards, err := snapshot.Cards(context.Background())
	if err == nil || cards != nil {
		t.Fatalf("partial list served: %+v %v", cards, err)
	}
	if _, err = snapshot.Card(context.Background(), "lost"); err == nil {
		t.Fatal("single read of an unreadable card succeeded")
	}
	if _, err = snapshot.Card(context.Background(), "good"); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotCardsSkipOversizedCards(t *testing.T) {
	fake, _ := openCardAssetSnapshot(t)
	addSnapshotFile(t, fake, "cards/good/card.json", cardJSON("Good"))
	addSnapshotFile(t, fake, "cards/big/card.json", cardJSON(strings.Repeat("x", 90)))
	previous := maxProjectAssetBytes
	maxProjectAssetBytes = len(cardJSON("Good")) + 10
	t.Cleanup(func() { maxProjectAssetBytes = previous })
	snapshot, err := OpenProjectSnapshot(context.Background(), fake, "demo-project-1", "work")
	if err != nil {
		t.Fatal(err)
	}
	cards, err := snapshot.Cards(context.Background())
	if err != nil || len(cards) != 1 || cards[0].ID != "good" {
		t.Fatalf("cards=%+v err=%v", cards, err)
	}
}
