package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func watchConnectionSource(id string) (WatchSource, error) {
	value, err := watchdaemon.ServiceConnectionSource(id)
	if err != nil || models4datatug.ValidateSharedProjectIdentifier(id) != nil {
		return WatchSource{}, watch.ErrForbidden
	}
	return WatchSource{ID: value.ID, Kind: value.Kind, SourceID: value.SourceID}, nil
}

// The same actual transaction joins trusted routing, current catalog/native
// identity and the paired private capsule. No User resolver or grant is used.
func (s *CloudWatchService) watchServiceConnection(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, id string) (dataaccess.ConnectionRef, *models4datatug.AccessProtection, *dataaccess.ExactReadSnapshot, error) {
	var zero dataaccess.ConnectionRef
	if s == nil || sharedProjectPortAbsent(ctx) || ctx.Err() != nil || sharedProjectPortAbsent(tx) || !s.watchMappedConnection(scope, id) {
		return zero, nil, nil, watch.ErrForbidden
	}
	r, project := models4datatug.NewSharedProjectRecord(scope.SpaceID, scope.ProjectID)
	if err := tx.Get(ctx, r); err != nil {
		return zero, nil, nil, err
	}
	if _, ok := project.Connections[id]; !ok {
		return zero, nil, nil, watch.ErrForbidden
	}
	a := s.serviceReads.access
	connection, err := a.connection(ctx, tx, AccessConnectionScope{AccessProjectScope{scope.SpaceID, scope.ProjectID}, id})
	if err != nil {
		return zero, nil, nil, err
	}
	policy, snapshot, err := a.protectionWithExactSnapshot(ctx, tx, AccessConnectionScope{AccessProjectScope{scope.SpaceID, scope.ProjectID}, id}, connection)
	if err != nil || snapshot == nil || ctx.Err() != nil {
		return zero, nil, nil, watch.ErrForbidden
	}
	return connection, policy, snapshot, nil
}

// Presence or host routing never falls back to opaque SQL/native artifacts.
func (s *CloudWatchService) watchServiceQuerySource(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, query datatug.QueryDefWithFolderPath) (WatchSource, bool, error) {
	if sharedProjectPortAbsent(ctx) {
		return WatchSource{}, false, watch.ErrForbidden
	}
	if !s.watchMappedConnection(scope, query.ConnectionID) {
		return WatchSource{}, false, s.refuseProtectedWatchQuery(ctx, tx, scope, query.ConnectionID)
	}
	if query.Type != datatug.QueryTypeTugQL || !query.StructuredBody || query.Federation != nil || len(query.Targets) != 0 {
		return WatchSource{}, false, watch.ErrForbidden
	}
	if _, _, _, err := s.watchServiceConnection(ctx, tx, scope, query.ConnectionID); err != nil {
		return WatchSource{}, false, err
	}
	source, err := watchConnectionSource(query.ConnectionID)
	return source, true, err
}

// WatchRunnerBundleEnvelope extends the existing runner/bundle response. A
// bootstrap is classification only; only resolve carries positive Service read
// authority. Nil optional fields preserve the legacy response bytes.
type WatchRunnerBundleEnvelope struct {
	Bundle      *WatchExecutionBundle            `json:"bundle,omitempty"`
	ServiceRead *watchdaemon.ServiceReadResponse `json:"serviceRead,omitempty"`
}

