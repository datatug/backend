package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// ConfigureShippingSQL explicitly enables the bounded native training adapter.
// It grants no source access: every operation still requires native publication.
func (s *DetectiveService) ConfigureShippingSQL() error {
	if s == nil || s.project == nil {
		return ErrDetectiveUnavailable
	}
	s.shippingSQL = true
	return nil
}
func shippingQuery(body []byte) (datatug.QueryDefWithFolderPath, bool, error) {
	var q datatug.QueryDefWithFolderPath
	if strictAssetDecode(body, &q) != nil {
		return q, false, ErrDetectiveInvalid
	}
	shipping := q.ConnectionID == models4datatug.ShippingSourceID
	if q.Type == datatug.QueryTypeSQL && !shipping {
		return q, false, ErrDetectiveUnauthorized
	}
	if shipping && (len(body) > maxHostedQueryBytes || admitShippingSQL(q.QueryDef) != nil) {
		return q, true, ErrDetectiveInvalid
	}
	return q, shipping, nil
}
func shippingValidPublication(p models4datatug.ShippingPublication, environment string) bool {
	return p.Version == 1 && p.Environment == environment && p.Revision >= 1 && p.Revision <= 32 && p.FixtureCommit == models4datatug.ShippingFixtureCommit && p.ActorID != "" && !p.At.IsZero() && p.At.Location() == time.UTC
}
func shippingEnvironment(access sharedProjectQueryAccess, environment string) bool {
	if !access.CanRun {
		return false
	}
	for _, env := range access.Environments {
		if env == environment {
			return true
		}
	}
	return false
}
func shippingNativeEnvironment(access sharedProjectQueryAccess, environment string) bool {
	if !shippingEnvironment(access, environment) {
		return false
	}
	if access.Demo {
		return true
	}
	for _, id := range access.NativeSources[environment] {
		if id == models4datatug.ShippingSourceID {
			return true
		}
	}
	return false
}
func (s *DetectiveService) shippingSourceInTx(ctx context.Context, tx dal.ReadTransaction, space, project, environment string, access sharedProjectQueryAccess, pin *models4datatug.ShippingSourcePin) (*models4datatug.ShippingSourcePin, error) {
	if !s.shippingSQL || !shippingNativeEnvironment(access, environment) {
		return nil, ErrDetectiveUnauthorized
	}
	var publication models4datatug.ShippingPublication
	r, err := shippingGet(ctx, tx, shippingKey(space, project, "shippingPublications", environment), &publication)
	if err != nil {
		return nil, err
	}
	if !r.Exists() || !shippingValidPublication(publication, environment) || !publication.Enabled {
		return nil, ErrDetectiveUnauthorized
	}
	if pin != nil {
		if pin.SpaceID != space || pin.ProjectID != project || pin.SourceID != models4datatug.ShippingSourceID || pin.Environment != environment || pin.BindingRevision != publication.Revision || !shippingValidRevision(pin.Revision) {
			return nil, ErrDetectiveUnauthorized
		}
		meta, _, err := shippingLoadRevision(ctx, tx, space, project, pin.Revision.ShippingPointer)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(meta, pin.Revision) {
			return nil, ErrDetectiveUnavailable
		}
		return pin, nil
	}
	_, source, err := shippingLoadSource(ctx, tx, models4datatug.ShippingAction{SpaceID: space, ProjectID: project})
	if err != nil {
		return nil, err
	}
	meta, _, err := shippingLoadRevision(ctx, tx, space, project, source.Current)
	if err != nil {
		return nil, err
	}
	return &models4datatug.ShippingSourcePin{SpaceID: space, ProjectID: project, SourceID: models4datatug.ShippingSourceID, Environment: environment, BindingRevision: publication.Revision, Revision: meta}, nil
}

