package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
)

// Reject cross-action fields instead of silently treating them as authority or
// accepting an intent different from what the caller thinks was reviewed.
func validatePostmortemAction(r m.PostmortemAction) error {
	_, err := encodePostmortemAction(r)
	return err
}

func encodePostmortemAction(r m.PostmortemAction) ([]byte, error) {
	allowed := map[string]bool{"spaceID": true, "projectID": true, "itemId": true, "expectedVersion": true, "operationId": true, "action": true}
	fields, ok := map[string][]string{"save": {"draft"}, "submit": {}, "approve": {}, "close": {"criteriaAccepted"}, "reopen": {}, "cancel-promotion": {}, "reconcile-promotion": {}, "generate": {}, "apply-generation": {"candidateId"}, "proposal-decision": {"proposalId", "decision", "rationale"}, "adjust-proposal": {"proposalId", "proposal", "rationale"}, "publish": {"publication", "approvedDigest", "previewAcknowledged"}, "create-link": {"publicationId", "expiresAt"}, "revoke-link": {"linkId"}, "send-email": {"publicationId", "token", "recipients"}, "promote": {"proposalId"}, "reuse": {"proposalId", "target", "targetVersion"}}[r.Action]
	if !ok {
		return nil, ErrDetectiveInvalid
	}
	for _, key := range fields {
		allowed[key] = true
	}
	raw, e := json.Marshal(r)
	if e != nil {
		return nil, ErrDetectiveInvalid
	}
	var envelope map[string]json.RawMessage
	_ = json.Unmarshal(raw, &envelope)
	for key := range envelope {
		if !allowed[key] {
			return nil, ErrDetectiveInvalid
		}
	}
	return raw, nil
}
