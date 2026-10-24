package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"slices"
	"strings"
)

var postmortemSections = []string{"executive-summary", "scope-impact", "timeline", "detection", "investigation", "root-cause", "contributing-factors", "resolution", "verification", "lessons-learned", "preventive-actions", "open-questions", "evidence"}

func validatePostmortemNative(p m.PostmortemRecommendation) error {
	switch p.Kind {
	case "query":
		var q datatug.QueryDefWithFolderPath
		if apicontract.DecodeStrict(p.DTO, &q) != nil || q.Validate() != nil || validatePostmortemReadOnlyQuery(q) != nil {
			return ErrDetectiveInvalid
		}
	case "check":
		var c detective.Check
		if apicontract.DecodeStrict(p.DTO, &c) != nil || detective.ValidateCheck(c) != nil {
			return ErrDetectiveInvalid
		}
	case "watch":
		var w watch.Definition
		if apicontract.DecodeStrict(p.DTO, &w) != nil {
			return ErrDetectiveInvalid
		}
		if watch.ValidateDefinition(w) != nil {
			return ErrDetectiveInvalid
		}
	default:
		return ErrDetectiveInvalid
	}
	return nil
}
func validatePostmortemDraft(d m.PostmortemDraft, evidence []m.PostmortemEvidence, strict bool) error {
	if len(evidence) > 100 || len(d.Sections) > 13 || len(d.Recommendations) > 20 {
		return ErrDetectiveCapacity
	}
	known := map[string]bool{}
	summaries := map[string]string{}
	for _, e := range evidence {
		known[e.ID] = true
		summaries[e.ID] = e.Summary
	}
	seen := map[string]bool{}
	total := 0
	for _, s := range d.Sections {
		if !slices.Contains(postmortemSections, s.Name) || seen[s.Name] || !slices.Contains([]string{"fact", "hypothesis", "unknown"}, s.Classification) {
			return ErrDetectiveInvalid
		}
		seen[s.Name] = true
		total += len(s.Text)
		if s.Classification == "fact" && strings.TrimSpace(s.Text) != "" && len(s.EvidenceIDs) == 0 {
			return ErrDetectiveInvalid
		}
		if s.Classification == "fact" && strings.TrimSpace(s.Text) != "" {
			supported := false
			for _, id := range s.EvidenceIDs {
				if strings.Contains(summaries[id], s.Text) {
					supported = true
				}
			}
			if !supported {
				return ErrDetectiveInvalid
			}
		}
		for _, id := range s.EvidenceIDs {
			if !known[id] {
				return ErrDetectiveInvalid
			}
		}
	}
	if total > 48<<10 {
		return ErrDetectiveCapacity
	}
	proposals := map[string]m.PostmortemRecommendation{}
	for _, p := range d.Recommendations {
		if !detectiveID(p.ID) || proposals[p.ID].ID != "" || !slices.Contains([]string{"query", "check", "watch"}, p.Kind) || len(p.DTO) > 64<<10 || !json.Valid(p.DTO) || len(p.Rationale) > 2048 || len(p.Decisions) > 100 {
			return ErrDetectiveInvalid
		}
		proposals[p.ID] = p
		for _, id := range p.EvidenceIDs {
			if !known[id] {
				return ErrDetectiveInvalid
			}
		}
		if strict && p.State != "rejected" && p.State != "ignored" {
			if e := validatePostmortemNative(p); e != nil {
				return e
			}
		}
	}
	if !strict {
		return nil
	}
	visiting, done := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(id string) error {
		if visiting[id] {
			return ErrDetectiveInvalid
		}
		if done[id] {
			return nil
		}
		visiting[id] = true
		for _, dep := range proposals[id].Dependencies {
			p, ok := proposals[dep.ProposalID]
			if !ok || p.Revision != dep.Revision {
				return ErrDetectiveConflict
			}
			if e := visit(dep.ProposalID); e != nil {
				return e
			}
		}
		visiting[id] = false
		done[id] = true
		return nil
	}
	for id, p := range proposals {
		if p.State == "rejected" || p.State == "ignored" {
			continue
		}
		if e := visit(id); e != nil {
			return e
		}
	}
	return nil
}

func validatePostmortemReadOnlyQuery(q datatug.QueryDefWithFolderPath) error {
	if q.Type == datatug.QueryTypeSQL && q.ConnectionID == m.ShippingSourceID {
		return admitShippingSQL(q.QueryDef)
	}
	return validateAIQuerySource(q)
}
