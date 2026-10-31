package facade4datatug

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func minimalCloudCloneFiles() map[string][]byte {
	return map[string][]byte{"datatug-project.json": []byte(`{}`)}
}
func prepareCloneFiles(files map[string][]byte) (*preparedCloudClone, error) {
	return prepareCloudClone(context.Background(), &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }})
}
func cloneArchiveBytes(t *testing.T, body []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, e := w.Write(body); e != nil {
		t.Fatal(e)
	}
	if e := w.Close(); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func TestCloudCloneRejectsUnsafeSourceSizesAndDeclarations(t *testing.T) {
	for _, mode := range []string{"file bytes", "total bytes", "file count", "archive bytes", "empty version", "folder declaration", "folder count", "environment JSON", "environment bytes", "definition JSON", "check typed JSON", "scenario typed JSON", "validator typed JSON", "query validators typed JSON", "asset bytes", "duplicate assets", "mutation count"} {
		t.Run(mode, func(t *testing.T) {
			files := minimalCloudCloneFiles()
			switch mode {
			case "file bytes":
				files["large.txt"] = bytes.Repeat([]byte{'x'}, (4<<20)+1)
			case "total bytes":
				for i := 0; i < 3; i++ {
					files[fmt.Sprintf("large%d.txt", i)] = bytes.Repeat([]byte{'x'}, 3<<20)
				}
			case "file count":
				for i := 0; i < 4096; i++ {
					files[fmt.Sprintf("item%d", i)] = nil
				}
			case "archive bytes":
				b := make([]byte, 1<<20)
				_, _ = rand.New(rand.NewSource(8)).Read(b)
				files["opaque.dat"] = b
			case "empty version":
				files["datatug-project.json"] = []byte(`{"version":""}`)
			case "folder declaration":
				files["queries/reports/.datatug-query-folder.json"] = []byte(`{"version":1,"name":"wrong"}`)
			case "folder count":
				for i := 0; i < 1001; i++ {
					name := fmt.Sprintf("folder%d", i)
					files["queries/"+name+"/.datatug-query-folder.json"] = []byte(fmt.Sprintf(`{"version":1,"name":%q}`, name))
				}
			case "environment JSON":
				files["environments/dev/dev.env.json"] = []byte(`{"id":[]}`)
			case "environment bytes":
				files["environments/dev/dev.env.json"] = []byte(`{"id":"dev","extra":"` + strings.Repeat("x", 300000) + `"}`)
			case "definition JSON":
				files["checks/c.json"] = []byte(`[]`)
			case "check typed JSON":
				files["checks/c.json"] = []byte(`{"id":"c","version":"bad"}`)
			case "scenario typed JSON":
				files["scenarios/s.json"] = []byte(`{"id":"s","version":"bad"}`)
			case "validator typed JSON":
				files["validators/v.json"] = []byte(`{"id":"v","version":"bad"}`)
			case "query validators typed JSON":
				files["query-validators/v.json"] = []byte(`{"queryId":"q","version":"bad"}`)
			case "asset bytes":
				files["entities/e.entity.json"] = []byte(`{"id":"e","title":"Entity","fields":[{"id":"id","type":"string","title":"` + strings.Repeat("x", 300000) + `"}]}`)
			case "duplicate assets":
				files["entities/e.entity.json"] = []byte(`{"title":"One"}`)
				files["entities/e/e.entity.json"] = []byte(`{"title":"Other"}`)
			case "mutation count":
				for i := 0; i < 401; i++ {
					files[fmt.Sprintf("queries/q%d.sql.json", i)] = []byte(`{"text":"select 1"}`)
				}
			}
			if _, err := prepareCloneFiles(files); err == nil {
				t.Fatal("unsafe source accepted")
			}
		})
	}
}
func TestCloudClonePreservesNativeValidatorsAndIdenticalAssetAliases(t *testing.T) {
	files := minimalCloudCloneFiles()
	validator := detective.PublishedValidator{ID: "present", Title: "Present", Version: 1, Validator: detective.Validator{ID: "v", Scope: "row", Kind: "non-null", Severity: "error", Field: "id"}}
	files["validators/present.validator.json"], _ = json.Marshal(validator)
	qv := detective.QueryValidators{Version: 1, QueryID: "reports/orders", Validators: []detective.Validator{{ID: "v", Scope: "row", Kind: "non-null", Severity: "error", Field: "id"}}}
	files["query-validators/q-"+queryDocumentID(qv.QueryID)[:32]+".json"], _ = json.Marshal(qv)
	files["entities/e.entity.json"] = []byte(`{}`)
	files["entities/e/e.entity.json"] = []byte(`{}`)
	prepared, err := prepareCloneFiles(files)
	if err != nil || len(prepared.definitions) != 2 || len(prepared.assets) != 1 {
		t.Fatal(prepared, err)
	}
	rows, err := prepared.records("space", "project", sharedTestTime)
	if err != nil || len(rows) != 3 {
		t.Fatal(len(rows), err)
	}
	if prepared.assets[0].collection != "entities" || !bytes.Contains(prepared.assets[0].content, []byte(`"title":"e"`)) {
		t.Fatal("missing native entity fallback", string(prepared.assets[0].content))
	}
	for _, definition := range prepared.definitions {
		if definition.collection == m.DetectiveQueryValidatorsCollection && definition.id != queryDocumentID(qv.QueryID) {
			t.Fatal("lost canonical query validator target")
		}
	}
}
func TestCloudCloneRejectsAmbiguousTugQLBodiesAndInvalidNativeRows(t *testing.T) {
	files := map[string][]byte{"queries/q.tugql.json": []byte(`{}`), "queries/q.tugql": []byte("a"), "queries/q.tugql.yaml": []byte("b")}
	if _, _, err := decodeCloudCloneQuery("queries/q.tugql.json", files["queries/q.tugql.json"], files); err == nil {
		t.Fatal("ambiguous source accepted")
	}
	legacy := []byte(`{"semanticModel":{},"unknown":"legacy schema","text":"select 1","title":"Legacy"}`)
	q, ok, err := decodeCloudCloneQuery("queries/q.sql.json", legacy, map[string][]byte{})
	if err != nil || !ok || !q.readOnly || q.query.Text != "select 1" || q.query.Title != "Legacy" {
		t.Fatal(q, ok, err)
	}
	var absent *preparedCloudClone
	if rows, err := absent.records("space", "project", time.Time{}); err != nil || rows != nil {
		t.Fatal(rows, err)
	}
	bad := &preparedCloudClone{queries: []clonedQuery{{query: datatug.QueryDefWithFolderPath{}}}}
	if _, err := bad.records("space", "project", sharedTestTime); err == nil {
		t.Fatal("invalid native query accepted")
	}
	bad = &preparedCloudClone{definitions: []clonedAsset{{collection: "invalid", id: "", content: []byte(`{}`)}}}
	if _, err := bad.records("space", "project", sharedTestTime); err == nil {
		t.Fatal("invalid native definition accepted")
	}
}
func TestCloudCopiedSnapshotCorruptionNeverBecomesEmptyProject(t *testing.T) {
	if files, err := copiedProjectFiles(nil); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
	for _, mode := range []string{"gzip header", "gzip checksum", "invalid archive JSON", "archive limit", "missing manifest", "invalid manifest"} {
		t.Run(mode, func(t *testing.T) {
			var archive []byte
			switch mode {
			case "gzip header":
				archive = []byte("not gzip")
			case "gzip checksum":
				archive = cloneArchiveBytes(t, []byte(`{}`))
				archive[len(archive)-5] ^= 1
			case "invalid archive JSON":
				archive = cloneArchiveBytes(t, []byte(`{"file":false}`))
			case "archive limit":
				archive = cloneArchiveBytes(t, bytes.Repeat([]byte{'x'}, 16<<20))
			case "missing manifest":
				archive = cloneArchiveBytes(t, []byte(`{}`))
			case "invalid manifest":
				raw, _ := json.Marshal(map[string][]byte{"datatug-project.json": []byte(`null`)})
				archive = cloneArchiveBytes(t, raw)
			}
			if _, err := copiedProjectManifest(archive); err == nil {
				t.Fatal("corrupt retained source accepted")
			}
		})
	}
}

func TestCloudClonePreparationRequiresServerOwnedSourceReader(t *testing.T) {
	if _, err := prepareCloudClone(context.Background(), &CloudProjectClone{Source: cloneSourceFixture()}); err == nil {
		t.Fatal("missing immutable reader accepted")
	}
}

func TestCloudCloneRicherEntitiesStayWithinNativeReadBudgets(t *testing.T) {
	for _, mode := range []string{"null definition", "full definition limit", "native collection budget"} {
		t.Run(mode, func(t *testing.T) {
			db, service, _ := cloudProjectServiceFixture(t)
			files := minimalCloudCloneFiles()
			switch mode {
			case "null definition":
				files["entities/e.entity.json"] = []byte(`null`)
			case "full definition limit":
				files["entities/e.entity.json"] = []byte(`{"id":"e","title":"Entity","extends":{"def":"` + strings.Repeat("x", 270000) + `"}}`)
			case "native collection budget":
				for i := 0; i < 39; i++ {
					id := fmt.Sprintf("e%d", i)
					files["entities/"+id+".entity.json"] = []byte(fmt.Sprintf(`{"id":%q,"title":"Entity","fields":[{"id":"id","type":"string","title":%q}],"extends":{"def":"source"}}`, id, strings.Repeat("x", 200000)))
				}
			}
			command := cloudCommand()
			command.Clone = &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return files, nil }}
			if _, err := service.CreateCloudProject(context.Background(), command); err == nil || recordExists(t, db, cloudSpaceKey("spcmd1")) {
				t.Fatal("unreadable native import published a project", err)
			}
		})
	}
}
