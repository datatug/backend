package facade4datatug

import (
	"context"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
)

// WatchServiceReadMapping is trusted host routing, never data authority. The
// existing exact policy and current source remain authoritative; enrollment or
// a mapping alone creates no Service standing permission.
type WatchServiceReadMapping struct {
	Scope               WatchCloudScope
	CatalogConnectionID string
}

type watchServiceReadConfiguration struct {
	access   *AccessControlService
	mappings map[WatchCloudScope]map[string]bool
}

func snapshotWatchServiceReadConfiguration(o CloudWatchOptions) (*watchServiceReadConfiguration, error) {
	if o.ServiceReadAccess == nil && len(o.ServiceReadMappings) == 0 {
		return nil, nil
	}
	a := o.ServiceReadAccess
	if a == nil || len(o.ServiceReadMappings) == 0 || len(o.ServiceReadMappings) > 50 ||
		a.options.Project != o.Detective.project || !sameNativePort(o.DB, o.Detective.project.db) || !sameNativePort(o.DB, a.options.Project.db) {
		return nil, watch.ErrInvalid
	}
	result := &watchServiceReadConfiguration{access: a, mappings: map[WatchCloudScope]map[string]bool{}}
	for _, value := range o.ServiceReadMappings {
		if value.Scope.Validate() != nil || models4datatug.ValidateSharedProjectIdentifier(value.CatalogConnectionID) != nil {
			return nil, watch.ErrInvalid
		}
		scope := AccessConnectionScope{AccessProjectScope: AccessProjectScope{value.Scope.SpaceID, value.Scope.ProjectID}, ConnectionID: value.CatalogConnectionID}
		if _, exists := a.exactBindings[scope]; !exists || result.mappings[value.Scope][value.CatalogConnectionID] {
			return nil, watch.ErrInvalid
		}
		if result.mappings[value.Scope] == nil {
			result.mappings[value.Scope] = map[string]bool{}
		}
		result.mappings[value.Scope][value.CatalogConnectionID] = true
	}
	return result, nil
}

func (s *CloudWatchService) watchMappedConnection(scope WatchCloudScope, id string) bool {
	return s.serviceReads != nil && s.serviceReads.mappings[scope][id]
}

// Presence, including malformed or unsupported protection, forbids a legacy
// source. Only an actual not-found read proves absence; no Access service is
// needed to make this refusal. Current configuration never supplies that proof.
func watchProtectionPresent(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, id string) (bool, error) {
	if sharedProjectPortAbsent(ctx) || ctx.Err() != nil || sharedProjectPortAbsent(tx) || scope.Validate() != nil || models4datatug.ValidateSharedProjectIdentifier(id) != nil {
		return false, watch.ErrForbidden
	}
	r, _ := models4datatug.NewAccessProtectionRecord(scope.SpaceID, models4datatug.AccessProtectionID(scope.ProjectID, id))
	err := tx.Get(ctx, r)
	if err != nil && !record.IsNotFound(err) {
		return false, err
	}
	if e := ctx.Err(); e != nil {
		return false, e
	}
	if record.IsNotFound(err) {
		return false, nil
	}
	if !r.Exists() {
		return false, watch.ErrForbidden
	}
	return true, nil
}

func (s *CloudWatchService) refuseProtectedWatchQuery(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, id string) error {
	if sharedProjectPortAbsent(ctx) {
		return watch.ErrForbidden
	}
	if id == "" {
		return ctx.Err() // Non-catalog legacy sources keep their existing admission.
	}
	present, err := watchProtectionPresent(ctx, tx, scope, id)
	if err != nil {
		return err
	}
	if present || s.watchMappedConnection(scope, id) {
		return watch.ErrForbidden // A legacy source must not open a protected connection.
	}
	return nil
}

