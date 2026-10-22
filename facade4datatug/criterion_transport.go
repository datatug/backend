package facade4datatug

import (
	"encoding/json"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

type HostedCriterionDraft struct {
	Version       uint64 `json:"version"`
	CheckID       string `json:"checkID"`
	MaxAgeSeconds int64  `json:"maxAgeSeconds"`
}

// Fixed-order actor-free v1 DTOs. The version is a hash domain, not another
// client-controlled field. Evidence uses its owning concrete declaration order.
type criterionCommonV1 struct {
	Storage     string `json:"storage"`
	SpaceID     string `json:"spaceID"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	OperationID string `json:"operationId"`
	IncidentRef string `json:"incidentRef"`
	ExpectedSeq uint64 `json:"expectedSeq"`
	Type        string `json:"type"`
}
type criterionDraftV1 struct {
	criterionCommonV1
	Criterion HostedCriterionDraft                   `json:"criterion"`
	Evidence  models4datatug.ShippingEvidenceRequest `json:"evidence"`
}
type criterionFinalizeV1 struct {
	criterionCommonV1
	CriterionVersion uint64 `json:"criterionVersion"`
}

func criterionRequestDigest(r HostedIncidentAction) (string, error) {
	if !criterionActionShape(r) {
		return "", ErrDetectiveInvalid
	}
	c := criterionCommonV1{r.Storage, r.SpaceID, r.Project, r.Environment, r.OperationID, r.IncidentRef, *r.ExpectedSeq, r.Type}
	var value any
	if r.Type == "criterion-draft" {
		value = criterionDraftV1{c, *r.Criterion, *r.Evidence}
	} else {
		value = criterionFinalizeV1{c, r.CriterionVersion}
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > 64<<10 {
		return "", ErrDetectiveInvalid
	}
	return shippingHash(append([]byte("datatug."+r.Type+"/v1\x00"), raw...)), nil
}
func criterionActionShape(r HostedIncidentAction) bool {
	if r.Run != nil || r.Recovery != nil || r.HumanNote != "" || r.ExpectedSeq == nil || *r.ExpectedSeq == 0 || r.IncidentRef == "" || r.IfMatch != 0 || r.Message != nil || r.CaseID != "" || r.Case != nil || r.Context != nil || r.Title != "" || r.Description != "" {
		return false
	}
	switch r.Type {
	case "criterion-draft":
		return r.Criterion != nil && r.Criterion.Version > 0 && r.Criterion.Version <= hostedIncidentMaxEvents && detectiveID(r.Criterion.CheckID) && r.Criterion.MaxAgeSeconds >= 1 && r.Criterion.MaxAgeSeconds <= 86400 && r.CriterionVersion == 0 && criterionEvidenceShape(r.Evidence) && r.Evidence.IncidentRef == r.IncidentRef && r.Evidence.Context.Scope.EnvironmentID == r.Environment
	case "criterion-finalize":
		return r.Criterion == nil && r.Evidence == nil && r.CriterionVersion > 0 && r.CriterionVersion < hostedIncidentMaxEvents
	default:
		return false
	}
}
func criterionEvidenceShape(e *models4datatug.ShippingEvidenceRequest) bool {
	if e == nil || e.Retention != "project-pinned" || (e.CaseID != "" && !detectiveID(e.CaseID)) || !detectiveID(e.Context.SessionID) || e.Context.ExpectedSessionVersion < 1 || !detectiveID(e.Context.ExpectedContextSetID) || !detectiveID(e.Context.Scope.EnvironmentID) || !detectiveID(e.Context.Scope.IdentityDomain) || len(e.Context.Bindings) != 1 {
		return false
	}
	b := e.Context.Bindings[0]
	return b.InputName == "order_id" && detectiveID(b.EntryID) && detectiveID(b.RevisionID)
}
func criterionMembers(raw []byte, required []string, optional ...string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, ErrDetectiveInvalid
	}
	allowed := map[string]bool{}
	for _, k := range required {
		allowed[k] = true
		if v, ok := fields[k]; !ok || string(v) == "null" {
			return nil, ErrDetectiveInvalid
		}
	}
	for _, k := range optional {
		allowed[k] = true
	}
	for k, v := range fields {
		if !allowed[k] || string(v) == "null" {
			return nil, ErrDetectiveInvalid
		}
	}
	return fields, nil
}

// DecodeIncidentCriterionAction is the strict disjoint HTTP boundary. The
// caller's common JSON walker rejects duplicate members before this function.
func DecodeIncidentCriterionAction(raw []byte, out *HostedIncidentAction) (bool, error) {
	if handled, err := decodeIncidentResolve(raw, out); handled {
		return handled, err
	}
	var probe struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &probe) != nil {
		return true, ErrDetectiveInvalid
	}
	if probe.Type != "criterion-draft" && probe.Type != "criterion-finalize" {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil {
			return true, ErrDetectiveInvalid
		}
		for _, name := range []string{"criterion", "criterionVersion", "evidence"} {
			if _, exists := fields[name]; exists {
				return true, ErrDetectiveInvalid
			}
		}
		return false, nil
	}
	required := []string{"storage", "spaceID", "project", "environment", "operationId", "incidentRef", "expectedSeq", "type"}
	if probe.Type == "criterion-draft" {
		required = append(required, "criterion", "evidence")
	} else {
		required = append(required, "criterionVersion")
	}
	fields, err := criterionMembers(raw, required)
	if err != nil {
		return true, err
	}
	if probe.Type == "criterion-draft" {
		if _, err = criterionMembers(fields["criterion"], []string{"version", "checkID", "maxAgeSeconds"}); err != nil {
			return true, err
		}
		evidence, e := criterionMembers(fields["evidence"], []string{"retention", "incidentRef", "context"}, "caseId")
		if e != nil {
			return true, e
		}
		if v, ok := evidence["caseId"]; ok {
			var id string
			if json.Unmarshal(v, &id) != nil || !detectiveID(id) {
				return true, ErrDetectiveInvalid
			}
		}
		context, e := criterionMembers(evidence["context"], []string{"sessionId", "expectedSessionVersion", "expectedContextSetId", "scope", "bindings"})
		if e != nil {
			return true, e
		}
		if _, e = criterionMembers(context["scope"], []string{"environmentId", "identityDomain"}); e != nil {
			return true, e
		}
		var bindings []json.RawMessage
		if json.Unmarshal(context["bindings"], &bindings) != nil || len(bindings) != 1 {
			return true, ErrDetectiveInvalid
		}
		if _, e = criterionMembers(bindings[0], []string{"inputName", "entryId", "revisionId"}); e != nil {
			return true, e
		}
		var dto criterionDraftV1
		if apicontract.DecodeStrict(raw, &dto) != nil {
			return true, ErrDetectiveInvalid
		}
		*out = HostedIncidentAction{Storage: dto.Storage, SpaceID: dto.SpaceID, Project: dto.Project, Environment: dto.Environment, OperationID: dto.OperationID, IncidentRef: dto.IncidentRef, ExpectedSeq: &dto.ExpectedSeq, Type: dto.Type, Criterion: &dto.Criterion, Evidence: &dto.Evidence}
	} else {
		var dto criterionFinalizeV1
		if apicontract.DecodeStrict(raw, &dto) != nil {
			return true, ErrDetectiveInvalid
		}
		*out = HostedIncidentAction{Storage: dto.Storage, SpaceID: dto.SpaceID, Project: dto.Project, Environment: dto.Environment, OperationID: dto.OperationID, IncidentRef: dto.IncidentRef, ExpectedSeq: &dto.ExpectedSeq, Type: dto.Type, CriterionVersion: dto.CriterionVersion}
	}
	if !criterionActionShape(*out) {
		return true, ErrDetectiveInvalid
	}
	return true, nil
}
