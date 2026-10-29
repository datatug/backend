package facade4datatug

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

type lifecycleBoundaryReadTx struct {
	dal.ReadTransaction
	collection                 string
	openErr, closeErr, nextErr error
	mutate                     func(record.Record) record.Record
	duplicate                  bool
}

func (tx lifecycleBoundaryReadTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	collection := q.(dal.StructuredQuery).From().Base().(dal.CollectionRef).Name()
	if collection != tx.collection {
		return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
	}
	if tx.openErr != nil {
		return nil, tx.openErr
	}
	reader, err := tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	return &lifecycleBoundaryRows{RecordsReader: reader, tx: tx}, nil
}

type lifecycleBoundaryRows struct {
	dal.RecordsReader
	tx    lifecycleBoundaryReadTx
	again record.Record
}

func (r *lifecycleBoundaryRows) Next() (record.Record, error) {
	if r.tx.nextErr != nil {
		return nil, r.tx.nextErr
	}
	if r.again != nil {
		row := r.again
		r.again = nil
		return row, nil
	}
	row, err := r.RecordsReader.Next()
	if row != nil && r.tx.mutate != nil {
		row = r.tx.mutate(row)
	}
	if row != nil && r.tx.duplicate {
		r.again = row
	}
	return row, err
}
func (r *lifecycleBoundaryRows) Close() error {
	if err := r.RecordsReader.Close(); err != nil {
		return err
	}
	return r.tx.closeErr
}

func TestWatchEnrollmentManifestValidatesImmutableTypedDescriptors(t *testing.T) {
	scope := watch.Scope{Namespace: "space", Project: "project", Environment: "prod"}
	for _, source := range []WatchSource{watchNativeSource(m.ShippingSourceID), watchDemoSource(template4datatug.DemoProjectCommit), watchOVDBSource(HostedProjectSourceBinding{Origin: "https://ovdb.example", Database: "physical", Collection: "customers"})} {
		value := watchEnrollmentSourceManifest{Version: 1, Scope: scope, EnrollmentID: "runner", OwnerID: "owner", RequestHash: watchHash("request"), SourceIDs: []string{source.ID}, Sources: []WatchSource{source}, CreatedAt: sharedTestTime}
		if err := value.validate("runner"); err != nil {
			t.Fatal("valid concrete source rejected", source, err)
		}
		for _, mode := range []string{"future version", "source index", "source identity", "source contract", "unexpected source field", "future source"} {
			t.Run(source.Kind+"/"+mode, func(t *testing.T) {
				copy := value
				copy.Sources = append([]WatchSource(nil), value.Sources...)
				switch mode {
				case "future version":
					copy.Version = 2
				case "source index":
					copy.Sources[0].ID = watchHash("other")
				case "source identity":
					copy.Sources[0].SourceID = "other"
					if source.Kind == "ovdb" {
						copy.Sources[0].Database = ""
					}
				case "source contract":
					copy.Sources[0].Kind = "ovdb"
					copy.Sources[0].Origin = "http://unsafe.invalid"
				case "unexpected source field":
					copy.Sources[0].Collection = "unexpected"
				case "future source":
					copy.Sources[0].Kind = "future"
				}
				if copy.validate("runner") == nil {
					t.Fatal("corrupt original source accepted", copy)
				}
			})
		}
	}
}

