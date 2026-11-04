package facade4datatug

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"strconv"

	"github.com/dal-go/dalgo/dal"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

// WatchExecutionBundle is one immutable, admitted dependency graph. The digest
// excludes transport leases and contains no monitored-source credentials.
// A receiver rebuilds Catalog with Core.LoadCatalog before Core.EvaluateCheck.
type WatchBundleQuery struct {
	Revision       string                            `json:"revision"`
	JSON           json.RawMessage                   `json:"json"`
	SourcePin      *models4datatug.ShippingSourcePin `json:"sourcePin,omitempty"`
	SourceIdentity *WatchSourceIdentity              `json:"sourceIdentity,omitempty"`
}

// WatchSourceIdentity describes execution semantics, not changing business rows.
// A shipping reset changes Generation; correction/replay within it does not.
type WatchSourceIdentity struct {
	SourceID        string `json:"sourceId"`
	Environment     string `json:"environment"`
	BindingRevision int64  `json:"bindingRevision"`
	Generation      string `json:"generation"`
	FixtureCommit   string `json:"fixtureCommit"`
	FixtureSHA256   string `json:"fixtureSHA256"`
	SchemaSHA256    string `json:"schemaSHA256"`
}

func watchShippingIdentity(pin *models4datatug.ShippingSourcePin) *WatchSourceIdentity {
	if pin == nil {
		return nil
	}
	return &WatchSourceIdentity{pin.SourceID, pin.Environment, pin.BindingRevision, pin.Revision.Generation, pin.Revision.FixtureCommit, pin.Revision.FixtureSHA256, pin.Revision.SchemaSHA256}
}

type WatchExecutionBundle struct {
	Contract       string                      `json:"contract"`
	Scope          watch.Scope                 `json:"scope"`
	CheckID        string                      `json:"checkId"`
	CheckVersion   string                      `json:"checkVersion"`
	SourceRevision string                      `json:"sourceRevision"`
	BundleDigest   string                      `json:"bundleDigest"`
	Catalog        detective.Catalog           `json:"catalog"`
	Queries        map[string]WatchBundleQuery `json:"queries"`
	Sources        []WatchSource               `json:"sources"`
	Dependencies   []WatchDependency           `json:"dependencies"`
	Artifacts      map[string][]byte           `json:"artifacts,omitempty"`
}
type WatchDependency struct {
	Kind     string `json:"kind" firestore:"kind"`
	ID       string `json:"id" firestore:"id"`
	Revision string `json:"revision" firestore:"revision"`
}

// Private dependency/serialization boundaries, following the existing service
// codec pattern. Never accepted from HTTP or deployment configuration; source
// authorization and the ordinary Core loader remain the production defaults.
type watchBundleCodec struct {
	marshal func(any) ([]byte, error)
	catalog func(context.Context, string, string, detective.CatalogReader) (detective.Catalog, error)
	sources func(sharedProjectQueryAccess, string, datatug.QueryDefWithFolderPath, *models4datatug.ShippingSourcePin) ([]WatchSource, error)
}

func (s *CloudWatchService) watchBundleCodec() watchBundleCodec {
	if s != nil && s.bundleCodec != nil {
		return *s.bundleCodec
	}
	return watchBundleCodec{marshal: json.Marshal, catalog: detective.LoadCatalog, sources: watchQuerySources}
}

