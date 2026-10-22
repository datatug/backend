package facade4datatug

import (
	"context"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
)

type nativeSemanticRead struct {
	pin       models4datatug.ShippingSourcePin
	schema    models4datatug.NativeSemanticSchema
	blob      []byte
	authority *shippingContextAuthority
	manifest  *models4datatug.ShippingAppliedManifest
	inputs    map[string]apicontract.TypedValueOrSet
	entities  datatug.Entities
}

func (s *DetectiveService) semanticCurrent(ctx context.Context, tx dal.ReadTransaction, actor string, scope models4datatug.NativeSemanticScope, expected *models4datatug.ShippingSourcePin, write bool) (*models4datatug.ShippingSourcePin, error) {
	if shippingScope(s, actor, scope.SpaceID, scope.ProjectID, scope.SourceID) != nil || !detectiveID(scope.Environment) {
		return nil, ErrDetectiveInvalid
	}
	access, err := s.assetAccess(ctx, tx, actor, scope.SpaceID, scope.ProjectID, scope.Environment, write)
	if err != nil {
		return nil, err
	}
	pin, err := s.shippingSourceInTx(ctx, tx, scope.SpaceID, scope.ProjectID, scope.Environment, access, nil)
	if err != nil {
		return nil, err
	}
	if expected != nil && !reflect.DeepEqual(*pin, *expected) {
		return nil, ErrDetectiveConflict
	}
	return pin, nil
}

// ReadNativeSemanticSchema reads current source metadata only; it does not grant
// data access, publish a source or create native context.
func (s *DetectiveService) ReadNativeSemanticSchema(ctx context.Context, actor, space, project, environment, source string) (models4datatug.NativeSemanticSchema, error) {
	scope := models4datatug.NativeSemanticScope{SpaceID: space, ProjectID: project, Environment: environment, SourceID: source}
	if err := assetRequestScope(s, actor, space, project, environment); err != nil {
		return models4datatug.NativeSemanticSchema{}, err
	}
	var pin *models4datatug.ShippingSourcePin
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var e error
		pin, e = s.semanticCurrent(ctx, tx, actor, scope, nil, false)
		return e
	})
	if err != nil {
		return models4datatug.NativeSemanticSchema{}, err
	}
	_, blob, err := s.ReadShippingRevision(ctx, actor, space, project, source, &pin.Revision.ShippingPointer)
	if err != nil {
		return models4datatug.NativeSemanticSchema{}, err
	}
	schema, err := inspectSemanticSchema(ctx, blob, *pin)
	if err != nil {
		return models4datatug.NativeSemanticSchema{}, err
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, e := s.semanticCurrent(ctx, tx, actor, scope, pin, false)
		return e
	})
	if err != nil {
		return models4datatug.NativeSemanticSchema{}, err
	}
	return schema, nil
}
func (s *DetectiveService) prepareNativeSemantic(ctx context.Context, actor string, scope models4datatug.NativeSemanticScope, token string) (nativeSemanticRead, error) {
	var out nativeSemanticRead
	if err := assetRequestScope(s, actor, scope.SpaceID, scope.ProjectID, scope.Environment); err != nil {
		return out, err
	}
	if shippingScope(s, actor, scope.SpaceID, scope.ProjectID, scope.SourceID) != nil || len(token) != 64 {
		return out, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		pin, e := s.semanticCurrent(ctx, tx, actor, scope, nil, false)
		if e == nil {
			out.pin = *pin
		}
		return e
	})
	if err != nil {
		return nativeSemanticRead{}, err
	}
	_, out.blob, err = s.ReadShippingRevision(ctx, actor, scope.SpaceID, scope.ProjectID, scope.SourceID, &out.pin.Revision.ShippingPointer)
	if err != nil {
		return nativeSemanticRead{}, err
	}
	out.schema, err = inspectSemanticSchema(ctx, out.blob, out.pin)
	if err != nil {
		return nativeSemanticRead{}, err
	}
	if token != out.schema.SchemaToken {
		return nativeSemanticRead{}, ErrDetectiveConflict
	}
	authority, err := s.prepareShippingContext(ctx, actor, scope.SpaceID, scope.ProjectID, &scope.Evidence)
	if err != nil {
		return out, err
	}
	// prepareShippingContext received a nonnil evidence address and admitted
	// exactly one binding. captureShippingManifest still validates the actual
	// entry/revision/bag/applied slot in the owning transaction below.
	binding := scope.Evidence.Context.Bindings[0]
	var value *apicontract.TypedValue
	for _, r := range authority.snapshot.Revisions {
		if r.ID == binding.RevisionID && r.EntryID == binding.EntryID && r.Value.Scalar != nil {
			copy := *r.Value.Scalar
			value = &copy
		}
	}
	if value == nil {
		return out, ErrDetectiveInvalid
	}
	out.authority = authority
	out.inputs = map[string]apicontract.TypedValueOrSet{"order_id": apicontract.ScalarValue(*value)}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		pin, e := s.semanticCurrent(ctx, tx, actor, scope, &out.pin, false)
		if e != nil {
			return e
		}
		out.manifest, e = s.captureShippingManifest(ctx, tx, actor, scope.SpaceID, scope.ProjectID, scope.Environment, &scope.Evidence, authority, pin, out.inputs)
		if e != nil {
			return e
		}
		return withAssetItemsStore(tx, scope.SpaceID, scope.ProjectID, func(store *dalgostore.ProjectStore) error {
			var e error
			out.entities, e = store.LoadEntities(ctx)
			return e
		})
	})
	if err != nil {
		return nativeSemanticRead{}, err
	}
	return out, nil
}
func (s *DetectiveService) fenceNativeSemantic(ctx context.Context, tx dal.ReadTransaction, actor string, scope models4datatug.NativeSemanticScope, read nativeSemanticRead, write bool) error {
	pin, err := s.semanticCurrent(ctx, tx, actor, scope, &read.pin, write)
	if err != nil {
		return err
	}
	manifest, err := s.captureShippingManifest(ctx, tx, actor, scope.SpaceID, scope.ProjectID, scope.Environment, &scope.Evidence, read.authority, pin, read.inputs)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(manifest, read.manifest) {
		return ErrDetectiveConflict
	}
	// A concurrent mapping edit must not publish offers computed from old entities.
	return withAssetItemsStore(tx, scope.SpaceID, scope.ProjectID, func(store *dalgostore.ProjectStore) error {
		entities, err := store.LoadEntities(ctx)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(entities, read.entities) {
			return ErrDetectiveConflict
		}
		return nil
	})
}
func (s *DetectiveService) finishNativeSemantic(ctx context.Context, actor string, scope models4datatug.NativeSemanticScope, read nativeSemanticRead) error {
	return s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return s.fenceNativeSemantic(ctx, tx, actor, scope, read, false)
	})
}
