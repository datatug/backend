package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
	core "github.com/datatug/datatug-core/pkg/detective"
)

func cloneWatchReferenceBundle(t *testing.T, value WatchExecutionBundle) WatchExecutionBundle {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var out WatchExecutionBundle
	if err = apicontract.DecodeStrict(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func watchReferenceBundle(t *testing.T, f watchAuthorityFixture) WatchExecutionBundle {
	t.Helper()
	var bundle WatchExecutionBundle
	if err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		bundle, err = f.s.bundleInTx(ctx, tx, f.definition)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return bundle
}
func watchReferenceDependencies(b *WatchExecutionBundle) {
	b.Dependencies = nil
	for id, v := range b.Catalog.Checks {
		b.Dependencies = append(b.Dependencies, WatchDependency{Kind: "check", ID: id, Revision: fmt.Sprint(v.Version)})
	}
	for id, v := range b.Catalog.Validators {
		b.Dependencies = append(b.Dependencies, WatchDependency{Kind: "validator", ID: id, Revision: fmt.Sprint(v.Version)})
	}
	for id, v := range b.Catalog.QueryValidators {
		b.Dependencies = append(b.Dependencies, WatchDependency{Kind: "query-validators", ID: id, Revision: fmt.Sprint(v.Version)})
	}
	for id, v := range b.Queries {
		b.Dependencies = append(b.Dependencies, WatchDependency{Kind: "query", ID: id, Revision: v.Revision})
	}
	sort.Slice(b.Dependencies, func(i, j int) bool {
		a, c := b.Dependencies[i], b.Dependencies[j]
		return a.Kind < c.Kind || a.Kind == c.Kind && a.ID < c.ID
	})
}
func TestWatchReferenceManifestNativePinValidatesEveryOwningIdentity(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	original := watchReferenceBundle(t, f)
	for _, mode := range []string{"valid", "missing check", "check map identity", "validator map identity", "local validator identity", "query JSON", "query identity", "query revision", "invalid definition", "dependency list", "root query alias", "transitive validators", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			b := cloneWatchReferenceBundle(t, original)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch mode {
			case "missing check":
				delete(b.Catalog.Checks, b.CheckID)
			case "check map identity":
				v := b.Catalog.Checks[b.CheckID]
				v.ID = "other"
				b.Catalog.Checks[b.CheckID] = v
			case "validator map identity":
				b.Catalog.Validators["wrong"] = core.PublishedValidator{ID: "other"}
			case "local validator identity":
				b.Catalog.QueryValidators["wrong"] = core.QueryValidators{QueryID: "other"}
			case "query JSON":
				for id, q := range b.Queries {
					q.JSON = []byte(`{"unknown":true}`)
					b.Queries[id] = q
				}
			case "query identity":
				for id, q := range b.Queries {
					var v datatug.QueryDefWithFolderPath
					if apicontract.DecodeStrict(q.JSON, &v) != nil {
						t.Fatal("fixture query")
					}
					v.ID = "other"
					q.JSON, _ = json.Marshal(v)
					b.Queries[id] = q
				}
			case "query revision":
				for id, q := range b.Queries {
					q.Revision = "changed"
					b.Queries[id] = q
				}
			case "invalid definition":
				v := b.Catalog.Checks[b.CheckID]
				v.Steps = nil
				b.Catalog.Checks[b.CheckID] = v
			case "dependency list":
				b.Dependencies = nil
			case "canceled":
				cancel()
			case "root query alias":
				for id, q := range b.Queries {
					var v datatug.QueryDefWithFolderPath
					_ = apicontract.DecodeStrict(q.JSON, &v)
					v.ID = "root"
					v.FolderPath = "~"
					q.JSON, _ = json.Marshal(v)
					q.Revision = m.SharedProjectQueryRevision(v)
					delete(b.Queries, id)
					b.Queries["root"] = q
					for checkID, check := range b.Catalog.Checks {
						for i := range check.Steps {
							if check.Steps[i].QueryID == id {
								check.Steps[i].QueryID = "root"
							}
						}
						b.Catalog.Checks[checkID] = check
					}
				}
				watchReferenceDependencies(&b)
			case "transitive validators":
				check := b.Catalog.Checks[b.CheckID]
				id := check.Steps[0].QueryID
				dependency := core.Check{ID: "dependency", Title: "Dependency", Version: 1, UpdatedAt: sharedTestTime, UpdatedBy: "actor", Steps: []core.Step{{ID: "query", Kind: "query", QueryID: id}}}
				b.Catalog.Checks[dependency.ID] = dependency
				check.Steps = append(check.Steps, core.Step{ID: "dependency", Kind: "check", CheckID: dependency.ID})
				check.Steps[0].Validators = append(check.Steps[0].Validators, core.Validator{ID: "use-promoted", ValidatorID: "promoted", Scope: "row", Severity: "error"})
				b.Catalog.Checks[b.CheckID] = check
				b.Catalog.Validators["promoted"] = core.PublishedValidator{ID: "promoted", Title: "Invoice present", Version: 1, Validator: core.Validator{ID: "present", Scope: "row", Kind: "non-null", Field: "invoice_id", Severity: "error"}}
				b.Catalog.QueryValidators[id] = core.QueryValidators{QueryID: id, Version: 1, Validators: []core.Validator{{ID: "local-present", Scope: "row", Kind: "non-null", Field: "invoice_id", Severity: "error"}}}
				watchReferenceDependencies(&b)
			}
			pin, err := watchManifestDefinition(ctx, b)
			valid := mode == "valid" || mode == "root query alias" || mode == "transitive validators"
			if (err == nil) != valid {
				t.Fatal("native pin identity validation mismatch", mode, err)
			}
			if valid && len(pin.Queries) != len(b.Queries) {
				t.Fatal("native pin dropped immutable queries")
			}
		})
	}
	manifest := watchSourceManifest{Version: 1, Scope: original.Scope, SourceRevision: original.SourceRevision, Bundle: watchSemanticBundle(original)}
	for id, q := range manifest.Bundle.Queries {
		q.SourcePin = &m.ShippingSourcePin{}
		manifest.Bundle.Queries[id] = q
	}
	if err := manifest.validate(context.Background(), watchManifestID(manifest.Scope, manifest.SourceRevision)); err == nil {
		t.Fatal("runtime source pin admitted to immutable semantic manifest")
	}
}
func TestWatchReferenceStagingIsImmutableAndFailureAtomic(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	for _, mode := range []string{"source read", "unencodable payload", "invalid time", "conflicting restage", "same restage"} {
		t.Run(mode, func(t *testing.T) {
			if err := f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				var read dal.ReadTransaction = tx
				if mode == "source read" {
					read = hostedInventoryFaultTx{ReadTransaction: tx, collection: watchSourceManifests, get: true}
				}
				w := watchManifestWriter{ctx: ctx, tx: read, scope: f.scope, at: sharedTestTime, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
				value := any(map[string]any{"immutable": "source"})
				if mode == "unencodable payload" {
					value = make(chan int)
				}
				if mode == "invalid time" {
					w.at = time.Time{}
				}
				err := w.stage(watchSourceManifests, "boundary-pin", value)
				if mode == "same restage" || mode == "conflicting restage" {
					if err != nil {
						t.Fatal(err)
					}
					if mode == "conflicting restage" {
						value = map[string]any{"immutable": "different"}
					}
					err = w.stage(watchSourceManifests, "boundary-pin", value)
				}
				if mode == "same restage" {
					if err != nil || len(w.pending) != 1 {
						t.Fatal("identical source retry expanded pending writes", err)
					}
				} else if err == nil {
					t.Fatal("invalid immutable staging succeeded", mode)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestWatchReferenceBindingsRejectMissingCorruptAndUnsupportedSources(t *testing.T) {
	for _, mode := range []string{"binding read", "manifest read", "malformed binding", "malformed manifest", "definition missing", "run with definition", "missing parent definition", "unsupported kind"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			store := watchManifestTestStore(t, f)
			d, err := store.PutDefinition(context.Background(), watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "boundary-definition", 0)
			if err != nil {
				t.Fatal(err)
			}
			binding, _, _ := readWatchManifestBinding(t, f, "definition", d.ID, d.Version)
			kind, id := "definition", d.ID
			if mode == "run with definition" || mode == "missing parent definition" {
				kind, id = "run", "boundary-run"
				binding.Kind, binding.ID = kind, id
				if mode == "missing parent definition" {
					binding.Definition = nil
				}
			}
			if mode == "unsupported kind" {
				kind = "future"
				binding.Kind = kind
			}
			if mode == "definition missing" {
				binding.Definition = nil
			}
			if err = f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				r, doc := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, watchSourceBindings, watchBindingID(d.Scope, kind, id, d.Version))
				if e := prepareDetectiveDocument(doc, f.scope.SpaceID, f.scope.ProjectID, watchSourceBindings, r.Key().ID.(string), 1, binding, sharedTestTime, time.Time{}); e != nil {
					return e
				}
				if mode == "malformed binding" {
					doc.Payload = []byte(`{"unknown":true}`)
				}
				var deleteKey *record.Key
				if mode == "missing parent definition" {
					deleteKey = m.NewDetectiveDocumentKey(f.scope.SpaceID, f.scope.ProjectID, watchSourceBindings, watchBindingID(d.Scope, "definition", d.ID, d.Version))
				}
				var manifest record.Record
				if mode == "malformed manifest" {
					mr, md, e := readDetectiveDocument(context.Background(), tx, f.scope.SpaceID, f.scope.ProjectID, watchSourceManifests, binding.ManifestID)
					if e != nil {
						return e
					}
					md.Payload = []byte(`{"unknown":true}`)
					manifest = mr
				}
				if e := tx.Set(context.Background(), r); e != nil {
					return e
				}
				if manifest != nil {
					if e := tx.Set(context.Background(), manifest); e != nil {
						return e
					}
				}
				if deleteKey != nil {
					return tx.Delete(context.Background(), deleteKey)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			err = f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				var read = tx
				if mode == "binding read" {
					read = hostedInventoryFaultTx{ReadTransaction: tx, collection: watchSourceBindings, get: true}
				}
				if mode == "manifest read" {
					read = hostedInventoryFaultTx{ReadTransaction: tx, collection: watchSourceManifests, get: true}
				}
				w := watchManifestWriter{ctx: ctx, tx: read, scope: f.scope, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
				_, found, e := w.binding(d.Scope, kind, id, d.Version)
				if e == nil || found {
					t.Fatal("unproven source binding accepted", mode, found, e)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWatchReferenceDefinitionReusePreservesPinsAndRejectsLegacySubstitution(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	store := watchManifestTestStore(t, f)
	d, err := store.PutDefinition(context.Background(), watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "reuse-boundary", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"same immutable version", "changed immutable version", "binding read failure", "malformed prior", "mismatched prior", "deleted identity keeps source", "legacy without source", "legacy unavailable source", "new unavailable source", "new source revision mismatch"} {
		t.Run(mode, func(t *testing.T) {
			if err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				current := d
				var prior *watch.CloudRetainedDocument
				var read = tx
				if mode == "binding read failure" {
					read = hostedInventoryFaultTx{ReadTransaction: tx, collection: watchSourceBindings, get: true}
				}
				switch mode {
				case "changed immutable version":
					current.CheckVersion = "999"
				case "malformed prior":
					current.Version++
					prior = &watch.CloudRetainedDocument{Payload: []byte(`{"unknown":true}`)}
				case "mismatched prior":
					current.Version++
					old := d
					old.CheckVersion = "999"
					body, _ := json.Marshal(old)
					prior = &watch.CloudRetainedDocument{Payload: body}
				case "deleted identity keeps source":
					current.Version++
					current.CheckID = ""
					current.Lifecycle = "deleted"
					body, _ := json.Marshal(d)
					prior = &watch.CloudRetainedDocument{Payload: body}
				case "legacy without source":
					current.ID = "legacy"
					current.CheckID = ""
					current.SourceRevision = ""
				case "legacy unavailable source":
					current.Version++
					current.CheckID = "missing"
					current.SourceRevision = "different"
					body, _ := json.Marshal(d)
					prior = &watch.CloudRetainedDocument{Payload: body}
				case "new unavailable source":
					current.ID = "new-missing"
					current.CheckID = "missing"
				case "new source revision mismatch":
					current.ID = "new-mismatch"
					current.SourceRevision = "different"
				}
				w := watchManifestWriter{ctx: ctx, tx: read, scope: f.scope, at: sharedTestTime, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
				e := f.s.prepareWatchDefinitionManifest(ctx, &w, current, prior)
				valid := mode == "same immutable version" || mode == "deleted identity keeps source" || mode == "legacy without source" || mode == "legacy unavailable source"
				if (e == nil) != valid {
					t.Fatal("definition reuse source proof mismatch", mode, e)
				}
				if mode == "deleted identity keeps source" {
					var retained watchSourceBinding
					for _, row := range w.pending {
						if apicontract.DecodeStrict(row.doc.Payload, &retained) != nil {
							t.Fatal("pending binding invalid")
						}
					}
					if retained.Definition == nil || retained.Definition.CheckID != d.CheckID || retained.Definition.Version != current.Version {
						t.Fatal("identity-only Watch tombstone erased full source pin", retained)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	// This exception belongs only to a deleted Watch's retained complete source
	// binding. An empty live/paused definition cannot claim that old dependency.
	binding, _, _ := readWatchManifestBinding(t, f, "definition", d.ID, d.Version)
	empty := d
	empty.CheckID = ""
	empty.Lifecycle = "paused"
	if binding.matchesDefinition(empty) {
		t.Fatal("non-deleted source-free Watch reused dependencies")
	}
}

type watchReferenceFaultWrite struct {
	dal.ReadwriteTransaction
	fault *watchAuthorityFault
}

func (tx watchReferenceFaultWrite) Get(ctx context.Context, r record.Record) error {
	if err := tx.fault.hit("get", r.Key().Collection()); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}
func (tx watchReferenceFaultWrite) GetMulti(ctx context.Context, rows []record.Record) error {
	for _, row := range rows {
		if err := tx.fault.hit("get", row.Key().Collection()); err != nil {
			return err
		}
	}
	return tx.ReadwriteTransaction.GetMulti(ctx, rows)
}
func (tx watchReferenceFaultWrite) Insert(ctx context.Context, r record.Record, o ...dal.InsertOption) error {
	if err := tx.fault.hit("insert", r.Key().Collection()); err != nil {
		return err
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, o...)
}
func TestWatchReferenceRetainedBatchRejectsInvalidRowsAndStorageFailures(t *testing.T) {
	for _, mode := range []string{"foreign namespace", "generation read", "invalid definition", "invalid run", "run binding read", "parent definition read", "legacy run", "pending timestamp", "cancel persist", "insert persist"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			bundle := watchReferenceBundle(t, f)
			d := f.definition
			d.Version = 1
			d.SourceRevision = bundle.SourceRevision
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var wanted error
			err := f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				scope := f.scope
				namespace := scope.SpaceID
				var write = tx
				changes := []watch.CloudRetainedWrite{}
				defBody, _ := json.Marshal(d)
				defDoc := &watch.CloudRetainedDocument{Collection: watch.CloudDefinitionCollection, Environment: d.Environment, WatchID: d.ID, Owner: d.Owner, Payload: defBody}
				run := watch.Run{Scope: d.Scope, ID: "legacy-run", WatchID: d.ID, DefinitionVersion: 1}
				runBody, _ := json.Marshal(run)
				runDoc := &watch.CloudRetainedDocument{Collection: watch.CloudRunCollection, Environment: run.Environment, WatchID: run.WatchID, Owner: d.Owner, Payload: runBody}
				switch mode {
				case "foreign namespace":
					namespace = "foreign"
				case "generation read":
					write = watchReferenceFaultWrite{tx, &watchAuthorityFault{kind: "get", table: projectLifecycleCollection, at: 1, err: errWatchAuthority}}
				case "invalid definition":
					defDoc.Payload = []byte(`{"unknown":true}`)
					changes = append(changes, watch.CloudRetainedWrite{After: defDoc})
				case "invalid run":
					runDoc.Payload = []byte(`{"unknown":true}`)
					changes = append(changes, watch.CloudRetainedWrite{After: runDoc})
				case "run binding read":
					write = watchReferenceFaultWrite{tx, &watchAuthorityFault{kind: "get", table: watchSourceBindings, at: 1, err: errWatchAuthority}}
					changes = append(changes, watch.CloudRetainedWrite{After: runDoc})
				case "parent definition read":
					write = watchReferenceFaultWrite{tx, &watchAuthorityFault{kind: "get", table: watchSourceBindings, at: 2, err: errWatchAuthority}}
					changes = append(changes, watch.CloudRetainedWrite{After: runDoc})
				case "legacy run":
					changes = append(changes, watch.CloudRetainedWrite{After: runDoc})
				case "pending timestamp":
					f.s.now = func() time.Time { return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }
					changes = append(changes, watch.CloudRetainedWrite{After: defDoc})
				case "cancel persist":
					changes = append(changes, watch.CloudRetainedWrite{After: defDoc})
				case "insert persist":
					write = watchReferenceFaultWrite{tx, &watchAuthorityFault{kind: "insert", table: watchSourceManifests, at: 1, err: errWatchAuthority}}
					changes = append(changes, watch.CloudRetainedWrite{After: defDoc})
				}
				plan, e := f.s.prepareWatchRetainedWrite(ctx, write, scope, namespace, scope.ProjectID, changes)
				if mode == "legacy run" {
					if e != nil || plan.Persist == nil {
						t.Fatal("legacy source-preserving run could not stay explicitly unknown", e)
					}
					return nil
				}
				if mode == "cancel persist" {
					if e != nil {
						t.Fatal(e)
					}
					cancel()
					e = plan.Persist()
				}
				if mode == "insert persist" {
					if e != nil {
						t.Fatal(e)
					}
					e = plan.Persist()
					wanted = e
					return e
				}
				if e == nil {
					t.Fatal("invalid retained batch accepted", mode)
				}
				return nil
			})
			if mode == "insert persist" {
				if !errors.Is(err, errWatchAuthority) || !errors.Is(wanted, errWatchAuthority) {
					t.Fatal("manifest write failure did not roll back", err, wanted)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}
