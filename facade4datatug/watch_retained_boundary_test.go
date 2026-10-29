package facade4datatug

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchRetainedSourceRejectsTypedHistoryAndCrossVersionAmbiguity(t *testing.T) {
	for _, mode := range []string{"invalid input", "future run state", "run version", "event check", "missing event", "missing current definition", "changed current source", "duplicate run version", "loop cancellation", "final cancellation"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			ctx := context.Background()
			store := watchManifestTestStore(t, f)
			actor := watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true, AccountID: "personal-1"}
			f.definition.InitialObservation = "notify"
			definition, err := store.PutDefinition(ctx, actor, f.definition, "retained-boundary", 0)
			if err != nil {
				t.Fatal(err)
			}
			enrollment, err := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "boundary-runner", SourceIDs: f.sourceIDs})
			if err != nil {
				t.Fatal(err)
			}
			server, runner, err := f.s.ForRunner(ctx, enrollment.Token, f.scope)
			if err != nil {
				t.Fatal(err)
			}
			runnerStore := server.Store.(*watch.Store)
			if err = runnerStore.RegisterRunner(ctx, runner); err != nil {
				t.Fatal(err)
			}
			if err = store.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			claim, err := runnerStore.ClaimDue(ctx, runner)
			if err != nil || claim == nil {
				t.Fatal("fixture claim", claim, err)
			}
			run, err := runnerStore.FinishRun(ctx, runner, watch.Completion{ClaimID: claim.RunID, RunID: claim.RunID, Fence: claim.Fence, ExecutionStatus: "completed", Outcome: "pass", SourceFingerprint: "fingerprint", SourceRevision: claim.Definition.SourceRevision})
			if err != nil || run.EventID == "" {
				t.Fatal("fixture event", run, err)
			}
			if mode == "duplicate run version" {
				definition.Title = "Updated same source"
				updated, e := store.PutDefinition(ctx, actor, definition, "definition-v2", definition.Version)
				if e != nil {
					t.Fatal(e)
				}
				if e = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					inventory, e := readRetainedWatchManifests(ctx, tx, f.scope, &projectUsageReadBudget{Documents: 100, Bytes: 1 << 20})
					if e != nil {
						return e
					}
					var binding watchSourceBinding
					for _, v := range inventory.Bindings {
						if v.Kind == "run" && v.ID == run.ID {
							binding = v
							break
						}
					}
					binding.DefinitionVersion = updated.Version
					id := watchBindingID(binding.Scope, "run", binding.ID, updated.Version)
					r, doc := m.NewDetectiveDocumentRecord(f.scope.SpaceID, f.scope.ProjectID, watchSourceBindings, id)
					if e = prepareDetectiveDocument(doc, f.scope.SpaceID, f.scope.ProjectID, watchSourceBindings, id, 1, binding, f.s.now().UTC(), time.Time{}); e != nil {
						return e
					}
					return tx.Set(ctx, r)
				}); e != nil {
					t.Fatal(e)
				}
			}
			if mode != "invalid input" && mode != "duplicate run version" && mode != "loop cancellation" && mode != "final cancellation" {
				if err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					inventory, e := store.RetainedProjectInventoryInTransaction(ctx, tx, watch.CloudRetainedInventoryLimits{MaxDocuments: 1000, MaxBytes: 4 << 20})
					if e != nil {
						return e
					}
					coordinator := record.NewKeyWithParentAndID(watchStorageRoot(f.scope), "watchCoordinators", watchHash([]string{f.scope.SpaceID}))
					changed := false
					for _, document := range inventory.Documents {
						target := mode == "future run state" && document.Collection == watch.CloudRunCollection || mode == "run version" && document.Collection == watch.CloudRunCollection || (mode == "event check" || mode == "missing event") && document.Collection == "dt_watch_events" || (mode == "missing current definition" || mode == "changed current source") && document.Collection == watch.CloudDefinitionCollection
						if !target {
							continue
						}
						changed = true
						key := record.NewKeyWithParentAndID(coordinator, document.Collection, document.ID)
						if mode == "missing event" || mode == "missing current definition" {
							if e = tx.Delete(ctx, key); e != nil {
								return e
							}
							continue
						}
						var body map[string]any
						if e = json.Unmarshal(document.Payload, &body); e != nil {
							return e
						}
						switch mode {
						case "future run state":
							body["state"] = "future"
						case "run version":
							body["definitionVersion"] = 99
						case "event check":
							body["checkId"] = "different"
						case "changed current source":
							body["sourceRevision"] = watchHash("different")
						}
						payload, e := json.Marshal(body)
						if e != nil {
							return e
						}
						row := map[string]any{"namespace": f.scope.SpaceID, "project": f.scope.ProjectID, "environment": document.Environment, "owner": document.Owner, "watch": document.WatchID, "payload": string(payload)}
						if e = tx.Set(ctx, record.NewRecordWithData(key, row)); e != nil {
							return e
						}
					}
					if !changed {
						t.Fatal("typed fixture lacks requested source", mode)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				selectedStore := store
				if mode == "invalid input" {
					selectedStore = nil
				}
				if mode == "loop cancellation" || mode == "final cancellation" {
					probe := &hostedFinalCancelContext{Context: ctx}
					if _, e := readRetainedWatchSources(probe, tx, store, f.scope, &projectUsageReadBudget{Documents: 1000, Bytes: 4 << 20}); e != nil {
						return e
					}
					at := probe.checks
					if mode == "loop cancellation" {
						at--
					}
					cancelled, cancel := context.WithCancel(ctx)
					defer cancel()
					ctx = &hostedFinalCancelContext{Context: cancelled, at: at, cancel: cancel}
				}
				out, e := readRetainedWatchSources(ctx, tx, selectedStore, f.scope, &projectUsageReadBudget{Documents: 1000, Bytes: 4 << 20})
				if e == nil || !reflect.DeepEqual(out, retainedWatchSources{}) {
					t.Fatal("partial/unresolved retained source returned", mode, out, e)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
