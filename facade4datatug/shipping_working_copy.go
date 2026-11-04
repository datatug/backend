package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
)

// specscore: shipping-working-copy
// Native records deliberately do not use bounded Detective JSON documents.
// The owning deployment must exempt shippingApplicationBlobs.bytes from indexes.
type shippingSource struct {
	Current     models4datatug.ShippingPointer `firestore:"current"`
	Generations int                            `firestore:"generations"`
}
type shippingGeneration struct {
	Revisions int `firestore:"revisions"`
	Receipts  int `firestore:"receipts"`
}
type shippingBlob struct {
	Bytes []byte `firestore:"bytes"`
}

func shippingKey(space, project, collection, id string) *record.Key {
	root, _ := models4datatug.NewSharedProjectRecord(space, project)
	source := record.NewKeyWithParentAndID(root.Key(), "shippingSources", models4datatug.ShippingSourceID)
	if collection == "shippingSources" {
		return source
	}
	return record.NewKeyWithParentAndID(source, collection, id)
}
func shippingRevisionKey(space, project, generation, collection string, revision int) *record.Key {
	return record.NewKeyWithParentAndID(shippingKey(space, project, "shippingGenerations", generation), collection, fmt.Sprint(revision))
}
func shippingGet(ctx context.Context, tx dal.ReadTransaction, key *record.Key, data any) (record.Record, error) {
	r := record.NewRecordWithData(key, data)
	if err := tx.Get(ctx, r); err != nil && !record.IsNotFound(err) {
		return r, err
	}
	return r, nil
}
func shippingValidPointer(p models4datatug.ShippingPointer) bool {
	return detectiveID(p.Generation) && p.Revision >= 1 && p.Revision <= models4datatug.ShippingMaxRevisions && len(p.SHA256) == 64 && shippingHex(p.SHA256)
}
func shippingHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
func shippingValidRevision(m models4datatug.ShippingRevision) bool {
	if !shippingValidPointer(m.ShippingPointer) || m.FixtureCommit != models4datatug.ShippingFixtureCommit || m.FixtureSHA256 != models4datatug.ShippingBaseSHA256 || m.SchemaSHA256 != shippingSchemaHash || m.Bytes < 1 || m.Bytes > models4datatug.ShippingMaxBytes || m.ActorID == "" || m.AcceptedAt.IsZero() || m.AcceptedAt.Location().String() != "UTC" || m.Configuration != 17 && m.Configuration != 18 || m.BusinessClock != "2018-05-20T10:00:00Z" && m.BusinessClock != "2018-05-20T10:05:00Z" || len(m.Artifacts) < 1 || len(m.Artifacts) > 3 {
		return false
	}
	seen := map[string]bool{}
	for _, a := range m.Artifacts {
		found := false
		for _, name := range []string{"logs/base.jsonl", "logs/recovery-11045.jsonl", "logs/recovery-11062.jsonl"} {
			// These paths are compile-time embedded; the preparation boundary checks
			// their manifest hashes before any revision can be admitted.
			b, _ := shippingFixture.ReadFile(shippingFixturePath + name)
			if a.ID == name && a.SHA256 == shippingHash(b) && a.Bytes == int64(len(b)) {
				found = true
			}
		}
		if !found || seen[a.ID] {
			return false
		}
		seen[a.ID] = true
	}
	return seen["logs/base.jsonl"]
}

