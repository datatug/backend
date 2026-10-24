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
	"github.com/datatug/datatug-core/pkg/detective"
)

// WatchExecutionBundle is one immutable, admitted dependency graph. The digest
// excludes transport leases and contains no monitored-source credentials.
// A receiver rebuilds Catalog with Core.LoadCatalog before Core.EvaluateCheck.
type WatchBundleQuery struct {
	Revision  string                            `json:"revision"`
	JSON      json.RawMessage                   `json:"json"`
	SourcePin *models4datatug.ShippingSourcePin `json:"sourcePin,omitempty"`
}

type WatchExecutionBundle struct {
	Contract       string                      `json:"contract"`
	Scope          watch.Scope                 `json:"scope"`
	CheckID        string                      `json:"checkId"`
	CheckVersion   string                      `json:"checkVersion"`
	SourceRevision string                      `json:"sourceRevision"`
	Catalog        detective.Catalog           `json:"catalog"`
	Queries        map[string]WatchBundleQuery `json:"queries"`
	Sources        []WatchSource               `json:"sources"`
	Dependencies   []WatchDependency           `json:"dependencies"`
}
type WatchDependency struct {
	Kind     string `json:"kind" firestore:"kind"`
	ID       string `json:"id" firestore:"id"`
	Revision string `json:"revision" firestore:"revision"`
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
	if !access.CanRun {
		return empty, watch.ErrForbidden
	}
	allowed := false
	for _, env := range access.Environments {
		allowed = allowed || env == d.Environment
	}
	if !allowed {
		return empty, watch.ErrForbidden
	}
	catalog, err := detective.LoadCatalog(ctx, d.CheckID, "", detectiveCatalogReader{tx: tx, space: d.Namespace, project: d.Project})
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
		raw, e := json.Marshal(q.Query)
		if e != nil || len(raw) > maxHostedQueryBytes {
			return empty, watch.ErrCapacity
		}
		pin, e := s.detective.admitExecutionSource(ctx, tx, d.Namespace, d.Project, d.Environment, raw, access, nil)
		if e != nil {
			return empty, e
		}
		bundle.Queries[id] = WatchBundleQuery{Revision: q.Revision, JSON: raw, SourcePin: pin}
		sources, e := watchQuerySources(access, d.Environment, q.Query, pin)
		if e != nil {
			return empty, e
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
	raw, err := json.Marshal(bundle)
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
