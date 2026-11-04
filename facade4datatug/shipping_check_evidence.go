package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
)

type ShippingCheckRunOpenResponse struct {
	Run       detective.CheckRun                     `json:"run"`
	SourcePin models4datatug.ShippingSourcePin       `json:"sourcePin"`
	Manifest  models4datatug.ShippingAppliedManifest `json:"manifest"`
	Results   []ShippingCheckNodeResult              `json:"results"`
}
type ShippingCheckNodeResult struct {
	Inputs            map[string]detective.InputValue `json:"inputs"`
	SavedQuery        json.RawMessage                 `json:"savedQuery"`
	QueryID           string                          `json:"queryId"`
	QueryRevision     string                          `json:"queryRevision"`
	ResultFingerprint string                          `json:"resultFingerprint"`
	Result            apicontract.Result              `json:"result"`
}

func shippingCheckRunRef(project string, run detective.CheckRun) (incidents.CheckRunRef, error) {
	ref := incidents.CheckRunRef{StoreID: models4datatug.FirestoreStoreID, ProjectID: project, Environment: run.Environment, CheckID: run.CheckID, RunID: run.ID}
	if run.ExecutionStatus != "completed" || run.Kind != "check" || run.Definition.ID != run.CheckID || run.Definition.Version < 1 {
		return ref, ErrDetectiveSnapshot
	}
	ref.CheckVersion = uint64(run.Definition.Version)
	return ref, ref.Validate()
}
func shippingCheckExecutions(steps []detective.StepResult) ([]detective.StepResult, error) {
	results := []detective.StepResult{}
	seen := map[string]bool{}
	budget := 0
	var visit func([]detective.StepResult, int) error
	visit = func(items []detective.StepResult, depth int) error {
		if depth > 16 {
			return ErrDetectiveCapacity
		}
		for _, step := range items {
			budget++
			if budget > 4096 {
				return ErrDetectiveCapacity
			}
			if step.Execution != nil {
				if step.Kind != "query" || step.Execution.Validate() != nil || step.QueryID == "" || step.QueryRevision == "" || step.ResultFingerprint == "" || seen[step.Execution.ExecutionID] {
					return ErrDetectiveSnapshot
				}
				seen[step.Execution.ExecutionID] = true
				results = append(results, step)
			}
			if err := visit(step.Children, depth+1); err != nil {
				return err
			}
			for _, validator := range step.Validators {
				if err := visit(validator.Children, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := visit(steps, 0); err != nil {
		return nil, err
	}
	if len(results) == 0 || len(results) > 100 {
		return nil, ErrDetectiveSnapshot
	}
	return results, nil
}

// readShippingCheckRun opens the actual saved run and all of its exact retained
// query nodes under current rights; a definition UUID alone is never evidence.
func (s *DetectiveService) readShippingCheckRun(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, ref incidents.CheckRunRef) (ShippingCheckRunOpenResponse, error) {
	var out ShippingCheckRunOpenResponse
	if ref.Validate() != nil || ref.StoreID != models4datatug.FirestoreStoreID || ref.ProjectID != project || ref.Environment != environment {
		return out, ErrDetectiveInvalid
	}
	access, err := s.detectiveExecutionAccess(ctx, tx, actor, space, project)
	if err != nil {
		return out, err
	}
	if !shippingEnvironment(access, environment) {
		return out, ErrDetectiveUnauthorized
	}
	var run detective.CheckRun
	record, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveRunsCollection, ref.RunID)
	if err != nil {
		return out, err
	}
	if !record.Exists() || doc.Revision != 2 || apicontract.DecodeStrict(doc.Payload, &run) != nil {
		return out, ErrDetectiveSnapshot
	}
	actual, err := shippingCheckRunRef(project, run)
	if err != nil || actual != ref || run.ExecutionStatus != "completed" {
		return out, ErrDetectiveSnapshot
	}
	// Current existence/identity is required, while the retained executed version
	// remains authoritative after an authorized definition edit.
	var current detective.Check
	if err = readDetectiveTyped(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, ref.CheckID, &current); err != nil || current.ID != ref.CheckID {
		return out, keepTxAbort(ErrDetectiveUnauthorized, err)
	}
	steps, err := shippingCheckExecutions(run.Steps)
	if err != nil {
		return out, err
	}
	if len(steps) != run.QueryExecutions {
		return out, ErrDetectiveSnapshot
	}
	out.Run = run
	out.Results = []ShippingCheckNodeResult{}
	for _, step := range steps {
		snapshot, found, err := s.readShippingPinnedSnapshot(ctx, tx, actor, space, project, step.QueryID, environment, *step.Execution, access)
		if err != nil {
			return ShippingCheckRunOpenResponse{}, err
		}
		if !found || snapshot.Pinned.CheckRun == nil || *snapshot.Pinned.CheckRun != ref || snapshot.Revision != step.QueryRevision || snapshot.Fingerprint != step.ResultFingerprint || snapshot.ActorID != run.Actor || snapshot.Pinned.Manifest.CaseID != run.CaseID {
			return ShippingCheckRunOpenResponse{}, ErrDetectiveSnapshot
		}
		// readShippingPinnedSnapshot already strictly decoded this exact held
		// definition and compared it with the same run document in this same
		// transaction via shippingAdmitPinnedCheckReceipt. The exact CheckRun
		// ref above ties that admitted run to this independently opened run.
		if len(out.Results) == 0 {
			out.SourcePin = snapshot.Pinned.SourcePin
			out.Manifest = snapshot.Pinned.Manifest
		} else if !reflect.DeepEqual(out.SourcePin, snapshot.Pinned.SourcePin) || out.Manifest.Ref != snapshot.Pinned.Manifest.Ref {
			return ShippingCheckRunOpenResponse{}, ErrDetectiveSnapshot
		}
		result := snapshot.decoded
		out.Results = append(out.Results, ShippingCheckNodeResult{Inputs: snapshot.Inputs, SavedQuery: append(json.RawMessage(nil), snapshot.Pinned.SavedQuery...), QueryID: step.QueryID, QueryRevision: step.QueryRevision, ResultFingerprint: step.ResultFingerprint, Result: result})
		body, err := json.Marshal(out)
		if err != nil || len(body) > maxSessionProducedSnapshotBytes {
			return ShippingCheckRunOpenResponse{}, ErrDetectiveCapacity
		}
	}
	return out, nil
}
func (s *DetectiveService) ReadShippingCheckRun(ctx context.Context, actor, space, project, environment string, ref incidents.CheckRunRef) (ShippingCheckRunOpenResponse, error) {
	var out ShippingCheckRunOpenResponse
	if shippingScope(s, actor, space, project, models4datatug.ShippingSourceID) != nil {
		return out, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		out, err = s.readShippingCheckRun(ctx, tx, actor, space, project, environment, ref)
		return err
	})
	if err != nil {
		return ShippingCheckRunOpenResponse{}, err
	}
	return out, nil
}
