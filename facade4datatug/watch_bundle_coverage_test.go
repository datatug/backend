package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
	core "github.com/datatug/datatug-core/pkg/detective"
)

type watchBundleCorruptRead struct {
	dal.ReadTransaction
	mutate func(*m.SharedProjectQuery)
}

func (tx watchBundleCorruptRead) Get(ctx context.Context, row record.Record) error {
	if err := tx.ReadTransaction.Get(ctx, row); err != nil {
		return err
	}
	if q, ok := row.Data().(*m.SharedProjectQuery); ok {
		tx.mutate(q)
	}
	return nil
}

func TestWatchBundleRejectsInvalidAuthorityGraphAndDependencyFailures(t *testing.T) {
	for _, mode := range []string{"scope", "owner", "environment", "missing-check", "version", "catalog-error", "query-limit", "query-reference", "query-read", "query-scope", "query-invalid", "query-encoding", "metadata-encoding", "metadata-limit", "source-admission", "source-construction", "dependencies"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			d := f.definition
			codec := f.s.watchBundleCodec()
			want := error(nil)
			switch mode {
			case "scope":
				d.Project = ""
				want = watch.ErrForbidden
			case "owner":
				d.Owner = "stranger"
				want = watch.ErrForbidden
			case "environment":
				d.Environment = "missing"
				want = watch.ErrForbidden
			case "missing-check":
				d.CheckID = "missing"
				want = core.ErrNotFound
			case "version":
				d.CheckVersion = "999"
				want = watch.ErrConflict
			case "catalog-error":
				codec.catalog = func(context.Context, string, string, core.CatalogReader) (core.Catalog, error) {
					return core.Catalog{}, errWatchAuthority
				}
				want = errWatchAuthority
			case "query-limit", "query-reference", "dependencies":
				original := codec.catalog
				codec.catalog = func(ctx context.Context, id, query string, reader core.CatalogReader) (core.Catalog, error) {
					catalog, err := original(ctx, id, query, reader)
					if err != nil {
						return catalog, err
					}
					check := catalog.Checks[id]
					if mode == "query-limit" {
						check.Steps = nil
						for i := range 51 {
							check.Steps = append(check.Steps, core.Step{ID: fmt.Sprint("step", i), Kind: "query", QueryID: fmt.Sprint("folder/q", i)})
						}
					}
					if mode == "query-reference" {
						check.Steps[0].QueryID = "../escape"
					}
					if mode == "dependencies" {
						catalog.Validators["promoted"] = core.PublishedValidator{ID: "promoted", Version: 2}
						catalog.QueryValidators["shipping/receipt"] = core.QueryValidators{QueryID: "shipping/receipt", Version: 3}
						check.Steps = append(check.Steps, check.Steps[0])
						check.Steps[1].QueryID = "shipping/second"
					}
					catalog.Checks[id] = check
					return catalog, nil
				}
				if mode == "query-limit" {
					want = watch.ErrCapacity
				}
				if mode == "query-reference" {
					want = core.ErrInvalid
				}
			case "query-read":
				want = errWatchAuthority
			case "query-scope":
				want = watch.ErrInvalid
			case "query-invalid":
				want = core.ErrNotFound
			case "query-encoding":
				codec.marshal = func(any) ([]byte, error) { return nil, errWatchAuthority }
				want = watch.ErrCapacity
			case "metadata-encoding", "metadata-limit":
				calls := 0
				codec.marshal = func(v any) ([]byte, error) {
					calls++
					if calls == 2 {
						if mode == "metadata-encoding" {
							return nil, errWatchAuthority
						}
						return make([]byte, 256<<10+1), nil
					}
					return json.Marshal(v)
				}
				if mode == "metadata-encoding" {
					want = errWatchAuthority
				} else {
					want = watch.ErrCapacity
				}
			case "source-admission":
				want = ErrDetectiveUnauthorized
			case "source-construction":
				codec.sources = func(sharedProjectQueryAccess, string, datatug.QueryDefWithFolderPath, *m.ShippingSourcePin) ([]WatchSource, error) {
					return nil, errWatchAuthority
				}
				want = errWatchAuthority
			}
			if mode == "dependencies" {
				row, q := m.NewSharedProjectQueryRecord(d.Namespace, d.Project, "shipping", "receipt")
				if err := f.s.db.Get(context.Background(), row); err != nil {
					t.Fatal(err)
				}
				second, _ := m.NewSharedProjectQueryRecord(d.Namespace, d.Project, "shipping", "second")
				q.QueryID, q.Query.ID = "second", "second"
				q.Revision = m.SharedProjectQueryRevision(q.Query)
				if err := f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					return tx.Set(ctx, record.NewRecordWithData(second.Key(), q))
				}); err != nil {
					t.Fatal(err)
				}
				codec.sources = func(a sharedProjectQueryAccess, e string, q datatug.QueryDefWithFolderPath, p *m.ShippingSourcePin) ([]WatchSource, error) {
					sources, err := watchQuerySources(a, e, q, p)
					if err != nil {
						return nil, err
					}
					return append(sources, watchOVDBSource(HostedProjectSourceBinding{Origin: "https://example.test", Database: "same", Collection: q.ID})), nil
				}
			}
			f.s.bundleCodec = &codec
			err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				if mode == "query-read" {
					tx = watchAuthorityFaultRead{tx, &watchAuthorityFault{kind: "get", table: m.SharedProjectQueriesCollection, at: 2}}
				}
				if mode == "query-scope" || mode == "query-invalid" || mode == "source-admission" {
					tx = watchBundleCorruptRead{tx, func(q *m.SharedProjectQuery) {
						switch mode {
						case "query-scope":
							q.SpaceID = "other"
						case "query-invalid":
							q.Version = 0
						case "source-admission":
							q.Query.ConnectionID = "ungranted"
							q.Revision = m.SharedProjectQueryRevision(q.Query)
						}
					}}
				}
				bundle, err := f.s.bundleInTx(ctx, tx, d)
				if err == nil && mode == "dependencies" && (len(bundle.Queries) != 2 || len(bundle.Sources) != 3 || len(bundle.Dependencies) != 5) {
					t.Fatalf("dependency graph truncated: queries%d sources%d deps%d", len(bundle.Queries), len(bundle.Sources), len(bundle.Dependencies))
				}
				return err
			})
			if want == nil && err != nil || want != nil && !errors.Is(err, want) {
				t.Fatalf("mode%s: got%v want%v", mode, err, want)
			}
		})
	}
	if watchShippingIdentity(nil) != nil {
		t.Fatal("nil pin acquired semantic identity")
	}
}

