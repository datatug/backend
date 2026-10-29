package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchExistingRunPinRejectsChangedWatchAndParentReadFailure(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	store := watchManifestTestStore(t, f)
	if _, err := store.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "run-join-boundary", 0); err != nil {
		t.Fatal(err)
	}
	if err := store.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	run := retainedWatchRuns(t, f, store)[0]
	for _, mode := range []string{"different watch", "parent read"} {
		t.Run(mode, func(t *testing.T) {
			if err := f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, real dal.ReadwriteTransaction) error {
				current := run
				var tx dal.ReadwriteTransaction = real
				if mode == "different watch" {
					current.WatchID = "different"
				} else {
					tx = watchReferenceFaultWrite{real, &watchAuthorityFault{kind: "get", table: watchSourceBindings, at: 2, err: errWatchAuthority}}
				}
				body, _ := json.Marshal(current)
				change := watch.CloudRetainedWrite{After: &watch.CloudRetainedDocument{Collection: watch.CloudRunCollection, Environment: current.Environment, WatchID: current.WatchID, Payload: body}}
				if plan, err := f.s.prepareWatchRetainedWrite(ctx, tx, f.scope, f.scope.SpaceID, f.scope.ProjectID, []watch.CloudRetainedWrite{change}); err == nil || plan.Persist != nil {
					t.Fatal("changed/unknown immutable run join acquired writes", plan, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
func TestWatchNewDefinitionPinRejectsManifestReadAndFinalValidationCancellation(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	bundle := watchReferenceBundle(t, f)
	d := f.definition
	d.ID = "new-manifest-boundary"
	d.Version = 1
	d.SourceRevision = bundle.SourceRevision
	if err := f.s.db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		writer := func(ctx context.Context, read dal.ReadTransaction) *watchManifestWriter {
			return &watchManifestWriter{ctx: ctx, tx: read, scope: f.scope, at: sharedTestTime, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
		}
		fault := hostedInventoryFaultTx{ReadTransaction: tx, collection: watchSourceManifests, get: true}
		if err := f.s.prepareWatchDefinitionManifest(ctx, writer(ctx, fault), d, nil); err == nil {
			t.Fatal("manifest read failure manufactured immutable pin")
		}
		probe := &hostedFinalCancelContext{Context: ctx}
		if err := f.s.prepareWatchDefinitionManifest(probe, writer(probe, tx), d, nil); err != nil {
			return err
		}
		cancelled, cancel := context.WithCancel(ctx)
		defer cancel()
		last := &hostedFinalCancelContext{Context: cancelled, at: probe.checks, cancel: cancel}
		if err := f.s.prepareWatchDefinitionManifest(last, writer(last, tx), d, nil); err == nil {
			t.Fatal("canceled canonical pin validation accepted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWatchCachedDefinitionBindingBoundaryRetainsAllDefensiveChecks(t *testing.T) {
	f := newWatchAuthorityFixture(t)
	ctx := context.Background()
	store := watchManifestTestStore(t, f)
	d, err := store.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true}, f.definition, "cached-boundary", 0)
	if err != nil {
		t.Fatal(err)
	}
	binding, manifest, found := readWatchManifestBinding(t, f, "definition", d.ID, d.Version)
	if !found {
		t.Fatal("fixture binding absent")
	}
	for _, mode := range []string{"binding mismatch", "manifest read", "manifest schema", "manifest identity"} {
		t.Run(mode, func(t *testing.T) {
			if err := f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, real dal.ReadTransaction) error {
				w := watchManifestWriter{ctx: ctx, tx: real, scope: f.scope, at: sharedTestTime, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
				current := d
				if mode == "binding mismatch" {
					current.Title = d.Title
					current.CheckID = "other"
				}
				if mode == "manifest read" {
					w.tx = hostedInventoryFaultTx{ReadTransaction: real, collection: watchSourceManifests, get: true}
				}
				if mode == "manifest schema" || mode == "manifest identity" {
					copied := manifest
					body := []byte(`{"future":true}`)
					if mode == "manifest identity" {
						copied.Bundle.CheckID = "other"
						body, _ = json.Marshal(copied)
					}
					r, doc := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, watchSourceManifests, binding.ManifestID)
					doc.Payload = body
					w.loaded[watchSourceManifests+"/"+binding.ManifestID] = watchPreparedManifest{r, doc}
				}
				if err := validateWatchDefinitionBinding(&w, current, binding); err == nil {
					t.Fatal("invalid cached typed binding accepted", mode)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	if err := f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		w := watchManifestWriter{ctx: ctx, tx: tx, scope: f.scope, pending: map[string]watchPreparedManifest{}, loaded: map[string]watchPreparedManifest{}}
		run := watch.Run{Scope: d.Scope, ID: "unstaged-run", WatchID: d.ID, DefinitionVersion: d.Version}
		body, _ := json.Marshal(run)
		if err := prepareWatchRunManifest(&w, f.scope.SpaceID, f.scope.ProjectID, watch.CloudRetainedDocument{Collection: watch.CloudRunCollection, Environment: d.Environment, WatchID: d.ID, Payload: body}); err == nil {
			t.Fatal("invalid staging clock error was discarded")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