// Classify the whole SELECTED enrollment view before selecting its Store identity.
// An existing manifest must be valid; malformed or unsupported retained
// descriptors never justify selecting the raw-ID path. A grant without a
// manifest predates manifests and is classified from its own source hashes,
// but may only ever be legacy: any protected classification is refused.
func (s *CloudWatchService) watchRunnerProtected(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, grant WatchRunnerEnrollment) (bool, error) {
	tx = watchBoundReads(ctx, tx, watchSourceReads, true)
	r, doc, err := readDetectiveDocument(ctx, tx, scope.SpaceID, scope.ProjectID, watchEnrollmentSourceManifests, grant.ID)
	if err != nil {
		return false, err
	}
	var manifest watchEnrollmentSourceManifest
	if !r.Exists() {
		if manifest.Sources, err = watchPreManifestSources(ctx, tx, scope, grant); err != nil {
			return false, err
		}
	} else if doc.Revision != 1 || apicontract.DecodeStrict(doc.Payload, &manifest) != nil || !manifest.matches(grant) || !sameStoredInstant(doc.UpdatedAt, manifest.CreatedAt) {
		return false, watch.ErrForbidden
	}
	protected := false
	for _, source := range manifest.Sources {
		// The closed manifest validates native as ONLY shipping-working-copy.
		// shippingQuery and watchQuerySources bind that descriptor to the exact
		// same catalog ID. Demo/OVDB are closed non-catalog source descriptors;
		// every actual accepted query still passes refuseProtectedWatchQuery
		// before any legacy selection. Do not infer an alias from a host map.
		if source.Kind == "connection" {
			if _, _, _, e := s.watchServiceConnection(ctx, tx, scope, source.SourceID); e != nil {
				return false, e
			}
			protected = true
			continue
		}
		if source.Kind != "native" {
			continue
		}
		id := source.SourceID
		present, e := watchProtectionPresent(ctx, tx, scope, id)
		if e != nil {
			return false, e
		}
		mapped := s.watchMappedConnection(scope, id)
		if present && !mapped {
			return false, watch.ErrForbidden // Removed/absent mapping is not legacy.
		}
		if mapped {
			r, project := models4datatug.NewSharedProjectRecord(scope.SpaceID, scope.ProjectID)
			if e = tx.Get(ctx, r); e != nil {
				return false, e
			}
			if _, exists := project.Connections[id]; !exists {
				return false, watch.ErrForbidden
			}
		}
		protected = protected || mapped || present
	}
	if protected && !r.Exists() {
		return false, watch.ErrForbidden // Protected sources need the grant-time manifest.
	}
	return protected, ctx.Err()
}

// Enrollments created before source manifests existed (2026-10-24..29) keep
// working with no control plane. Their opaque source hashes can only be matched
// against today's descriptors: a hash of any current project connection is
// refused outright, the native shipping hash is classified like a manifest
// entry, and every other hash (demo, OVDB) is legacy and still passes
// refuseProtectedWatchQuery for each accepted query.
func watchPreManifestSources(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, grant WatchRunnerEnrollment) ([]WatchSource, error) {
	r, project := models4datatug.NewSharedProjectRecord(scope.SpaceID, scope.ProjectID)
	if err := tx.Get(ctx, r); err != nil {
		return nil, err
	}
	selected := map[string]bool{}
	for _, id := range grant.SourceIDs {
		selected[id] = true
	}
	for id := range project.Connections {
		// An invalid connection ID yields an empty source ID, which no hash matches.
		if source, _ := watchConnectionSource(id); selected[source.ID] {
			return nil, watch.ErrForbidden
		}
	}
	if native := watchNativeSource(models4datatug.ShippingSourceID); selected[native.ID] {
		return []WatchSource{native}, nil
	}
	return nil, nil
}

// This pure identifier codec accepts only the already authenticated incarnation
// retained by ForRunner. Computing an ID is not metadata validation/admission.
func watchStoreRunnerID(scope WatchCloudScope, grant WatchRunnerEnrollment) string {
	return watchHash([5]any{"datatug-watch-store-runner/1", [3]string{scope.SpaceID, scope.ProjectID, scope.Environment}, grant.ID, grant.Revision, grant.ExpiresAt.UTC().Format(time.RFC3339Nano)})
}

func sameWatchRunnerIncarnation(a, b WatchRunnerEnrollment) bool {
	return a.ID == b.ID && a.Scope == b.Scope && a.Environment == b.Environment && a.Revision == b.Revision && a.ExpiresAt.Equal(b.ExpiresAt)
}

// The closure owns the authenticated raw incarnation and never accepts a raw
// identity from transport. It changes only a detached copy for existing source
// admission, whose enrollment record lookup deliberately uses the raw ID.
func (s *CloudWatchService) watchRunnerAdmission(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, token string, grant WatchRunnerEnrollment, protected bool) error {
	current, err := s.runnerInTx(ctx, tx, scope, token)
	if err != nil {
		return err
	}
	mode, err := s.watchRunnerProtected(ctx, tx, scope, current)
	if err != nil {
		return err
	}
	if !sameWatchRunnerIncarnation(current, grant) || mode != protected {
		return watch.ErrForbidden
	}
	return ctx.Err()
}

func (s *CloudWatchService) watchProtectedRunnerAdmission(scope WatchCloudScope, token string, grant WatchRunnerEnrollment, id string) func(context.Context, dal.ReadTransaction, watch.Definition, watch.RunnerIdentity) (bool, error) {
	return func(ctx context.Context, tx dal.ReadTransaction, d watch.Definition, runner watch.RunnerIdentity) (bool, error) {
		if runner.ID != id || runner.Scope != scope.Scope() {
			return false, watch.ErrForbidden
		}
		if err := s.watchRunnerAdmission(ctx, tx, scope, token, grant, true); err != nil {
			return false, err
		}
		raw := runner
		raw.ID = grant.ID
		raw.Capabilities = append([]string(nil), runner.Capabilities...)
		return s.admittedRunner(ctx, tx, d, raw)
	}
}
