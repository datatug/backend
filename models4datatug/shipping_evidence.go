package models4datatug

import (
	"encoding/json"
	"fmt"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type ShippingEvidenceBinding struct {
	InputName  string `json:"inputName"`
	EntryID    string `json:"entryId"`
	RevisionID string `json:"revisionId"`
}
type ShippingEvidenceContext struct {
	SessionID              string                    `json:"sessionId"`
	ExpectedSessionVersion int64                     `json:"expectedSessionVersion"`
	ExpectedContextSetID   string                    `json:"expectedContextSetId"`
	Scope                  sessioncontext.Scope      `json:"scope"`
	Bindings               []ShippingEvidenceBinding `json:"bindings"`
}

// ShippingEvidenceRequest intentionally shares admitted executed inputs/rows
// with current project contacts. It never publishes arbitrary working context.
type ShippingEvidenceRequest struct {
	Retention   string                  `json:"retention"`
	IncidentRef string                  `json:"incidentRef"`
	CaseID      string                  `json:"caseId,omitempty"`
	Context     ShippingEvidenceContext `json:"context"`
}

// Selected audit projections contain provenance, never whole private working
// records. Native Core records remain the only context authority at capture.
type ShippingSelectedSessionAudit struct {
	ID                    string `json:"id"`
	DatabaseID            string `json:"databaseId"`
	ProjectID             string `json:"projectId"`
	Owner                 string `json:"owner"`
	State                 string `json:"state"`
	Version               int64  `json:"version"`
	ContextSetID          string `json:"contextSetId"`
	NativeFenceGeneration int64  `json:"nativeFenceGeneration"`
}
type ShippingSelectedBagAudit struct {
	ID           string                    `json:"id"`
	SessionID    string                    `json:"sessionId"`
	Scope        sessioncontext.Scope      `json:"scope"`
	Version      int64                     `json:"version"`
	ClearVersion int64                     `json:"clearVersion"`
	Entries      []sessioncontext.EntryRef `json:"entries"`
}
type ShippingSelectedSlotAudit struct {
	Scope      sessioncontext.Scope      `json:"scope"`
	BagID      string                    `json:"bagId"`
	BagVersion int64                     `json:"bagVersion"`
	Version    int64                     `json:"version"`
	Entries    []sessioncontext.EntryRef `json:"entries"`
}
type ShippingSelectedContextAudit struct {
	ID        string                      `json:"id"`
	SessionID string                      `json:"sessionId"`
	Enabled   bool                        `json:"enabled"`
	Slots     []ShippingSelectedSlotAudit `json:"slots"`
}
type ShippingAppliedManifest struct {
	WorkContext []ShippingWorkContextSelection         `json:"workContext,omitempty"`
	AuditSHA256 string                                 `json:"auditSHA256"`
	Version     int                                    `json:"version"`
	Ref         string                                 `json:"ref"`
	ActorID     string                                 `json:"actorId"`
	IncidentRef string                                 `json:"incidentRef"`
	CaseID      string                                 `json:"caseId,omitempty"`
	CaseVersion int64                                  `json:"caseVersion,omitempty"`
	Session     ShippingSelectedSessionAudit           `json:"session"`
	ContextSet  ShippingSelectedContextAudit           `json:"contextSet"`
	Scope       sessioncontext.Scope                   `json:"scope"`
	Bag         ShippingSelectedBagAudit               `json:"bag"`
	Entries     []sessioncontext.EntryRef              `json:"entries"`
	Inputs      map[string]apicontract.TypedValueOrSet `json:"inputs"`
}

// Canonical Work selections are audit references, never another value store.
// The private applied session remains the execution input authority.
type ShippingWorkContextSelection struct {
	WorkItemID     string `json:"workItemId"`
	WorkVersion    int64  `json:"workVersion"`
	SessionID      string `json:"sessionId"`
	SessionVersion int64  `json:"sessionVersion"`
	BagID          string `json:"bagId"`
	BagVersion     int64  `json:"bagVersion"`
	EntryID        string `json:"entryId"`
	RevisionID     string `json:"revisionId"`
}

// ShippingRetainedExecution is stored in the existing snapshot owner, with no
// TTL. Accepted definitions, source pin and manifest remain immutable.
type ShippingRetainedExecution struct {
	OperationID     string                  `json:"operationId"`
	CheckRun        *incidents.CheckRunRef  `json:"checkRun,omitempty"`
	SourcePin       ShippingSourcePin       `json:"sourcePin"`
	Manifest        ShippingAppliedManifest `json:"manifest"`
	SavedQuery      json.RawMessage         `json:"savedQuery"`
	CheckDefinition json.RawMessage         `json:"checkDefinition,omitempty"`
}

// These transport objects accept canonical member names only. Go's default
// case-insensitive struct matching is not an authority boundary.
func shippingEvidenceMembers(data []byte, allowed ...string) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return fmt.Errorf("invalid shipping evidence object")
	}
	for key := range fields {
		found := false
		for _, name := range allowed {
			if key == name {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("unsupported shipping evidence member")
		}
	}
	return nil
}
func (v *ShippingEvidenceRequest) UnmarshalJSON(data []byte) error {
	if err := shippingEvidenceMembers(data, "retention", "incidentRef", "caseId", "context"); err != nil {
		return err
	}
	type wire ShippingEvidenceRequest
	var value wire
	if err := apicontract.DecodeStrict(data, &value); err != nil {
		return err
	}
	*v = ShippingEvidenceRequest(value)
	return nil
}
func (v *ShippingEvidenceContext) UnmarshalJSON(data []byte) error {
	if err := shippingEvidenceMembers(data, "sessionId", "expectedSessionVersion", "expectedContextSetId", "scope", "bindings"); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields)
	if err := shippingEvidenceMembers(fields["scope"], "environmentId", "identityDomain"); err != nil {
		return err
	}
	type wire ShippingEvidenceContext
	var value wire
	if err := apicontract.DecodeStrict(data, &value); err != nil {
		return err
	}
	*v = ShippingEvidenceContext(value)
	return nil
}
func (v *ShippingEvidenceBinding) UnmarshalJSON(data []byte) error {
	if err := shippingEvidenceMembers(data, "inputName", "entryId", "revisionId"); err != nil {
		return err
	}
	type wire ShippingEvidenceBinding
	var value wire
	if err := apicontract.DecodeStrict(data, &value); err != nil {
		return err
	}
	*v = ShippingEvidenceBinding(value)
	return nil
}