// shippingAccess proves current native project authority without pretending a
// training alias is published by an environment/query provider.
func (s *DetectiveService) shippingAccess(ctx context.Context, tx dal.ReadTransaction, actor, space, project string, write bool) error {
	access, found, err := s.project.readDemoProjectAccess(ctx, tx, actor, space, project, write)
	if err != nil {
		return err
	}
	if found {
		if !access.Demo || access.TemplateCommit != template4datatug.DemoProjectCommit {
			return ErrDetectiveUnauthorized
		}
		return nil
	}
	access, err = s.project.readSharedProjectQueryAccess(ctx, tx, actor, space, project, write)
	if errors.Is(err, ErrSharedProjectUnauthorized) {
		return ErrDetectiveUnauthorized
	}
	if err != nil {
		return err
	}
	if write {
		return s.project.verifyQueryProjectWriteService(ctx, tx, access, s.now().UTC())
	}
	return nil
}
func shippingScope(s *DetectiveService, actor, space, project, source string) error {
	if s == nil || s.project == nil || sharedProjectPortAbsent(s.project.db) {
		return ErrDetectiveUnavailable
	}
	if detectiveScope(actor, space, project) != nil || source != models4datatug.ShippingSourceID {
		return ErrDetectiveInvalid
	}
	return nil
}
func shippingRequest(s *DetectiveService, actor string, r models4datatug.ShippingAction) error {
	if err := shippingScope(s, actor, r.SpaceID, r.ProjectID, r.SourceID); err != nil {
		return err
	}
	if !detectiveID(r.OperationID) {
		return ErrDetectiveInvalid
	}
	switch r.Action {
	case "initialize":
		if r.Expected != nil || r.OrderID != 0 {
			return ErrDetectiveInvalid
		}
	case "reset", "correct":
		if r.Expected == nil || !shippingValidPointer(*r.Expected) || r.OrderID != 0 {
			return ErrDetectiveInvalid
		}
	case "replay":
		if r.Expected == nil || !shippingValidPointer(*r.Expected) || (r.OrderID != 11045 && r.OrderID != 11062) {
			return ErrDetectiveInvalid
		}
	default:
		return ErrDetectiveInvalid
	}
	return nil
}
func shippingLoadSource(ctx context.Context, tx dal.ReadTransaction, r models4datatug.ShippingAction) (record.Record, shippingSource, error) {
	var source shippingSource
	rec, err := shippingGet(ctx, tx, shippingKey(r.SpaceID, r.ProjectID, "shippingSources", ""), &source)
	if err == nil && rec.Exists() && (!shippingValidPointer(source.Current) || source.Generations < 1 || source.Generations > models4datatug.ShippingMaxGenerations) {
		err = ErrDetectiveUnavailable
	}
	return rec, source, err
}
func shippingLoadRevision(ctx context.Context, tx dal.ReadTransaction, space, project string, p models4datatug.ShippingPointer) (models4datatug.ShippingRevision, []byte, error) {
	var meta models4datatug.ShippingRevision
	var blob shippingBlob
	mr, err := shippingGet(ctx, tx, shippingRevisionKey(space, project, p.Generation, "shippingRevisions", p.Revision), &meta)
	if err != nil {
		return meta, nil, err
	}
	br, err := shippingGet(ctx, tx, shippingRevisionKey(space, project, p.Generation, models4datatug.ShippingBlobCollection, p.Revision), &blob)
	if err != nil {
		return meta, nil, err
	}
	if !mr.Exists() || !br.Exists() || !shippingValidRevision(meta) || meta.ShippingPointer != p || len(blob.Bytes) != meta.Bytes || shippingHash(blob.Bytes) != p.SHA256 {
		return meta, nil, ErrDetectiveUnavailable
	}
	return meta, blob.Bytes, nil
}

// ReadShippingRevision returns immutable application bytes only through current
// project rights. This internal host API is not an executable source admission.
func (s *DetectiveService) ReadShippingRevision(ctx context.Context, actor, space, project, source string, p *models4datatug.ShippingPointer) (models4datatug.ShippingRevision, []byte, error) {
	var meta models4datatug.ShippingRevision
	var blob []byte
	if err := shippingScope(s, actor, space, project, source); err != nil {
		return meta, nil, err
	}
	if p != nil && !shippingValidPointer(*p) {
		return meta, nil, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := s.shippingAccess(ctx, tx, actor, space, project, false); err != nil {
			return err
		}
		rec, current, err := shippingLoadSource(ctx, tx, models4datatug.ShippingAction{SpaceID: space, ProjectID: project})
		if err != nil {
			return err
		}
		if !rec.Exists() {
			return ErrDetectiveUnavailable
		}
		selected := current.Current
		if p != nil {
			selected = *p
		}
		meta, blob, err = shippingLoadRevision(ctx, tx, space, project, selected)
		return err
	})
	if err != nil {
		return models4datatug.ShippingRevision{}, nil, err
	}
	return meta, blob, nil
}

