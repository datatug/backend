package template4datatug

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"github.com/datatug/datatug-core/pkg/storage/filestore"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestShippingComponentExactBundleAndIndependentDemoPin(t *testing.T) {
	files, err := ShippingComponentFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 22 || DemoProjectCommit == ShippingComponentCommit || ShippingComponentCommit != "f97d71ea1b16e4494f4b57e42c5dbc43234930b9" {
		t.Fatal("component changed original admission or has unexpected definitions")
	}
	for name := range files {
		if strings.Contains(name, "carrier-assignment") || strings.Contains(name, "fixtures/") || strings.Contains(name, "logs/") {
			t.Fatal("noninitial content bundled")
		}
	}
	original := string(files["boards/shipping/board.json"])
	files["boards/shipping/board.json"][0] = 'x'
	delete(files, "checks/shipping-request-received.json")
	again, err := ShippingComponentFiles()
	if err != nil || string(again["boards/shipping/board.json"]) != original || len(again) != 22 {
		t.Fatal("caller mutation changed canonical bytes")
	}
}
func TestShippingComponentRejectsTamperAndMalformedBundle(t *testing.T) {
	saved := shippingComponentReadFile
	t.Cleanup(func() { shippingComponentReadFile = saved })
	for _, fault := range []func(string) ([]byte, error){func(string) ([]byte, error) { return nil, errors.New("storage") }, func(string) ([]byte, error) { return []byte("tampered"), nil }, func(string) ([]byte, error) { return make([]byte, (1<<20)+1), nil }} {
		shippingComponentReadFile = fault
		if files, err := ShippingComponentFiles(); err == nil || files != nil {
			t.Fatal("tampered bundle exposed")
		}
	}
	body, err := shippingComponentAssets.ReadFile("assets/shipping-component-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*shippingComponentManifest){
		func(m *shippingComponentManifest) { m.ComponentID = "foreign" }, func(m *shippingComponentManifest) { m.Version++ }, func(m *shippingComponentManifest) { m.SourceCommit = "foreign" }, func(m *shippingComponentManifest) { m.Files = m.Files[:1] }, func(m *shippingComponentManifest) { m.Files[0].Path = "../foreign" }, func(m *shippingComponentManifest) { m.Files[1] = m.Files[0] }, func(m *shippingComponentManifest) { m.Files[0].Size = 0 }, func(m *shippingComponentManifest) { m.Files[0].Size = 256<<10 + 1 }, func(m *shippingComponentManifest) { m.Files[0].Size++ }, func(m *shippingComponentManifest) { m.Files[0].SHA256 = strings.Repeat("0", 64) },
	} {
		var manifest shippingComponentManifest
		if json.Unmarshal(body, &manifest) != nil {
			t.Fatal("fixture")
		}
		change(&manifest)
		modified, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := decodeShippingComponent(modified); err == nil || out != nil {
			t.Fatal("malformed bundle accepted")
		}
	}
	if out, err := decodeShippingComponent([]byte(`{}`)); err == nil || out != nil {
		t.Fatal("empty manifest accepted")
	}
}

// The original complete template remains independently loadable under the published Core pin.
func TestOriginalDemoTemplateWholeProjectLoadValidate(t *testing.T) {
	files, err := CloneDemoProject("demo-project-1", "project-clone", "Cloned demo", time.Date(2026, 10, 22, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for name, body := range files {
		dest := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dest, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	store := filestore.NewProjectStore("demo-project-1", filepath.Join(root, "demo-project-1"))
	project, err := store.LoadProject(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := project.Validate(); err != nil {
		t.Fatal(err)
	}
	source, err := DemoProjectFiles("demo-project-1")
	if err != nil {
		t.Fatal(err)
	}
	const checkPath = "demo-project-1/checks/shipping-carrier-assignment.json"
	if len(source[checkPath]) == 0 || !bytes.Equal(files[checkPath], source[checkPath]) {
		t.Fatal("clone changed the reviewed Check definition; raw files create no installation receipt")
	}
}
