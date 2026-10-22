package facade4datatug

import (
	"context"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

// A completed acceptance does not substitute for the atomically produced run
// receipt. Read the actual stored run directly here: calling its retained-node
// opener would recurse into this same snapshot admission.
func shippingAdmitPinnedCheckReceipt(ctx context.Context, tx dal.ReadTransaction, space, project, environment string, snapshot shippingPinnedRead, execution apicontract.ExecutionRef, accepted *models4datatug.DetectiveRunAcceptance) error {
	proof := snapshot.Pinned
	if proof == nil || proof.CheckRun == nil || accepted.RunID != detectiveRunID(snapshot.ActorID, proof.OperationID) {
		return ErrDetectiveSnapshot
	}
	r, doc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveRunsCollection, accepted.RunID)
	var run detective.CheckRun
	if err != nil || !r.Exists() || doc.Revision != 2 || apicontract.DecodeStrict(doc.Payload, &run) != nil {
		return ErrDetectiveSnapshot
	}
	ref, err := shippingCheckRunRef(project, run)
	if err != nil || ref != *proof.CheckRun || run.Environment != environment || run.Actor != snapshot.ActorID || run.CaseID != proof.Manifest.CaseID {
		return ErrDetectiveSnapshot
	}
	var definition detective.Check
	if apicontract.DecodeStrict(proof.CheckDefinition, &definition) != nil || !reflect.DeepEqual(definition, run.Definition) {
		return ErrDetectiveSnapshot
	}
	nodes, err := shippingCheckExecutions(run.Steps)
	if err != nil || len(nodes) != run.QueryExecutions {
		return ErrDetectiveSnapshot
	}
	matches := 0
	for _, node := range nodes {
		if *node.Execution == execution {
			if node.QueryID != snapshot.QueryID || node.QueryRevision != snapshot.Revision || node.ResultFingerprint != snapshot.Fingerprint {
				return ErrDetectiveSnapshot
			}
			matches++
		}
	}
	if matches != 1 {
		return ErrDetectiveSnapshot
	}
	receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(space, project, snapshot.ActorID, proof.OperationID)
	var response HostedDetectiveResponse
	if tx.Get(ctx, receiptRecord) != nil || !receiptRecord.Exists() || !receipt.MatchesReplay(space, project, snapshot.ActorID, proof.OperationID, "run-check", accepted.RequestDigest) || strictAssetDecode(receipt.Response, &response) != nil {
		return ErrDetectiveSnapshot
	}
	switch response.CaseLinkStatus {
	case "", "linked", "already-linked", "link-unavailable", "case-unavailable", "case-archived", "case-changed":
	default:
		return ErrDetectiveSnapshot
	}
	expected := HostedDetectiveResponse{ActionResponse: detective.ActionResponse{Run: &run}, Revision: 2, Receipt: proof.OperationID, CaseLinkStatus: response.CaseLinkStatus}
	if !reflect.DeepEqual(response, expected) {
		return ErrDetectiveSnapshot
	}
	return nil
}