// admitExecutionSource is the common source boundary for saved queries, Check
// definitions and recursively resolved board sources. Access comes from the
// current actor's native project authorization in this same transaction.
func (s *DetectiveService) admitExecutionSource(ctx context.Context, tx dal.ReadTransaction, space, project, environment string, body []byte, access sharedProjectQueryAccess, pin *models4datatug.ShippingSourcePin) (*models4datatug.ShippingSourcePin, error) {
	_, shipping, err := shippingQuery(body)
	if err != nil {
		return nil, err
	}
	if shipping {
		return s.shippingSourceInTx(ctx, tx, space, project, environment, access, pin)
	}
	return nil, admittedHostedQuerySource(access, environment, body)
}
func (s *DetectiveService) PublishShippingSource(ctx context.Context, actor string, request models4datatug.ShippingPublicationRequest) (models4datatug.ShippingPublication, error) {
	var out models4datatug.ShippingPublication
	if shippingScope(s, actor, request.SpaceID, request.ProjectID, request.SourceID) != nil || !s.shippingSQL || !detectiveID(request.Environment) || !detectiveID(request.OperationID) || request.ExpectedRevision < 0 {
		return out, ErrDetectiveInvalid
	}
	raw, _ := json.Marshal(request)
	digest := shippingHash(raw)
	err := s.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.detectiveAccess(ctx, tx, actor, request.SpaceID, request.ProjectID, true)
		if err != nil {
			return err
		}
		if !access.CanSave || !shippingNativeEnvironment(access, request.Environment) {
			return ErrDetectiveUnauthorized
		}
		if err = s.shippingAccess(ctx, tx, actor, request.SpaceID, request.ProjectID, true); err != nil {
			return err
		}
		var prior models4datatug.ShippingPublication
		r, err := shippingGet(ctx, tx, shippingKey(request.SpaceID, request.ProjectID, "shippingPublications", request.Environment), &prior)
		if err != nil {
			return err
		}
		var receipt models4datatug.ShippingPublicationReceipt
		rr, err := shippingGet(ctx, tx, shippingKey(request.SpaceID, request.ProjectID, "shippingPublicationReceipts", shippingHash([]byte(actor+"\x00"+request.OperationID))), &receipt)
		if err != nil {
			return err
		}
		if rr.Exists() {
			if receipt.RequestSHA256 != digest {
				return ErrDetectiveConflict
			}
			if !r.Exists() || !shippingValidPublication(prior, request.Environment) || !shippingValidPublication(receipt.Publication, request.Environment) || receipt.Publication.ActorID != actor || receipt.Publication.Revision > prior.Revision {
				return ErrDetectiveUnavailable
			}
			out = receipt.Publication
			return nil
		}
		if r.Exists() && !shippingValidPublication(prior, request.Environment) {
			return ErrDetectiveUnavailable
		}
		if prior.Revision != request.ExpectedRevision {
			return ErrDetectiveConflict
		}
		if prior.Revision >= 32 {
			return ErrDetectiveCapacity
		}
		_, source, err := shippingLoadSource(ctx, tx, models4datatug.ShippingAction{SpaceID: request.SpaceID, ProjectID: request.ProjectID})
		if err != nil {
			return err
		}
		if _, _, err = shippingLoadRevision(ctx, tx, request.SpaceID, request.ProjectID, source.Current); err != nil {
			return err
		}
		out = models4datatug.ShippingPublication{Version: 1, Environment: request.Environment, Revision: prior.Revision + 1, Enabled: request.Enabled, FixtureCommit: models4datatug.ShippingFixtureCommit, ActorID: actor, At: s.now().UTC()}
		if out.At.IsZero() {
			return ErrDetectiveUnavailable
		}
		*r.Data().(*models4datatug.ShippingPublication) = out
		receipt = models4datatug.ShippingPublicationReceipt{RequestSHA256: digest, Publication: out}
		*rr.Data().(*models4datatug.ShippingPublicationReceipt) = receipt
		persistReferences, err := prepareUnprojectedProjectWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: actor, Storage: models4datatug.FirestoreStoreID, SpaceID: request.SpaceID, Project: request.ProjectID, Environment: request.Environment}, out.At)
		if err != nil {
			return err
		}
		if err = tx.Set(ctx, r); err != nil {
			return err
		}
		if err = persistReferences(); err != nil {
			return err
		}
		return tx.Insert(ctx, rr)
	})
	if err != nil {
		return models4datatug.ShippingPublication{}, err
	}
	return out, nil
}
func (s *DetectiveService) executeHostedQuery(ctx context.Context, request HostedSavedQueryExecution) (HostedSavedQueryResult, error) {
	request, dispatch, err := s.newSpaceSourceDispatch(request)
	if err != nil {
		return HostedSavedQueryResult{}, err
	}
	q, shipping, err := shippingQuery(request.QueryJSON)
	if err != nil {
		return HostedSavedQueryResult{}, err
	}
	if !shipping {
		if request.SourcePin != nil || s.execute == nil {
			return HostedSavedQueryResult{}, ErrDetectiveUnavailable
		}
		if err = s.requireManagedDispatchQualification(ctx, request); err != nil {
			return HostedSavedQueryResult{}, err
		}
		dispatch.sourceCheck = s.nonshippingExecutionSourceCheck(request)
		return s.execute.ExecuteSavedQuery(ctx, request)
	}
	if request.SourcePin == nil {
		return HostedSavedQueryResult{}, ErrDetectiveUnauthorized
	}
	authority, err := s.prepareShippingContext(ctx, request.ActorID, request.SpaceID, request.ProjectID, request.shippingEvidence)
	if err != nil {
		return HostedSavedQueryResult{}, err
	}
	dispatch.sourceCheck = func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return s.verifyShippingExecutionSource(ctx, tx, request, authority)
	}
	err = s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		return s.verifyShippingExecutionSource(ctx, tx, request, authority)
	})
	if err != nil {
		return HostedSavedQueryResult{}, err
	}
	meta, blob, err := s.ReadShippingRevision(ctx, request.ActorID, request.SpaceID, request.ProjectID, models4datatug.ShippingSourceID, &request.SourcePin.Revision.ShippingPointer)
	if err != nil {
		return HostedSavedQueryResult{}, err
	}
	return executeShippingSQL(ctx, blob, meta, q, request, s.now())
}

