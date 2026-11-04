package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/template4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

const watchEnrollmentSourceManifests = "watchEnrollmentSources"

// Private immutable grant-time descriptors. A source hash is not a connection,
// query or database identity; current configuration cannot reconstruct an old
// grant after its source was edited or removed. Revocation/rotation retain this.
type watchEnrollmentSourceManifest struct {
	Version      int           `json:"version"`
	Scope        watch.Scope   `json:"scope"`
	EnrollmentID string        `json:"enrollmentId"`
	OwnerID      string        `json:"ownerId"`
	RequestHash  string        `json:"requestHash"`
	SourceIDs    []string      `json:"sourceIds"`
	Sources      []WatchSource `json:"sources"`
	CreatedAt    time.Time     `json:"createdAt"`
}

func (m watchEnrollmentSourceManifest) validate(id string) error {
	scope := WatchCloudScope{SpaceID: m.Scope.Namespace, ProjectID: m.Scope.Project, Environment: m.Scope.Environment}
	if m.Version != 1 || scope.Validate() != nil || m.EnrollmentID != id || !detectiveID(id) || m.OwnerID == "" || len(m.OwnerID) > 256 || strings.TrimSpace(m.OwnerID) != m.OwnerID || strings.ContainsAny(m.OwnerID, "\x00\r\n") || !watchSourceIDsValid([]string{m.RequestHash}) || !watchSourceIDsValid(m.SourceIDs) || len(m.Sources) != len(m.SourceIDs) || m.CreatedAt.IsZero() || m.CreatedAt.Location() != time.UTC {
		return datatug.ErrProjectUsageIncomplete
	}
	for i, source := range m.Sources {
		if source.ID != m.SourceIDs[i] {
			return datatug.ErrProjectUsageIncomplete
		}
		var expected WatchSource
		switch source.Kind {
		case "native":
			if source.SourceID != models4datatug.ShippingSourceID {
				return datatug.ErrProjectUsageIncomplete
			}
			expected = watchNativeSource(source.SourceID)
		case "connection":
			var err error
			expected, err = watchConnectionSource(source.SourceID)
			if err != nil {
				return datatug.ErrProjectUsageIncomplete
			}
		case "demo":
			if source.SourceID != template4datatug.DemoProjectCommit {
				return datatug.ErrProjectUsageIncomplete
			}
			expected = watchDemoSource(source.SourceID)
		case "ovdb":
			binding := HostedProjectSourceBinding{Origin: source.Origin, Database: source.Database, Collection: source.Collection}
			if validateHostedSourceBindings([]HostedProjectSourceBinding{binding}) != nil {
				return datatug.ErrProjectUsageIncomplete
			}
			expected = watchOVDBSource(binding)
		default:
			return datatug.ErrProjectUsageIncomplete
		}
		if source != expected {
			return datatug.ErrProjectUsageIncomplete
		}
	}
	return nil
}

// sameStoredInstant compares a time kept in a payload with one kept by the
// store, at the precision DALgo guarantees every adapter round-trips.
func sameStoredInstant(a, b time.Time) bool {
	return dal.NormalizeTime(a).Equal(dal.NormalizeTime(b))
}

func (m watchEnrollmentSourceManifest) matches(grant WatchRunnerEnrollment) bool {
	return m.validate(grant.ID) == nil && m.Scope == grant.Scope && m.Scope.Environment == grant.Environment && m.OwnerID == grant.OwnerID && m.RequestHash == grant.RequestHash && sameStoredInstant(m.CreatedAt, grant.CreatedAt) && reflect.DeepEqual(m.SourceIDs, grant.SourceIDs)
}