func (s *CloudWatchService) bundleInTx(ctx context.Context, tx dal.ReadTransaction, d watch.Definition) (WatchExecutionBundle, error) {
	cacheKey := watchHash([]string{d.Namespace, d.Project, d.Environment, d.Owner, d.CheckID, d.CheckVersion})
	state := watchAdmission(ctx)
	if state != nil {
		if bundle, ok := state.bundles[cacheKey]; ok {
			return bundle, nil
		}
	}
	tx = watchBoundReads(ctx, tx, watchSourceReads, true)
	var empty WatchExecutionBundle
	if d.Namespace == "" || d.Project == "" || d.Environment == "" || d.Owner == "" || s == nil || s.detective == nil {
		return empty, watch.ErrForbidden
	}
	access, err := s.detective.detectiveExecutionAccess(ctx, tx, d.Owner, d.Namespace, d.Project)
	if err != nil {
		return empty, cloudWatchForbidden(err)
	}
	allowed := false
	for _, env := range access.Environments {
		allowed = allowed || env == d.Environment
	}
	if !allowed {
		return empty, watch.ErrForbidden
	}
	codec := s.watchBundleCodec()
	catalog, err := codec.catalog(ctx, d.CheckID, "", detectiveCatalogReader{tx: tx, space: d.Namespace, project: d.Project})
	if err != nil {
		return empty, err
	}
	check := catalog.Checks[d.CheckID]
	version := strconv.FormatInt(check.Version, 10)
	if d.CheckVersion != "" && d.CheckVersion != version {
		return empty, watch.ErrConflict
	}
	bundle := WatchExecutionBundle{Contract: "watch-execution-bundle/1", Scope: d.Scope, CheckID: d.CheckID, CheckVersion: version, Catalog: catalog, Queries: map[string]WatchBundleQuery{}}
	ids := map[string]bool{}
	for id, check := range catalog.Checks {
		bundle.Dependencies = append(bundle.Dependencies, WatchDependency{Kind: "check", ID: id, Revision: strconv.FormatInt(check.Version, 10)})
		for _, step := range check.Steps {
			if step.Kind == "query" {
				ids[step.QueryID] = true
			}
		}
	}
	for id, v := range catalog.Validators {
		bundle.Dependencies = append(bundle.Dependencies, WatchDependency{Kind: "validator", ID: id, Revision: strconv.FormatInt(v.Version, 10)})
	}
	for id, v := range catalog.QueryValidators {
		bundle.Dependencies = append(bundle.Dependencies, WatchDependency{Kind: "query-validators", ID: id, Revision: strconv.FormatInt(v.Version, 10)})
	}
	if len(ids) > 50 {
		return empty, watch.ErrCapacity
	}
	for id := range ids {
		folder, queryID, e := splitDetectiveQueryID(id)
		if e != nil {
			return empty, e
		}
		rec, q := models4datatug.NewSharedProjectQueryRecord(d.Namespace, d.Project, folder, queryID)
		if e = tx.Get(ctx, rec); e != nil {
			return empty, e
		}
		if q.Validate() != nil || q.SpaceID != d.Namespace || q.ProjectID != d.Project || q.QueryID != queryID || q.FolderPath != folder {
			return empty, watch.ErrInvalid
		}
		serviceSource, protected, e := s.watchServiceQuerySource(ctx, tx, WatchCloudScope{d.Namespace, d.Project, d.Environment}, q.Query)
		if e != nil {
			return empty, e
		}
		raw, e := codec.marshal(q.Query)
		if e != nil || len(raw) > maxHostedQueryBytes {
			return empty, watch.ErrCapacity
		}
		// The owner's current run admission (CanRun, environment) is
		// detectiveExecutionAccess above and gates both branches. A protected
		// query skips only legacy source selection: admitExecutionSource admits
		// federated/native legacy sources and refuses structured TugQL.
		var pin *models4datatug.ShippingSourcePin
		if !protected {
			pin, e = s.detective.admitExecutionSource(ctx, tx, d.Namespace, d.Project, d.Environment, raw, access, nil)
			if e != nil {
				return empty, e
			}
		}
		bundle.Queries[id] = WatchBundleQuery{Revision: q.Revision, JSON: raw, SourcePin: pin, SourceIdentity: watchShippingIdentity(pin)}
		sources := []WatchSource{serviceSource}
		if !protected {
			sources, e = codec.sources(access, d.Environment, q.Query, pin)
			if e != nil {
				return empty, e
			}
		}
		for _, source := range sources {
			exists := false
			for _, known := range bundle.Sources {
				exists = exists || known.ID == source.ID
			}
			if !exists {
				bundle.Sources = append(bundle.Sources, source)
			}
		}
		bundle.Dependencies = append(bundle.Dependencies, WatchDependency{Kind: "query", ID: id, Revision: q.Revision})
	}
	sort.Slice(bundle.Dependencies, func(i, j int) bool {
		a, b := bundle.Dependencies[i], bundle.Dependencies[j]
		return a.Kind < b.Kind || a.Kind == b.Kind && a.ID < b.ID
	})
	sort.Slice(bundle.Sources, func(i, j int) bool { return bundle.Sources[i].ID < bundle.Sources[j].ID })
	semantic := watchSemanticBundle(bundle)
	raw, err := codec.marshal(semantic)
	if err != nil {
		return empty, err
	}
	if len(raw) > 256<<10 {
		return empty, watch.ErrCapacity
	}
	sum := sha256.Sum256(raw)
	bundle.SourceRevision = hex.EncodeToString(sum[:])
	if state != nil {
		state.bundles[cacheKey] = bundle
	}
	return bundle, nil
}

func watchSemanticBundle(bundle WatchExecutionBundle) WatchExecutionBundle {
	bundle.SourceRevision, bundle.BundleDigest, bundle.Artifacts = "", "", nil
	queries := make(map[string]WatchBundleQuery, len(bundle.Queries))
	for id, query := range bundle.Queries {
		query.SourcePin = nil
		queries[id] = query
	}
	bundle.Queries = queries
	return bundle
}

// attachWatchArtifacts runs only inside WithClaim's authorized snapshot. The
// bounded synthetic database is read with its exact admitted pointer, never by
// a URL or caller-supplied artifact ID. Missing/pruned bytes remain an error.
func attachWatchArtifacts(ctx context.Context, tx dal.ReadTransaction, bundle *WatchExecutionBundle) error {
	return (*CloudWatchService)(nil).attachWatchArtifacts(ctx, tx, bundle)
}

func (s *CloudWatchService) attachWatchArtifacts(ctx context.Context, tx dal.ReadTransaction, bundle *WatchExecutionBundle) error {
	codec := s.watchBundleCodec()
	metadata, err := codec.marshal(bundle)
	if err != nil || len(metadata) > 256<<10 {
		return watch.ErrCapacity
	}
	bundle.Artifacts = map[string][]byte{}
	for _, query := range bundle.Queries {
		pin := query.SourcePin
		if pin == nil {
			continue
		}
		if _, ok := bundle.Artifacts[pin.SourceID]; ok {
			continue
		}
		if len(bundle.Artifacts) != 0 || pin.SourceID != models4datatug.ShippingSourceID {
			return watch.ErrForbidden
		}
		_, data, err := shippingLoadRevision(ctx, tx, pin.SpaceID, pin.ProjectID, pin.Revision.ShippingPointer)
		if err != nil {
			return err
		}
		bundle.Artifacts[pin.SourceID] = data
	}
	bundle.BundleDigest = ""
	raw, err := codec.marshal(bundle)
	if err != nil || len(raw) > 1<<20 {
		return watch.ErrCapacity
	}
	sum := sha256.Sum256(raw)
	bundle.BundleDigest = hex.EncodeToString(sum[:])
	return nil
}
