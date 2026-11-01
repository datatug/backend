package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
)

func TestOrdinaryGitHubServerDiscoveryPreservesOwnedSnapshot(t *testing.T) {
	files := map[string][]byte{
		"datatug-project.json":                              []byte(`{"id":"project","title":"Project","access":"private","dbServers":[{"id":"postgres/warehouse"}]}`),
		"dbs/postgres/warehouse.dbserver.json":              []byte(`{"id":"warehouse","host":"private-host","password":"secret"}`),
		"dbs/mysql/mysql:local:3306/.datatug-dbserver.json": []byte(`{"id":"mysql:local:3306","server":{"driver":"mysql","host":"local","port":3306}}`),
		"queries/untouched.query.json":                      []byte(`{"id":"untouched","type":"SQL","text":"select 1"}`),
	}
	snapshot := visibilitySnapshotFiles(files)
	if _, err := snapshot.ServerDiscoveryRefs(t.Context()); err == nil {
		t.Fatal("missing authoritative archive binding accepted")
	}
	snapshot.ArchivedItems = map[datatug.ProjectObjectRef]bool{}
	rows, err := snapshot.ServerDiscoveryRefs(t.Context())
	if err != nil || len(rows) != 2 {
		t.Fatalf("all owned files %+v %v", rows, err)
	}
	snapshot.ArchivedItems[datatug.ProjectObjectRef{Kind: "server", ID: "postgres/warehouse"}] = true
	rows, err = snapshot.ServerDiscoveryRefs(t.Context())
	if err != nil || !reflect.DeepEqual(rows, []datatug.ProjectObjectRef{{Kind: "server", ID: "mysql/mysql:local:3306"}}) {
		t.Fatalf("active refs %+v %v", rows, err)
	}
	body, _ := json.Marshal(rows)
	if strings.Contains(string(body), "secret") || strings.Contains(string(body), "warehouse") || strings.Contains(string(body), "host") {
		t.Fatal("source information escaped identity projection", string(body))
	}
	for name, original := range files {
		retained, err := snapshot.ReadFile(t.Context(), name)
		if err != nil || !reflect.DeepEqual(retained, original) {
			t.Fatal("discovery changed direct reference source", name, err)
		}
	}
	broken := visibilitySnapshotFiles(map[string][]byte{"datatug-project.json": files["datatug-project.json"]})
	broken.ArchivedItems = map[datatug.ProjectObjectRef]bool{}
	if rows, err := broken.ServerDiscoveryRefs(t.Context()); err == nil || rows != nil {
		t.Fatal("missing declared server became an empty result")
	}
}

// Deliver cancellation immediately after the last live-context observation,
// modeling the signal arriving while the final pure projection is computed.
type discoveryCancelAfterPoll struct {
	context.Context
	cancel context.CancelFunc
	once   sync.Once
}

func (ctx *discoveryCancelAfterPoll) Err() error {
	err := ctx.Context.Err()
	ctx.once.Do(ctx.cancel)
	return err
}

func TestOrdinaryGitHubServerDiscoveryRefusesUnreadableAndLateCanceledSource(t *testing.T) {
	files := map[string][]byte{"datatug-project.json": []byte(`{"id":"project","title":"Project","access":"private"}`)}
	snapshot := visibilitySnapshotFiles(files)
	snapshot.ArchivedItems = map[datatug.ProjectObjectRef]bool{}
	child, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx := &discoveryCancelAfterPoll{Context: child, cancel: cancel}
	if rows, err := snapshot.ServerDiscoveryRefs(ctx); !errors.Is(err, context.Canceled) || rows != nil {
		t.Fatal("late cancellation released projection", rows, err)
	}
	client := snapshot.client.(*cloneMemoryClient)
	client.files = map[string][]byte{}
	if rows, err := snapshot.ServerDiscoveryRefs(t.Context()); err == nil || rows != nil {
		t.Fatal("unreadable immutable blob became empty discovery", rows, err)
	}
}
