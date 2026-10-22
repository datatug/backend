package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
)

var errCriterionCoverageReadFailure = errors.New("injected owning DAL read failure")
var errCriterionCoverageWriteBoundary = errors.New("stopped before first owning write")

type criterionCoverageReads struct {
	count, fail int
	hit         bool
}
type criterionCoverageReadTx struct {
	dal.ReadTransaction
	probe *criterionCoverageReads
}

func (tx criterionCoverageReadTx) Get(ctx context.Context, r record.Record) error {
	tx.probe.count++
	if tx.probe.count == tx.probe.fail {
		tx.probe.hit = true
		return errCriterionCoverageReadFailure
	}
	return tx.ReadTransaction.Get(ctx, r)
}
func (tx criterionCoverageReadTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	tx.probe.count++
	if tx.probe.count == tx.probe.fail {
		tx.probe.hit = true
		return nil, errCriterionCoverageReadFailure
	}
	return tx.ReadTransaction.ExecuteQueryToRecordsReader(ctx, q)
}

type criterionCoverageWriteTx struct {
	dal.ReadwriteTransaction
	criterionCoverageReadTx
}

func (tx criterionCoverageWriteTx) Get(ctx context.Context, r record.Record) error {
	return tx.criterionCoverageReadTx.Get(ctx, r)
}
func (tx criterionCoverageWriteTx) ExecuteQueryToRecordsReader(ctx context.Context, q dal.Query) (dal.RecordsReader, error) {
	return tx.criterionCoverageReadTx.ExecuteQueryToRecordsReader(ctx, q)
}
func (criterionCoverageWriteTx) Set(context.Context, record.Record) error {
	return errCriterionCoverageWriteBoundary
}
func (criterionCoverageWriteTx) Insert(context.Context, record.Record, ...dal.InsertOption) error {
	return errCriterionCoverageWriteBoundary
}

// Fault every actual owning read on a real fixture, including the final native
// transaction. The first write is stopped in the discovery pass, so neither a
// fault nor its absence can reserve an operation or partially append an event.
func TestCriterionCoverageEveryOwningReadFailsClosed(t *testing.T) {
	for _, kind := range []string{"draft", "finalize", "resolve", "criterion-replay", "resolve-replay"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			var s *DetectiveService
			var request HostedIncidentAction
			switch kind {
			case "resolve", "resolve-replay":
				s, _, _, request, _, _ = resolveJourneyFixture(t)
			default:
				s, _, _, request = criterionFixture(t)
			}
			if kind == "finalize" {
				drafted, e := s.IncidentAction(ctx, "actor", request)
				assetAssert.NoError(t, e)
				request = criterionFinalizeRequest(request, drafted.Event.Seq)
			}
			replay := kind == "criterion-replay" || kind == "resolve-replay"
			if replay {
				_, e := s.IncidentAction(ctx, "actor", request)
				assetAssert.NoError(t, e)
			}
			base := s.project.db
			before, e := s.ProjectIncident(ctx, "actor", request.SpaceID, request.Project, request.Environment, request.IncidentRef)
			assetAssert.NoError(t, e)
			for _, phase := range []string{"prepare", "commit"} {
				t.Run(phase, func(t *testing.T) {
					install := func(p *criterionCoverageReads) {
						db := incidentFaultDB{DB: base}
						if phase == "prepare" {
							first := true
							db.wrapRO = func(tx dal.ReadTransaction) dal.ReadTransaction {
								if !first {
									return tx
								}
								first = false
								return criterionCoverageReadTx{tx, p}
							}
						}
						db.wrapRW = func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
							probe := p
							if phase != "commit" {
								probe = new(criterionCoverageReads)
							}
							return criterionCoverageWriteTx{tx, criterionCoverageReadTx{tx, probe}}
						}
						s.project.db = db
					}
					discovery := new(criterionCoverageReads)
					install(discovery)
					out, err := s.IncidentAction(ctx, "actor", request)
					if !replay && (err == nil || !reflect.DeepEqual(out, HostedIncidentResponse{})) {
						t.Fatal("fresh action crossed blocked write boundary", err)
					}
					if replay && err != nil {
						t.Fatal("real replay unexpectedly writes", err)
					}
					count := discovery.count
					if count == 0 {
						t.Fatal("owning phase performed no actual reads")
					}
					for n := 1; n <= count; n++ {
						t.Run(fmt.Sprint(n), func(t *testing.T) {
							probe := &criterionCoverageReads{fail: n}
							install(probe)
							denied, err := s.IncidentAction(ctx, "actor", request)
							if !probe.hit || err == nil || !reflect.DeepEqual(denied, HostedIncidentResponse{}) {
								t.Fatalf("read fault did not close response hit=%v err=%v", probe.hit, err)
							}
						})
					}
					s.project.db = base
				})
			}
			s.project.db = base
			after, e := s.ProjectIncident(ctx, "actor", request.SpaceID, request.Project, request.Environment, request.IncidentRef)
			assetAssert.NoError(t, e)
			if !reflect.DeepEqual(before, after) {
				t.Fatal("read failure sweep changed authoritative Incident")
			}
		})
	}
}
