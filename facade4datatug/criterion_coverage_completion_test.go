package facade4datatug

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
)

type criterionCoverageProjectionFailureDB struct {
	dal.DB
	committed bool
}

func (db *criterionCoverageProjectionFailureDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, o ...dal.TransactionOption) error {
	err := db.DB.RunReadwriteTransaction(ctx, f, o...)
	if err == nil {
		db.committed = true
	}
	return err
}
func (db *criterionCoverageProjectionFailureDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, o ...dal.TransactionOption) error {
	if !db.committed {
		return db.DB.RunReadonlyTransaction(ctx, f, o...)
	}
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return f(ctx, criterionCoverageReadTx{tx, &criterionCoverageReads{fail: 1}})
	}, o...)
}
func TestCriterionCoverageCommittedMutationReadbackFailureRetriesExactly(t *testing.T) {
	for _, kind := range []string{"draft", "resolve"} {
		t.Run(kind, func(t *testing.T) {
			var s *DetectiveService
			var request HostedIncidentAction
			if kind == "resolve" {
				s, _, _, request, _, _ = resolveJourneyFixture(t)
			} else {
				s, _, _, request = criterionFixture(t)
			}
			if kind == "draft" {
				note := HostedIncidentAction{Storage: request.Storage, SpaceID: request.SpaceID, Project: request.Project, Environment: request.Environment, OperationID: "coverage-prior-note", IncidentRef: request.IncidentRef, ExpectedSeq: request.ExpectedSeq, Type: "append-message", Message: &HostedIncidentMessage{Body: "Existing human note before designation."}}
				added, e := s.IncidentAction(context.Background(), "actor", note)
				assetAssert.NoError(t, e)
				seq := added.Event.Seq
				request.ExpectedSeq = &seq
			}
			base := s.project.db
			db := &criterionCoverageProjectionFailureDB{DB: base}
			s.project.db = db
			out, err := s.IncidentAction(context.Background(), "actor", request)
			s.project.db = base
			if !db.committed || err == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
				t.Fatal("unreadable committed response exposed", err)
			}
			retry, err := s.IncidentAction(context.Background(), "actor", request)
			assetAssert.NoError(t, err)
			if !retry.Replayed || retry.Event.Seq != *request.ExpectedSeq+1 {
				t.Fatal("readback failure duplicated mutation")
			}
		})
	}
}
func TestCriterionCoverageCapacityEncodingAndNoQueryClosure(t *testing.T) {
	ctx := context.Background()
	s, a, _, draft := criterionFixture(t)
	huge := criterionCoverageClone(t, draft)
	huge.OperationID = strings.Repeat("x", 70<<10)
	if _, e := criterionRequestDigest(huge); e == nil {
		t.Fatal("unbounded draft intent hashed")
	}
	_, _, _, r, _, _ := resolveJourneyFixture(t)
	r.SpaceID = strings.Repeat("x", 70<<10)
	if _, e := resolveRequestDigest(r); e == nil {
		t.Fatal("unbounded resolve intent hashed")
	}
	scope := hostedIncidentScope{"actor", a.SpaceID, a.ProjectID, "demo"}
	assetAssert.NoError(t, s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		for _, test := range []struct {
			id    string
			value any
			at    time.Time
		}{{"invalid/value", map[string]any{"valid": true}, s.now()}, {"valid", func() {}, s.now()}, {"valid", map[string]any{"valid": true}, time.Time{}}} {
			if _, e := prepareCriterionWrite(ctx, tx, scope, test.id, test.value, test.at); e == nil {
				t.Fatal("invalid private write staged")
			}
		}
		return nil
	}))
	before := s.now
	s.now = func() time.Time { return time.Time{} }
	out, e := s.criterionAction(ctx, "actor", draft)
	s.now = before
	if e == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
		t.Fatal("zero owning clock admitted")
	}
	first, e := s.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, e)
	_, e = s.IncidentAction(ctx, "actor", criterionFinalizeRequest(draft, first.Event.Seq))
	assetAssert.NoError(t, e)
	changed := criterionCoverageClone(t, draft)
	changed.OperationID = "new-draft-after-final"
	changed.Criterion.Version = 3
	seq := first.Event.Seq + 1
	changed.ExpectedSeq = &seq
	out, e = s.IncidentAction(ctx, "actor", changed)
	if e == nil || !reflect.DeepEqual(out, HostedIncidentResponse{}) {
		t.Fatal("finalized designation replaced")
	}
	// Bundle failure is an explicit unavailable profile, never generic SQL lineage.
	prior := shippingComponentFiles
	shippingComponentFiles = func() (map[string][]byte, error) { return nil, errors.New("bundle read failed") }
	t.Cleanup(func() { shippingComponentFiles = prior })
	if _, e := resolveObservationProfile([]byte(`{}`)); e == nil {
		t.Fatal("unavailable profile admitted")
	}
}
