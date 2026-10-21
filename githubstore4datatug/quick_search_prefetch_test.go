package githubstore4datatug

import (
	"context"
	"errors"
	"fmt"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"reflect"
	"sync/atomic"
	"testing"
)

type metadataBlockingClient struct {
	*snapshotFake
	entered             chan struct{}
	release             chan struct{}
	calls, active, peak atomic.Int32
	blobErr             error
}

func (c *metadataBlockingClient) GetBlob(ctx context.Context, oid string) ([]byte, error) {
	c.calls.Add(1)
	n := c.active.Add(1)
	defer c.active.Add(-1)
	for old := c.peak.Load(); n > old && !c.peak.CompareAndSwap(old, n); old = c.peak.Load() {
	}
	if c.entered != nil {
		c.entered <- struct{}{}
	}
	if c.release != nil {
		select {
		case <-c.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if c.blobErr != nil {
		return nil, c.blobErr
	}
	return c.snapshotFake.GetBlob(ctx, oid)
}

func metadataPrefetchFixture(t *testing.T, count int) (*ProjectSnapshot, *metadataBlockingClient) {
	t.Helper()
	f := &snapshotFake{files: map[string][]byte{}}
	addSnapshotFile(t, f, "demo-project-1/datatug-project.json", `{}`)
	for i := 0; i < count; i++ {
		addSnapshotFile(t, f, fmt.Sprintf("demo-project-1/queries/q%d.query.json", i), fmt.Sprintf(`{"title":"Q%d"}`, i))
	}
	addSnapshotFile(t, f, "demo-project-1/dbmodels/model/private.ddl.sql", "DO NOT READ")
	addSnapshotFile(t, f, "demo-project-1/private-config.json", "DO NOT READ")
	c := &metadataBlockingClient{snapshotFake: f}
	s, err := OpenProjectSnapshot(context.Background(), c, "demo-project-1", "main")
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestMetadataPrefetchOverlapsBoundedAndRetainsCanonicalProjection(t *testing.T) {
	s, c := metadataPrefetchFixture(t, 94)
	c.entered = make(chan struct{}, 95)
	c.release = make(chan struct{})
	type result struct {
		out qs.MetadataSnapshot
		err error
	}
	done := make(chan result, 1)
	go func() { out, err := s.SearchMetadata(context.Background()); done <- result{out, err} }()
	for i := 0; i < qs.ReadConcurrency; i++ {
		<-c.entered
	}
	if c.active.Load() != qs.ReadConcurrency {
		t.Fatal(c.active.Load())
	}
	close(c.release)
	r := <-done
	if r.err != nil || len(r.out.Documents) != 94 || c.calls.Load() != 95 || c.active.Load() != 0 || c.peak.Load() != qs.ReadConcurrency {
		t.Fatal(r.err, len(r.out.Documents), c.calls.Load(), c.peak.Load())
	}
	// A fresh operation refetches, preserving complete deterministic documents.
	c.entered = nil
	c.release = nil
	again, err := s.SearchMetadata(context.Background())
	if err != nil || !reflect.DeepEqual(r.out, again) || c.calls.Load() != 190 {
		t.Fatal(err, c.calls.Load())
	}
}

func TestMetadataPrefetchCancellationJoinsWorkersAndBoundsBeforeIO(t *testing.T) {
	s, c := metadataPrefetchFixture(t, 30)
	c.entered = make(chan struct{}, 31)
	c.release = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := s.SearchMetadata(ctx); done <- err }()
	for i := 0; i < qs.ReadConcurrency; i++ {
		<-c.entered
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if c.active.Load() != 0 || c.calls.Load() != qs.ReadConcurrency {
		t.Fatal("unjoined or post-cancel IO", c.active.Load(), c.calls.Load())
	}
	s, c = metadataPrefetchFixture(t, 4)
	for name, entry := range s.files {
		if searchMetadataPath(name) {
			entry.Size = 4 << 20
			s.files[name] = entry
		}
	}
	if _, err := s.SearchMetadata(context.Background()); err != qs.ErrCapacity || c.calls.Load() != 0 {
		t.Fatal("capacity must precede every blob read", err, c.calls.Load())
	}
}

func TestMetadataPrefetchExactPathsAndMissingMemo(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"datatug-project.json", true}, {"dbmodels/x.dbmodel.json", true}, {"dbmodels/x/x.dbmodel.json", true},
		{"dbmodels/x/main/tables/t/main.t.columns.json", true}, {"dbmodels/x/main/views/v/main.v.columns.json", true},
		{"dbmodels/x/private.dbmodel.json", false}, {"dbmodels/x/main/tables/t/private.columns.json", false},
		{"dbmodels/x/main/tables/t/main.t.ddl.sql", false}, {"dbmodels/x/config.json", false}, {"config.json", false},
		{"queries/a.sql.json", true}, {"boards/a/board.json", true}, {"checks/a.json", true},
	} {
		if got := searchMetadataPath(tc.path); got != tc.want {
			t.Fatal(tc.path, got)
		}
	}
	s, c := metadataPrefetchFixture(t, 1)
	read, err := s.prefetchSearchMetadata(context.Background(), []string{"datatug-project.json", "datatug-project.json", "queries/q0.query.json"})
	if err != nil || c.calls.Load() != 2 {
		t.Fatal(err, c.calls.Load())
	}
	if _, err = read("absent"); err != ErrProjectFileMissing {
		t.Fatal(err)
	}
	// Per-path source failures are memoized for serial category handling.
	for oid := range c.files {
		delete(c.files, oid)
	}
	read, err = s.prefetchSearchMetadata(context.Background(), []string{"queries/q0.query.json"})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err = read("queries/q0.query.json"); err == nil {
			t.Fatal("missing blob")
		}
	}
	if c.calls.Load() != 3 {
		t.Fatal(c.calls.Load())
	}
}

func TestMetadataPrefetchSourceErrorsPreserveUnavailableCategories(t *testing.T) {
	s, c := metadataPrefetchFixture(t, 1)
	entry := s.files["queries/q0.query.json"]
	delete(c.files, entry.OID)
	out, err := s.SearchMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, coverage := range out.SourceCoverage {
		if coverage.Kind == "query" && (coverage.Status != "unavailable" || coverage.Count != 0) {
			t.Fatal(coverage)
		}
	}
	entry = s.files["datatug-project.json"]
	delete(c.files, entry.OID)
	if _, err = s.SearchMetadata(context.Background()); err != qs.ErrUnavailable {
		t.Fatal(err)
	}
}

func TestMetadataPrefetchWrappedCancellationAndCapacityFailWholeOperation(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, qs.ErrCapacity} {
		t.Run(cause.Error(), func(t *testing.T) {
			s, c := metadataPrefetchFixture(t, 3)
			c.blobErr = fmt.Errorf("source transport: %w", cause)
			out, err := s.SearchMetadata(context.Background())
			if !errors.Is(err, cause) || len(out.Documents) != 0 || len(out.SourceCoverage) != 0 || c.active.Load() != 0 {
				t.Fatal(out, err)
			}
		})
	}
}
