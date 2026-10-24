//go:build integration

package api4datatug

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Pause the first gate read in each of two real Firestore transactions. This
// preserves the adapter's actual queries, locks, commits and automatic retries.
type workGateRaceDB struct {
	dal.DB
	active  atomic.Bool
	reads   atomic.Int32
	arrived chan struct{}
	release chan struct{}
}

func (db *workGateRaceDB) RunReadwriteTransaction(ctx context.Context, worker dal.RWTxWorker, options ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return worker(ctx, &workGateRaceTransaction{ReadwriteTransaction: tx, gate: db})
	}, options...)
}

type workGateRaceTransaction struct {
	dal.ReadwriteTransaction
	gate    *workGateRaceDB
	entered bool
}

func (tx *workGateRaceTransaction) Get(ctx context.Context, r record.Record) error {
	err := tx.ReadwriteTransaction.Get(ctx, r)
	if tx.gate.active.Load() && !tx.entered && r.Key().Collection() == m.WorkControlCollection && r.Key().ID == "migration_v1" {
		tx.entered = true
		if tx.gate.reads.Add(1) <= 2 {
			tx.gate.arrived <- struct{}{}
			select {
			case <-tx.gate.release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return err
}

type workGateRaceMounted struct {
	id string
	db dal.DB
}

func (m workGateRaceMounted) ID() string { return m.id }
func (m workGateRaceMounted) DB() dal.DB { return m.db }

func TestWorkMigrationFirestoreFirstCreateSerializesWithLegacyWriter(t *testing.T) {
	for _, mode := range []string{"canonical-first", "legacy-first", "overlapping-transactions"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			f := newWorkFirestoreFixture(t, ctx, false)
			f.installAttestationSeam()
			raced := &workGateRaceDB{DB: f.mounted.DB(), arrived: make(chan struct{}, 2), release: make(chan struct{})}
			shared := workPaidAdmissionService(t, raced, f.now)
			native, err := facade4datatug.NewDetectiveService(shared, nil)
			if err != nil {
				t.Fatal(err)
			}
			f.service, err = facade4datatug.NewWorkService(shared, workGateRaceMounted{id: f.mounted.ID(), db: raced}, func(context.Context, string, string, string) ([]m.WorkEnvironment, error) { return f.environments, nil })
			if err != nil {
				t.Fatal(err)
			}
			legacyRequest := facade4datatug.HostedDetectiveAction{Storage: "firestore", SpaceID: "space", OperationID: "legacy-create", ActionRequest: detective.ActionRequest{Project: "project", Type: "create-case", Case: &detective.Case{ID: "legacy-racing-case", Title: "Retain real legacy investigation"}}}
			canonicalRequest := workCreateCommand("canonical-first-create", "task")
			canonicalRequest.SpaceID, canonicalRequest.ProjectID = "space", "project"
			post := func(h http.HandlerFunc, body any) *httptest.ResponseRecorder {
				data, _ := json.Marshal(body)
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(data))).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				res := httptest.NewRecorder()
				h(res, req)
				return res
			}
			legacy := func() *httptest.ResponseRecorder {
				return post(httpPostDetectiveAction(DetectiveRouteOptions{Service: native}), legacyRequest)
			}
			canonical := func() *httptest.ResponseRecorder { return post(workHandler(f.service, "actions"), canonicalRequest) }
			var workResult, legacyResult *httptest.ResponseRecorder
			switch mode {
			case "canonical-first":
				workResult = canonical()
				legacyResult = legacy()
			case "legacy-first":
				legacyResult = legacy()
				workResult = canonical()
			default:
				raced.active.Store(true)
				workDone, legacyDone := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
				go func() { workDone <- canonical() }()
				go func() { legacyDone <- legacy() }()
				for n := 0; n < 2; n++ {
					select {
					case <-raced.arrived:
					case <-ctx.Done():
						t.Fatal("both transactions did not reach gate snapshot", ctx.Err())
					}
				}
				close(raced.release)
				select {
				case workResult = <-workDone:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				select {
				case legacyResult = <-legacyDone:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if raced.reads.Load() < 2 {
					t.Fatal("race did not overlap actual gate reads")
				}
			}
			workWon, legacyWon := workResult.Code == http.StatusOK, legacyResult.Code == http.StatusOK
			if mode == "canonical-first" && !workWon || mode == "legacy-first" && !legacyWon {
				t.Fatalf("ordered schedule selected wrong winner: %s Work=%d legacy=%d", mode, workResult.Code, legacyResult.Code)
			}
			if workWon == legacyWon {
				t.Fatalf("competing authorities: Work%d=%s legacy%d=%s", workResult.Code, workResult.Body.String(), legacyResult.Code, legacyResult.Body.String())
			}
			losing := workResult
			if workWon {
				losing = legacyResult
			}
			if losing.Code != http.StatusConflict {
				t.Fatalf("losing writer did not reauthorize against cutover: %d %s", losing.Code, losing.Body.String())
			}
			legacyDoc, legacyErr := f.client.Doc(m.NewDetectiveDocumentKey("space", "project", m.DetectiveCasesCollection, "legacy-racing-case").String()).Get(ctx)
			gateDoc, gateErr := f.client.Doc(m.NewDetectiveDocumentKey("space", "project", m.WorkControlCollection, "migration_v1").String()).Get(ctx)
			items, err := f.service.List(ctx, "alice", "space", "project", facade4datatug.WorkFilter{})
			if err != nil {
				t.Fatal(err)
			}
			if workWon {
				if status.Code(legacyErr) != codes.NotFound || len(items.Items) != 1 || gateErr != nil || !gateDoc.Exists() {
					t.Fatal("canonical win left mixed authority", legacyErr, len(items.Items), gateErr)
				}
			} else {
				if legacyErr != nil || !legacyDoc.Exists() || len(items.Items) != 0 || status.Code(gateErr) != codes.NotFound {
					t.Fatal("legacy win partially committed canonical cutover", legacyErr, len(items.Items), gateErr)
				}
				if !strings.Contains(workResult.Body.String(), "work_migration_required") {
					t.Fatal("missing actionable migration conflict", workResult.Body.String())
				}
				plan, e := f.service.PlanMigration(ctx, "alice", "space", "project")
				if e != nil || plan.Cases != 1 {
					t.Fatal(plan, e)
				}
				if _, e = f.service.MigrateLegacy(ctx, "alice", "space", "project", plan.Digest); e != nil {
					t.Fatal(e)
				}
				retried := canonical()
				if retried.Code != http.StatusOK {
					t.Fatal("migration did not recover canonical create", retried.Code, retried.Body.String())
				}
			}
		})
	}
}