func prepareWatchEnrollmentSources(ctx context.Context, tx dal.ReadwriteTransaction, scope WatchCloudScope, grant WatchRunnerEnrollment, sources []WatchSource, at time.Time) (func() error, error) {
	value := watchEnrollmentSourceManifest{Version: 1, Scope: grant.Scope, EnrollmentID: grant.ID, OwnerID: grant.OwnerID, RequestHash: grant.RequestHash, SourceIDs: append([]string(nil), grant.SourceIDs...), Sources: append([]WatchSource(nil), sources...), CreatedAt: grant.CreatedAt}
	if !value.matches(grant) {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	w := watchManifestWriter{ctx: ctx, tx: tx, scope: scope, at: at, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
	if err := w.stage(watchEnrollmentSourceManifests, grant.ID, value); err != nil {
		return nil, err
	}
	return func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, pending := range w.pending {
			if err := tx.Insert(ctx, pending.record); err != nil {
				return err
			}
		}
		return ctx.Err()
	}, nil
}

// No legacy backfill from today's sources. Missing descriptors leave coverage
// unknown. All private immutable manifests remain inventoried.
func readRetainedWatchEnrollmentSourceManifests(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, budget *projectUsageReadBudget) (map[string]watchEnrollmentSourceManifest, error) {
	if scope.Validate() != nil {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	documents, err := readProjectUsageDocuments(ctx, tx, scope.SpaceID, scope.ProjectID, watchEnrollmentSourceManifests, budget)
	if err != nil {
		return nil, fmt.Errorf("enrollment manifest envelopes: %w", err)
	}
	out := map[string]watchEnrollmentSourceManifest{}
	for _, document := range documents {
		var value watchEnrollmentSourceManifest
		if document.stored.Revision != 1 || apicontract.DecodeStrict(document.stored.Payload, &value) != nil || value.Scope.Namespace != scope.SpaceID || value.Scope.Project != scope.ProjectID || value.validate(document.stored.ID) != nil || !sameStoredInstant(document.stored.UpdatedAt, value.CreatedAt) {
			return nil, fmt.Errorf("%w: enrollment descriptor payload", datatug.ErrProjectUsageIncomplete)
		}
		if _, exists := out[value.EnrollmentID]; exists {
			return nil, datatug.ErrProjectUsageIncomplete
		}
		out[value.EnrollmentID] = value
	}
	return out, ctx.Err()
}

type retainedWatchEnrollmentSource struct {
	Manifest watchEnrollmentSourceManifest
	Active   bool
}

// No owner, environment, revoked or expiry filter. Missing original descriptors
// leave legacy grants unknown; orphan manifests remain historical references.
func readRetainedWatchEnrollments(ctx context.Context, tx dal.ReadTransaction, scope WatchCloudScope, budget *projectUsageReadBudget, at time.Time) (out map[string]retainedWatchEnrollmentSource, retErr error) {
	if at.IsZero() || at.Location() != time.UTC {
		return nil, datatug.ErrProjectUsageIncomplete
	}
	manifests, err := readRetainedWatchEnrollmentSourceManifests(ctx, tx, scope, budget)
	if err != nil {
		return nil, err
	}
	out = map[string]retainedWatchEnrollmentSource{}
	for id, manifest := range manifests {
		out[id] = retainedWatchEnrollmentSource{Manifest: manifest}
	}
	parent := watchStorageRoot(scope)
	q := dal.From(dal.NewCollectionRef("watchRunnerEnrollments", "", parent)).NewQuery().OrderBy(dal.Ascending(dal.DocumentID())).Limit(budget.Documents + 1).SelectIntoRecord(func() record.Record {
		return record.NewRecordWithData(record.NewIncompleteKey("watchRunnerEnrollments", reflect.String, parent), new(map[string]any))
	})
	reader, err := tx.ExecuteQueryToRecordsReader(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := reader.Close(); err != nil && retErr == nil {
			out, retErr = nil, err
		}
	}()
	seen := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		row, err := reader.Next()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if errors.Is(err, dal.ErrNoMoreRecords) || errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if budget.Documents == 0 || row == nil || row.Key() == nil || row.Key().Validate() != nil || row.Key().Collection() != "watchRunnerEnrollments" || row.Key().Parent() == nil || row.Key().Parent().String() != parent.String() {
			return nil, fmt.Errorf("%w: enrollment physical identity or row capacity", datatug.ErrProjectUsageIncomplete)
		}
		budget.Documents--
		id, ok := row.Key().ID.(string)
		raw, rawOK := row.Data().(*map[string]any)
		if !ok || seen[id] || !rawOK || raw == nil {
			return nil, fmt.Errorf("%w: enrollment neutral envelope (%T)", datatug.ErrProjectUsageIncomplete, row.Data())
		}
		seen[id] = true
		body, err := json.Marshal(*raw)
		if err != nil || len(body)+len(id)+128 > budget.Bytes {
			return nil, fmt.Errorf("%w: enrollment payload byte capacity", datatug.ErrProjectUsageIncomplete)
		}
		budget.Bytes -= len(body) + len(id) + 128
		// Private storage fields are intentionally omitted by the public DTO.
		var wire struct {
			WatchRunnerEnrollment
			Environment string `json:"environment"`
			TokenHash   string `json:"tokenHash"`
			RequestHash string `json:"requestHash"`
		}
		if err := apicontract.DecodeStrict(body, &wire); err != nil {
			return nil, fmt.Errorf("%w: enrollment storage schema: %v", datatug.ErrProjectUsageIncomplete, err)
		}
		grant := wire.WatchRunnerEnrollment
		grant.Environment, grant.TokenHash, grant.RequestHash = wire.Environment, wire.TokenHash, wire.RequestHash
		manifest, exists := manifests[id]
		if !exists || grant.ID != id || grant.Scope.Namespace != scope.SpaceID || grant.Scope.Project != scope.ProjectID || grant.Revision < 1 || grant.UpdatedAt.Before(grant.CreatedAt) || grant.UpdatedAt.Location() != time.UTC || !grant.ExpiresAt.After(grant.CreatedAt) || grant.ExpiresAt.Location() != time.UTC || !manifest.matches(grant) {
			return nil, fmt.Errorf("%w: enrollment source manifest join", datatug.ErrProjectUsageIncomplete)
		}
		out[id] = retainedWatchEnrollmentSource{Manifest: manifest, Active: !grant.Revoked && at.Before(grant.ExpiresAt)}
	}
}