func (s *CloudWatchService) RunnerBundleEnvelope(ctx context.Context, scope WatchCloudScope, token string, request WatchBundleRequest) (WatchRunnerBundleEnvelope, error) {
	var out WatchRunnerBundleEnvelope
	if !detectiveID(request.ClaimID) || request.Fence < 1 || request.ServiceRead != nil && request.ServiceRead.Validate() != nil {
		return out, watch.ErrInvalid
	}
	server, runner, err := s.ForRunner(ctx, token, scope)
	if err != nil {
		return out, err
	}
	// ForRunner owns this concrete Store; no caller-supplied store is accepted.
	store := server.Store.(*watch.Store)
	err = store.WithClaim(ctx, runner, request.ClaimID, request.Fence, func(ctx context.Context, tx dal.ReadTransaction, claim watch.Claim) error {
		out = WatchRunnerBundleEnvelope{} // Every native transaction retry starts empty.
		bundle, e := s.watchBundleForClaim(ctx, tx, claim)
		if e != nil {
			return e
		}
		protected := []string{}
		for _, source := range bundle.Sources {
			if source.Kind == "connection" {
				protected = append(protected, source.ID)
			}
		}
		if request.ServiceRead == nil {
			if len(protected) > 0 {
				return watch.ErrForbidden
			}
			out.Bundle = &bundle
			return ctx.Err()
		}
		if request.ServiceRead.Phase == watchdaemon.ServiceReadCatalog {
			out.Bundle = &bundle
			if len(protected) > 0 {
				response := watchdaemon.ServiceReadResponse{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadCatalog, Mode: "protected", ProtectedSources: protected}
				out.ServiceRead = &response
			}
			return ctx.Err()
		}
		grant, e := s.runnerInTx(ctx, tx, scope, token)
		if e != nil {
			return e
		}
		if runner.ID != watchStoreRunnerID(scope, grant) {
			return watch.ErrForbidden
		}
		response, e := s.resolveWatchServiceRead(ctx, tx, scope, claim, grant, bundle, *request.ServiceRead)
		if e != nil {
			return e
		}
		out.ServiceRead = &response
		return ctx.Err()
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return WatchRunnerBundleEnvelope{}, cloudWatchForbidden(err)
	}
	if out.ServiceRead != nil && out.ServiceRead.Phase == watchdaemon.ServiceReadResolve && (!s.now().Before(out.ServiceRead.Resolution.ValidUntil) || !s.now().Before(out.ServiceRead.RunCeiling)) {
		return WatchRunnerBundleEnvelope{}, watch.ErrStaleLease
	}
	if out.Bundle == nil && out.ServiceRead == nil {
		return WatchRunnerBundleEnvelope{}, watch.ErrForbidden
	}
	return out, nil
}

var errWatchServiceCapture = errors.New("watch admission query capture")

// Evaluate the unchanged sealed engine with an error-only runner. The result
// is discarded: captures are reached parameter variants, never successful rows,
// Check evidence, execution attestation or a general iteration of deferred work.
func watchServiceIntent(ctx context.Context, binding watchdaemon.ServiceReadBinding, request watchdaemon.ServiceReadRequest) (watchdaemon.ServiceReadIntent, error) {
	var zero watchdaemon.ServiceReadIntent
	catalog, err := binding.Bundle.VerifiedCatalog(ctx, binding.Claim)
	if err != nil {
		return zero, err
	}
	requested, err := watchdaemon.BuildServiceReadIntent(ctx, binding, request.Parameters, request.Request.Nonce)
	if err != nil {
		return zero, err
	}
	var matched *watchdaemon.ServiceReadIntent
	var captureErr error
	_, err = detective.EvaluateCheck(ctx, detective.RunRequest{ID: "watch-service-" + watchHash(binding.Claim.RunID), CheckID: binding.Bundle.CheckID, Environment: binding.Claim.Definition.Environment, Inputs: binding.Claim.Definition.Inputs}, catalog, func(ctx context.Context, id, environment string, parameters map[string]apicontract.TypedValueOrSet) (apicontract.Result, error) {
		if id == binding.QueryID && environment == binding.Claim.Definition.Environment {
			derived, e := watchdaemon.BuildServiceReadIntent(ctx, binding, parameters, request.Request.Nonce)
			if e != nil {
				captureErr = e
			} else if derived.WatchBindingSHA256 == requested.WatchBindingSHA256 {
				matched = &derived
			}
		}
		return apicontract.Result{}, errWatchServiceCapture
	}, nil)
	if err != nil || captureErr != nil || ctx.Err() != nil || matched == nil || matched.Request != *request.Request {
		return zero, watch.ErrForbidden
	}
	return *matched, nil
}

func (s *CloudWatchService) resolveWatchServiceRead(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, claim watch.Claim, grant WatchRunnerEnrollment, bundle WatchExecutionBundle, request watchdaemon.ServiceReadRequest) (watchdaemon.ServiceReadResponse, error) {
	var zero watchdaemon.ServiceReadResponse
	query, ok := bundle.Queries[request.QueryID]
	if !ok {
		return zero, watch.ErrForbidden
	}
	var saved datatug.QueryDefWithFolderPath
	if apicontract.DecodeStrict(query.JSON, &saved) != nil {
		return zero, watch.ErrForbidden
	}
	source, err := watchConnectionSource(saved.ConnectionID)
	if err != nil {
		return zero, err
	}
	connection, policy, snapshot, err := s.watchServiceConnection(ctx, tx, scope, saved.ConnectionID)
	if err != nil {
		return zero, err
	}
	raw, err := json.Marshal(bundle)
	if err != nil {
		return zero, err
	}
	var accepted watchdaemon.CloudExecutionBundle
	if apicontract.DecodeStrict(raw, &accepted) != nil {
		return zero, watch.ErrForbidden
	}
	intent, err := watchServiceIntent(ctx, watchdaemon.ServiceReadBinding{Claim: claim, Bundle: accepted, QueryID: request.QueryID, SourceID: source.ID, Connection: connection}, request)
	if err != nil {
		return zero, err
	}
	at := s.now().UTC()
	ceiling, err := claim.ExecutionCeiling(at, grant.ExpiresAt)
	if err != nil {
		return zero, err
	}
	validUntil := minAccessTime(at.Add(watchdaemon.ServiceReadLease), minAccessTime(ceiling, claim.LeaseUntil))
	bounded, cancel := context.WithDeadline(ctx, validUntil)
	defer cancel()
	resolution, err := dataaccess.ProjectExactRead(bounded, dataaccess.Resolution{Subject: dataaccess.Subject{Realm: s.serviceReads.access.options.Realm, Kind: dataaccess.Service, ID: grant.ID}, Connection: connection, Protection: policy.Protection.CoreProtection(), Grants: []dataaccess.Grant{}, ServerTime: at, ValidUntil: validUntil}, snapshot)
	if err != nil || bounded.Err() != nil || !s.now().Before(validUntil) {
		return zero, watch.ErrForbidden
	}
	response := watchdaemon.ServiceReadResponse{Contract: watchdaemon.ServiceReadContract, Phase: watchdaemon.ServiceReadResolve, QueryID: request.QueryID, QueryRevision: query.Revision, BundleDigest: bundle.BundleDigest, SourceID: source.ID, EnrollmentRevision: grant.Revision, RunCeiling: ceiling, Nonce: intent.Request.Nonce, WatchBindingSHA256: intent.WatchBindingSHA256, Resolution: &resolution}
	if response.Validate() != nil {
		return zero, watch.ErrForbidden
	}
	return response, nil
}
