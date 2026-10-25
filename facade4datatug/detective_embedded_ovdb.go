package facade4datatug

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/openvaultdb/openvaultdb-go/pkg/core"
	"github.com/openvaultdb/openvaultdb-go/pkg/mount"
	"github.com/openvaultdb/openvaultdb-go/pkg/server"
)

const HostedEmbeddedDemoOrigin = "https://detective-demo.internal"

//go:embed detective_demo_assets/*.sqlite detective_demo_assets/*.yaml
var hostedDemoAssets embed.FS

var hostedDemoAssetHashes = map[string]string{
	"crm.sqlite":         "236c7a3f9052116502bc9ece2d1686ec0ef17f3c8894128739a1cf2b39759a86",
	"invoices-db.sqlite": "5723af1dacdb00392e96d04945b99a96f9a9a764cf9410b5a42d2775c9bec320",
}

// HostedEmbeddedDemoExecutor runs admitted TugQL against two immutable, synthetic
// SQLite snapshots through OpenVaultDB's actual mount and HTTP query handler.
// Its transport never dials: requests are dispatched to a private in-process
// read-only handler. The operator owns this instance and closes it at shutdown.
type HostedEmbeddedDemoExecutor struct {
	*HostedOVDBExecutor
	mu     sync.RWMutex
	closed bool
	dir    string
	server *server.Server
	dbs    []*core.Database
}

var (
	demoAssetReadFile    = hostedDemoAssets.ReadFile
	demoOSWriteFile      = os.WriteFile
	demoMountFile        = mount.FileWithOptions
	demoServerNewChecked = server.NewChecked
)

func NewHostedEmbeddedDemoExecutor(now func() time.Time) (_ *HostedEmbeddedDemoExecutor, err error) {
	if now == nil {
		return nil, ErrDetectiveUnavailable
	}
	dir, err := os.MkdirTemp("", "datatug-detective-demo-")
	if err != nil {
		return nil, err
	}
	demo := &HostedEmbeddedDemoExecutor{dir: dir}
	defer func() {
		if err != nil {
			_ = demo.Close()
		}
	}()
	for _, name := range []string{"invoices-db.sqlite", "crm.sqlite", "invoices-db.yaml", "crm.yaml"} {
		body, readErr := demoAssetReadFile("detective_demo_assets/" + name)
		if readErr != nil {
			return nil, readErr
		}
		if expected, fixed := hostedDemoAssetHashes[name]; fixed {
			sum := sha256.Sum256(body)
			if hex.EncodeToString(sum[:]) != expected {
				return nil, fmt.Errorf("detective demo asset %s failed integrity verification", name)
			}
		}
		if writeErr := demoOSWriteFile(filepath.Join(dir, name), body, 0o600); writeErr != nil {
			return nil, writeErr
		}
	}
	dbs := make(map[string]*core.Database, 2)
	for _, name := range []string{"invoices-db.yaml", "crm.yaml"} {
		db, mountErr := demoMountFile(filepath.Join(dir, name), mount.Options{CatalogueDir: dir})
		if mountErr != nil {
			return nil, mountErr
		}
		demo.dbs = append(demo.dbs, db)
		dbs[db.ID()] = db
	}
	demo.server, err = demoServerNewChecked("detective-demo", dbs, server.WithReadOnly(true), server.WithQueryLimits(server.QueryLimits{Timeout: 10 * time.Second, InMemory: 1, Database: 2, MaxSourceRows: 1000, MaxSourceBytes: 4 << 20}))
	if err != nil {
		return nil, err
	}
	demo.HostedOVDBExecutor = &HostedOVDBExecutor{
		Origin: HostedEmbeddedDemoOrigin,
		AllowedSources: map[string]map[string]bool{
			"invoices-db": {"Invoice": true, "InvoiceLine": true, "InvoiceDetail": true},
			"crm":         {"Customer": true},
		},
		Client: &http.Client{Transport: &hostedDemoTransport{owner: demo}},
		Now:    now,
	}
	return demo, nil
}

func (d *HostedEmbeddedDemoExecutor) Close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	if d.server != nil {
		d.server.CloseSnapshots()
	}
	var all error
	for _, db := range d.dbs {
		all = errors.Join(all, db.Close())
	}
	if d.dir != "" {
		all = errors.Join(all, os.RemoveAll(d.dir))
	}
	return all
}

type hostedDemoTransport struct{ owner *HostedEmbeddedDemoExecutor }

func (t *hostedDemoTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if t == nil || t.owner == nil || request == nil || request.URL == nil || request.URL.Scheme+"://"+request.URL.Host != HostedEmbeddedDemoOrigin {
		return nil, ErrDetectiveUnavailable
	}
	t.owner.mu.RLock()
	defer t.owner.mu.RUnlock()
	if t.owner.closed || t.owner.server == nil || request.Method != http.MethodPost {
		return nil, ErrDetectiveUnavailable
	}
	// Recorder is an in-memory ResponseWriter. There is no listener, arbitrary
	// target, or redirect to cross this trusted transport boundary.
	recorder := httptest.NewRecorder()
	t.owner.server.Handler().ServeHTTP(recorder, request)
	return recorder.Result(), nil
}
