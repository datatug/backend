package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"testing"
	"time"
)

func TestShippingComponentCodecAndConstructorFailureNeverPublishPartialSuccess(t *testing.T) {
	for _, kind := range []string{"marshal", "digest", "query-constructor", "check-encoding", "check-constructor", "items-factory"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s, a, _ := shippingPublishedFixture(t)
			request := componentRequest(a)
			before, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
			assetAssert.NoError(t, err)
			codec := s.shippingComponentCodec()
			failure := errors.New("component boundary unavailable")
			switch kind {
			case "marshal":
				codec.marshal = func(any) ([]byte, error) { return nil, failure }
			case "digest":
				codec.digest = func(string, string, string, string, any) (string, error) { return "", failure }
			case "query-constructor":
				codec.queryValue = func(space, project string, q datatug.QueryDefWithFolderPath, at time.Time) models4datatug.SharedProjectQuery {
					v := componentQueryValue(space, project, q, at)
					v.Version = 0
					return v
				}
			case "check-encoding":
				codec.encodeCheck = func(any) ([]byte, error) { return nil, failure }
			case "check-constructor":
				codec.checkValue = func(space, project string, c detective.Check, p []byte, at time.Time) models4datatug.DetectiveDocument {
					v := componentCheckValue(space, project, c, p, at)
					v.SpaceID = "foreign"
					return v
				}
			case "items-factory":
				codec.items = func(dal.ReadSession, string, string) (*dalgostore.ProjectStore, error) { return nil, failure }
			}
			s.componentCodec = &codec
			t.Cleanup(func() { s.componentCodec = nil })
			out, err := s.InstallShippingComponent(ctx, "actor", request)
			assetAssert.Error(t, err)
			assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
			s.componentCodec = nil
			assertComponentNotInstalled(t, s, request)
			after, _, err := s.ReadShippingRevision(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, nil)
			assetAssert.NoError(t, err)
			assetAssert.Equal(t, before, after)
		})
	}
}
func TestShippingComponentCurrentStorageFailuresAndZeroClock(t *testing.T) {
	ctx := context.Background()
	for _, collection := range []string{shippingComponentInstallations, shippingComponentReceipts, models4datatug.SharedProjectQueriesCollection, models4datatug.DetectiveChecksCollection} {
		t.Run(collection, func(t *testing.T) {
			s, a, _ := shippingPublishedFixture(t)
			request := componentRequest(a)
			base := s.project.db
			seen := 0
			s.project.db = shippingReadFaultDB{DB: base, collection: collection, nth: 1, seen: &seen}
			out, err := s.InstallShippingComponent(ctx, "actor", request)
			assetAssert.Error(t, err)
			assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
			if collection == shippingComponentInstallations {
				seen = 0
				state, err := s.ReadShippingComponent(ctx, "actor", a.SpaceID, a.ProjectID, a.SourceID, "demo")
				assetAssert.Error(t, err)
				assetAssert.Equal(t, models4datatug.ShippingComponentState{}, state)
			}
			s.project.db = base
			assertComponentNotInstalled(t, s, request)
		})
	}
	s, a, _ := shippingPublishedFixture(t)
	request := componentRequest(a)
	before := s.now
	s.now = func() time.Time { return time.Time{} }
	out, err := s.InstallShippingComponent(ctx, "actor", request)
	assetAssert.ErrorIs(t, err, ErrDetectiveUnavailable)
	assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
	s.now = before
	assertComponentNotInstalled(t, s, request)
}

type componentQueryFailureDB struct {
	dal.DB
	nth     int
	reader  dal.RecordsReader
	failure error
}
type componentQueryFailureTx struct {
	dal.ReadwriteTransaction
	fault componentQueryFailureDB
	seen  int
}

