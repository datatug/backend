package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"reflect"
)

func TestWorkWatchRuntimeConfigPrivateFileAndManifestBoundary(t *testing.T) {
	f, h := newWorkWatchFixture(t)
	config := WorkWatchConfig{Bindings: f.s.watch.bindings}
	encoded, e := json.Marshal(config)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "private.json")
	if e = os.WriteFile(path, encoded, 0600); e != nil {
		t.Fatal(e)
	}
	f.s.watch = nil
	if e = f.s.ConfigureWatchFile(path); e != nil {
		t.Fatal("valid private runtime config rejected", e)
	}
	if e = os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if e = f.s.ConfigureWatchFile(path); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal("world-readable credentials accepted", e)
	}
	if e = os.Chmod(path, 0600); e != nil {
		t.Fatal(e)
	}
	link := filepath.Join(filepath.Dir(path), "link.json")
	if e = os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	if e = f.s.ConfigureWatchFile(link); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal("symlinked credential file accepted", e)
	}
	if e = os.WriteFile(path, append(encoded, []byte(` {}`)...), 0600); e != nil {
		t.Fatal(e)
	}
	if e = f.s.ConfigureWatchFile(path); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal("trailing config document accepted", e)
	}
	bad := config
	bad.Bindings = append([]WorkWatchBinding(nil), config.Bindings...)
	bad.Bindings[0].Endpoint = "http://remote.example.test"
	if e = f.s.ConfigureWatch(bad); !errors.Is(e, ErrDetectiveInvalid) {
		t.Fatal("insecure nonloopback source accepted", e)
	}
	if e = f.s.PublishWatchCoordination(f.ctx, "reader", f.space, f.project); !errors.Is(e, ErrDetectiveUnauthorized) {
		t.Fatal("viewer published coordinator", e)
	}
	before := h.requests
	e = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, p := m.NewSharedLinkedProjectRecord(f.space, f.project)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		p.Coordination = &datatug.WatchCoordination{Endpoint: "https://different.example.test", Namespace: "native"}
		return tx.Set(ctx, r)
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch"); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal("manifest/runtime mismatch contacted old coordinator", e)
	}
	if h.requests != before {
		t.Fatal("manifest mismatch still sent credentials")
	}
	// Missing integration is isolated from existing project Work creation/read.
	f.s.watch = nil
	item := f.create("task")
	if item.Item.ID == "" || !f.get(item.Item.ID).Capabilities.CanRead {
		t.Fatal("optional bridge broke ordinary Work")
	}
}

func TestWorkWatchHTTPNeverRedirectsCredentialsAndBoundsResponses(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	forwarded := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded++; w.WriteHeader(200) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer redirect.Close()
	binding := f.s.watch.bindings[0]
	binding.Endpoint = redirect.URL
	if e := f.s.watchGet(f.ctx, binding, WorkWatchActor{ActorID: "actor", Token: "must-not-forward"}, "identity", nil, new(any)); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal("redirect accepted", e)
	}
	if forwarded != 0 {
		t.Fatal("runtime credential forwarded to redirected origin")
	}
	huge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"oversized":"` + strings.Repeat("x", 1<<20) + `"}`))
	}))
	defer huge.Close()
	binding.Endpoint = huge.URL
	if e := f.s.watchGet(f.ctx, binding, WorkWatchActor{ActorID: "actor", Token: "private"}, "identity", nil, new(any)); !errors.Is(e, ErrDetectiveUnavailable) {
		t.Fatal("oversize response accepted", e)
	}
}

func TestWorkWatchNativeAndHostedCoordinatorMetadataRemainDistinct(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	hosted := map[string]m.WatchCoordination{"demo": {Endpoint: "https://datatug.example/v0/datatug/watch/space/project/demo", Namespace: "hosted-space"}}
	if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, project := m.NewSharedLinkedProjectRecord(f.space, f.project)
		if e := tx.Get(ctx, r); e != nil {
			return e
		}
		project.CoordinationByEnvironment = hosted
		return tx.Set(ctx, r)
	}); e != nil {
		t.Fatal(e)
	}
	if e := f.s.PublishWatchCoordination(f.ctx, "actor", f.space, f.project); e != nil {
		t.Fatal(e)
	}
	raw, e := f.s.project.ReadSharedProjectSummary(f.ctx, "actor", f.space, f.project)
	var summary struct {
		Coordination              *datatug.WatchCoordination     `json:"coordination"`
		CoordinationByEnvironment map[string]m.WatchCoordination `json:"coordinationByEnvironment"`
	}
	if e != nil || json.Unmarshal(raw, &summary) != nil || summary.Coordination == nil || summary.Coordination.Endpoint != f.s.watch.bindings[0].Endpoint || summary.Coordination.Namespace != "native" || !reflect.DeepEqual(summary.CoordinationByEnvironment, hosted) {
		t.Fatalf("coordinator metadata was lost or aliased: %+v %v", summary, e)
	}
	if _, e = f.s.WatchEvents(f.ctx, "actor", f.space, f.project, "watch"); e != nil {
		t.Fatal("native bridge no longer uses its trusted endpoint", e)
	}
}

func TestWorkWatchRuntimeConfigRootedAbsoluteRelativeAndMissingParent(t *testing.T) {
	f, _ := newWorkWatchFixture(t)
	encoded, e := json.Marshal(WorkWatchConfig{Bindings: f.s.watch.bindings})
	if e != nil {
		t.Fatal(e)
	}
	directory := t.TempDir()
	path := filepath.Join(directory, "private.json")
	if e = os.WriteFile(path, encoded, 0600); e != nil {
		t.Fatal(e)
	}
	f.s.watch = nil
	if e = f.s.ConfigureWatchFile(path); e != nil || f.s.watch == nil {
		t.Fatal("absolute private runtime config rejected", e)
	}
	t.Chdir(directory)
	f.s.watch = nil
	if e = f.s.ConfigureWatchFile("private.json"); e != nil || f.s.watch == nil {
		t.Fatal("relative private runtime config rejected", e)
	}
	for _, name := range []string{"missing-parent/private.json", "private.json/child.json", "missing.json", "."} {
		if e = f.s.ConfigureWatchFile(name); !errors.Is(e, ErrDetectiveInvalid) {
			t.Fatalf("invalid runtime config path %q accepted: %v", name, e)
		}
	}
}