func TestWatchEnrollmentInventoryRejectsPrivatePartialRowsAndJoins(t *testing.T) {
	for _, mode := range []string{"invalid time", "invalid scope", "manifest schema", "manifest duplicate", "open", "next", "close", "cancel loop", "cancel after next", "row capacity", "nil row", "numeric ID", "duplicate", "wrong neutral type", "nil neutral", "unencodable", "byte capacity", "unknown member", "grant join"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			ctx := context.Background()
			grant, err := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "boundary", SourceIDs: f.sourceIDs})
			if err != nil {
				t.Fatal(err)
			}
			err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, real dal.ReadTransaction) error {
				tx := lifecycleBoundaryReadTx{ReadTransaction: real, collection: "watchRunnerEnrollments"}
				scope := f.scope
				at := f.s.now().UTC()
				budget := projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}
				switch mode {
				case "invalid time":
					at = time.Time{}
				case "invalid scope":
					scope.SpaceID = "../outside"
				case "manifest schema":
					tx.collection = watchEnrollmentSourceManifests
					tx.mutate = func(row record.Record) record.Record {
						row.Data().(*m.DetectiveDocument).Payload = []byte(`{"future":true}`)
						return row
					}
				case "manifest duplicate":
					tx.collection = watchEnrollmentSourceManifests
					tx.duplicate = true
				case "open":
					tx.openErr = errUsageReader
				case "next":
					tx.nextErr = errUsageReader
				case "close":
					tx.closeErr = errUsageReader
				case "row capacity":
					budget.Documents = 1
				case "nil row":
					tx.mutate = func(record.Record) record.Record { return nil }
				case "numeric ID":
					tx.mutate = func(row record.Record) record.Record {
						return record.NewRecordWithData(record.NewKeyWithParentAndID(row.Key().Parent(), "watchRunnerEnrollments", 123), row.Data())
					}
				case "duplicate":
					tx.duplicate = true
				case "wrong neutral type":
					tx.mutate = func(row record.Record) record.Record { return record.NewRecordWithData(row.Key(), new(struct{})) }
				case "nil neutral":
					tx.mutate = func(row record.Record) record.Record {
						var missing *map[string]any
						return record.NewRecordWithData(row.Key(), missing)
					}
				case "unencodable", "unknown member", "grant join":
					tx.mutate = func(row record.Record) record.Record {
						raw := row.Data().(*map[string]any)
						switch mode {
						case "unencodable":
							(*raw)["invalid"] = math.NaN()
						case "unknown member":
							(*raw)["futureUse"] = true
						case "grant join":
							(*raw)["requestHash"] = watchHash("different")
						}
						return row
					}
				case "byte capacity":
					manifestBudget := budget
					if _, err := readRetainedWatchEnrollmentSourceManifests(ctx, real, scope, &manifestBudget); err != nil {
						return err
					}
					budget.Bytes -= manifestBudget.Bytes
					budget.Bytes++
				}
				if mode == "cancel loop" || mode == "cancel after next" {
					probe := &hostedFinalCancelContext{Context: ctx}
					if _, err := readRetainedWatchEnrollmentSourceManifests(probe, real, scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}); err != nil {
						return err
					}
					cancelled, cancel := context.WithCancel(ctx)
					defer cancel()
					n := probe.checks + 1
					if mode == "cancel after next" {
						n++
					}
					ctx = &hostedFinalCancelContext{Context: cancelled, at: n, cancel: cancel}
				}
				out, err := readRetainedWatchEnrollments(ctx, tx, scope, &budget, at)
				if err == nil || out != nil {
					t.Fatalf("partial private enrollment inventory: %s %+v %v (grant %s)", mode, out, err, grant.Enrollment.ID)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWatchEnrollmentPreparationFailsBeforeOrAtomicallyAtCommit(t *testing.T) {
	for _, mode := range []string{"descriptor mismatch", "stage read", "cancel commit", "insert commit"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			ctx := context.Background()
			result, err := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "stage-existing", SourceIDs: f.sourceIDs})
			if err != nil {
				t.Fatal(err)
			}
			err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				values, err := readRetainedWatchEnrollmentSourceManifests(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
				if err != nil {
					return err
				}
				manifest := values[result.Enrollment.ID]
				grant := result.Enrollment
				grant.ID = "new-boundary"
				sources := manifest.Sources
				if mode == "descriptor mismatch" {
					sources = nil
				}
				if mode == "stage read" {
					tx = sharedQueryWriteFaultTx{ReadwriteTransaction: tx, collection: watchEnrollmentSourceManifests, err: errUsageReader}
				}
				cancelCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				persist, err := prepareWatchEnrollmentSources(cancelCtx, tx, f.scope, grant, sources, sharedTestTime)
				if mode == "cancel commit" {
					cancel()
				}
				if mode == "insert commit" {
					tx2 := sharedQueryWriteFaultTx{ReadwriteTransaction: tx, insertErrCollection: watchEnrollmentSourceManifests}
					persist, err = prepareWatchEnrollmentSources(ctx, tx2, f.scope, grant, sources, sharedTestTime)
				}
				if err == nil {
					err = persist()
				}
				if err == nil {
					t.Fatal("invalid/failed source pin was committed", mode)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				values, err := readRetainedWatchEnrollmentSourceManifests(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
				if err == nil && (len(values) != 1 || !values[result.Enrollment.ID].matches(result.Enrollment)) {
					t.Fatal("failed commit changed source manifests")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
