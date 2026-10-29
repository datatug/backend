package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-cli/pkg/watchdaemon"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/datatug"
)

func watchManifestTestStore(t *testing.T, f watchAuthorityFixture) *watch.Store {
	t.Helper()
	h, err := f.s.ForUser(context.Background(), "actor", f.scope)
	if err != nil {
		t.Fatal(err)
	}
	return h.(*watchdaemon.Server).Store.(*watch.Store)
}
func readWatchManifestBinding(t *testing.T, f watchAuthorityFixture, kind, id string, version int64) (watchSourceBinding, watchSourceManifest, bool) {
	t.Helper()
	var binding watchSourceBinding
	var manifest watchSourceManifest
	var found bool
	err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		w := watchManifestWriter{ctx: ctx, tx: tx, scope: f.scope, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
		var err error
		binding, found, err = w.binding(f.scope.Scope(), kind, id, version)
		if err != nil || !found {
			return err
		}
		stored, err := w.load(watchSourceManifests, binding.ManifestID)
		if err != nil {
			return err
		}
		return apicontract.DecodeStrict(stored.doc.Payload, &manifest)
	})
	if err != nil {
		t.Fatal(err)
	}
	return binding, manifest, found
}
func retainedWatchRuns(t *testing.T, f watchAuthorityFixture, store *watch.Store) []watch.Run {
	t.Helper()
	out := []watch.Run{}
	err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		inventory, err := store.RetainedProjectInventoryInTransaction(ctx, tx, watch.CloudRetainedInventoryLimits{MaxDocuments: 100, MaxBytes: 1 << 20})
		if err != nil {
			return err
		}
		for _, doc := range inventory.Documents {
			if doc.Collection == watch.CloudRunCollection {
				var run watch.Run
				if err = apicontract.DecodeStrict(doc.Payload, &run); err != nil {
					return err
				}
				out = append(out, run)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestWatchReferenceManifestsKeepVersionedDependenciesAfterWatchEdits(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	store := watchManifestTestStore(t, f)
	actor := watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true, AccountID: "personal-1"}
	d, err := store.PutDefinition(context.Background(), actor, f.definition, "manifest-create", 0)
	if err != nil {
		t.Fatal(err)
	}
	first, original, found := readWatchManifestBinding(t, f, "definition", d.ID, d.Version)
	if !found || original.SourceRevision != d.SourceRevision || len(original.Bundle.Queries) != 1 || original.Bundle.Artifacts != nil {
		t.Fatalf("missing immutable source: %+v %+v", first, original)
	}
	pin, err := watchManifestDefinition(context.Background(), original.Bundle)
	if err != nil || len(pin.Queries) != 1 || pin.Queries[0].QueryID != "shipping/receipt" {
		t.Fatalf("incorrect canonical source identities: %+v %v", pin, err)
	}
	if err = store.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	runs := retainedWatchRuns(t, f, store)
	if len(runs) != 1 {
		t.Fatalf("expected scheduled retained run, got %+v", runs)
	}
	runBinding, _, found := readWatchManifestBinding(t, f, "run", runs[0].ID, runs[0].DefinitionVersion)
	if !found || runBinding.ManifestID != first.ManifestID {
		t.Fatalf("scheduled run has no immutable dependencies: %+v", runBinding)
	}
	// Editing the Watch creates a new version. Old bindings and their full query
	// definitions survive cancellation of the previous version's retained run.
	d.Title = "Updated Watch"
	updated, err := store.PutDefinition(context.Background(), actor, d, "manifest-edit", d.Version)
	if err != nil {
		t.Fatal(err)
	}
	second, _, found := readWatchManifestBinding(t, f, "definition", updated.ID, updated.Version)
	if !found || second.ManifestID != first.ManifestID {
		t.Fatalf("identical source was not shared immutably: %+v", second)
	}
	again, retained, found := readWatchManifestBinding(t, f, "definition", d.ID, d.Version)
	if !found || !reflect.DeepEqual(first, again) || !reflect.DeepEqual(original, retained) {
		t.Fatal("new Watch version changed retained source")
	}
	runs = retainedWatchRuns(t, f, store)
	if len(runs) != 1 || runs[0].State != "cancelled" {
		t.Fatalf("retained canceled run missing: %+v", runs)
	}
	again, _, found = readWatchManifestBinding(t, f, "run", runs[0].ID, runs[0].DefinitionVersion)
	if !found || again.ManifestID != first.ManifestID {
		t.Fatal("cancellation erased old dependencies")
	}
	var query datatug.QueryDefWithFolderPath
	if err = apicontract.DecodeStrict(original.Bundle.Queries["shipping/receipt"].JSON, &query); err != nil {
		t.Fatal(err)
	}
	query.Text = strings.Replace(query.Text, "SELECT", "SELECT 999 AS added,", 1)
	shippingSaveTestQuery(t, f.s.detective, models4datatug.ShippingAction{SpaceID: f.scope.SpaceID, ProjectID: f.scope.ProjectID}, query)
	updated, err = store.PutDefinition(context.Background(), actor, updated, "manifest-new-source", updated.Version)
	if err != nil {
		t.Fatal(err)
	}
	third, latest, found := readWatchManifestBinding(t, f, "definition", updated.ID, updated.Version)
	if !found || third.ManifestID == first.ManifestID || latest.SourceRevision == original.SourceRevision {
		t.Fatal("changed query did not pin a new immutable graph")
	}
	_, retained, found = readWatchManifestBinding(t, f, "definition", d.ID, d.Version)
	if !found || !reflect.DeepEqual(original, retained) {
		t.Fatal("current query definition replaced retained source")
	}
	if err = f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		inventory, err := readRetainedWatchManifests(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
		if err != nil {
			return err
		}
		if len(inventory.Manifests) != 2 || len(inventory.Bindings) != 4 {
			t.Fatalf("bounded inventory lost retained sources: manifests=%d bindings=%d", len(inventory.Manifests), len(inventory.Bindings))
		}
		joined, err := readRetainedWatchSources(ctx, tx, store, f.scope, &projectUsageReadBudget{Documents: 200, Bytes: 2 << 20})
		if err != nil {
			return err
		}
		if len(joined.Manifests.Manifests) != 2 || len(joined.SourcePins) != 5 {
			t.Fatalf("raw rows did not join all retained source versions: pins=%d manifests=%d", len(joined.SourcePins), len(joined.Manifests.Manifests))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWatchReferenceManifestFailuresRollBackSourceBindingsAndGeneration(t *testing.T) {
	for _, collection := range []string{watchSourceManifests, watchSourceBindings, projectLifecycleCollection} {
		t.Run(collection, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			beforeRecord, before := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, projectLifecycleCollection, "control")
			if err := f.s.db.Get(context.Background(), beforeRecord); err != nil && !record.IsNotFound(err) {
				t.Fatal(err)
			}
			var source WatchExecutionBundle
			if err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				var err error
				source, err = f.s.bundleInTx(ctx, tx, f.definition)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			fault := &watchAuthorityFault{kind: "insert", table: collection, at: 1, err: errWatchAuthority}
			if collection == projectLifecycleCollection {
				fault.kind = "set"
			}
			original := f.s.db
			f.s.db = watchAuthorityFaultDB{DB: original, fault: fault}
			store := watchManifestTestStore(t, f)
			_, err := store.PutDefinition(context.Background(), watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "manifest-fault", 0)
			if !fault.triggered || !errors.Is(err, errWatchAuthority) {
				t.Fatalf("fault not propagated: %+v %v", fault, err)
			}
			f.s.db = original
			clean := watchManifestTestStore(t, f)
			if _, err = clean.GetDefinition(context.Background(), watch.Actor{ID: "actor", Scope: f.scope.Scope()}, f.definition.ID); !errors.Is(err, watch.ErrNotFound) {
				t.Fatalf("failed source write persisted: %v", err)
			}
			if _, _, found := readWatchManifestBinding(t, f, "definition", f.definition.ID, 1); found {
				t.Fatal("failed binding persisted")
			}
			manifestRecord, _ := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, watchSourceManifests, watchManifestID(f.scope.Scope(), source.SourceRevision))
			if err = original.Get(context.Background(), manifestRecord); !record.IsNotFound(err) {
				t.Fatalf("failed transaction retained orphan manifest: %v", err)
			}
			afterRecord, after := models4datatug.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, projectLifecycleCollection, "control")
			err = original.Get(context.Background(), afterRecord)
			if beforeRecord.Exists() && (err != nil || !reflect.DeepEqual(before, after)) || !beforeRecord.Exists() && !record.IsNotFound(err) {
				t.Fatalf("failed transaction changed generation: %v", err)
			}
		})
	}
}

func TestWatchReferenceManifestRejectsChangedQueryAndScope(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	store := watchManifestTestStore(t, f)
	d, err := store.PutDefinition(context.Background(), watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "manifest-validation", 0)
	if err != nil {
		t.Fatal(err)
	}
	binding, original, _ := readWatchManifestBinding(t, f, "definition", d.ID, d.Version)
	for _, mode := range []string{"query", "scope", "digest", "runtime artifacts"} {
		t.Run(mode, func(t *testing.T) {
			body, _ := json.Marshal(original)
			var changed watchSourceManifest
			if err := apicontract.DecodeStrict(body, &changed); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "query":
				for id, value := range changed.Bundle.Queries {
					value.JSON = []byte(strings.Replace(string(value.JSON), "SELECT", "SELECT 999,", 1))
					changed.Bundle.Queries[id] = value
				}
			case "scope":
				changed.Scope.Project = "foreign"
			case "digest":
				changed.SourceRevision = strings.Repeat("a", 64)
			case "runtime artifacts":
				changed.Bundle.Artifacts = map[string][]byte{"rows": []byte("private result")}
			}
			if err := changed.validate(context.Background(), binding.ManifestID); err == nil {
				t.Fatal("changed immutable manifest accepted")
			}
		})
	}
}