func (db componentQueryFailureDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return f(ctx, &componentQueryFailureTx{ReadwriteTransaction: tx, fault: db})
	}, options...)
}
func (tx *componentQueryFailureTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	tx.seen++
	if tx.seen == tx.fault.nth {
		return tx.fault.reader, tx.fault.failure
	}
	return tx.ReadwriteTransaction.ExecuteQueryToRecordsReader(ctx, q)
}
func TestShippingComponentCapacityQueryFailuresAndCorruptStoredRowsAbort(t *testing.T) {
	ctx := context.Background()
	failure := errors.New("query unavailable")
	for _, kind := range []string{"query-open", "query-next", "invalid-type", "invalid-query", "check-capacity", "check-read-failure", "board-capacity"} {
		t.Run(kind, func(t *testing.T) {
			s, a, _ := shippingPublishedFixture(t)
			request := componentRequest(a)
			base := s.project.db
			fault := componentQueryFailureDB{DB: base, nth: 1, failure: failure}
			switch kind {
			case "query-next":
				fault.failure = nil
				fault.reader = failReader{err: failure}
			case "invalid-type":
				fault.failure = nil
				fault.reader = &mockInventoryReader{rows: []record.Record{record.NewRecordWithData(record.NewKeyWithID("queries", "bad"), new(string)).SetError(nil)}}
			case "invalid-query":
				fault.failure = nil
				fault.reader = &mockInventoryReader{rows: []record.Record{record.NewRecordWithData(record.NewKeyWithID("queries", "bad"), &models4datatug.SharedProjectQuery{}).SetError(nil)}}
			case "check-read-failure":
				fault.nth = 2
			case "board-capacity":
				fault.nth = 3
			case "check-capacity":
				state, err := s.State(ctx, "actor", a.SpaceID, a.ProjectID, "")
				assetAssert.NoError(t, err)
				assetAssert.NoError(t, base.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					for i := len(state.Checks); i < detectiveCatalogLimit; i++ {
						id := fmt.Sprintf("existing-check-%03d", i)
						check := detective.Check{ID: id, Title: "Existing", Version: 1, Steps: []detective.Step{{ID: "query", Kind: "query", QueryID: "detective/invoice-list"}}}
						payload, err := detectiveJSON(check)
						if err != nil {
							return err
						}
						r, doc := models4datatug.NewDetectiveDocumentRecord(a.SpaceID, a.ProjectID, models4datatug.DetectiveChecksCollection, id)
						*doc = componentCheckValue(a.SpaceID, a.ProjectID, check, payload, s.now())
						if err = tx.Insert(ctx, r); err != nil {
							return err
						}
					}
					return nil
				}))
				fault.nth = 0

			}
			s.project.db = fault
			out, err := s.InstallShippingComponent(ctx, "actor", request)
			assetAssert.Error(t, err)
			assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
			s.project.db = base
			assertComponentNotInstalled(t, s, request)
		})
	}
}

func TestShippingComponentUnresolvedBundleDependenciesAbortBeforeWrites(t *testing.T) {
	saved := shippingComponentFiles
	t.Cleanup(func() { shippingComponentFiles = saved })
	for _, kind := range []string{"check", "board"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			s, a, _ := shippingPublishedFixture(t)
			r := componentRequest(a)
			files, err := saved()
			assetAssert.NoError(t, err)
			if kind == "check" {
				var check detective.Check
				assetAssert.NoError(t, strictAssetDecode(files["checks/shipping-request-received.json"], &check))
				check.Steps[0].QueryID = "shipping/not-installed"
				files["checks/shipping-request-received.json"], err = json.Marshal(check)
			} else {
				var board datatug.Board
				assetAssert.NoError(t, strictAssetDecode(files["boards/shipping/board.json"], &board))
				var chart datatug.ChartWidgetDef
				body, err := json.Marshal(board.Rows[0].Cards[0].Widget.Data)
				assetAssert.NoError(t, err)
				assetAssert.NoError(t, strictAssetDecode(body, &chart))
				chart.Sources[0].QueryID = "shipping/not-installed"
				board.Rows[0].Cards[0].Widget.Data = chart
				files["boards/shipping/board.json"], err = json.Marshal(board)
				assetAssert.NoError(t, err)
			}
			assetAssert.NoError(t, err)
			shippingComponentFiles = func() (map[string][]byte, error) { return files, nil }
			out, err := s.InstallShippingComponent(ctx, "actor", r)
			assetAssert.Error(t, err)
			assetAssert.Equal(t, models4datatug.ShippingComponentInstallation{}, out)
			shippingComponentFiles = saved
			assertComponentNotInstalled(t, s, r)
		})
	}
}
func TestShippingComponentProjectedRecordRejectsWrongDecodeTarget(t *testing.T) {
	// Exact canonical staged key with an incompatible driver target must refuse,
	// never populate a different record kind or read another scope.
	key := record.NewKeyWithID("queries", "staged")
	tx := shippingComponentCatalog{queries: map[string]models4datatug.SharedProjectQuery{key.String(): {}}}
	target := record.NewRecordWithData(key, new(string))
	assetAssert.ErrorIs(t, tx.Get(context.Background(), target), ErrDetectiveUnavailable)
}
