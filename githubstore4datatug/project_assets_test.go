package githubstore4datatug

import (
	"context"
	"encoding/json"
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
