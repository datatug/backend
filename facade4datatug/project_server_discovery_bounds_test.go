package facade4datatug

import (
	"context"
	"strings"
	"testing"
)

func TestOrdinaryServerDefinitionDiscoveryRefusesAmbiguousSource(t *testing.T) {
	manifest := []byte(`{"id":"project","title":"Project"}`)
	for _, tc := range []struct {
		name  string
		files map[string][]byte
	}{
		{"missing-source", nil},
		{"missing-manifest", map[string][]byte{"dbs/postgres/warehouse.dbserver.json": []byte(`{}`)}},
		{"invalid-manifest", map[string][]byte{"datatug-project.json": []byte(`[]`)}},
		{"foreign-path", map[string][]byte{"datatug-project.json": manifest, "../dbs/postgres/warehouse.dbserver.json": []byte(`{}`)}},
		{"foreign-id", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/warehouse.dbserver.json": []byte(`{"id":"foreign"}`)}},
		{"duplicate-id-member", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/warehouse.dbserver.json": []byte(`{"id":"foreign","id":"warehouse"}`)}},
		{"nonobject-source", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/warehouse.dbserver.json": []byte(`null`)}},
		{"invalid-source", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/warehouse.dbserver.json": []byte(`{"id":`)}},
		{"trailing-source", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/warehouse.dbserver.json": []byte(`{} {}`)}},
		{"unclosed-source", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/warehouse.dbserver.json": []byte(`{"id":"warehouse"`)}},
		{"invalid-layout", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/deeper/warehouse.dbserver.json": []byte(`{}`)}},
		{"dual-layout", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/warehouse.dbserver.json": []byte(`{}`), "dbs/postgres/warehouse/.datatug-dbserver.json": []byte(`{}`)}},
		{"missing-declared", map[string][]byte{"datatug-project.json": []byte(`{"id":"project","servers":[{"id":"missing"}]}`)}},
		{"invalid-declared", map[string][]byte{"datatug-project.json": []byte(`{"id":"project","dbServers":{}}`)}},
		{"null-declared", map[string][]byte{"datatug-project.json": []byte(`{"id":"project","dbServers":null}`)}},
		{"oversize-source", map[string][]byte{"datatug-project.json": manifest, "dbs/postgres/warehouse.dbserver.json": []byte(strings.Repeat(" ", (4<<20)+1))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refs, err := ProjectServerDefinitionRefs(t.Context(), tc.files)
			if err == nil || refs != nil {
				t.Fatalf("invalid source disclosed refs %+v %v", refs, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if refs, err := ProjectServerDefinitionRefs(ctx, map[string][]byte{"datatug-project.json": manifest}); err == nil || refs != nil {
		t.Fatal("canceled source admitted")
	}
	for _, requestContext := range []context.Context{nil, t.Context()} {
		_, err := ProjectServerDefinitionRefs(requestContext, map[string][]byte{"datatug-project.json": manifest})
		if (requestContext == nil) != (err != nil) {
			t.Fatalf("context presence and refusal disagree: nil=%v err=%v", requestContext == nil, err)
		}
	}
}
