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
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

type sessionNativeExecution struct {
	repo      *sessioncontext.DALRepository
	owner     *sessioncontext.DetectiveOwner
	principal sessioncontext.Principal
	fence     sessioncontext.DetectiveFence
	pin       sessioncontext.DetectiveInputPin
}

// Double encoded bytes plus per-document overhead bounds Firestore's encoded
// payload, leaving ample space below10MiB for the acceptance, run and Case writes.
const maxSessionProducedSnapshotBytes = 2 << 20
const maxSessionProducedRunBytes = 256 << 10

type sessionProducedBudget struct {
	used      int
	exhausted bool
}

func (b *sessionProducedBudget) reserve(encodedBytes int) bool {
	cost := 2*encodedBytes + 4096
	if b.exhausted || cost > maxSessionProducedSnapshotBytes-b.used {
		b.exhausted = true
		return false
	}
	b.used += cost
	return true
}
func validateSessionProducedBudget(run detective.CheckRun, snapshots []hostedRunNodeSnapshot) error {
	encoded, err := json.Marshal(run)
	if err != nil || len(encoded) > maxSessionProducedRunBytes {
		return ErrDetectiveCapacity
	}
	var budget sessionProducedBudget
	for _, snapshot := range snapshots {
		encoded, err := json.Marshal(snapshot.data)
		if err != nil || !budget.reserve(len(encoded)) {
			return ErrDetectiveCapacity
		}
	}
	return nil
}

type sessionNativeAuthorizationKey struct{}
type sessionNativeAuthorization struct {
	Actor     string
	Namespace sessioncontext.NativeNamespace
	Database  dal.DB
	Reader    *nativeSessionAccountReadTransaction
}

// The native transaction has already read current project/Case authority. This
// scoped marker lets Core's fence reader reuse that proof without attempting a
// nested Firestore transaction. It is private, action-specific and never HTTP data.
func (e *sessionNativeExecution) fenceContext(ctx context.Context, tx dal.ReadTransaction, db dal.DB) context.Context {
	reader := &nativeSessionAccountReadTransaction{ReadTransaction: tx}
	ctx = dal.NewContextWithTransaction(ctx, reader)
	return context.WithValue(ctx, sessionNativeAuthorizationKey{}, sessionNativeAuthorization{Actor: e.principal.Actor, Namespace: e.repo.NativeNamespace(), Database: db, Reader: reader})
}

func (e *sessionNativeExecution) action() HostedDetectiveAction {
	// Evaluator normalization must never mutate the sealed acceptance pin.
	raw, _ := json.Marshal(e.pin)
	var owned sessioncontext.DetectiveInputPin
	_ = json.Unmarshal(raw, &owned)
	d := owned.Dispatch
	return HostedDetectiveAction{Storage: d.NativeStoreID, SpaceID: d.NativeSpaceID, OperationID: d.NativeOperationID, ActionRequest: detective.ActionRequest{Type: d.Action, Project: d.NativeProjectID, CheckID: d.CheckID, CaseID: d.CaseID, Environment: owned.Reference.EnvironmentID, Inputs: owned.EffectiveInputs, InputReference: &owned.Reference, ExpectedDefinitionDigest: d.DefinitionDigest, ExpectedCaseContextDigest: d.CaseContextDigest}, sessionNative: e}
}
func (e *sessionNativeExecution) validateAction(actor string, request HostedDetectiveAction) error {
	expected := e.action()
	if actor != e.fence.Identity.Actor || request.Storage != expected.Storage || request.SpaceID != expected.SpaceID || request.OperationID != expected.OperationID || !reflect.DeepEqual(request.ActionRequest, expected.ActionRequest) {
		return ErrDetectiveConflict
	}
	return nil
}
func (e *sessionNativeExecution) matchesAcceptance(a *models4datatug.DetectiveRunAcceptance) error {
	storedPin, storedErr := json.Marshal(a.SessionPin)
	expectedPin, expectedErr := json.Marshal(e.pin)
	if a.SessionFence == nil || a.SessionPin == nil {
		return fmt.Errorf("native ownership missing: %w", ErrDetectiveConflict)
	}
	if *a.SessionFence != e.fence {
		return fmt.Errorf("native ownership changed: %w", ErrDetectiveConflict)
	}
	if storedErr != nil || expectedErr != nil || !reflect.DeepEqual(storedPin, expectedPin) {
		if !reflect.DeepEqual(a.SessionPin.Reference, e.pin.Reference) {
			return fmt.Errorf("native reference changed: %w", ErrDetectiveConflict)
		}
		if !reflect.DeepEqual(a.SessionPin.Dispatch, e.pin.Dispatch) {
			return fmt.Errorf("native dispatch changed: %w", ErrDetectiveConflict)
		}
		if !reflect.DeepEqual(a.SessionPin.EffectiveInputs, e.pin.EffectiveInputs) {
			return fmt.Errorf("native input changed: %w", ErrDetectiveConflict)
		}
		left, _, leftErr := sessioncontext.CanonicalDetectiveDefinition(context.Background(), a.SessionPin.Definition)
		right, _, rightErr := sessioncontext.CanonicalDetectiveDefinition(context.Background(), e.pin.Definition)
		leftJSON, _ := json.Marshal(left)
		rightJSON, _ := json.Marshal(right)
		if leftErr != nil || rightErr != nil || !reflect.DeepEqual(leftJSON, rightJSON) {
			return fmt.Errorf("native definition changed: %w", ErrDetectiveConflict)
		}
	}
	if a.RequestDigest != e.fence.Identity.Digest || a.ActorID != e.fence.Identity.Actor || a.SpaceID != e.fence.Identity.NativeSpaceID || a.ProjectID != e.fence.Identity.NativeProjectID || a.OperationID != e.fence.Identity.NativeOperationID {
		return ErrDetectiveConflict
	}
	return nil
}

