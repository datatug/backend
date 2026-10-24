package facade4datatug

import (
	"encoding/json"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func validatePostmortemBindings(draft m.PostmortemDraft, selected ...string) error {
	owners := map[string]m.PostmortemRecommendation{}
	for _, p := range draft.Recommendations {
		if p.State == "rejected" || p.State == "ignored" {
			continue
		}
		switch p.Kind {
		case "query":
			var q datatug.QueryDefWithFolderPath
			if json.Unmarshal(p.DTO, &q) != nil {
				continue
			}
			id := q.ID
			if q.FolderPath != "" && q.FolderPath != "~" {
				id = q.FolderPath + "/" + id
			}
			owners["query:"+id] = p
		case "check":
			var c detective.Check
			if json.Unmarshal(p.DTO, &c) != nil {
				continue
			}
			owners["check:"+c.ID] = p
		}
	}
	for _, p := range draft.Recommendations {
		if len(selected) > 0 && p.ID != selected[0] {
			continue
		}
		if p.State == "rejected" || p.State == "ignored" {
			continue
		}
		refs := map[string]bool{}
		switch p.Kind {
		case "check":
			var c detective.Check
			if json.Unmarshal(p.DTO, &c) != nil {
				continue
			}
			for _, step := range c.Steps {
				if step.QueryID != "" {
					refs["query:"+step.QueryID] = true
				}
				if step.CheckID != "" {
					refs["check:"+step.CheckID] = true
				}
				for _, v := range step.Validators {
					if v.CheckID != "" {
						refs["check:"+v.CheckID] = true
					}
				}
			}
		case "watch":
			var w watch.Definition
			if json.Unmarshal(p.DTO, &w) != nil {
				continue
			}
			refs["check:"+w.CheckID] = true
		}
		for ref := range refs {
			owner, embedded := owners[ref]
			if !embedded {
				continue
			}
			found := false
			for _, dep := range p.Dependencies {
				if dep.ProposalID == owner.ID && dep.Revision == owner.Revision && ref == owner.Kind+":"+dep.NativeID {
					found = true
				}
			}
			if !found {
				return ErrDetectiveInvalid
			}
		}
	}
	return nil
}