func TestWatchReferenceBindingsRejectValidSameScopeManifestRedirection(t *testing.T) {
	for _, mode := range []string{"definition manifest", "definition owner", "definition watch", "run manifest", "run owner", "run watch"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			store := watchManifestTestStore(t, f)
			actor := watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}
			d, err := store.PutDefinition(context.Background(), actor, f.definition, "manifest-redirect", 0)
			if err != nil {
				t.Fatal(err)
			}
			_, manifest, _ := readWatchManifestBinding(t, f, "definition", d.ID, d.Version)
			if err = store.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			runs := retainedWatchRuns(t, f, store)
			if len(runs) != 1 {
				t.Fatal(runs)
			}
			// A second valid immutable source has a different canonical query.
			var query datatug.QueryDefWithFolderPath
			if err = apicontract.DecodeStrict(manifest.Bundle.Queries["shipping/receipt"].JSON, &query); err != nil {
				t.Fatal(err)
			}
			query.ID = "alternate"
			raw, _ := json.Marshal(query)
			value := manifest.Bundle.Queries["shipping/receipt"]
			value.JSON, value.Revision = raw, models4datatug.SharedProjectQueryRevision(query)
			manifest.Bundle.Queries = map[string]WatchBundleQuery{"shipping/alternate": value}
			check := manifest.Bundle.Catalog.Checks[manifest.Bundle.CheckID]
			check.Steps[0].QueryID = "shipping/alternate"
			manifest.Bundle.Catalog.Checks[manifest.Bundle.CheckID] = check
			for i := range manifest.Bundle.Dependencies {
				if manifest.Bundle.Dependencies[i].Kind == "query" {
					manifest.Bundle.Dependencies[i].ID = "shipping/alternate"
					manifest.Bundle.Dependencies[i].Revision = value.Revision
				}
			}
			body, _ := json.Marshal(watchSemanticBundle(manifest.Bundle))
			manifest.SourceRevision = watchHashBytes(body)
			alternateID := watchManifestID(manifest.Scope, manifest.SourceRevision)
			if err = manifest.validate(context.Background(), alternateID); err != nil {
				t.Fatalf("alternate source must be valid: %v", err)
			}
			kind, id, version := "definition", d.ID, d.Version
			if strings.HasPrefix(mode, "run") {
				kind, id, version = "run", runs[0].ID, runs[0].DefinitionVersion
			}
			bindingID := watchBindingID(f.scope.Scope(), kind, id, version)
			err = f.s.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				w := watchManifestWriter{ctx: ctx, tx: tx, scope: f.scope, at: f.s.now().UTC(), pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
				if err := w.stage(watchSourceManifests, alternateID, manifest); err != nil {
					return err
				}
				r, doc, err := readDetectiveDocument(ctx, tx, f.scope.SpaceID, f.scope.ProjectID, watchSourceBindings, bindingID)
				if err != nil {
					return err
				}
				var binding watchSourceBinding
				if err = apicontract.DecodeStrict(doc.Payload, &binding); err != nil {
					return err
				}
				switch {
				case strings.HasSuffix(mode, "manifest"):
					binding.ManifestID = alternateID
				case strings.HasSuffix(mode, "owner"):
					binding.Owner = "wrong-owner"
				case strings.HasSuffix(mode, "watch"):
					binding.WatchID = "other-watch"
				}
				doc.Payload, _ = json.Marshal(binding)
				for _, value := range w.pending {
					if err = tx.Insert(ctx, value.record); err != nil {
						return err
					}
				}
				return tx.Set(ctx, r)
			})
			if err != nil {
				t.Fatal(err)
			}
			err = f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				inventory, err := readRetainedWatchManifests(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
				if err != nil && (inventory.Manifests != nil || inventory.Bindings != nil) {
					t.Fatal("broken binding returned partial source inventory")
				}
				return err
			})
			if err == nil {
				t.Fatal("corrupt binding redirected an authoritative graph")
			}
			if kind == "definition" {
				d.Title = "Try copying corrupt source"
				if _, err = store.PutDefinition(context.Background(), actor, d, "corrupt-reuse", d.Version); err == nil {
					t.Fatal("corrupt binding propagated to a new Watch version")
				}
			}
		})
	}
}
