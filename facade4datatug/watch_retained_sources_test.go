package facade4datatug

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
)

func TestWatchRetainedSourceJoinsRefuseMissingPinsAndPartialBudgets(t *testing.T) {
	for _, scenario := range []string{"missing definition binding", "missing run binding", "raw document budget", "raw byte budget", "foreign store", "cancelled", "complete"} {
		t.Run(scenario, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			store := watchManifestTestStore(t, f)
			ctx := context.Background()
			d, err := store.PutDefinition(ctx, watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true, AccountID: "personal-1"}, f.definition, "join-fixture", 0)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			runs := retainedWatchRuns(t, f, store)
			if len(runs) != 1 {
				t.Fatal("missing scheduled run")
			}
			if scenario == "missing definition binding" || scenario == "missing run binding" {
				kind, id, version := "definition", d.ID, d.Version
				if scenario == "missing run binding" {
					kind, id, version = "run", runs[0].ID, runs[0].DefinitionVersion
				}
				key := models4datatug.NewDetectiveDocumentKey(f.scope.SpaceID, f.scope.ProjectID, watchSourceBindings, watchBindingID(d.Scope, kind, id, version))
				if err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error { return tx.Delete(ctx, key) }); err != nil {
					t.Fatal(err)
				}
			}
			err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				budget := projectUsageReadBudget{Documents: 100, Bytes: 1 << 20}
				if scenario == "raw document budget" || scenario == "raw byte budget" {
					manifestBudget := budget
					if _, err := readRetainedWatchManifests(ctx, tx, f.scope, &manifestBudget); err != nil {
						return err
					}
					if scenario == "raw document budget" {
						budget.Documents -= manifestBudget.Documents
					} else {
						budget.Bytes -= manifestBudget.Bytes
					}
				}
				scope := f.scope
				if scenario == "foreign store" {
					scope.ProjectID = "foreign-project"
				}
				if scenario == "cancelled" {
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
				}
				out, err := readRetainedWatchSources(ctx, tx, store, scope, &budget)
				if scenario == "complete" {
					if err != nil || len(out.Sources) < 4 || len(out.SourcePins) != 3 {
						t.Fatalf("missing source joins: %+v %v", out, err)
					}
				} else if err == nil || out.Sources != nil || out.Manifests.Manifests != nil || out.SourcePins != nil {
					t.Fatalf("partial/unknown retained source accepted: %+v %v", out, err)
				}
				return nil
			})
			if err != nil && !record.IsNotFound(err) {
				t.Fatal(err)
			}
		})
	}
}

func TestWatchRetainedSourceObservationAndDeliveryJoins(t *testing.T) {
	for _, mode := range []string{"independent observation pointers", "deleted observation", "retry delivery audit", "missing retry delivery"} {
		t.Run(mode, func(t *testing.T) {
			f := newWatchAuthorityFixture(t)
			now := f.s.now()
			f.s.now = func() time.Time { return now }
			ctx := context.Background()
			store := watchManifestTestStore(t, f)
			a := watch.Actor{ID: "actor", Scope: f.scope.Scope(), SharedEditor: true, AccountID: "personal-1", Email: "actor@example.test"}
			f.definition.InitialObservation = "notify"
			d, err := store.PutDefinition(ctx, a, f.definition, "continuous-fixture", 0)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Subscribe(ctx, a, watch.Subscription{WatchID: d.ID, Channels: []string{"in_app"}}); err != nil {
				t.Fatal(err)
			}
			enrollment, err := f.s.EnrollRunner(ctx, "actor", f.scope, WatchEnrollmentRequest{OperationID: "continuous-runner", SourceIDs: f.sourceIDs})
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
			var runID, firstEvent string
			for i := 0; i < 2; i++ {
				if err = store.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				claim, err := runnerStore.ClaimDue(ctx, runner)
				if err != nil || claim == nil {
					t.Fatalf("claim: %+v %v", claim, err)
				}
				run, err := runnerStore.FinishRun(ctx, runner, watch.Completion{ClaimID: claim.RunID, RunID: claim.RunID, Fence: claim.Fence, ExecutionStatus: "completed", Outcome: "pass", SourceFingerprint: "fingerprint", SourceRevision: claim.Definition.SourceRevision})
				if err != nil {
					t.Fatal(err)
				}
				runID = run.ID
				if i == 0 {
					firstEvent = run.EventID
				}
				now = now.Add(5 * time.Second)
			}
			if firstEvent == "" {
				t.Fatal("fixture produced no initial event")
			}
			if mode == "deleted observation" {
				// Internal store primitive seeds retained legacy deletion; public
				// transports continue to require the verified lifecycle authority.
				if err = store.DeleteDefinition(ctx, a, d.ID, "legacy-delete", d.Version); err != nil {
					t.Fatal(err)
				}
			}
			auditID := "retry-audit"
			if mode == "retry delivery audit" || mode == "missing retry delivery" {
				err = f.s.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					raw, err := store.RetainedProjectInventoryInTransaction(ctx, tx, watch.CloudRetainedInventoryLimits{MaxDocuments: 1000, MaxBytes: 4 << 20})
					if err != nil {
						return err
					}
					var deliveryKey *record.Key
					var delivery watch.Delivery
					coordinator := record.NewKeyWithParentAndID(watchStorageRoot(f.scope), "watchCoordinators", watchHash([]string{f.scope.SpaceID}))
					for _, document := range raw.Documents {
						if document.Collection == "dt_watch_outbox" {
							if err = json.Unmarshal(document.Payload, &delivery); err != nil {
								return err
							}
							deliveryKey = record.NewKeyWithParentAndID(coordinator, document.Collection, document.ID)
							break
						}
					}
					if deliveryKey == nil {
						t.Fatal("fixture has no delivery")
					}
					value := watch.AuditEvent{ID: auditID, Scope: f.scope.Scope(), Actor: "actor", Action: "notification.retry", ResourceID: delivery.ID, At: now}
					payload, _ := json.Marshal(value)
					key := record.NewKeyWithParentAndID(coordinator, "dt_watch_audit", watchHash([]string{f.scope.SpaceID, f.scope.ProjectID, f.scope.Environment, auditID}))
					row := map[string]any{"namespace": f.scope.SpaceID, "project": f.scope.ProjectID, "environment": f.scope.Environment, "owner": "actor", "watch": delivery.ID, "payload": string(payload)}
					if err = tx.Insert(ctx, record.NewRecordWithData(key, row)); err != nil {
						return err
					}
					if mode == "missing retry delivery" {
						return tx.Delete(ctx, deliveryKey)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			err = f.s.db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
				inventory, err := readRetainedWatchSources(ctx, tx, store, f.scope, &projectUsageReadBudget{Documents: 1000, Bytes: 4 << 20})
				if mode == "missing retry delivery" {
					if err == nil || inventory.Sources != nil {
						t.Fatalf("missing retained delivery linkage accepted: sources=%d err=%v", len(inventory.Sources), err)
					}
					return nil
				}
				if err != nil {
					return err
				}
				seenObservation, seenAudit := false, false
				for _, source := range inventory.Sources {
					if source.Observation != nil {
						seenObservation = true
						if source.RunID != runID || source.EventID != firstEvent || source.Active != (mode != "deleted observation") {
							t.Fatalf("wrong retained observation: %+v", source)
						}
					}
					if source.DeliveryID != "" && source.RunID == "" {
						seenAudit = inventory.SourcePins[source.Collection+"/"+source.RecordID] != ""
					}
				}
				if !seenObservation || mode == "retry delivery audit" && !seenAudit {
					t.Fatal("retained observation or retry pin missing")
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
