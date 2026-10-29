package facade4datatug

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

// Immutable history lives in the existing server-private Space/project subtree.
// No TTL or Watch retention operation removes these dependency pins/bindings.
const watchSourceManifests = "watchSourceManifests"
const watchSourceBindings = "watchSourceBindings"

type watchSourceManifest struct {
	Version        int                  `json:"version"`
	Scope          watch.Scope          `json:"scope"`
	SourceRevision string               `json:"sourceRevision"`
	Bundle         WatchExecutionBundle `json:"bundle"`
}
type watchSourceBinding struct {
	Version           int               `json:"version"`
	Scope             watch.Scope       `json:"scope"`
	Kind              string            `json:"kind"`
	ID                string            `json:"id"`
	WatchID           string            `json:"watchId"`
	DefinitionVersion int64             `json:"definitionVersion"`
	Owner             string            `json:"owner"`
	ManifestID        string            `json:"manifestId"`
	Definition        *watch.Definition `json:"definition,omitempty"`
}

func (b watchSourceBinding) matchesDefinition(d watch.Definition) bool {
	if b.Kind != "definition" || b.Definition == nil || b.ID != d.ID || b.WatchID != d.ID || b.Scope != d.Scope || b.Owner != d.Owner || b.DefinitionVersion != d.Version {
		return false
	}
	// Identity-only retention tombstones keep the prior dependency snapshot.
	if d.CheckID == "" {
		return d.Lifecycle == "deleted"
	}
	return b.Definition.CheckID == d.CheckID && b.Definition.CheckVersion == d.CheckVersion && b.Definition.SourceRevision == d.SourceRevision
}

func watchManifestID(scope watch.Scope, revision string) string {
	return projectLifecycleHash(struct {
		Domain   string
		Scope    watch.Scope
		Revision string
	}{"watch-source-manifest/1", scope, revision})
}
func watchBindingID(scope watch.Scope, kind, id string, version int64) string {
	return projectLifecycleHash(struct {
		Domain   string
		Scope    watch.Scope
		Kind, ID string
		Version  int64
	}{"watch-source-binding/1", scope, kind, id, version})
}

