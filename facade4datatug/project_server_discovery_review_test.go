package facade4datatug

import (
	"encoding/json"
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestAstraDiscoveryNativeServerIdentity(t *testing.T) {
	const name = "dbs/mysql/mysql:local:3306/.datatug-dbserver.json"
	manifest := []byte(`{"id":"project","title":"Project","access":"private"}`)
	valid := []byte(`{"id":"mysql:local:3306","server":{"driver":"mysql","host":"local","port":3306}}`)
	if refs, err := ProjectServerDefinitionRefs(t.Context(), map[string][]byte{"datatug-project.json": manifest, name: valid}); err != nil || len(refs) != 1 {
		t.Fatalf("canonical positive control: %v %v", refs, err)
	}
	cases := []struct{ name, body string }{
		{"different-driver", `{"id":"mysql:local:3306","server":{"driver":"postgres","host":"local","port":3306}}`},
		{"different-host", `{"id":"mysql:local:3306","server":{"driver":"mysql","host":"foreign","port":3306}}`},
		{"negative-port", `{"id":"mysql:local:3306","server":{"driver":"mysql","host":"local","port":-1}}`},
		{"malformed-server", `{"id":"mysql:local:3306","server":false}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var native datatug.ProjDbServer
			decodeErr := json.Unmarshal([]byte(tc.body), &native)
			validateErr := native.Validate()
			if decodeErr == nil && validateErr == nil {
				t.Fatal("broken fixture unexpectedly native-valid")
			}
			refs, err := ProjectServerDefinitionRefs(t.Context(), map[string][]byte{"datatug-project.json": manifest, name: []byte(tc.body)})
			t.Logf("native decode=%v validate=%v; discovered=%v err=%v", decodeErr, validateErr, refs, err)
			if err == nil || refs != nil {
				t.Fatalf("contradictory native source identity emitted: %v %v", refs, err)
			}
		})
	}
}

func TestAstraDiscoveryNestedManifestIdentityAmbiguity(t *testing.T) {
	files := map[string][]byte{
		"datatug-project.json":                 []byte(`{"id":"project","servers":[{"id":"postgres/foreign","id":"postgres/warehouse"}]}`),
		"dbs/postgres/warehouse.dbserver.json": []byte(`{"id":"warehouse"}`),
	}
	refs, err := ProjectServerDefinitionRefs(t.Context(), files)
	if err == nil || refs != nil {
		t.Fatalf("ambiguous manifest identity accepted: %v %v", refs, err)
	}
}
