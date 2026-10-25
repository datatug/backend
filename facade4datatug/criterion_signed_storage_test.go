package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestCriterionSignedStorageOverflowRefusesBeforeNativeAcceptance(t *testing.T) {
	ctx := context.Background()
	service, action, run, draft := criterionFixture(t)
	staged, err := service.IncidentAction(ctx, "actor", draft)
	assetAssert.NoError(t, err)
	final := criterionFinalizeRequest(draft, staged.Event.Seq)
	_, err = service.IncidentAction(ctx, "actor", final)
	assetAssert.NoError(t, err)
	state := criterionReadOperation(t, service, final).State
	// Inject a structurally valid Core uint64 criterion beyond the Firestore
	// signed domain into both current owning records. Neither a cast nor a float
	// may turn that corrupt provider value into a different accepted authority.
	state.Criterion.Version = uint64(math.MaxInt64) + 1
	assetAssert.NoError(t, state.Criterion.Validate())
	criterionCoveragePut(t, service, draft, criterionStateID(draft.IncidentRef), state)
	criterionCoveragePut(t, service, draft, criterionFenceID(state), state)
	ref, err := incidents.ParseIncidentRef(draft.IncidentRef)
	assetAssert.NoError(t, err)
	assetAssert.NoError(t, service.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc, e := readDetectiveDocument(ctx, tx, action.SpaceID, action.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID)
		if e != nil {
			return e
		}
		var incident incidents.Incident
		if e = json.Unmarshal(doc.Payload, &incident); e != nil {
			return e
		}
		incident.ResolutionCriterion = &state.Criterion
		return writeDetectiveDocument(ctx, tx, r, doc, action.SpaceID, action.ProjectID, models4datatug.DetectiveIncidentRecordsCollection, ref.IncidentID, doc.Revision+1, incident, service.now())
	}))
	run.OperationID = "overflow-native-root"
	result, err := service.Action(ctx, "actor", run)
	if !errors.Is(err, ErrDetectiveUnavailable) || result.Run != nil {
		t.Fatalf("overflow criterion acquired native acceptance: %v", err)
	}
	assetAssert.NoError(t, service.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, _ := models4datatug.NewDetectiveRunAcceptanceRecord(action.SpaceID, action.ProjectID, "actor", run.OperationID)
		if e := tx.Get(ctx, r); e != nil && !record.IsNotFound(e) {
			return e
		}
		if r.Exists() {
			t.Fatal("overflow left durable acceptance")
		}
		return nil
	}))
}