// Convert the complete admitted catalog through Core's native executable pin
// validator. Root folder aliases are normalized from their trusted saved DTO;
// arbitrary opaque IDs are never inferred from text, links or result strings.
func watchManifestDefinition(ctx context.Context, bundle WatchExecutionBundle) (sessioncontext.DetectiveCheckDefinitionPin, error) {
	check, ok := bundle.Catalog.Checks[bundle.CheckID]
	if !ok || strconv.FormatInt(check.Version, 10) != bundle.CheckVersion {
		return sessioncontext.DetectiveCheckDefinitionPin{}, watch.ErrInvalid
	}
	pin := sessioncontext.DetectiveCheckDefinitionPin{SchemaVersion: 1, Check: check}
	for id, value := range bundle.Catalog.Checks {
		if id != value.ID {
			return pin, watch.ErrInvalid
		}
		if id != check.ID {
			pin.Dependencies = append(pin.Dependencies, value)
		}
	}
	for id, value := range bundle.Catalog.Validators {
		if id != value.ID {
			return pin, watch.ErrInvalid
		}
		pin.PublishedValidators = append(pin.PublishedValidators, value)
	}
	for id, value := range bundle.Catalog.QueryValidators {
		if id != value.QueryID {
			return pin, watch.ErrInvalid
		}
		pin.QueryValidators = append(pin.QueryValidators, value)
	}
	for id, value := range bundle.Queries {
		accepted, err := watchAcceptedQueryPin(id, value)
		if err != nil {
			return pin, watch.ErrInvalid
		}
		pin.Queries = append(pin.Queries, accepted)
	}
	pin, _, err := sessioncontext.CanonicalDetectiveDefinition(ctx, pin)
	if err != nil {
		return pin, err
	}
	dependencies := []WatchDependency{}
	for id, value := range bundle.Catalog.Checks {
		dependencies = append(dependencies, WatchDependency{Kind: "check", ID: id, Revision: strconv.FormatInt(value.Version, 10)})
	}
	for id, value := range bundle.Catalog.Validators {
		dependencies = append(dependencies, WatchDependency{Kind: "validator", ID: id, Revision: strconv.FormatInt(value.Version, 10)})
	}
	for id, value := range bundle.Catalog.QueryValidators {
		dependencies = append(dependencies, WatchDependency{Kind: "query-validators", ID: id, Revision: strconv.FormatInt(value.Version, 10)})
	}
	for id, value := range bundle.Queries {
		dependencies = append(dependencies, WatchDependency{Kind: "query", ID: id, Revision: value.Revision})
	}
	sort.Slice(dependencies, func(i, j int) bool {
		a, b := dependencies[i], dependencies[j]
		return a.Kind < b.Kind || a.Kind == b.Kind && a.ID < b.ID
	})
	if !reflect.DeepEqual(dependencies, bundle.Dependencies) {
		return pin, watch.ErrInvalid
	}
	return pin, err
}
func (m watchSourceManifest) validate(ctx context.Context, id string) error {
	decoded, err := hex.DecodeString(m.SourceRevision)
	if m.Version != 1 || (WatchCloudScope{m.Scope.Namespace, m.Scope.Project, m.Scope.Environment}).Validate() != nil || err != nil || len(decoded) != 32 || m.SourceRevision != hex.EncodeToString(decoded) || watchManifestID(m.Scope, m.SourceRevision) != id || m.Bundle.Contract != "watch-execution-bundle/1" || m.Bundle.Scope != m.Scope || m.Bundle.SourceRevision != "" || m.Bundle.BundleDigest != "" || len(m.Bundle.Artifacts) != 0 {
		return watch.ErrInvalid
	}
	for _, query := range m.Bundle.Queries {
		if query.SourcePin != nil {
			return watch.ErrInvalid
		}
	}
	raw, err := json.Marshal(watchSemanticBundle(m.Bundle))
	if err != nil || len(raw) > 256<<10 || watchHashBytes(raw) != m.SourceRevision {
		return watch.ErrInvalid
	}
	_, err = watchManifestDefinition(ctx, m.Bundle)
	return err
}
func watchHashBytes(raw []byte) string {
	// The existing semantic bundle contract uses SHA-256 over exact JSON bytes.
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type watchPreparedManifest struct {
	record record.Record
	doc    *models4datatug.DetectiveDocument
}
type watchManifestWriter struct {
	ctx     context.Context
	tx      dal.ReadTransaction
	scope   WatchCloudScope
	at      time.Time
	pending map[string]watchPreparedManifest
	loaded  map[string]watchPreparedManifest
}

func (w *watchManifestWriter) load(collection, id string) (watchPreparedManifest, error) {
	key := collection + "/" + id
	if value, ok := w.pending[key]; ok {
		return value, nil
	}
	if value, ok := w.loaded[key]; ok {
		return value, nil
	}
	r, doc, err := readDetectiveDocument(w.ctx, w.tx, w.scope.SpaceID, w.scope.ProjectID, collection, id)
	if err != nil {
		return watchPreparedManifest{}, err
	}
	value := watchPreparedManifest{r, doc}
	w.loaded[key] = value
	return value, nil
}
func (w *watchManifestWriter) stage(collection, id string, value any) error {
	stored, err := w.load(collection, id)
	if err != nil {
		return err
	}
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	key := collection + "/" + id
	if _, pending := w.pending[key]; pending || stored.record.Exists() {
		if stored.doc.Revision != 1 || !bytes.Equal(stored.doc.Payload, body) {
			return watch.ErrConflict
		}
		return nil
	}
	if err = prepareDetectiveDocument(stored.doc, w.scope.SpaceID, w.scope.ProjectID, collection, id, 1, value, w.at, time.Time{}); err != nil {
		return err
	}
	w.pending[key] = stored
	return nil
}
func (w *watchManifestWriter) binding(scope watch.Scope, kind, id string, version int64) (watchSourceBinding, bool, error) {
	key := watchBindingID(scope, kind, id, version)
	stored, err := w.load(watchSourceBindings, key)
	if err != nil {
		return watchSourceBinding{}, false, err
	}
	_, pending := w.pending[watchSourceBindings+"/"+key]
	if !pending && !stored.record.Exists() {
		return watchSourceBinding{}, false, nil
	}
	var binding watchSourceBinding
	if apicontract.DecodeStrict(stored.doc.Payload, &binding) != nil || stored.doc.Revision != 1 || binding.Version != 1 || binding.Scope != scope || binding.Kind != kind || binding.ID != id || !detectiveID(binding.ID) || binding.DefinitionVersion != version || version < 1 || binding.Owner == "" || len(binding.Owner) > 256 || strings.TrimSpace(binding.Owner) != binding.Owner || strings.ContainsAny(binding.Owner, "\x00\r\n") || !detectiveID(binding.WatchID) || binding.ManifestID == "" {
		return binding, false, watch.ErrInvalid
	}
	manifest, err := w.load(watchSourceManifests, binding.ManifestID)
	if err != nil {
		return binding, false, err
	}
	_, pending = w.pending[watchSourceManifests+"/"+binding.ManifestID]
	var value watchSourceManifest
	if !pending && !manifest.record.Exists() || manifest.doc.Revision != 1 || apicontract.DecodeStrict(manifest.doc.Payload, &value) != nil || value.Scope != scope || value.validate(w.ctx, binding.ManifestID) != nil {
		return binding, false, watch.ErrInvalid
	}
	switch kind {
	case "definition":
		if binding.Definition == nil || binding.ID != binding.WatchID || !binding.matchesDefinition(*binding.Definition) || binding.Definition.CheckID != value.Bundle.CheckID || binding.Definition.SourceRevision != value.SourceRevision || binding.Definition.CheckVersion != "" && binding.Definition.CheckVersion != value.Bundle.CheckVersion {
			return binding, false, watch.ErrInvalid
		}
	case "run":
		if binding.Definition != nil {
			return binding, false, watch.ErrInvalid
		}
		definition, found, err := w.binding(scope, "definition", binding.WatchID, version)
		if err != nil {
			return binding, false, err
		}
		if !found || definition.ManifestID != binding.ManifestID || definition.Owner != binding.Owner {
			return binding, false, watch.ErrInvalid
		}
	default:
		return binding, false, watch.ErrInvalid
	}
	return binding, true, nil
}

func (s *CloudWatchService) prepareWatchRetainedWrite(ctx context.Context, tx dal.ReadwriteTransaction, scope WatchCloudScope, namespace, project string, changes []watch.CloudRetainedWrite) (watch.CloudRetainedWritePlan, error) {
	if namespace != scope.SpaceID || project != scope.ProjectID {
		return watch.CloudRetainedWritePlan{}, watch.ErrForbidden
	}
	at := s.now().UTC()
	persist, err := prepareWatchProjectReferenceWrite(ctx, tx, datatug.ProjectLifecycleScope{ActorID: "watch-coordinator", Storage: models4datatug.FirestoreStoreID, SpaceID: scope.SpaceID, Project: scope.ProjectID}, at)
	if err != nil {
		return watch.CloudRetainedWritePlan{}, err
	}
	w := watchManifestWriter{ctx: ctx, tx: tx, scope: scope, at: at, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
	// Definitions precede runs, including scheduled runs emitted in this batch.
	for _, change := range changes {
		if change.After == nil || change.After.Collection != watch.CloudDefinitionCollection {
			continue
		}
		var definition watch.Definition
		if apicontract.DecodeStrict(change.After.Payload, &definition) != nil || (WatchCloudScope{definition.Namespace, definition.Project, definition.Environment}).Validate() != nil || definition.Namespace != namespace || definition.Project != project || definition.Environment != change.After.Environment || definition.ID != change.After.WatchID || definition.Owner != change.After.Owner || !detectiveID(definition.ID) || definition.Version < 1 {
			return watch.CloudRetainedWritePlan{}, watch.ErrInvalid
		}
		if err = s.prepareWatchDefinitionManifest(ctx, &w, definition, change.Before); err != nil {
			return watch.CloudRetainedWritePlan{}, err
		}
	}
	for _, change := range changes {
		if change.After == nil || change.After.Collection != watch.CloudRunCollection {
			continue
		}
		if err := prepareWatchRunManifest(&w, namespace, project, *change.After); err != nil {
			return watch.CloudRetainedWritePlan{}, err
		}
	}
	// Include every immutable manifest/binding plus the project generation in
	// the coordinator's existing aggregate write budget before source flushing.
	writeBytes := 1024
	for _, value := range w.pending {
		raw, err := json.Marshal(value.doc)
		if err != nil {
			return watch.CloudRetainedWritePlan{}, err
		}
		writeBytes += len(raw) + len(value.record.Key().String()) + 64
	}
	return watch.CloudRetainedWritePlan{WriteRows: len(w.pending) + 1, WriteBytes: writeBytes, Persist: func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ids := make([]string, 0, len(w.pending))
		for id := range w.pending {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if err := tx.Insert(ctx, w.pending[id].record); err != nil {
				return err
			}
		}
		return persist()
	}}, nil
}

func (s *CloudWatchService) prepareWatchDefinitionManifest(ctx context.Context, w *watchManifestWriter, d watch.Definition, before *watch.CloudRetainedDocument) error {
	if binding, found, err := w.binding(d.Scope, "definition", d.ID, d.Version); err != nil {
		return err
	} else if found {
		return validateWatchDefinitionBinding(w, d, binding)
	}
	if before != nil {
		var prior watch.Definition
		if apicontract.DecodeStrict(before.Payload, &prior) != nil || prior.Scope != d.Scope || prior.ID != d.ID || prior.Owner != d.Owner {
			return watch.ErrInvalid
		}
		if d.SourceRevision == prior.SourceRevision || d.CheckID == "" && d.Lifecycle == "deleted" {
			binding, found, err := w.binding(prior.Scope, "definition", prior.ID, prior.Version)
			if err != nil {
				return err
			}
			if found {
				if !binding.matchesDefinition(prior) {
					return watch.ErrInvalid
				}
				binding.DefinitionVersion = d.Version
				if d.CheckID != "" {
					binding.Definition = &d
				} else {
					copy := *binding.Definition
					copy.Version = d.Version
					binding.Definition = &copy
				}
				return w.stage(watchSourceBindings, watchBindingID(d.Scope, "definition", d.ID, d.Version), binding)
			}
		}
	}
	if d.CheckID == "" || d.SourceRevision == "" {
		return nil
	}
	bundle, err := s.bundleInTx(ctx, w.tx, d)
	// Legacy operational pauses/retention can preserve a now-unavailable source.
	// They remain explicitly unverified; no substitute pin is manufactured.
	if err != nil || bundle.SourceRevision != d.SourceRevision {
		if before == nil {
			if err != nil {
				return err
			}
			return watch.ErrConflict
		}
		return nil
	}
	manifest := watchSourceManifest{1, d.Scope, d.SourceRevision, watchSemanticBundle(bundle)}
	id := watchManifestID(d.Scope, d.SourceRevision)
	if err = manifest.validate(ctx, id); err != nil {
		return err
	}
	if err = w.stage(watchSourceManifests, id, manifest); err != nil {
		return err
	}
	binding := watchSourceBinding{Version: 1, Scope: d.Scope, Kind: "definition", ID: d.ID, WatchID: d.ID, DefinitionVersion: d.Version, Owner: d.Owner, ManifestID: id, Definition: &d}
	return w.stage(watchSourceBindings, watchBindingID(d.Scope, "definition", d.ID, d.Version), binding)
}

func watchAcceptedQueryPin(id string, value WatchBundleQuery) (sessioncontext.DetectiveAcceptedQueryPin, error) {
	var query datatug.QueryDefWithFolderPath
	if apicontract.DecodeStrict(value.JSON, &query) != nil || strictAssetDecode(value.JSON, &query) != nil {
		return sessioncontext.DetectiveAcceptedQueryPin{}, watch.ErrInvalid
	}
	folder, queryID, err := splitDetectiveQueryID(id)
	if err != nil || query.ID != queryID || query.FolderPath != folder && (folder != "~" || query.FolderPath != "") {
		return sessioncontext.DetectiveAcceptedQueryPin{}, watch.ErrInvalid
	}
	if models4datatug.SharedProjectQueryRevision(query) != value.Revision {
		return sessioncontext.DetectiveAcceptedQueryPin{}, watch.ErrInvalid
	}
	if folder == "~" {
		query.FolderPath = ""
	}
	return encodeSessionAcceptedQuery(id, value.Revision, query)
}

func prepareWatchRunManifest(w *watchManifestWriter, namespace, project string, change watch.CloudRetainedDocument) error {
	var run watch.Run
	if apicontract.DecodeStrict(change.Payload, &run) != nil || (WatchCloudScope{run.Namespace, run.Project, run.Environment}).Validate() != nil || run.Namespace != namespace || run.Project != project || run.Environment != change.Environment || run.WatchID != change.WatchID || !detectiveID(run.ID) || !detectiveID(run.WatchID) || run.DefinitionVersion < 1 {
		return watch.ErrInvalid
	}
	if binding, found, err := w.binding(run.Scope, "run", run.ID, run.DefinitionVersion); err != nil {
		return err
	} else if found {
		if binding.WatchID != run.WatchID {
			return watch.ErrInvalid
		}
		return nil
	}
	definition, found, err := w.binding(run.Scope, "definition", run.WatchID, run.DefinitionVersion)
	if err != nil {
		return err
	}
	// A missing legacy pin stays unknown. Current definitions and opaque
	// CheckRunRef values cannot be substituted for its immutable history.
	if !found {
		return nil
	}
	binding := watchSourceBinding{Version: 1, Scope: run.Scope, Kind: "run", ID: run.ID, WatchID: run.WatchID, DefinitionVersion: run.DefinitionVersion, Owner: definition.Owner, ManifestID: definition.ManifestID}
	return w.stage(watchSourceBindings, watchBindingID(run.Scope, "run", run.ID, run.DefinitionVersion), binding)
}

func validateWatchDefinitionBinding(w *watchManifestWriter, d watch.Definition, binding watchSourceBinding) error {
	if !binding.matchesDefinition(d) {
		return watch.ErrInvalid
	}
	stored, err := w.load(watchSourceManifests, binding.ManifestID)
	var manifest watchSourceManifest
	if err != nil || apicontract.DecodeStrict(stored.doc.Payload, &manifest) != nil {
		return watch.ErrInvalid
	}
	if d.CheckID != "" && (manifest.Bundle.CheckID != d.CheckID || manifest.SourceRevision != d.SourceRevision) {
		return watch.ErrConflict
	}
	return nil
}