// ShippingAction prepares real SQLite outside the transaction, then atomically
// compares the exact pointer and persists a closed revision + immutable receipt.
func (s *DetectiveService) ShippingAction(ctx context.Context, actor string, r models4datatug.ShippingAction) (models4datatug.ShippingActionResponse, error) {
	var out models4datatug.ShippingActionResponse
	if err := shippingRequest(s, actor, r); err != nil {
		return out, err
	}
	digest := shippingActionRequestDigest(r)
	receiptID := shippingHash([]byte(actor + "\x00" + r.OperationID))
	var prior []byte
	var prepared models4datatug.ShippingRevision
	var snapshot shippingSource
	var retry bool
	read := func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := s.shippingAccess(ctx, tx, actor, r.SpaceID, r.ProjectID, true); err != nil {
			return err
		}
		rec, current, err := shippingLoadSource(ctx, tx, r)
		if err != nil {
			return err
		}
		var receipt models4datatug.ShippingReceipt
		rr, err := shippingGet(ctx, tx, shippingKey(r.SpaceID, r.ProjectID, "shippingActionReceipts", receiptID), &receipt)
		if err != nil {
			return err
		}
		if rr.Exists() {
			if receipt.ActorID != actor || receipt.OperationID != r.OperationID || receipt.RequestSHA256 != digest {
				return dto.ErrOperationConflict
			}
			if !rec.Exists() || !shippingValidRevision(receipt.Revision) || receipt.Action != r.Action || receipt.AcceptedAt.IsZero() || receipt.Outcome != "applied" && receipt.Outcome != "already-applied" {
				return ErrDetectiveUnavailable
			}
			meta, _, e := shippingLoadRevision(ctx, tx, r.SpaceID, r.ProjectID, receipt.Revision.ShippingPointer)
			if e != nil {
				return e
			}
			if !reflect.DeepEqual(meta, receipt.Revision) {
				return ErrDetectiveUnavailable
			}
			out = models4datatug.ShippingActionResponse{Receipt: receipt, Current: current.Current}
			retry = true
			return nil
		}
		if r.Action == "initialize" {
			if rec.Exists() {
				return dto.ErrAssetRevisionConflict
			}
		} else {
			if !rec.Exists() || current.Current != *r.Expected {
				return dto.ErrAssetRevisionConflict
			}
			var e error
			_, prior, e = shippingLoadRevision(ctx, tx, r.SpaceID, r.ProjectID, current.Current)
			if e != nil {
				return e
			}
		}
		snapshot = current
		return nil
	}
	if err := s.project.db.RunReadonlyTransaction(ctx, read); err != nil || retry {
		return out, err
	}
	generation := snapshot.Current.Generation
	if r.Action == "initialize" || r.Action == "reset" {
		generation = "g-" + shippingHash([]byte("shipping-generation/v1\x00" + r.SpaceID + "\x00" + r.ProjectID + "\x00" + receiptID))[:32]
	}
	accepted, prepared, unchanged, err := prepareShipping(ctx, prior, generation, r.Action, r.OrderID)
	if err != nil {
		return out, err
	}
	at := dal.NormalizeTime(s.now().UTC())
	if at.IsZero() {
		return out, ErrDetectiveUnavailable
	}
	err = s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		retry = false
		if err := read(ctx, tx); err != nil || retry {
			return err
		}
		// read() refreshes the snapshot, but expectations prohibit any changed source.
		var generationState shippingGeneration
		genKey := shippingKey(r.SpaceID, r.ProjectID, "shippingGenerations", generation)
		gr, err := shippingGet(ctx, tx, genKey, &generationState)
		if err != nil {
			return err
		}
		isNew := r.Action == "initialize" || r.Action == "reset"
		if isNew {
			if gr.Exists() {
				return ErrDetectiveUnavailable
			}
			if snapshot.Generations >= models4datatug.ShippingMaxGenerations {
				return ErrDetectiveCapacity
			}
		} else if !gr.Exists() || generationState.Revisions != snapshot.Current.Revision || generationState.Revisions < 1 || generationState.Revisions > models4datatug.ShippingMaxRevisions || generationState.Receipts < 1 || generationState.Receipts > models4datatug.ShippingMaxReceipts {
			return ErrDetectiveUnavailable
		}
		if generationState.Receipts >= models4datatug.ShippingMaxReceipts || !unchanged && generationState.Revisions >= models4datatug.ShippingMaxRevisions {
			return ErrDetectiveCapacity
		}
		receipt := models4datatug.ShippingReceipt{ActorID: actor, OperationID: r.OperationID, RequestSHA256: digest, Action: r.Action, Outcome: "applied", AcceptedAt: at}
		if unchanged {
			receipt.Outcome = "already-applied"
			receipt.Revision, _, err = shippingLoadRevision(ctx, tx, r.SpaceID, r.ProjectID, snapshot.Current)
			if err != nil {
				return err
			}
		} else {
			prepared.Revision = generationState.Revisions + 1
			prepared.ActorID = actor
			prepared.AcceptedAt = at
			receipt.Revision = prepared
		}
		generationState.Receipts++
		if !unchanged {
			generationState.Revisions++
			snapshot.Current = prepared.ShippingPointer
		}
		if isNew {
			snapshot.Generations++
		}
		// Every authorization/receipt/source/hash/capacity read is complete.
		persistReferences, err := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: r.SpaceID, Project: r.ProjectID}, at)
		if err != nil {
			return err
		}
		if !unchanged {
			if err = tx.Insert(ctx, record.NewRecordWithData(shippingRevisionKey(r.SpaceID, r.ProjectID, generation, "shippingRevisions", prepared.Revision), &prepared)); err != nil {
				return err
			}
			if err = tx.Insert(ctx, record.NewRecordWithData(shippingRevisionKey(r.SpaceID, r.ProjectID, generation, models4datatug.ShippingBlobCollection, prepared.Revision), &shippingBlob{Bytes: accepted})); err != nil {
				return err
			}
		}
		if err = tx.Set(ctx, record.NewRecordWithData(genKey, &generationState)); err != nil {
			return err
		}
		if err = tx.Set(ctx, record.NewRecordWithData(shippingKey(r.SpaceID, r.ProjectID, "shippingSources", ""), &snapshot)); err != nil {
			return err
		}
		if err = tx.Insert(ctx, record.NewRecordWithData(shippingKey(r.SpaceID, r.ProjectID, "shippingActionReceipts", receiptID), &receipt)); err != nil {
			return err
		}
		if err = persistReferences(); err != nil {
			return err
		}
		out = models4datatug.ShippingActionResponse{Receipt: receipt, Current: snapshot.Current}
		return nil
	})
	if err != nil {
		return models4datatug.ShippingActionResponse{}, err
	}
	return out, nil
}

// Preserve the original concrete ShippingAction declaration order and bytes.
func shippingActionRequestDigest(r models4datatug.ShippingAction) string {
	raw, _ := json.Marshal(r)
	return shippingHash(raw)
}
