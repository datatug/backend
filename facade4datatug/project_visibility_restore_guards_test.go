package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/sessioncontext"
)

func legacyRestoreTargets(space, project, kind, id string) ProjectVisibilityTargets {
	ref := datatug.ProjectObjectRef{Kind: kind, ID: id}
	return ProjectVisibilityTargets{SpaceID: space, ProjectID: project, Objects: []datatug.ProjectObjectUsage{{Ref: ref, Title: "Archived", Archived: true}}, Access: map[datatug.ProjectObjectRef]ProjectLifecyclePermissions{ref: {CanRead: true, CanManage: true}}}
}
func legacyRestoreScope(f *workTestFixture) datatug.ProjectLifecycleScope {
	return datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: f.space, Project: f.project}
}
func legacyStandaloneCase(t *testing.T, f *workTestFixture) record.Record {
	t.Helper()
	value, _, err := detective.CreateCase(detective.Case{ID: "legacy-case", Title: "Legacy retained case"}, "actor", sharedTestTime)
	if err != nil {
		t.Fatal(err)
	}
	value.Status = "archived"
	value.ClosureReason = "Retained closure"
	r, d := m.NewDetectiveDocumentRecord(f.space, f.project, m.DetectiveCasesCollection, value.ID)
	if err = prepareDetectiveDocument(d, f.space, f.project, m.DetectiveCasesCollection, value.ID, value.Version, value, sharedTestTime, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err = cloudVisibilitySet(f.ctx, f.db, r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLegacyVisibilityRestorePublicAuthorityAndPlannerGuards(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("case").Item
	scope := legacyRestoreScope(f)
	inv := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s}).(*operationalProjectVisibilityInventory)
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := inv.PrepareProjectVisibilityRestore(ctx, tx, scope, datatug.ProjectObjectRef{Kind: "work", ID: item.ID})
		return err
	}); !errors.Is(err, datatug.ErrProjectLifecycleConflict) {
		t.Fatal("active source restored", err)
	}
	stranger := scope
	stranger.ActorID = "stranger"
	if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		_, err := inv.PrepareProjectVisibilityRestore(ctx, tx, stranger, datatug.ProjectObjectRef{Kind: "work", ID: item.ID})
		return err
	}); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal("unlinked actor planned restore", err)
	}
	missing := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{}).(*operationalProjectVisibilityInventory)
	if _, err := missing.PrepareProjectVisibilityRestore(f.ctx, nil, scope, datatug.ProjectObjectRef{}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal(err)
	}
	missing.options.Project = f.s.project
	for _, kind := range []string{"work", "session", "watch"} {
		t.Run(kind, func(t *testing.T) {
			targets := legacyRestoreTargets(f.space, f.project, kind, "missing")
			ref := targets.Objects[0].Ref
			if err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				_, err := missing.prepareProjectVisibilityRestore(ctx, tx, scope, targets, ref)
				return err
			}); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
				t.Fatal(err)
			}
		})
	}
	principal := sessioncontext.Principal{Actor: "actor", DatabaseID: "db", ProjectID: f.project}
	authorize := sessionVisibilityRestoreAuthorizer(principal)
	if err := authorize(f.ctx, sessioncontext.Access{Principal: principal}); err != nil {
		t.Fatal(err)
	}
	principal.Actor = "other"
	if err := authorize(f.ctx, sessioncontext.Access{Principal: principal}); !errors.Is(err, sessioncontext.ErrForbidden) {
		t.Fatal("foreign restore principal accepted", err)
	}
}
func TestLegacyWorkRestoreRechecksRetainedItemAndAllPreparationReads(t *testing.T) {
	for _, mode := range []string{"read failure", "wrong type", "transition", "item write preparation", "graph", "activity"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			kind := "case"
			if mode == "wrong type" {
				kind = "task"
			}
			item := f.create(kind).Item
			f.seedArchivedFixture(item.ID)
			scope := legacyRestoreScope(f)
			inv := NewOperationalProjectVisibilityInventory(OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s}).(*operationalProjectVisibilityInventory)
			targets := legacyRestoreTargets(f.space, f.project, "work", item.ID)
			if mode == "transition" {
				f.s.project.now = func() time.Time { return time.Time{} }
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				reads := 0
				faulty := visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool {
					switch mode {
					case "read failure":
						return key.Collection() == m.WorkItemsCollection
					case "item write preparation":
						if key.Collection() == m.WorkItemsCollection {
							reads++
							return reads == 2
						}
					case "graph":
						return key.Collection() == m.WorkControlCollection
					case "activity":
						return key.Collection() == m.WorkActivityCollection
					}
					return false
				}, err: errors.New("native record read failed")}
				_, err := inv.prepareProjectVisibilityRestore(ctx, legacyRestoreReadTx{ReadwriteTransaction: tx, reader: faulty}, scope, targets, targets.Objects[0].Ref)
				return err
			})
			if err == nil {
				t.Fatal("invalid native Work restore prepared")
			}
		})
	}
}