func TestWatchArtifactAssemblyFailsClosedAtPrivateCodecAndPointerBoundaries(t *testing.T) {
	for _, mode := range []string{"metadata-limit", "metadata-invalid-json", "no-native-pin", "foreign-native-source", "encoding-after-read", "total-transport-limit", "duplicate-native-pin"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			codec := f.s.watchBundleCodec()
			err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				bundle, err := f.s.bundleInTx(ctx, tx, f.definition)
				if err != nil {
					return err
				}
				want := error(nil)
				switch mode {
				case "metadata-limit":
					bundle.CheckID = strings.Repeat("x", 256<<10)
					want = watch.ErrCapacity
				case "metadata-invalid-json":
					bundle.Queries["malformed"] = WatchBundleQuery{JSON: json.RawMessage("{")}
					want = watch.ErrCapacity
				case "no-native-pin":
					bundle.Queries = map[string]WatchBundleQuery{"metadata": {JSON: json.RawMessage("{}")}}
				case "foreign-native-source":
					q := bundle.Queries["shipping/receipt"]
					q.SourcePin.SourceID = "other-native"
					bundle.Queries["shipping/receipt"] = q
					want = watch.ErrForbidden
				case "encoding-after-read", "total-transport-limit":
					calls := 0
					codec.marshal = func(v any) ([]byte, error) {
						calls++
						if calls == 2 {
							if mode == "encoding-after-read" {
								return nil, errWatchAuthority
							}
							return make([]byte, 1<<20+1), nil
						}
						return json.Marshal(v)
					}
					want = watch.ErrCapacity
				case "duplicate-native-pin":
					bundle.Queries["shipping/duplicate"] = bundle.Queries["shipping/receipt"]
				}
				f.s.bundleCodec = &codec
				err = f.s.attachWatchArtifacts(ctx, tx, &bundle)
				if want != nil && !errors.Is(err, want) || want == nil && err != nil {
					t.Fatalf("got%v want%v", err, want)
				}
				if err == nil && len(bundle.BundleDigest) != 64 {
					t.Fatal("successful assembly lacked immutable digest")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