type sessionPinnedCatalogReader struct {
	definition sessioncontext.DetectiveCheckDefinitionPin
}

func (r sessionPinnedCatalogReader) GetCheck(_ context.Context, id string) (detective.Check, error) {
	for _, v := range append([]detective.Check{r.definition.Check}, r.definition.Dependencies...) {
		if v.ID == id {
			return v, nil
		}
	}
	return detective.Check{}, detective.ErrNotFound
}
func (r sessionPinnedCatalogReader) GetPublishedValidator(_ context.Context, id string) (detective.PublishedValidator, error) {
	for _, v := range r.definition.PublishedValidators {
		if v.ID == id {
			return v, nil
		}
	}
	return detective.PublishedValidator{}, detective.ErrNotFound
}
func (r sessionPinnedCatalogReader) GetQueryValidators(_ context.Context, id string) (detective.QueryValidators, bool, error) {
	for _, v := range r.definition.QueryValidators {
		if v.QueryID == id {
			return v, true, nil
		}
	}
	return detective.QueryValidators{}, false, nil
}
func (r sessionPinnedCatalogReader) QueryExists(_ context.Context, id string) (bool, error) {
	for _, v := range r.definition.Queries {
		if v.QueryID == id {
			return true, nil
		}
	}
	return false, nil
}
func (e *sessionNativeExecution) catalog(ctx context.Context) (detective.Catalog, map[string]models4datatug.DetectiveAcceptedQuery, error) {
	definition, _, err := sessioncontext.CanonicalDetectiveDefinition(ctx, e.pin.Definition)
	if err != nil {
		return detective.Catalog{}, nil, err
	}
	catalog, err := detective.LoadCatalog(ctx, definition.Check.ID, "", sessionPinnedCatalogReader{definition})
	queries := map[string]models4datatug.DetectiveAcceptedQuery{}
	for _, query := range e.pin.Definition.Queries {
		queries[query.QueryID] = models4datatug.DetectiveAcceptedQuery{Revision: query.Revision, JSON: query.DefinitionJSON}
	}
	return catalog, queries, err
}