type legacyRestoreReadTx struct {
	dal.ReadwriteTransaction
	reader dal.ReadTransaction
}

func (tx legacyRestoreReadTx) Get(ctx context.Context, r record.Record) error {
	return tx.reader.Get(ctx, r)
}

func TestLegacyRestoreEveryStorageFailureRollsBackNativeTransitionAndReceipt(t *testing.T) {
	for _, kind := range []string{"work", "case"} {
		t.Run(kind, func(t *testing.T) {
			f := newWorkTestFixture(t)
			var native record.Record
			var id string
			options := OperationalProjectVisibilityOptions{Project: f.s.project, Work: f.s}
			if kind == "work" {
				item := f.create("case").Item
				f.seedArchivedFixture(item.ID)
				id = item.ID
				native, _ = m.NewDetectiveDocumentRecord(f.space, f.project, m.WorkItemsCollection, id)
			} else {
				native = legacyStandaloneCase(t, f)
				id = "legacy-case"
				options.Work = nil
				options.Detective, _ = NewDetectiveService(f.s.project, nil)
			}
			if err := f.db.Get(f.ctx, native); err != nil {
				t.Fatal(err)
			}
			before := append([]byte(nil), native.Data().(*m.DetectiveDocument).Payload...)
			inventory := NewOperationalProjectVisibilityInventory(options)
			store, _ := NewProjectVisibilityStore(ProjectVisibilityOptions{Project: f.s.project, Additional: inventory})
			scope := legacyRestoreScope(f)
			ref := datatug.ProjectObjectRef{Kind: kind, ID: id}
			review, err := store.ReviewProjectLifecycle(f.ctx, scope, ref)
			if err != nil || !review.CanRestore {
				t.Fatal(review, err)
			}
			write := datatug.ProjectLifecycleWrite{OperationID: "restore-retained-atomic", ExpectedRevision: review.Revision, Change: datatug.ProjectLifecycleChange{Object: ref, Action: "restore"}}
			for failAt := 1; failAt < 250; failAt++ {
				fault := &cloudFaultDB{DB: f.db, failAt: failAt, err: errors.New("interrupted native restoration")}
				f.s.project.db = fault
				ack, err := store.ChangeProjectLifecycle(f.ctx, scope, write)
				if fault.seen < failAt {
					if err != nil || ack.Revision == "" {
						t.Fatal("unfaulted native restoration failed", err)
					}
					f.s.project.db = f.db
					return
				}
				if err == nil {
					t.Fatalf("storage failure %d acknowledged restore", failAt)
				}
				if err = f.db.Get(f.ctx, native); err != nil || !bytes.Equal(before, native.Data().(*m.DetectiveDocument).Payload) {
					t.Fatal("partial native transition escaped rollback", failAt, err)
				}
				receipt, _ := m.NewDetectiveDocumentRecord(f.space, f.project, projectVisibilityReceipts, lifecycleReceiptID(scope.ActorID, write.OperationID))
				if recordExists(t, f.db, receipt.Key()) {
					t.Fatal("failed restore published a receipt", failAt)
				}
			}
			t.Fatal("native restoration fault sweep did not terminate")
		})
	}
}

func TestLegacyStandaloneCaseRestoreUsesOwningVersionAndAuditTransaction(t *testing.T) {
	for _, mode := range []string{"read failure", "missing", "bad JSON", "version", "linked", "active", "clock", "encoding bounds", "apply write", "audit write", "success"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			scope := legacyRestoreScope(f)
			targets := legacyRestoreTargets(f.space, f.project, "case", "legacy-case")
			inv := &operationalProjectVisibilityInventory{options: OperationalProjectVisibilityOptions{Project: f.s.project}}
			var native record.Record
			if mode != "missing" {
				native = legacyStandaloneCase(t, f)
				if err := f.db.Get(f.ctx, native); err != nil {
					t.Fatal(err)
				}
				doc := native.Data().(*m.DetectiveDocument)
				var c detective.Case
				if err := json.Unmarshal(doc.Payload, &c); err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "bad JSON":
					doc.Payload = []byte(`[]`)
				case "version":
					c.Version++
				case "linked":
					c.WorkItemID = "work"
				case "active":
					c.Status = "active"
				}
				if mode != "bad JSON" {
					doc.Payload, _ = json.Marshal(c)
				}
				if err := cloudVisibilitySet(f.ctx, f.db, native); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "clock" {
				f.s.project.now = func() time.Time { return time.Time{} }
			}
			if mode == "encoding bounds" {
				f.s.project.now = func() time.Time { return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) }
			}
			err := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
				if mode == "read failure" {
					tx = legacyRestoreReadTx{ReadwriteTransaction: tx, reader: visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool { return key.Collection() == m.DetectiveCasesCollection }, err: errors.New("case record unreadable")}}
				}
				if mode == "apply write" {
					tx = sharedQueryWriteFaultTx{ReadwriteTransaction: tx, setErrCollection: m.DetectiveCasesCollection}
				}
				if mode == "audit write" {
					tx = sharedQueryWriteFaultTx{ReadwriteTransaction: tx, insertErrCollection: m.DetectiveAuditCollection}
				}
				prepared, err := inv.prepareProjectVisibilityRestore(ctx, tx, scope, targets, targets.Objects[0].Ref)
				if err != nil {
					return err
				}
				return prepared.Apply()
			})
			if mode != "success" {
				if err == nil {
					t.Fatal("invalid or partial legacy Case restore committed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = f.db.Get(f.ctx, native); err != nil {
				t.Fatal(err)
			}
			var restored detective.Case
			if err = json.Unmarshal(native.Data().(*m.DetectiveDocument).Payload, &restored); err != nil || restored.Status != "active" || restored.Version != 2 || len(restored.Timeline) != 2 || restored.ClosureReason != "" {
				t.Fatal(restored, err)
			}
		})
	}
}

