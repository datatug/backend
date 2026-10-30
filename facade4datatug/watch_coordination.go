package facade4datatug

import (
	"context"
	"net"
	"net/url"
	"strings"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/dto"
)

// This public API base is deployment authority, never an incoming Host header,
// project-supplied URL, or credential destination selected by the browser.
func defaultWatchCoordinatorEndpoint(scope WatchCloudScope) string {
	return "https://api.sneat.cloud/v0/datatug/watch/" + url.PathEscape(scope.SpaceID) + "/" + url.PathEscape(scope.ProjectID) + "/" + url.PathEscape(scope.Environment)
}

func (s *CloudWatchService) expectedCoordination(scope WatchCloudScope) (models4datatug.WatchCoordination, error) {
	if s == nil || scope.Validate() != nil || s.coordinatorEndpoint == nil {
		return models4datatug.WatchCoordination{}, watch.ErrInvalid
	}
	endpoint := s.coordinatorEndpoint(scope)
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" || strings.HasSuffix(parsed.Path, "/") || (parsed.Scheme != "https" && (parsed.Scheme != "http" || !net.ParseIP(parsed.Hostname()).IsLoopback())) {
		return models4datatug.WatchCoordination{}, watch.ErrInvalid
	}
	// The configured endpoint must bind the complete route scope. Operators can
	// select an API origin; they cannot accidentally publish a different project.
	suffix := "/datatug/watch/" + url.PathEscape(scope.SpaceID) + "/" + url.PathEscape(scope.ProjectID) + "/" + url.PathEscape(scope.Environment)
	if !strings.HasSuffix(parsed.EscapedPath(), suffix) {
		return models4datatug.WatchCoordination{}, watch.ErrInvalid
	}
	return models4datatug.WatchCoordination{Endpoint: endpoint, Namespace: scope.SpaceID}, nil
}

func (s *CloudWatchService) coordinationForScope(scope WatchCloudScope, entries map[string]models4datatug.WatchCoordination) (*watchdaemon.CoordinatorReference, error) {
	value, present := entries[scope.Environment]
	if !present {
		return nil, nil
	}
	expected, err := s.expectedCoordination(scope)
	if err != nil {
		return nil, err
	}
	if value != expected {
		return nil, watch.ErrConflict
	}
	return &watchdaemon.CoordinatorReference{Endpoint: value.Endpoint, Namespace: value.Namespace}, nil
}

// Prepare the canonical project patch before any writes. The caller has already
// checked current manager/source authority and writes this together with the
// new enrollment. Existing other environments are preserved byte-for-byte.
func (s *CloudWatchService) prepareEnrollmentCoordination(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope) (*record.Key, []update.Update, error) {
	root, project := models4datatug.NewSharedLinkedProjectRecord(scope.SpaceID, scope.ProjectID)
	if err := tx.Get(ctx, root); err != nil {
		return nil, nil, err
	}
	expected, err := s.expectedCoordination(scope)
	if err != nil {
		return nil, nil, err
	}
	if _, present := project.CoordinationByEnvironment[scope.Environment]; present {
		_, err = s.coordinationForScope(scope, project.CoordinationByEnvironment)
		return root.Key(), nil, err
	}
	entries := make(map[string]models4datatug.WatchCoordination, len(project.CoordinationByEnvironment)+1)
	for env, value := range project.CoordinationByEnvironment {
		entries[env] = value
	}
	entries[scope.Environment] = expected
	return root.Key(), []update.Update{update.ByFieldName("coordinationByEnvironment", entries)}, nil
}

func (s *CloudWatchService) requireEnrollmentCoordination(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope) error {
	root, project := models4datatug.NewSharedLinkedProjectRecord(scope.SpaceID, scope.ProjectID)
	if err := tx.Get(ctx, root); err != nil {
		return err
	}
	value, err := s.coordinationForScope(scope, project.CoordinationByEnvironment)
	if err != nil {
		return err
	}
	if value == nil {
		return watch.ErrConflict
	}
	return nil
}

// Asynchronous queue scope is routing metadata, not current target authority.
// Re-resolve the declared environment in the final tick transaction, including
// the pinned virtual demo and operator-owned execution environment provider.
func (s *CloudWatchService) requireCurrentWatchEnvironment(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope) error {
	if s == nil || s.detective == nil || scope.Validate() != nil {
		return watch.ErrForbidden
	}
	root, metadata := models4datatug.NewSharedEnvironmentMetadataRecord(scope.SpaceID, scope.ProjectID)
	if err := tx.Get(ctx, root); err != nil {
		return err
	}
	envs, err := readHostedEnvironments(ctx, tx, dto.EnvironmentScope{StoreID: models4datatug.FirestoreStoreID, SpaceID: &scope.SpaceID, ProjectID: scope.ProjectID}, metadata.EnvironmentOrder)
	if err != nil {
		return err
	}
	found := false
	for _, environment := range envs {
		found = found || environment.ID == scope.Environment
	}
	demoRecord, _ := models4datatug.NewDetectiveDemoAdmissionRecord(scope.SpaceID, scope.ProjectID)
	if err = tx.Get(ctx, demoRecord); err != nil && !record.IsNotFound(err) {
		return err
	}
	// Detective's owning admission uses the demo's separate declared grant;
	// paid configuration cannot manufacture an alternate grant after its loss.
	if !demoRecord.Exists() && s.detective.paidEnvironments != nil {
		bindings, err := s.detective.paidEnvironments.ReadProjectEnvironments(ctx, tx, scope.SpaceID, scope.ProjectID)
		if err != nil {
			return err
		}
		if len(bindings) > 100 {
			return watch.ErrCapacity
		}
		seen := map[string]bool{}
		for _, binding := range bindings {
			if binding.SpaceID != scope.SpaceID || binding.ProjectID != scope.ProjectID || !detectiveID(binding.Name) || seen[binding.Name] || len(binding.Sources)+len(binding.NativeSources) == 0 || len(binding.Sources) > 100 || len(binding.NativeSources) > 1 || validateHostedSourceBindings(binding.Sources) != nil {
				return watch.ErrForbidden
			}
			for _, id := range binding.NativeSources {
				if id != models4datatug.ShippingSourceID {
					return watch.ErrForbidden
				}
			}
			seen[binding.Name] = true
			found = found || binding.Name == scope.Environment
		}
	}
	if !found {
		return watch.ErrForbidden
	}
	return nil
}