func (s *DetectiveService) persistSessionProduced(ctx context.Context, actor string, request HostedDetectiveAction, digest string, generation int64, run detective.CheckRun, snapshots []hostedRunNodeSnapshot) error {
	if len(snapshots) > 100 {
		return ErrDetectiveCapacity
	}
	if err := validateSessionProducedBudget(run, snapshots); err != nil {
		return err
	}
	return s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, a := models4datatug.NewDetectiveRunAcceptanceRecord(request.SpaceID, request.Project, actor, request.OperationID)
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if request.sessionNative == nil {
			return ErrDetectiveConflict
		}
		if err := request.sessionNative.matchesAcceptance(a); err != nil {
			return err
		}
		if a.Generation != generation || a.RequestDigest != digest || a.Completed {
			return ErrDetectiveConflict
		}
		if a.ProducedRun != "" {
			return nil
		}
		produced, doc, err := readDetectiveDocument(ctx, tx, request.SpaceID, request.Project, models4datatug.DetectiveProducedRunsCollection, run.ID)
		if err != nil || produced.Exists() {
			return keepTxAbort(ErrDetectiveConflict, err)
		}
		type pending struct {
			r record.Record
			d *models4datatug.DetectiveDocument
			s hostedRunNodeSnapshot
		}
		nodes := make([]pending, 0, len(snapshots))
		for _, snapshot := range snapshots {
			r, d, err := readDetectiveDocument(ctx, tx, request.SpaceID, request.Project, models4datatug.DetectiveQuerySnapshotsCollection, snapshot.id)
			if err != nil || r.Exists() {
				return keepTxAbort(ErrDetectiveConflict, err)
			}
			nodes = append(nodes, pending{r, d, snapshot})
		}
		at := dal.NormalizeTime(s.now().UTC())
		if at.IsZero() {
			return ErrDetectiveInvalid
		}
		persistReferences, err := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.Project}, at)
		if err != nil {
			return err
		}
		if err := writeDetectiveDocument(ctx, tx, produced, doc, request.SpaceID, request.Project, models4datatug.DetectiveProducedRunsCollection, run.ID, 1, run, at); err != nil {
			return err
		}
		for _, node := range nodes {
			if err := writeDetectiveDocumentWithExpiry(ctx, tx, node.r, node.d, request.SpaceID, request.Project, models4datatug.DetectiveQuerySnapshotsCollection, node.s.id, 1, node.s.data, at, node.s.data.ExpiresAt); err != nil {
				return err
			}
			a.ProducedSnapshots = append(a.ProducedSnapshots, node.s.id)
		}
		a.ProducedRun = run.ID
		if err := tx.Set(ctx, r); err != nil {
			return err
		}
		return persistReferences()
	})
}

// lookupSessionNative is metadata-only and never requires source content. Its
// caller supplies the authenticated accepted actor and exact full identity.
func (s *DetectiveService) lookupSessionNative(ctx context.Context, id sessioncontext.DetectiveIdentity) (sessioncontext.DetectiveObservation, error) {
	out := sessioncontext.DetectiveObservation{Identity: id}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, a := models4datatug.NewDetectiveRunAcceptanceRecord(id.NativeSpaceID, id.NativeProjectID, id.Actor, id.NativeOperationID)
		if err := tx.Get(ctx, r); err != nil {
			if record.IsNotFound(err) {
				return sessioncontext.ErrNotFound
			}
			return err
		}
		if a.SessionFence == nil || (a.SessionPin == nil && !a.SessionPinRedacted) || a.SessionFence.Identity != id || a.ActorID != id.Actor || a.OperationID != id.NativeOperationID || a.RequestDigest != id.Digest {
			return ErrDetectiveConflict
		}
		out.FenceGeneration = a.SessionFence.Generation
		out.SessionGeneration = a.SessionFence.SessionGeneration
		if a.ProducedRun != "" {
			var run detective.CheckRun
			if err := readDetectiveTyped(ctx, tx, id.NativeSpaceID, id.NativeProjectID, models4datatug.DetectiveProducedRunsCollection, a.ProducedRun, &run); err != nil {
				return err
			}
			if run.ID != a.RunID || run.Actor != id.Actor {
				return ErrDetectiveConflict
			}
			out.Produced = true
			out.NativeRunID = a.RunID
		}
		if a.Completed {
			receiptRecord, receipt := models4datatug.NewDetectiveReceiptRecord(id.NativeSpaceID, id.NativeProjectID, id.Actor, id.NativeOperationID)
			if err := tx.Get(ctx, receiptRecord); err != nil {
				return err
			}
			var response HostedDetectiveResponse
			if !receipt.MatchesReplay(id.NativeSpaceID, id.NativeProjectID, id.Actor, id.NativeOperationID, "run-check", id.Digest) || json.Unmarshal(receipt.Response, &response) != nil || response.Run == nil || response.Run.ID != a.RunID || response.Receipt != id.NativeOperationID || !out.Produced {
				return ErrDetectiveConflict
			}
			out.Done = true
			out.NativeReceiptID = id.NativeOperationID
			out.State = "completed"
			out.CaseLinkStatus = response.CaseLinkStatus
			if response.Run.ExecutionStatus == "error" {
				out.State = "failed"
			}
		}
		return nil
	})
	return out, err
}