func legacyArchivedSession(t *testing.T, f *workTestFixture) (*sessioncontext.DALRepository, sessioncontext.Session) {
	t.Helper()
	mounted := migrationTestMount{f.db}
	repo, err := SessionNativeRepository(mounted, SessionOperationScope{Storage: m.FirestoreStoreID, Project: f.project, SpaceID: f.space, ProjectID: f.project})
	if err != nil {
		t.Fatal(err)
	}
	service, _ := sessioncontext.NewService(repo, func(context.Context, sessioncontext.Access) error { return nil })
	p := sessioncontext.Principal{Actor: "actor", DatabaseID: mounted.ID(), ProjectID: f.project}
	result, err := service.Execute(f.ctx, p, sessioncontext.Command{OpID: "create-restore", Action: "createSession", SessionID: "legacy-session", BagID: "legacy-bag", DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, Title: "Private session", Scope: &sessioncontext.Scope{EnvironmentID: "demo", IdentityDomain: "source-demo"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = service.Execute(f.ctx, p, sessioncontext.Command{OpID: "archive-restore", Action: "transitionSession", SessionID: "legacy-session", DatabaseID: p.DatabaseID, ProjectID: p.ProjectID, ExpectedVersion: result.Receipt.SessionVersion, Transition: "archive"}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := service.GetSnapshot(f.ctx, p, "legacy-session")
	if err != nil {
		t.Fatal(err)
	}
	return repo, snapshot.Session
}
func TestLegacySessionRestoreRequiresExactOwnerNamespaceAndState(t *testing.T) {
	for _, mode := range []string{"source namespace", "nil transaction", "missing session", "owner", "linked", "state", "database", "project", "command failure", "cancelled preparation"} {
		t.Run(mode, func(t *testing.T) {
			f := newWorkTestFixture(t)
			repo, session := legacyArchivedSession(t, f)
			scope := legacyRestoreScope(f)
			targets := legacyRestoreTargets(f.space, f.project, "session", visibilitySessionID(t, migrationTestMount{f.db}, SessionOperationScope{Storage: scope.Storage, Project: scope.Project, SpaceID: f.space, ProjectID: f.project}, session.ID))
			ref := targets.Objects[0].Ref
			inv := &operationalProjectVisibilityInventory{options: OperationalProjectVisibilityOptions{Project: f.s.project, Mounted: migrationTestMount{f.db}}}
			switch mode {
			case "source namespace":
				scope.Storage = "local"
			case "missing session":
				ref.ID = visibilitySessionID(t, migrationTestMount{f.db}, SessionOperationScope{Storage: scope.Storage, Project: scope.Project, SpaceID: f.space, ProjectID: f.project}, "missing")
				targets = legacyRestoreTargets(f.space, f.project, "session", ref.ID)
			case "owner":
				session.Owner = "foreign"
			case "linked":
				session.WorkItemID = "work"
			case "state":
				session.State = "stopped"
			case "database":
				session.DatabaseID = "foreign-db"
			case "project":
				session.ProjectID = "foreign-project"
			case "command failure":
				session.SchemaVersion = 2
			}
			if mode == "owner" || mode == "linked" || mode == "state" || mode == "database" || mode == "project" || mode == "command failure" {
				if err := repo.Transact(f.ctx, func(tx sessioncontext.Transaction) error {
					var previous sessioncontext.Session
					if _, err := tx.Load(f.ctx, sessioncontext.Sessions, session.ID, &previous); err != nil {
						return err
					}
					return tx.Save(f.ctx, sessioncontext.Sessions, session.ID, session, session.Version, session.Owner, session.ID)
				}); err != nil {
					t.Fatal(err)
				}
			}
			var observed error
			if mode == "nil transaction" {
				_, observed = inv.prepareProjectVisibilityRestore(f.ctx, nil, scope, targets, ref)
			} else {
				observed = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if mode == "cancelled preparation" {
						var cancel context.CancelFunc
						ctx, cancel = context.WithCancel(ctx)
						cancel()
					}
					_, err := inv.prepareProjectVisibilityRestore(ctx, tx, scope, targets, ref)
					return err
				})
			}
			if observed == nil {
				t.Fatal("unowned or invalid native session restore prepared")
			}
		})
	}
}
