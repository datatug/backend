package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

var ErrProjectAssetReadOnly = errors.New("copied asset contains source fields this editor cannot preserve")

// ProjectEntityDefinition preserves the complete native declaration for HTTP
// readers while typed domain resolvers keep their existing Entity contract.
type ProjectEntityDefinition struct {
	Entity   json.RawMessage
	Revision string
}

func readNativeEntityDefinition(ctx context.Context, tx dal.ReadTransaction, space, project, id string) (record.Record, *cloudCloneAssetDocument, error) {
	parent, _ := m.NewSharedProjectRecord(space, project)
	document := new(cloudCloneAssetDocument)
	r := record.NewRecordWithData(record.NewKeyWithParentAndID(parent.Key(), "entities", id), document)
	err := tx.Get(ctx, r)
	return r, document, err
}
func (s *DetectiveService) ReadProjectEntityDefinition(ctx context.Context, actor, space, project, environment, id string) (out ProjectEntityDefinition, err error) {
	if err = assetRequestScope(s, actor, space, project, environment); err != nil {
		return out, err
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.assetAccess(ctx, tx, actor, space, project, environment, false); err != nil {
			return err
		}
		return withAssetItemsStore(tx, space, project, func(store *dalgostore.ProjectStore) error {
			loaded, err := loadProjectAsset(ctx, store, "entity", id)
			if err != nil {
				return err
			}
			_, native, err := readNativeEntityDefinition(ctx, tx, space, project, id)
			if err != nil {
				return err
			}
			readOnly := native.CloneReadOnly || len(native.CloneDefinition) > 0
			definition := native.Content
			if readOnly {
				definition = native.CloneDefinition
			}
			var fields map[string]json.RawMessage
			if len(definition) > dalgostore.MaxProjectAssetBytes || json.Unmarshal(definition, &fields) != nil || fields == nil {
				return ErrDetectiveUnavailable
			}
			out.Revision = loaded.revision
			if readOnly {
				out.Revision, _ = dto.ProjectAssetRevision("entity", json.RawMessage(definition))
				fields["readOnly"] = json.RawMessage(`true`)
			}
			out.Entity, _ = json.Marshal(fields)
			return nil
		})
	})
	if err != nil {
		return ProjectEntityDefinition{}, assetFailure(err)
	}
	return out, nil
}