// nonshippingExecutionSourceCheck is the fresh source admission reused inside
// the final consuming transaction. The nonshipping early branch previously had
// no source recheck at this location.
func (s *DetectiveService) nonshippingExecutionSourceCheck(request HostedSavedQueryExecution) func(context.Context, dal.ReadwriteTransaction) error {
	return func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		access, err := s.detectiveExecutionAccess(ctx, tx, request.ActorID, request.SpaceID, request.ProjectID)
		if err != nil {
			return err
		}
		_, err = s.admitExecutionSource(ctx, tx, request.SpaceID, request.ProjectID, request.Environment, request.QueryJSON, access, request.SourcePin)
		return err
	}
}

func (s *DetectiveService) verifyShippingExecutionSource(ctx context.Context, tx dal.ReadTransaction, request HostedSavedQueryExecution, authority *shippingContextAuthority) error {
	if request.comparison != nil {
		if _, e := s.shippingOperationAccess(ctx, tx, request.ActorID, request.SpaceID, request.ProjectID, request.Environment); e != nil {
			return e
		}
	}
	access, e := s.detectiveExecutionAccess(ctx, tx, request.ActorID, request.SpaceID, request.ProjectID)
	if e != nil {
		return e
	}
	_, e = s.admitExecutionSource(ctx, tx, request.SpaceID, request.ProjectID, request.Environment, request.QueryJSON, access, request.SourcePin)
	if e != nil {
		return e
	}
	if request.shippingManifest != nil {
		if !reflect.DeepEqual(request.Inputs["order_id"], request.shippingManifest.Inputs["order_id"]) {
			return ErrDetectiveUnauthorized
		}
		current, e := s.captureShippingManifest(ctx, tx, request.ActorID, request.SpaceID, request.ProjectID, request.Environment, request.shippingEvidence, authority, request.SourcePin, request.shippingManifest.Inputs)
		if e != nil {
			return e
		}
		if !reflect.DeepEqual(current, request.shippingManifest) {
			return ErrDetectiveConflict
		}
	}
	return nil
}

