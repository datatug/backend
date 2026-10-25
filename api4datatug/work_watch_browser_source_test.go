//go:build integration

package api4datatug

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
)

// This opt-in test host materializes the real accepted hosted revision for the
// existing native Runner fixture. Production never exports or mutates files.
// ShippingAction remains the sole mutation authority, and the sidecar records
// the exact accepted generation/revision/SHA used by the native Runner.
type workWatchBrowserShipping struct {
	*facade4datatug.DetectiveService
	path string
	mu   sync.Mutex
}

// Production handlers discover these optional ports by type assertion. Embed
// the concrete service so the test-only materializer preserves its full method
// set; embedding the minimal ShippingRouteService silently hid these routes.
var (
	_ ShippingRouteService                = (*workWatchBrowserShipping)(nil)
	_ shippingEvidenceRouteService        = (*workWatchBrowserShipping)(nil)
	_ shippingRetainedRouteService        = (*workWatchBrowserShipping)(nil)
	_ ShippingSourceRouteService          = (*workWatchBrowserShipping)(nil)
	_ shippingPublicationReader           = (*workWatchBrowserShipping)(nil)
	_ shippingSourceOperationRouteService = (*workWatchBrowserShipping)(nil)
	_ ShippingComponentRouteService       = (*workWatchBrowserShipping)(nil)
)

func (s *workWatchBrowserShipping) materialize(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	metadata, bytes, e := s.ReadShippingRevision(ctx, "alice", "space", "project", m.ShippingSourceID, nil)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(s.path), 0700); e != nil {
		return e
	}
	if e = workWatchAtomicFile(s.path, bytes); e != nil {
		return e
	}
	receipt, e := json.MarshalIndent(metadata, "", "  ")
	if e != nil {
		return e
	}
	return workWatchAtomicFile(s.path+".receipt.json", receipt)
}
func workWatchAtomicFile(path string, bytes []byte) error {
	file, e := os.CreateTemp(filepath.Dir(path), ".work-watch-*")
	if e != nil {
		return e
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if _, e = file.Write(bytes); e != nil {
		_ = file.Close()
		return e
	}
	if e = file.Sync(); e != nil {
		_ = file.Close()
		return e
	}
	if e = file.Close(); e != nil {
		return e
	}
	return os.Rename(name, path)
}
func (s *workWatchBrowserShipping) ShippingAction(ctx context.Context, actor string, request m.ShippingAction) (m.ShippingActionResponse, error) {
	response, e := s.DetectiveService.ShippingAction(ctx, actor, request)
	if e != nil {
		return response, e
	}
	if e = s.materialize(ctx); e != nil {
		return response, e
	}
	return response, nil
}
func workWatchBrowserSource(t *testing.T, ctx context.Context, service *facade4datatug.DetectiveService) ShippingRouteService {
	t.Helper()
	path := os.Getenv("DATATUG_WORK_WATCH_NATIVE_SQLITE")
	if path == "" {
		return service
	}
	if !filepath.IsAbs(path) {
		t.Fatal("DATATUG_WORK_WATCH_NATIVE_SQLITE must be an owned absolute fixture path")
	}
	wrapper := &workWatchBrowserShipping{DetectiveService: service, path: path}
	if e := wrapper.materialize(ctx); e != nil {
		t.Fatal(e)
	}
	t.Log("WORK_WATCH_NATIVE_SOURCE_READY accepted hosted SQLite revision materialized with SHA receipt")
	return wrapper
}