// resumeSessionFinalization observes a produced native acceptance. It may finish
// the native transaction but cannot execute a source or create an acceptance.
func (s *HostedSessionDetectiveService) resumeSessionFinalization(ctx context.Context, actor string, scope SessionOperationScope, id sessioncontext.DetectiveIdentity) error {
	repo, _, owner, p, err := s.owner(ctx, actor, scope)
	if err != nil {
		return err
	}
	var acceptance models4datatug.DetectiveRunAcceptance
	err = s.options.Detective.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		r, a := models4datatug.NewDetectiveRunAcceptanceRecord(id.NativeSpaceID, id.NativeProjectID, id.Actor, id.NativeOperationID)
		if err := tx.Get(ctx, r); err != nil {
			if record.IsNotFound(err) {
				return sessioncontext.ErrNotFound
			}
			return err
		}
		acceptance = *a
		return nil
	})
	if err != nil {
		return err
	}
	if acceptance.Completed || acceptance.ProducedRun == "" {
		return nil
	}
	if acceptance.SessionPinRedacted {
		return nil
	}
	if acceptance.SessionFence == nil || acceptance.SessionPin == nil || acceptance.SessionFence.Identity != id {
		return ErrDetectiveConflict
	}
	e := &sessionNativeExecution{repo: repo, owner: owner, principal: p, fence: *acceptance.SessionFence, pin: *acceptance.SessionPin}
	var run detective.CheckRun
	nodes := []hostedRunNodeSnapshot{}
	err = s.options.Detective.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if err := readDetectiveTyped(ctx, tx, id.NativeSpaceID, id.NativeProjectID, models4datatug.DetectiveProducedRunsCollection, acceptance.ProducedRun, &run); err != nil {
			return err
		}
		for _, nodeID := range acceptance.ProducedSnapshots {
			var node models4datatug.DetectiveQuerySnapshot
			if err := readDetectiveTyped(ctx, tx, id.NativeSpaceID, id.NativeProjectID, models4datatug.DetectiveQuerySnapshotsCollection, nodeID, &node); err != nil {
				return err
			}
			if node.ActorID != actor || node.SpaceID != id.NativeSpaceID || node.ProjectID != id.NativeProjectID {
				return ErrDetectiveConflict
			}
			nodes = append(nodes, hostedRunNodeSnapshot{nodeID, node})
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, err = s.options.Detective.finalizeRun(ctx, actor, e.action(), id.Digest, acceptance.Generation, run, nodes)
	return err
}

func isSessionContentDenied(err error) bool {
	return errors.Is(err, ErrDetectiveUnauthorized) || errors.Is(err, ErrSharedProjectUnauthorized) || errors.Is(err, sessioncontext.ErrForbidden) || errors.Is(err, sessioncontext.ErrReadOnly)
}

// NativeSessionAccountReader exposes only the exact reader installed by the
// existing private native fence boundary. Ordinary/foreign ambient transactions
// are not account authority, even if their database IDs happen to match.
func NativeSessionAccountReader(ctx context.Context, actor string, db dal.DB) (dal.ReadTransaction, bool) {
	authorization, ok := ctx.Value(sessionNativeAuthorizationKey{}).(sessionNativeAuthorization)
	if !ok || actor == "" || authorization.Actor != actor || !sameNativePort(authorization.Database, db) {
		return nil, false
	}
	reader, ok := dal.GetTransaction(ctx).(*nativeSessionAccountReadTransaction)
	if !ok || reader == nil || authorization.Reader != reader {
		return nil, false
	}
	return reader, true
}
func sameNativePort(left, right any) bool {
	a, b := reflect.ValueOf(left), reflect.ValueOf(right)
	return a.IsValid() && b.IsValid() && a.Comparable() && b.Comparable() && a.Interface() == b.Interface()
}

// Pointer identity supports drivers whose transaction values contain functions;
// every read still delegates to the exact supplied native transaction.
type nativeSessionAccountReadTransaction struct{ dal.ReadTransaction }
