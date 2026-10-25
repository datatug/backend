package facade4datatug

import (
	"encoding/json"
	"strings"

	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/incidents"
)

type incidentResolveV1 struct {
	ExpectedWorkVersion int64 `json:"expectedWorkVersion,omitempty"`
	CriteriaAccepted    bool  `json:"criteriaAccepted,omitempty"`
	criterionCommonV1
	CriterionVersion uint64                       `json:"criterionVersion"`
	Run              incidents.CheckRunRef        `json:"run"`
	Recovery         incidents.SourceOperationRef `json:"recovery"`
	HumanNote        string                       `json:"humanNote"`
}

func resolveActionShape(r HostedIncidentAction) bool {
	return r.ExpectedWorkVersion >= 0 && r.Type == "resolve" && r.ExpectedSeq != nil && *r.ExpectedSeq > 0 && r.CriterionVersion > 0 && r.Run != nil && r.Run.Validate() == nil && r.Recovery != nil && r.Recovery.Validate() == nil && strings.TrimSpace(r.HumanNote) != "" && len(r.HumanNote) <= 4000 && r.Criterion == nil && r.Evidence == nil && r.IfMatch == 0 && r.Message == nil && r.CaseID == "" && r.Case == nil && r.Context == nil && r.Title == "" && r.Description == "" && r.IncidentRef != ""
}
func resolveRequestDigest(r HostedIncidentAction) (string, error) {
	if !resolveActionShape(r) {
		return "", ErrDetectiveInvalid
	}
	raw, err := json.Marshal(incidentResolveV1{ExpectedWorkVersion: r.ExpectedWorkVersion, CriteriaAccepted: r.CriteriaAccepted, criterionCommonV1: criterionCommonV1{r.Storage, r.SpaceID, r.Project, r.Environment, r.OperationID, r.IncidentRef, *r.ExpectedSeq, r.Type}, CriterionVersion: r.CriterionVersion, Run: *r.Run, Recovery: *r.Recovery, HumanNote: r.HumanNote})
	if err != nil || len(raw) > 64<<10 {
		return "", ErrDetectiveInvalid
	}
	return shippingHash(append([]byte("datatug.resolve/v1\x00"), raw...)), nil
}

// decodeIncidentResolve validates only the resolve arm selected by the owner.
func decodeIncidentResolve(raw []byte, out *HostedIncidentAction) error {
	fields, err := criterionMembers(raw, []string{"storage", "spaceID", "project", "environment", "operationId", "incidentRef", "expectedSeq", "type", "criterionVersion", "run", "recovery", "humanNote"}, "criteriaAccepted", "expectedWorkVersion")
	if err != nil {
		return err
	}
	if _, err = criterionMembers(fields["run"], []string{"storeId", "projectId", "environment", "checkId", "checkVersion", "runId"}); err != nil {
		return err
	}
	ref, err := criterionMembers(fields["recovery"], []string{"storeId", "spaceID", "projectId", "sourceId", "receiptActorId", "operationId", "requestSHA256", "result"})
	if err != nil {
		return err
	}
	if _, err = criterionMembers(ref["result"], []string{"generation", "revision", "sha256"}); err != nil {
		return err
	}
	var dto incidentResolveV1
	if apicontract.DecodeStrict(raw, &dto) != nil {
		return ErrDetectiveInvalid
	}
	*out = HostedIncidentAction{Storage: dto.Storage, SpaceID: dto.SpaceID, Project: dto.Project, Environment: dto.Environment, OperationID: dto.OperationID, IncidentRef: dto.IncidentRef, ExpectedSeq: &dto.ExpectedSeq, Type: dto.Type, CriterionVersion: dto.CriterionVersion, Run: &dto.Run, Recovery: &dto.Recovery, HumanNote: dto.HumanNote, CriteriaAccepted: dto.CriteriaAccepted, ExpectedWorkVersion: dto.ExpectedWorkVersion}
	if !resolveActionShape(*out) {
		return ErrDetectiveInvalid
	}
	return nil
}
