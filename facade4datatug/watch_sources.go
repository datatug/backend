package facade4datatug

import (
	"context"
	"errors"
	"sort"

	"github.com/dal-go/record"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type WatchSource struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Origin     string `json:"origin,omitempty"`
	Database   string `json:"database,omitempty"`
	Collection string `json:"collection,omitempty"`
	SourceID   string `json:"sourceId,omitempty"`
}

func watchOVDBSource(binding HostedProjectSourceBinding) WatchSource {
	value := WatchSource{Kind: "ovdb", Origin: binding.Origin, Database: binding.Database, Collection: binding.Collection}
	value.ID = watchHash(value)
	return value
}
func watchNativeSource(id string) WatchSource {
	value := WatchSource{Kind: "native", SourceID: id}
	value.ID = watchHash(value)
	return value
}
func watchDemoSource(commit string) WatchSource {
	value := WatchSource{Kind: "demo", SourceID: commit}
	value.ID = watchHash(value)
	return value
}
func watchQuerySources(access sharedProjectQueryAccess, environment string, query datatug.QueryDefWithFolderPath, pin *models4datatug.ShippingSourcePin) ([]WatchSource, error) {
	if pin != nil {
		return []WatchSource{watchNativeSource(models4datatug.ShippingSourceID)}, nil
	}
	if query.Federation != nil && query.Federation.OVDBBaseURL == HostedEmbeddedDemoOrigin && access.Demo && access.TemplateCommit != "" {
		return []WatchSource{watchDemoSource(access.TemplateCommit)}, nil
	}
	if query.Federation != nil {
		result := []WatchSource{}
		seen := map[string]bool{}
		for _, table := range query.Federation.Tables {
			source := watchOVDBSource(HostedProjectSourceBinding{Origin: query.Federation.OVDBBaseURL, Database: table.Database, Collection: table.Name})
			if !seen[source.ID] {
				result = append(result, source)
				seen[source.ID] = true
			}
		}
		if len(result) == 0 {
			return nil, watch.ErrForbidden
		}
		return result, nil
	}
	if access.Demo && access.TemplateCommit != "" {
		return []WatchSource{watchDemoSource(access.TemplateCommit)}, nil
	}
	return nil, watch.ErrForbidden
}
func (s *CloudWatchService) sourcesInTx(ctx context.Context, tx dal.ReadTransaction, user string, scope WatchCloudScope) ([]WatchSource, error) {
	_, access, err := s.currentUser(ctx, tx, user, scope, false)
	if err != nil {
		return nil, err
	}
	sources := []WatchSource{}
	for _, binding := range access.EnvironmentSources[scope.Environment] {
		sources = append(sources, watchOVDBSource(binding))
	}
	for _, id := range access.NativeSources[scope.Environment] {
		sources = append(sources, watchNativeSource(id))
	}
	// Demo execution authorizes this native adapter through its current
	// publication rather than the paid environment's NativeSources list. Expose
	// it for enrollment only after the same publication and retained-image proof
	// used by execution succeeds. Missing/disabled publication grants nothing.
	if access.Demo && s.detective.shippingSQL {
		pin, sourceErr := s.detective.shippingSourceInTx(ctx, tx, scope.SpaceID, scope.ProjectID, scope.Environment, access, nil)
		if sourceErr == nil {
			sources = append(sources, watchNativeSource(pin.SourceID))
		} else if !errors.Is(sourceErr, ErrDetectiveUnauthorized) {
			return nil, sourceErr
		}
	}
	if access.Demo {
		sources = append(sources, watchDemoSource(access.TemplateCommit))
		queries, e := loadAdmittedDemoQueries()
		if e != nil {
			return nil, e
		}
		for _, q := range queries {
			items, e := watchQuerySources(access, scope.Environment, q, nil)
			if e != nil {
				return nil, e
			}
			sources = append(sources, items...)
		}
	}
	// A host mapping offers routing metadata only. Selection is separately
	// checked against the current native connection and private protection.
	if s.serviceReads != nil {
		for id := range s.serviceReads.mappings[scope] {
			source, err := watchConnectionSource(id)
			if err != nil {
				return nil, err
			}
			sources = append(sources, source)
		}
	}
	unique := map[string]WatchSource{}
	for _, source := range sources {
		unique[source.ID] = source
	}
	sources = sources[:0]
	for _, source := range unique {
		sources = append(sources, source)
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].ID < sources[j].ID })
	return sources, nil
}
func (s *CloudWatchService) Sources(ctx context.Context, user string, scope WatchCloudScope) ([]WatchSource, error) {
	if s == nil || scope.Validate() != nil {
		return nil, watch.ErrInvalid
	}
	var result []WatchSource
	err := s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		result, err = s.sourcesInTx(ctx, tx, user, scope)
		return err
	})
	return result, err
}
func (s *CloudWatchService) admittedRunner(ctx context.Context, tx dal.ReadTransaction, d watch.Definition, runner watch.RunnerIdentity) (bool, error) {
	tx = watchBoundReads(ctx, tx, watchSourceReads, true)
	scope := WatchCloudScope{SpaceID: d.Namespace, ProjectID: d.Project, Environment: d.Environment}
	var grant WatchRunnerEnrollment
	if err := tx.Get(ctx, recordForWatchEnrollment(scope, runner.ID, &grant)); err != nil {
		if record.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if grant.Environment != d.Environment || grant.Scope != d.Scope || grant.ID != runner.ID || grant.Revoked || !s.now().Before(grant.ExpiresAt) {
		return false, nil
	}
	// A personal Watch's inputs and executable graph are private to its owner.
	// Project/source management alone never grants a runner that private data.
	if d.Visibility != "shared" && grant.OwnerID != d.Owner {
		return false, nil
	}
	if err := s.enrollmentManager(ctx, tx, grant.OwnerID, scope); err != nil {
		if errors.Is(err, watch.ErrForbidden) {
			return false, nil
		}
		return false, err
	}
	currentSources, err := s.sourcesInTx(ctx, tx, grant.OwnerID, scope)
	if err != nil {
		if errors.Is(err, watch.ErrForbidden) {
			return false, nil
		}
		return false, err
	}
	current := map[string]bool{}
	for _, source := range currentSources {
		current[source.ID] = true
	}
	bundle, err := s.bundleInTx(ctx, tx, d)
	if err != nil {
		return false, err
	}
	allowed := map[string]bool{}
	for _, id := range grant.SourceIDs {
		allowed[id] = true
	}
	for _, source := range bundle.Sources {
		if !allowed[source.ID] || !current[source.ID] {
			return false, nil
		}
	}
	return true, nil
}
func watchSourceIDsValid(ids []string) bool {
	if len(ids) == 0 || len(ids) > 50 {
		return false
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if len(id) != 64 || seen[id] {
			return false
		}
		for _, c := range id {
			if c < '0' || c > '9' {
				if c < 'a' || c > 'f' {
					return false
				}
			}
		}
		seen[id] = true
	}
	return true
}
func (s *CloudWatchService) authorizeEnrollmentSources(ctx context.Context, tx dal.ReadTransaction, user string, scope WatchCloudScope, ids []string) error {
	_, err := s.authorizedEnrollmentSourceDescriptors(ctx, tx, user, scope, ids)
	return err
}

func (s *CloudWatchService) authorizedEnrollmentSourceDescriptors(ctx context.Context, tx dal.ReadTransaction, user string, scope WatchCloudScope, ids []string) ([]WatchSource, error) {
	if !watchSourceIDsValid(ids) {
		return nil, watch.ErrInvalid
	}
	sources, err := s.sourcesInTx(ctx, tx, user, scope)
	if err != nil {
		return nil, err
	}
	available := map[string]WatchSource{}
	for _, source := range sources {
		available[source.ID] = source
	}
	selected := make([]WatchSource, 0, len(ids))
	for _, id := range ids {
		value, exists := available[id]
		if !exists {
			return nil, watch.ErrForbidden
		}
		if value.Kind == "connection" {
			if _, _, _, err := s.watchServiceConnection(ctx, tx, scope, value.SourceID); err != nil {
				return nil, err
			}
		}
		selected = append(selected, value)
	}
	return selected, nil
}
