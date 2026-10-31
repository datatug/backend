package facade4datatug

import (
	"context"
	"encoding/json"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

// DetectiveStateVisibilityJSON annotates HTTP discovery copies only. State and
// its definitions remain complete for selected details, saved references and
// execution resolvers; archive metadata never enters mutation/source DTOs.
func (s *DetectiveService) DetectiveStateVisibilityJSON(ctx context.Context, actor, space, project string, value detective.State) (json.RawMessage, error) {
	if s == nil || s.project == nil || ctx == nil {
		return nil, ErrDetectiveUnavailable
	}
	if err := detectiveScope(actor, space, project); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	// The typed State encoder fixes these object/array/string shapes. Decode
	// only its freshly encoded bytes, retaining raw values without float coercion.
	_ = json.Unmarshal(raw, &fields)
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.definitionMetadataAccess(ctx, tx, actor, space, project, false); err != nil {
			return err
		}
		state, err := readProjectLifecycleState(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: m.FirestoreStoreID, SpaceID: space, Project: project}, nil)
		if err != nil {
			return err
		}
		for key, kind := range map[string]string{"checks": "check", "validators": "validator", "queryValidators": "query-validator", "scenarios": "scenario", "cases": "case"} {
			var items []map[string]json.RawMessage
			_ = json.Unmarshal(fields[key], &items)
			for _, item := range items {
				member := "id"
				if kind == "query-validator" {
					member = "queryId"
				}
				var id string
				_ = json.Unmarshal(item[member], &id)
				ref := datatug.ProjectObjectRef{Kind: kind, ID: id}
				if ref.Validate() != nil {
					return ErrDetectiveUnavailable
				}
				archived := state.archived[ref]
				if kind == "case" {
					_, doc, e := readDetectiveDocument(ctx, tx, space, project, m.DetectiveCasesCollection, id)
					if e != nil {
						return e
					}
					archived = archived || doc.WorkItemID != "" && state.archived[datatug.ProjectObjectRef{Kind: "work", ID: doc.WorkItemID}]
				}
				if archived {
					item["archived"] = json.RawMessage(`true`)
				}
			}
			fields[key], _ = json.Marshal(items)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(fields)
}
