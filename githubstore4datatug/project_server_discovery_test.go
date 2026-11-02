package githubstore4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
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
	polls  atomic.Int32
}

func (ctx *discoveryCancelAfterPoll) Err() error {
	err := ctx.Context.Err()
	if ctx.polls.Add(1) == 2 {
		ctx.cancel()
	}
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
	if ctx.polls.Load() < 3 {
		t.Fatal("final source projection cancellation check was not reached")
	}
	client := snapshot.client.(*cloneMemoryClient)
	client.files = map[string][]byte{}
	if rows, err := snapshot.ServerDiscoveryRefs(t.Context()); err == nil || rows != nil {
		t.Fatal("unreadable immutable blob became empty discovery", rows, err)
	}
}

func TestOrdinaryGitHubServerDiscoveryMetadataAdmission(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*ProjectSnapshot)
	}{
		{"negative-size", func(s *ProjectSnapshot) {
			e := s.files["datatug-project.json"]
			e.Size = -1
			s.files["datatug-project.json"] = e
		}},
		{"oversize-body", func(s *ProjectSnapshot) {
			e := s.files["datatug-project.json"]
			e.Size = (4 << 20) + 1
			s.files["datatug-project.json"] = e
		}},
		{"oversize-name", func(s *ProjectSnapshot) {
			s.files["dbs/postgres/"+strings.Repeat("x", 1024)+".dbserver.json"] = s.files["datatug-project.json"]
		}},
		{"too-many-selected-files", func(s *ProjectSnapshot) {
			for i := 0; i < 4096; i++ {
				s.files[fmt.Sprintf("dbs/postgres/server%d.dbserver.json", i)] = s.files["datatug-project.json"]
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := visibilitySnapshotFiles(map[string][]byte{"datatug-project.json": []byte(`{"id":"project"}`)})
			s.ArchivedItems = map[datatug.ProjectObjectRef]bool{}
			counter := &astraDiscoveryCountingClient{scopedReadClient: s.client}
			s.client = counter
			tc.change(s)
			if refs, err := s.ServerDiscoveryRefs(t.Context()); err == nil || refs != nil || counter.calls != 0 {
				t.Fatalf("inadmissible immutable metadata fetched bodies: %v %v calls=%d", refs, err, counter.calls)
			}
		})
	}
	s := visibilitySnapshotFiles(map[string][]byte{"datatug-project.json": []byte(`{"id":"project"}`)})
	s.ArchivedItems = map[datatug.ProjectObjectRef]bool{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if refs, err := s.ServerDiscoveryRefs(ctx); !errors.Is(err, context.Canceled) || refs != nil {
		t.Fatalf("already-canceled source: %v %v", refs, err)
	}
	// Preflight metadata is not sufficient: the existing immutable reader must
	// still reject a body that disagrees with its admitted size/content binding.
	e := s.files["datatug-project.json"]
	e.Size++
	s.files["datatug-project.json"] = e
	if refs, err := s.ServerDiscoveryRefs(t.Context()); err == nil || refs != nil {
		t.Fatalf("body disagrees with immutable source metadata: %v %v", refs, err)
	}
}
