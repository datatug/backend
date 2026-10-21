package api4datatug

import (
	"context"
	"errors"
	qs "github.com/datatug/backend/quicksearch4datatug"
	"sync"
	"sync/atomic"
	"testing"
)

func TestQuickSearchRequestSingleFlightSharesSuccessAndFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "body", true: "error"}[fail], func(t *testing.T) {
			cache := &quickSearchRequestCache{}
			var creates, reads atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			sentinel := errors.New("missing")
			create := func() (func(string) ([]byte, error), error) {
				creates.Add(1)
				return func(string) ([]byte, error) {
					if reads.Add(1) == 1 {
						close(entered)
					}
					<-release
					if fail {
						return nil, sentinel
					}
					return []byte("metadata"), nil
				}, nil
			}
			done := make(chan []error, 1)
			go func() {
				done <- qs.ReadBatch(context.Background(), 32, func(int) error {
					read, err := cache.reader(context.Background(), "scope", create)
					if err != nil {
						return err
					}
					body, err := read("same")
					if !fail && string(body) != "metadata" {
						return errors.New("wrong body")
					}
					return err
				})
			}()
			<-entered
			close(release)
			for _, err := range <-done {
				if fail && err != sentinel || !fail && err != nil {
					t.Fatal(err)
				}
			}
			if creates.Load() != 1 || reads.Load() != 1 {
				t.Fatal(creates.Load(), reads.Load())
			}
			// Another request must issue fresh source reads.
			fresh := &quickSearchRequestCache{}
			read, err := fresh.reader(context.Background(), "scope", create)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = read("same")
			if creates.Load() != 2 || reads.Load() != 2 {
				t.Fatal("cross-request reuse")
			}
		})
	}
}

func TestQuickSearchReaderInitializationAndFileWaitersCancel(t *testing.T) {
	cache := &quickSearchRequestCache{}
	entered, release := make(chan struct{}), make(chan struct{})
	sentinel := errors.New("revoked")
	creatorDone := make(chan error, 1)
	go func() {
		_, err := cache.reader(context.Background(), "scope", func() (func(string) ([]byte, error), error) { close(entered); <-release; return nil, sentinel })
		creatorDone <- err
	}()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := cache.reader(ctx, "scope", nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	if err := <-creatorDone; err != sentinel {
		t.Fatal(err)
	}
	if _, err := cache.reader(context.Background(), "scope", nil); err != sentinel {
		t.Fatal("failed initialization not shared", err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	entered, release = make(chan struct{}), make(chan struct{})
	read := quickSearchMemoReader(ctx, func(string) ([]byte, error) { close(entered); <-release; return nil, sentinel })
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _, _ = read("file") }()
	<-entered
	cancel()
	if _, err := read("file"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := read("other"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	wg.Wait()
}

func TestQuickSearchGitHubBatchSharesColumnWrapper(t *testing.T) {
	scope := qs.Scope{Storage: "github.com", RepositoryID: 91, Project: "demo", Branch: "main"}
	var reads atomic.Int32
	// Use the same synchronized memo as the actual request source initializer.
	read := quickSearchMemoReader(context.Background(), func(file string) ([]byte, error) {
		reads.Add(1)
		if file == "dbmodels/chinook/main/tables/Customer/main.Customer.columns.json" {
			return []byte(`{"columns":[{"name":"ID"},{"name":"Name"}]}`), nil
		}
		return nil, errors.New("missing")
	})
	ctx := context.WithValue(context.Background(), quickSearchCacheKey{}, &quickSearchRequestCache{readers: map[string]func(string) ([]byte, error){scope.Key(): read}})
	a := quickSearchAuthority{}
	docs := []qs.Document{qs.SchemaDocument("chinook", "", "main", "Customer", "", "table", nil), qs.SchemaDocument("chinook", "", "main", "Customer", "ID", "table", nil), qs.SchemaDocument("chinook", "", "main", "Customer", "Name", "table", nil)}
	for _, err := range a.AdmitBatch(ctx, "actor", qs.Access{Scope: scope}, docs) {
		if err != nil {
			t.Fatal(err)
		}
	}
	if reads.Load() != 1 {
		t.Fatal("one split wrapper expected", reads.Load())
	}
	// A cancelled separate batch cannot initiate source reads.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, err := range a.AdmitBatch(canceled, "actor", qs.Access{Scope: scope}, docs[:1]) {
		if err == nil {
			t.Fatal("fresh request reused source")
		}
	}
}

func TestQuickSearchHostedBatchPreservesDomainAdmission(t *testing.T) {
	// A missing hosted authority must still deny each object independently.
	a := quickSearchAuthority{}
	docs := []qs.Document{{Kind: "dashboard", ID: "a", Name: "A", Reference: qs.Reference{ObjectID: "a"}}, {Kind: "dashboard", ID: "b", Name: "B", Reference: qs.Reference{ObjectID: "b"}}}
	out := a.AdmitBatch(context.Background(), "reader", qs.Access{Scope: qs.Scope{Storage: "firestore"}}, docs)
	if len(out) != len(docs) {
		t.Fatal(out)
	}
	for _, err := range out {
		if !errors.Is(err, qs.ErrDenied) {
			t.Fatal(err)
		}
	}
}