// ReadShippingPublication distinguishes authorized absence from denied or failed reads.
// Disabled publications remain readable without promoting their execution grant.
func (s *DetectiveService) ReadShippingPublication(ctx context.Context, actor, space, project, source, environment string) (models4datatug.ShippingPublicationState, error) {
	var out models4datatug.ShippingPublicationState
	if err := shippingScope(s, actor, space, project, source); err != nil {
		return out, err
	}
	if !s.shippingSQL {
		return out, ErrDetectiveUnavailable
	}
	if !detectiveID(environment) {
		return out, ErrDetectiveInvalid
	}
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, err := s.detectiveAccess(ctx, tx, actor, space, project, false)
		if err != nil {
			return err
		}
		if !shippingNativeEnvironment(access, environment) {
			return ErrDetectiveUnauthorized
		}
		if err = s.shippingAccess(ctx, tx, actor, space, project, false); err != nil {
			return err
		}
		var publication models4datatug.ShippingPublication
		r, err := shippingGet(ctx, tx, shippingKey(space, project, "shippingPublications", environment), &publication)
		if err != nil {
			return err
		}
		if !r.Exists() {
			return nil
		}
		if !shippingValidPublication(publication, environment) {
			return ErrDetectiveUnavailable
		}
		out = models4datatug.ShippingPublicationState{Exists: true, Publication: &models4datatug.ShippingPublicationStatus{Revision: publication.Revision, Enabled: publication.Enabled}}
		return nil
	})
	if err != nil {
		return models4datatug.ShippingPublicationState{}, err
	}
	return out, nil
}

// ShippingSessionCatalog classifies an already declared environment under current
// access. Missing native binding/publication and disabled publication omit only
// shipping; failed access, infrastructure and corrupt metadata never do.
func (s *DetectiveService) ShippingSessionCatalog(ctx context.Context, actor, space, project, environment string) (sessioncontext.Scope, sessioncontext.Subject, bool, error) {
	var scope sessioncontext.Scope
	var subject sessioncontext.Subject
	if err := shippingScope(s, actor, space, project, models4datatug.ShippingSourceID); err != nil {
		return scope, subject, false, err
	}
	if !s.shippingSQL {
		return scope, subject, false, ErrDetectiveUnavailable
	}
	if !detectiveID(environment) {
		return scope, subject, false, ErrDetectiveInvalid
	}
	available := false
	err := s.project.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := s.detectiveExecutionAccess(ctx, tx, actor, space, project)
		if e != nil {
			return e
		}
		if !shippingEnvironment(access, environment) {
			return ErrDetectiveUnauthorized
		}
		if !shippingNativeEnvironment(access, environment) {
			return nil
		}
		var publication models4datatug.ShippingPublication
		r, e := shippingGet(ctx, tx, shippingKey(space, project, "shippingPublications", environment), &publication)
		if e != nil {
			return e
		}
		if !r.Exists() {
			return nil
		}
		if !shippingValidPublication(publication, environment) {
			return ErrDetectiveUnavailable
		}
		if !publication.Enabled {
			return nil
		}
		pin, e := s.shippingSourceInTx(ctx, tx, space, project, environment, access, nil)
		if e != nil {
			return e
		}
		scope, subject = shippingContextIdentity(space, project, environment, *pin)
		available = true
		return nil
	})
	if err != nil {
		return sessioncontext.Scope{}, sessioncontext.Subject{}, false, err
	}
	return scope, subject, available, nil
}
