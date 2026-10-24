package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/detective"
)

func remapPostmortemProposal(chosen m.PostmortemRecommendation, all []m.PostmortemRecommendation) (m.PostmortemRecommendation, error) {
	mapped := chosen
	for _, dep := range chosen.Dependencies {
		var target *m.WorkTarget
		version := ""
		for _, p := range all {
			if p.ID == dep.ProposalID && p.Revision == dep.Revision && p.State == "approved" && p.Target != nil {
				target = p.Target
				version = p.TargetVersion
			}
		}
		if target == nil {
			return mapped, ErrDetectiveConflict
		}
		id := target.ID
		if target.Kind == "query" && target.Folder != "" && target.Folder != "~" {
			id = target.Folder + "/" + id
		}
		switch chosen.Kind {
		case "check":
			var c detective.Check
			if json.Unmarshal(mapped.DTO, &c) != nil {
				return mapped, ErrDetectiveInvalid
			}
			matched := false
			for i := range c.Steps {
				step := &c.Steps[i]
				if target.Kind == "query" && step.QueryID == dep.NativeID {
					step.QueryID = id
					matched = true
				}
				if target.Kind == "check" && step.CheckID == dep.NativeID {
					step.CheckID = id
					matched = true
				}
				for j := range step.Validators {
					if target.Kind == "check" && step.Validators[j].CheckID == dep.NativeID {
						step.Validators[j].CheckID = id
						matched = true
					}
				}
			}
			if !matched {
				return mapped, ErrDetectiveInvalid
			}
			mapped.DTO, _ = json.Marshal(c)
		case "watch":
			var w watch.Definition
			if json.Unmarshal(mapped.DTO, &w) != nil || target.Kind != "check" || w.CheckID != dep.NativeID {
				return mapped, ErrDetectiveInvalid
			}
			w.CheckID = id
			w.CheckVersion = version
			mapped.DTO, _ = json.Marshal(w)
		default:
			return mapped, ErrDetectiveInvalid
		}
	}
	return mapped, nil
}
