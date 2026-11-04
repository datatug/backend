package facade4datatug

import (
	"context"
	"errors"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/storage/dalgostore"
	"io"
	"reflect"
	"time"
)

const shippingComponentInstallations = "shippingComponentInstallations"
const shippingComponentReceipts = "shippingComponentReceipts"

type shippingComponentRecord struct {
	Version      int                                          `firestore:"v"`
	SpaceID      string                                       `firestore:"spaceID"`
	ProjectID    string                                       `firestore:"projectID"`
	Environment  string                                       `firestore:"environment"`
	Installation models4datatug.ShippingComponentInstallation `firestore:"installation"`
}
type shippingComponentReceipt struct {
	Record shippingComponentRecord `firestore:"record"`
	Digest string                  `firestore:"digest"`
}

func validComponentRecord(value shippingComponentRecord, space, project, environment string, bundle shippingComponentBundle) bool {
	installed := value.Installation
	expected := bundle.installation(installed.ActorID, installed.OperationID)
	expected.InstalledAt = installed.InstalledAt
	return value.Version == 1 && value.SpaceID == space && value.ProjectID == project && value.Environment == environment && installed.ActorID != "" && detectiveID(installed.OperationID) && !installed.InstalledAt.IsZero() && installed.InstalledAt.Location() == time.UTC && reflect.DeepEqual(installed, expected)
}
func (s *DetectiveService) shippingComponentAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project, environment string, write bool, bundle shippingComponentBundle) (sharedProjectQueryAccess, error) {
	access, err := s.assetAccess(ctx, tx, actor, space, project, environment, write)
	if err != nil {
		return access, err
	}
	// This installer is explicitly a private Demo component, not a paid service
	// exemption or a grant inferred from a project name.
	if !access.Demo || access.TemplateCommit != template4datatug.DemoProjectCommit {
		return sharedProjectQueryAccess{}, ErrDetectiveUnauthorized
	}
	for _, query := range bundle.queries {
		body, err := s.shippingComponentCodec().marshal(query)
		if err != nil {
			return sharedProjectQueryAccess{}, ErrDetectiveUnavailable
		}
		if err = s.admitAssetQuerySource(ctx, tx, space, project, environment, body, access); err != nil {
			return sharedProjectQueryAccess{}, err
		}
	}
	return access, nil
}
func (s *DetectiveService) ReadShippingComponent(ctx context.Context, actor, space, project, source, environment string) (models4datatug.ShippingComponentState, error) {
	var result models4datatug.ShippingComponentState
	if err := shippingScope(s, actor, space, project, source); err != nil {
		return result, err
	}
	if !detectiveID(environment) {
		return result, ErrDetectiveInvalid
	}
	bundle, err := loadShippingComponent()
	if err != nil {
		return result, err
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if _, err := s.shippingComponentAccess(ctx, tx, actor, space, project, environment, false, bundle); err != nil {
			return err
		}
		var installed shippingComponentRecord
		r, err := shippingGet(ctx, tx, shippingKey(space, project, shippingComponentInstallations, environment), &installed)
		if err != nil {
			return err
		}
		result.Available = shippingComponentDescriptor()
		if r.Exists() {
			if !validComponentRecord(installed, space, project, environment, bundle) {
				return ErrDetectiveUnavailable
			}
			result.Exists = true
			result.Installation = &installed.Installation
		}
		return nil
	})
	if err != nil {
		return models4datatug.ShippingComponentState{}, err
	}
	return result, nil
}
func (s *DetectiveService) InstallShippingComponent(ctx context.Context, actor string, request models4datatug.ShippingComponentInstallRequest) (models4datatug.ShippingComponentInstallation, error) {
	var result models4datatug.ShippingComponentInstallation
	if err := shippingScope(s, actor, request.SpaceID, request.ProjectID, request.SourceID); err != nil {
		return result, err
	}
	if !detectiveID(request.Environment) || !detectiveID(request.OperationID) || request.ComponentID != template4datatug.ShippingComponentID || request.Version != template4datatug.ShippingComponentVersion || request.ComponentDigest != template4datatug.ShippingComponentDigest {
		return result, ErrDetectiveInvalid
	}
	bundle, err := loadShippingComponent()
	if err != nil {
		return result, err
	}
	digest, err := s.shippingComponentCodec().digest(request.SpaceID, request.ProjectID, actor, "shipping-component-install", request)
	if err != nil {
		return result, ErrDetectiveInvalid
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		space, project, environment := request.SpaceID, request.ProjectID, request.Environment
		access, err := s.shippingComponentAccess(ctx, tx, actor, space, project, environment, true, bundle)
		if err != nil {
			return err
		}
		var installed shippingComponentRecord
		ir, err := shippingGet(ctx, tx, shippingKey(space, project, shippingComponentInstallations, environment), &installed)
		if err != nil {
			return err
		}
		var receipt shippingComponentReceipt
		receiptID := models4datatug.DetectiveProjectScopeKey("shipping-component", actor, request.OperationID)
		rr, err := shippingGet(ctx, tx, shippingKey(space, project, shippingComponentReceipts, receiptID), &receipt)
		if err != nil {
			return err
		}
		if rr.Exists() {
			if receipt.Digest != digest || !validComponentRecord(receipt.Record, space, project, environment, bundle) || receipt.Record.Installation.ActorID != actor || receipt.Record.Installation.OperationID != request.OperationID {
				return ErrDetectiveConflict
			}
			if !ir.Exists() || !validComponentRecord(installed, space, project, environment, bundle) || !reflect.DeepEqual(installed, receipt.Record) {
				return ErrDetectiveUnavailable
			}
			result = receipt.Record.Installation
			return nil
		}
		if ir.Exists() {
			if !validComponentRecord(installed, space, project, environment, bundle) {
				return ErrDetectiveUnavailable
			}
			return ErrDetectiveConflict
		}
		at := dal.NormalizeTime(s.now().UTC())
		if at.IsZero() {
			return ErrDetectiveUnavailable
		}
		queryRecords := make([]record.Record, 0, len(bundle.queries))
		staged := make(map[string]models4datatug.SharedProjectQuery, len(bundle.queries))
		for _, query := range bundle.queries {
			r, item := models4datatug.NewSharedProjectQueryRecord(space, project, query.FolderPath, query.ID)
			if err = tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
				return err
			}
			if r.Exists() {
				return ErrDetectiveConflict
			}
			*item = s.shippingComponentCodec().queryValue(space, project, query, at)
			if item.Validate() != nil {
				return ErrDetectiveUnavailable
			}
			staged[r.Key().String()] = *item
			queryRecords = append(queryRecords, r)
		}
		if err = shippingComponentQueryCapacity(ctx, tx, space, project, len(bundle.queries)); err != nil {
			return err
		}
		cr, checkDoc, err := readDetectiveDocument(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, bundle.check.ID)
		if err != nil {
			return err
		}
		if cr.Exists() {
			return ErrDetectiveConflict
		}
		if err = ensureDetectiveCatalogCapacity(ctx, tx, space, project, models4datatug.DetectiveChecksCollection, false); err != nil {
			return err
		}
		check := bundle.check
		check.Version = 1
		check.UpdatedAt = at
		check.UpdatedBy = actor
		projected := shippingComponentCatalog{ReadTransaction: sharedProjectReadTransaction{tx}, queries: staged}
		// The projection supplies canonical staged records only. It does not preload
		// the board admission cache: every referenced query still crosses the real
		// current source/publication gate through admitBoardQuery.
		if _, err = detective.LoadCatalog(ctx, check.ID, "", detectiveCatalogReader{tx: projected, space: space, project: project, checkOverride: &check}); err != nil {
			return detectorError(err)
		}
		for _, board := range bundle.assets.Boards {
			if err = s.admitBoard(ctx, projected, actor, space, project, environment, board, access); err != nil {
				return err
			}
		}
		payload, err := s.shippingComponentCodec().encodeCheck(check)
		if err != nil {
			return err
		}
		*checkDoc = s.shippingComponentCodec().checkValue(space, project, check, payload, at)
		if checkDoc.Validate(space, project, models4datatug.DetectiveChecksCollection, check.ID) != nil {
			return ErrDetectiveUnavailable
		}
		installed = shippingComponentRecord{Version: 1, SpaceID: space, ProjectID: project, Environment: environment, Installation: bundle.installation(actor, request.OperationID)}
		installed.Installation.InstalledAt = at
		receipt = shippingComponentReceipt{Record: installed, Digest: digest}
		items, err := s.shippingComponentCodec().items(tx, space, project)
		if err != nil {
			return err
		}
		persistReferences, err := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: space, Project: project, Environment: environment}, at)
		if err != nil {
			return err
		}
		// This is the final read boundary. Core admits every asset target/capacity
		// before its first write; all following calls are create-only writes.
		if err = items.CreateAssets(ctx, bundle.assets); err != nil {
			if errors.Is(err, dalgostore.ErrAssetConflict) {
				return ErrDetectiveConflict
			}
			return assetFailure(err)
		}
		for _, r := range queryRecords {
			if err = tx.Insert(ctx, r); err != nil {
				return err
			}
		}
		if err = tx.Insert(ctx, cr); err != nil {
			return err
		}
		if err = tx.Insert(ctx, ir); err != nil {
			return err
		}
		if err = tx.Insert(ctx, rr); err != nil {
			return err
		}
		if err = persistReferences(); err != nil {
			return err
		}
		result = installed.Installation
		return nil
	})
	if err != nil {
		return models4datatug.ShippingComponentInstallation{}, err
	}
	return result, nil
}

