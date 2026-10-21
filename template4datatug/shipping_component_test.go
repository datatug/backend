package template4datatug

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestShippingComponentExactBundleAndIndependentDemoPin(t *testing.T) {
	files, err := ShippingComponentFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 20 || DemoProjectCommit != "436350d41371103be11144ffa346c605f85e1342" || ShippingComponentCommit != "cb841345e88d01229857b2bdb51cc07f4ef4bec7" {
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
	if err != nil || string(again["boards/shipping/board.json"]) != original || len(again) != 20 {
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