// This read-only view is bound to this caller's transaction and exact canonical
// staged keys. It cannot mutate storage or admit an arbitrary source.
type shippingComponentCatalog struct {
	dal.ReadTransaction
	queries map[string]models4datatug.SharedProjectQuery
}

func (tx shippingComponentCatalog) Get(ctx context.Context, r record.Record) error {
	query, ok := tx.queries[r.Key().String()]
	if !ok {
		return tx.ReadTransaction.Get(ctx, r)
	}
	r.SetError(nil)
	target, ok := r.Data().(*models4datatug.SharedProjectQuery)
	if !ok {
		return ErrDetectiveUnavailable
	}
	*target = query
	return nil
}
func shippingComponentQueryCapacity(ctx context.Context, tx dal.ReadTransaction, space, project string, additional int) error {
	root, _ := models4datatug.NewSharedProjectRecord(space, project)
	query := dal.From(dal.NewCollectionRef(models4datatug.SharedProjectQueriesCollection, "", root.Key())).NewQuery().Limit(maxSharedProjectQueryList + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithIncompleteKey(models4datatug.SharedProjectQueriesCollection, reflect.String, new(models4datatug.SharedProjectQuery))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, query)
	if err != nil {
		return err
	}
	defer func() { _ = reader.Close() }()
	count := 0
	for {
		r, err := reader.Next()
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		stored, ok := r.Data().(*models4datatug.SharedProjectQuery)
		if !ok || stored.Validate() != nil || stored.SpaceID != space || stored.ProjectID != project {
			return ErrDetectiveUnavailable
		}
		count++
		if count+additional > maxSharedProjectQueryList {
			return ErrDetectiveCapacity
		}
	}
}
