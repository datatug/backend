package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/sneat-ext-contracts/contactus/contactusmodels/const4contactus"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

var sharedTestTime = time.Date(2026, 10, 6, 13, 0, 0, 123456789, time.UTC)

func sharedCommand() SharedProjectCreateCommand {
	return SharedProjectCreateCommand{ActorID: "actor", SpaceID: "space", CommandID: "command", Title: "Shared"}
}

type sharedAuthority struct {
	prepare func(SharedProjectCreateBinding) (PreparedSharedProjectCreate, error)
	check   func(context.Context, dal.ReadwriteTransaction, SharedProjectCreateBinding, time.Time) error
}

func (a *sharedAuthority) PrepareSharedProjectCreate(_ context.Context, b SharedProjectCreateBinding) (PreparedSharedProjectCreate, error) {
	if a.prepare != nil {
		return a.prepare(b)
	}
	return PreparedSharedProjectCreate{Binding: b, IssuedAt: sharedTestTime, Validator: a}, nil
}

func (a *sharedAuthority) ValidateSharedProjectCreateInTransaction(ctx context.Context, tx dal.ReadwriteTransaction, b SharedProjectCreateBinding, at time.Time) error {
	if a.check != nil {
		return a.check(ctx, tx, b, at)
	}
	return nil
}

func newSharedService(t *testing.T, db dal.DB, ids IDGenerator, authority SharedProjectCreateAuthority) *SharedProjectService {
	t.Helper()
	s, err := NewSharedProjectService(db, ids, authority, func() time.Time { return sharedTestTime })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustReadSharedReceipt(t *testing.T, db dal.DB, c SharedProjectCreateCommand) models4datatug.SharedProjectCreateReceipt {
	t.Helper()
	r, data := models4datatug.NewSharedProjectCreateReceiptRecord(c.SpaceID, c.CommandID)
	if err := db.Get(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	return *data
}

func assertSharedAbsent(t *testing.T, db dal.DB, space, project, command string) {
	t.Helper()
	p, _ := models4datatug.NewSharedProjectRecord(space, project)
	r, _ := models4datatug.NewSharedProjectCreateReceiptRecord(space, command)
	for _, item := range []record.Record{p, r} {
		if err := db.Get(context.Background(), item); !record.IsNotFound(err) {
			t.Fatalf("unexpected record %s: %v", item.Key(), err)
		}
	}
}

func TestSharedProjectCreateReplayAndScopeIsolation(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	ctx := context.Background()
	if _, err := NewFacade(db, fakeIDGenerator{next: "same"}).CreateProject(ctx, "actor", "firestore", "Private"); err != nil {
		t.Fatal(err)
	}
	var validations atomic.Int32
	a := &sharedAuthority{check: func(_ context.Context, _ dal.ReadwriteTransaction, _ SharedProjectCreateBinding, _ time.Time) error {
		validations.Add(1)
		return nil
	}}
	s := newSharedService(t, db, fakeIDGenerator{next: "same"}, a)
	c := sharedCommand()
	first, err := s.Create(ctx, c)
	if err != nil || first.ProjectID != "same" || first.SpaceID != c.SpaceID {
		t.Fatalf("first %+v: %v", first, err)
	}
	receipt := mustReadSharedReceipt(t, db, c)
	s.ids = fakeIDGenerator{err: errors.New("entropy unavailable after commit")}
	s.now = func() time.Time { return sharedTestTime.Add(time.Hour) }
	second, err := s.Create(ctx, c)
	if err != nil || first != second || receipt != mustReadSharedReceipt(t, db, c) || validations.Load() != 2 {
		t.Fatalf("replay %+v: %v, validations %d", second, err, validations.Load())
	}
	s.ids = fakeIDGenerator{next: "same"}
	c.SpaceID = "other-space"
	if _, err = s.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, space := range []string{"space", "other-space"} {
		r, p := models4datatug.NewSharedProjectRecord(space, "same")
		if err = db.Get(ctx, r); err != nil || p.Title != "Shared" || p.Access != models4datatug.AccessProtected || p.Storage != models4datatug.FirestoreStoreID || len(p.UserIDs) != 0 {
			t.Fatalf("shared payload %s %+v: %v", space, p, err)
		}
	}
	r, private := models4datatug.NewProjectRecord("same")
	if err = db.Get(ctx, r); err != nil || private.Title != "Private" || len(private.UserIDs) != 1 {
		t.Fatalf("private project changed %+v: %v", private, err)
	}
	indexRecord, index := models4datatug.NewUserExtRecord("actor", "datatug")
	if err = db.Get(ctx, indexRecord); err != nil || len(index.Stores["firestore"].Projects) != 1 || index.Stores["firestore"].Projects["same"].Title != "Private" {
		t.Fatalf("private index changed %+v: %v", index, err)
	}
}

func TestSharedProjectCreateConflictsAndReauthorization(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	a := &sharedAuthority{}
	s := newSharedService(t, db, fakeIDGenerator{next: "project"}, a)
	c := sharedCommand()
	if _, err := s.Create(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*SharedProjectCreateCommand){func(c *SharedProjectCreateCommand) { c.Title = "Changed" }, func(c *SharedProjectCreateCommand) { c.ActorID = "other" }} {
		changed := c
		change(&changed)
		if _, err := s.Create(context.Background(), changed); !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("changed command: %v", err)
		}
	}
	a.check = func(context.Context, dal.ReadwriteTransaction, SharedProjectCreateBinding, time.Time) error {
		return errors.New("role revoked")
	}
	if ref, err := s.Create(context.Background(), c); !errors.Is(err, ErrSharedProjectUnauthorized) || ref != (models4datatug.SharedProjectRef{}) {
		t.Fatalf("unauthorized replay %+v: %v", ref, err)
	}
}

func TestSharedProjectCreatePreparedBindingAndClock(t *testing.T) {
	for _, field := range []string{"actor", "space", "command", "digest", "nil-validator", "future", "zero-issued"} {
		t.Run(field, func(t *testing.T) {
			db := sneatcoretesting.NewMemoryDB()
			a := &sharedAuthority{}
			a.prepare = func(b SharedProjectCreateBinding) (PreparedSharedProjectCreate, error) {
				p := PreparedSharedProjectCreate{Binding: b, IssuedAt: sharedTestTime, Validator: a}
				switch field {
				case "actor":
					p.Binding.ActorID = "foreign"
				case "space":
					p.Binding.SpaceID = "foreign"
				case "command":
					p.Binding.CommandID = "foreign"
				case "digest":
					p.Binding.RequestDigest = "foreign"
				case "nil-validator":
					var nilValidator *sharedAuthority
					p.Validator = nilValidator
				case "future":
					p.IssuedAt = sharedTestTime.Add(time.Second)
				case "zero-issued":
					p.IssuedAt = time.Time{}
				}
				return p, nil
			}
			s := newSharedService(t, db, fakeIDGenerator{next: "project"}, a)
			if _, err := s.Create(context.Background(), sharedCommand()); !errors.Is(err, ErrSharedProjectUnauthorized) {
				t.Fatal(err)
			}
			assertSharedAbsent(t, db, "space", "project", "command")
		})
	}
	prepared := false
	a := &sharedAuthority{}
	a.prepare = func(b SharedProjectCreateBinding) (PreparedSharedProjectCreate, error) {
		prepared = true
		return PreparedSharedProjectCreate{Binding: b, IssuedAt: sharedTestTime, Validator: a}, nil
	}
	a.check = func(_ context.Context, _ dal.ReadwriteTransaction, _ SharedProjectCreateBinding, at time.Time) error {
		if !at.Equal(dal.NormalizeTime(sharedTestTime.Add(time.Second))) {
			return errors.New("wrong validation time")
		}
		return nil
	}
	s := newSharedService(t, sneatcoretesting.NewMemoryDB(), fakeIDGenerator{next: "project"}, a)
	s.now = func() time.Time {
		if !prepared {
			t.Fatal("clock captured before preparation")
		}
		return sharedTestTime.Add(time.Second)
	}
	if _, err := s.Create(context.Background(), sharedCommand()); err != nil {
		t.Fatal(err)
	}
}

// These decorators reuse the real transactional memory fixture, injecting
// failures without replacing its atomicity, snapshot or retry semantics.
type sharedFaultDB struct {
	dal.DB
	wrap        func(dal.ReadwriteTransaction) dal.ReadwriteTransaction
	afterCommit error
}

func (db sharedFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	err := db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if db.wrap != nil {
			tx = db.wrap(tx)
		}
		return f(ctx, tx)
	}, opts...)
	if err == nil {
		return db.afterCommit
	}
	return err
}

type sharedFaultTx struct {
	dal.ReadwriteTransaction
	failRead   bool
	failGet    int
	gets       int
	failInsert int
	inserts    int
	failSet    int
	sets       int
	failUpdate int
	updates    int
}

func (tx *sharedFaultTx) Get(ctx context.Context, r record.Record) error {
	tx.gets++
	if tx.failRead || (tx.failGet > 0 && tx.gets == tx.failGet) {
		return errors.New("read failed")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *sharedFaultTx) Insert(ctx context.Context, r record.Record, opts ...dal.InsertOption) error {
	tx.inserts++
	if tx.failInsert > 0 && tx.inserts == tx.failInsert {
		return errors.New("insert failed")
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, opts...)
}

func (tx *sharedFaultTx) Set(ctx context.Context, r record.Record) error {
	tx.sets++
	if tx.failSet > 0 && tx.sets == tx.failSet {
		return errors.New("set failed")
	}
	return tx.ReadwriteTransaction.Set(ctx, r)
}

func (tx *sharedFaultTx) Update(ctx context.Context, key *record.Key, updates []update.Update, preconditions ...dal.Precondition) error {
	tx.updates++
	if tx.failUpdate > 0 && tx.updates == tx.failUpdate {
		return errors.New("update failed")
	}
	return tx.ReadwriteTransaction.Update(ctx, key, updates, preconditions...)
}

func TestSharedProjectCreateTransactionFaultsAndResponseLoss(t *testing.T) {
	for _, fault := range []string{"read", "project", "receipt"} {
		t.Run(fault, func(t *testing.T) {
			base := sneatcoretesting.NewMemoryDB()
			db := sharedFaultDB{DB: base, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
				f := &sharedFaultTx{ReadwriteTransaction: tx}
				switch fault {
				case "read":
					f.failRead = true
				case "project":
					f.failInsert = 1
				case "receipt":
					f.failInsert = 2
				}
				return f
			}}
			if ref, err := newSharedService(t, db, fakeIDGenerator{next: "project"}, &sharedAuthority{}).Create(context.Background(), sharedCommand()); err == nil || ref != (models4datatug.SharedProjectRef{}) {
				t.Fatalf("fault returned %+v: %v", ref, err)
			}
			assertSharedAbsent(t, base, "space", "project", "command")
		})
	}
	base := sneatcoretesting.NewMemoryDB()
	s := newSharedService(t, sharedFaultDB{DB: base, afterCommit: errors.New("response lost after commit")}, fakeIDGenerator{next: "project"}, &sharedAuthority{})
	if ref, err := s.Create(context.Background(), sharedCommand()); err == nil || ref != (models4datatug.SharedProjectRef{}) {
		t.Fatalf("response loss %+v: %v", ref, err)
	}
	s.db = base
	s.ids = fakeIDGenerator{err: errors.New("no new entropy")}
	if ref, err := s.Create(context.Background(), sharedCommand()); err != nil || ref.ProjectID != "project" {
		t.Fatalf("recovery %+v: %v", ref, err)
	}
}

type sharedCounterIDs struct{ n atomic.Int32 }

func (ids *sharedCounterIDs) NewID(context.Context) (string, error) {
	return fmt.Sprintf("project-%d", ids.n.Add(1)), nil
}

type sharedGateTx struct {
	dal.ReadwriteTransaction
	n     *atomic.Int32
	gate  chan struct{}
	count int32
}

func (tx sharedGateTx) Get(ctx context.Context, r record.Record) error {
	err := tx.ReadwriteTransaction.Get(ctx, r)
	if strings.Contains(r.Key().String(), "/projectCreates/") {
		if n := tx.n.Add(1); n <= tx.count {
			if n == tx.count {
				close(tx.gate)
			}
			select {
			case <-tx.gate:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return err
}

func TestSharedProjectCreateConcurrentSameCommand(t *testing.T) {
	const count = 8
	base := sneatcoretesting.NewMemoryDB()
	gate := make(chan struct{})
	var reads, validations atomic.Int32
	db := sharedFaultDB{DB: base, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return sharedGateTx{ReadwriteTransaction: tx, n: &reads, gate: gate, count: count}
	}}
	a := &sharedAuthority{check: func(context.Context, dal.ReadwriteTransaction, SharedProjectCreateBinding, time.Time) error {
		validations.Add(1)
		return nil
	}}
	ids := &sharedCounterIDs{}
	s := newSharedService(t, db, ids, a)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type outcome struct {
		ref models4datatug.SharedProjectRef
		err error
	}
	out := make(chan outcome, count)
	var wg sync.WaitGroup
	for range count {
		wg.Go(func() { ref, err := s.Create(ctx, sharedCommand()); out <- outcome{ref, err} })
	}
	wg.Wait()
	close(out)
	var expected models4datatug.SharedProjectRef
	for result := range out {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if expected == (models4datatug.SharedProjectRef{}) {
			expected = result.ref
		}
		if result.ref != expected {
			t.Fatalf("concurrent result %+v != %+v", result.ref, expected)
		}
	}
	if validations.Load() <= count || reads.Load() <= count || ids.n.Load() != count {
		t.Fatalf("retry proof validation=%d reads=%d ids=%d", validations.Load(), reads.Load(), ids.n.Load())
	}
	var committed int
	for i := 1; i <= count; i++ {
		r, _ := models4datatug.NewSharedProjectRecord("space", fmt.Sprintf("project-%d", i))
		if err := base.Get(ctx, r); err == nil {
			committed++
		} else if !record.IsNotFound(err) {
			t.Fatal(err)
		}
	}
	if committed != 1 {
		t.Fatalf("committed %d projects", committed)
	}
}

type sharedCurrentAuthority struct {
	Allowed bool `json:"allowed"`
}

func sharedAuthorityRecord() (record.Record, *sharedCurrentAuthority) {
	data := new(sharedCurrentAuthority)
	return record.NewRecordWithData(record.NewKeyWithID("sharedTestAuthority", "current"), data), data
}
func setSharedAuthority(t *testing.T, db dal.DB, allowed bool) {
	t.Helper()
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		r, data := sharedAuthorityRecord()
		data.Allowed = allowed
		return tx.Set(ctx, r)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSharedProjectCreateRevocationFencesConcurrentCommit(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	setSharedAuthority(t, db, true)
	read, release := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	a := &sharedAuthority{check: func(ctx context.Context, tx dal.ReadwriteTransaction, _ SharedProjectCreateBinding, _ time.Time) error {
		r, data := sharedAuthorityRecord()
		if err := tx.Get(ctx, r); err != nil {
			return err
		}
		if !data.Allowed {
			return errors.New("role revoked")
		}
		if attempts.Add(1) == 1 {
			close(read)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	}}
	s := newSharedService(t, db, fakeIDGenerator{next: "project"}, a)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.Create(ctx, sharedCommand()); done <- err }()
	select {
	case <-read:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	setSharedAuthority(t, db, false)
	close(release)
	if err := <-done; !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatal(err)
	}
	assertSharedAbsent(t, db, "space", "project", "command")
}

func TestSharedProjectCreateMissingPortsAndInvalidCommands(t *testing.T) {
	db := sneatcoretesting.NewMemoryDB()
	var nilAuthority *sharedAuthority
	var nilIDs *sharedCounterIDs
	for _, tc := range []struct {
		db        dal.DB
		ids       IDGenerator
		authority SharedProjectCreateAuthority
		now       func() time.Time
	}{
		{nil, fakeIDGenerator{}, &sharedAuthority{}, time.Now}, {db, nilIDs, &sharedAuthority{}, time.Now}, {db, fakeIDGenerator{}, nilAuthority, time.Now}, {db, fakeIDGenerator{}, &sharedAuthority{}, nil},
	} {
		if _, err := NewSharedProjectService(tc.db, tc.ids, tc.authority, tc.now); !errors.Is(err, ErrSharedProjectUnavailable) {
			t.Fatal(err)
		}
	}
	for _, mutate := range []func(*SharedProjectCreateCommand){func(c *SharedProjectCreateCommand) { c.ActorID = "" }, func(c *SharedProjectCreateCommand) { c.SpaceID = "../foreign" }, func(c *SharedProjectCreateCommand) { c.CommandID = "a/b" }, func(c *SharedProjectCreateCommand) { c.Title = " " }} {
		c := sharedCommand()
		mutate(&c)
		a := &sharedAuthority{prepare: func(SharedProjectCreateBinding) (PreparedSharedProjectCreate, error) {
			t.Fatal("invalid input reached authority")
			return PreparedSharedProjectCreate{}, nil
		}}
		if _, err := newSharedService(t, db, fakeIDGenerator{next: "project"}, a).Create(context.Background(), c); !errors.Is(err, ErrSharedProjectInvalid) {
			t.Fatal(err)
		}
	}
}

func TestSharedProjectCreate_Coverage(t *testing.T) {
	// 1. Validate control char in ActorID (line 56)
	cmd := sharedCommand()
	cmd.ActorID = "actor\x01actor"
	if err := cmd.Validate(); !errors.Is(err, ErrSharedProjectInvalid) {
		t.Fatalf("expected ErrSharedProjectInvalid on control char, got %v", err)
	}

	// 1b. Activating paid service with invalid context (line 133)
	_, sAct, _ := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
	if _, err := sAct.Create(context.Background(), sharedCommand()); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on missing user context, got %v", err)
	}

	// 2. NewDetectiveSharedProjectService edge cases
	if _, err := NewDetectiveSharedProjectService(nil, fakeIDGenerator{}, time.Now, nil); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on nil db, got %v", err)
	}
	db := sneatcoretesting.NewMemoryDB()
	if _, err := NewDetectiveSharedProjectService(db, fakeIDGenerator{}, time.Now, &PaidProjectOwnerLinksOptions{Roles: ProjectRoleCatalog{Roles: []string{""}}}); err == nil {
		t.Fatal("expected error from snapshotProjectOwnerLinks")
	}
	detectiveSvc, err := NewDetectiveSharedProjectService(db, fakeIDGenerator{}, time.Now, paidFixtureOwnerLinks())
	if err != nil || detectiveSvc == nil {
		t.Fatalf("expected success, got %v", err)
	}

	// 3. s.Create nil receiver
	var nilSvc *SharedProjectService
	if _, err := nilSvc.Create(context.Background(), sharedCommand()); !errors.Is(err, ErrSharedProjectUnavailable) {
		t.Fatalf("expected ErrSharedProjectUnavailable on nil service, got %v", err)
	}

	// 4. resolveSharedProjectCreateBinding error
	s := newSharedService(t, db, fakeIDGenerator{next: "project"}, &sharedAuthority{})
	cmdWithIntent := sharedCommand()
	cmdWithIntent.BillingIntent = BillingIntentPersonalPro
	if _, err := s.Create(context.Background(), cmdWithIntent); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on intent with unconfigured service, got %v", err)
	}

	// 5. Invalid generated project ID
	sBadID := newSharedService(t, db, fakeIDGenerator{next: "bad id with spaces"}, &sharedAuthority{})
	if _, err := sBadID.Create(context.Background(), sharedCommand()); err == nil {
		t.Fatal("expected error on invalid generated project ID")
	}

	// 6. ID generation failure during create (line 222)
	sErrID := newSharedService(t, db, fakeIDGenerator{err: errors.New("id generator failed")}, &sharedAuthority{})
	if _, err := sErrID.Create(context.Background(), sharedCommand()); err == nil || !strings.Contains(err.Error(), "id generator failed") {
		t.Fatalf("expected id generator failed error, got %v", err)
	}

	// 7. Paid service: paidAt in past (line 164)
	_, sPaid, _ := paidCreateFixture(t)
	calls7 := 0
	sPaid.now = func() time.Time {
		calls7++
		if calls7 > 1 {
			return sharedTestTime.Add(-time.Hour)
		}
		return sharedTestTime
	}
	_, paidCreateErr := sPaid.Create(context.Background(), sharedCommand())
	t.Logf("subtest 7 err: %v", paidCreateErr)
	if !errors.Is(paidCreateErr, ErrSharedProjectUnauthorized) {
		t.Fatalf("expected ErrSharedProjectUnauthorized on past paidAt, got %v", paidCreateErr)
	}

	// 8. Business service edge cases
	t.Run("business_service_edges", func(t *testing.T) {
		dbBiz := sneatcoretesting.NewMemoryDB()
		seedPaidOwnerContact(t, dbBiz, "space")
		access := validPaymentusBusinessAccess(sharedTestTime)
		access.Scope.Mode = contract4paymentus.ModeTest
		access.Scope.SpaceID, access.PayerSpaceID = "space", "space"
		reader := &businessCurrentServiceReader{access: access, mode: contract4paymentus.ModeTest}
		sBiz, err := NewBusinessSharedProjectService(dbBiz, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return sharedTestTime }, BusinessSharedProjectOptions{
			AccessPolicy:  BusinessProjectAccessPolicy{GrantVersion: "business-project-test-v1", Mode: contract4paymentus.ModeTest},
			ServiceReader: reader, ContactLinks: paidFixtureOwnerLinks(),
		})
		if err != nil {
			t.Fatal(err)
		}

		// 8a. paidAt before observedAt (line 173)
		calls8a := 0
		sBiz.now = func() time.Time {
			calls8a++
			if calls8a > 1 {
				return sharedTestTime.Add(-time.Hour)
			}
			return sharedTestTime
		}
		if _, err := sBiz.Create(context.Background(), sharedCommand()); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on past business paidAt, got %v", err)
		}
		sBiz.now = func() time.Time { return sharedTestTime }

		// 8c. Successful create, then replay with receipt field mismatch (line 196)
		ref, err := sBiz.Create(context.Background(), sharedCommand())
		if err != nil {
			t.Fatalf("failed to create business project: %v", err)
		}
		_ = ref

		// Corrupt receipt Mode in DB
		receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord("space", "command")
		err = dbBiz.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Get(ctx, receiptRecord); err != nil {
				return err
			}
			receipt.Mode = "live"
			receipt.RequestDigest = models4datatug.PaidSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product)
			return tx.Set(ctx, receiptRecord)
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sBiz.Create(context.Background(), sharedCommand()); !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("expected ErrSharedProjectConflict on receipt mode mismatch, got %v", err)
		}

		// Replay with receipt ActorID mismatch (line 193)
		err = dbBiz.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Get(ctx, receiptRecord); err != nil {
				return err
			}
			receipt.Mode = string(contract4paymentus.ModeTest)
			receipt.ActorID = "another-actor"
			receipt.RequestDigest = models4datatug.PaidSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product)
			return tx.Set(ctx, receiptRecord)
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sBiz.Create(context.Background(), sharedCommand()); !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("expected ErrSharedProjectConflict on receipt actor mismatch, got %v", err)
		}

		// Replay with owner contact mismatch in receipt (line 211)
		err = dbBiz.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Get(ctx, receiptRecord); err != nil {
				return err
			}
			receipt.ActorID = "actor"
			receipt.OwnerContact.Role = "mismatched-role"
			receipt.RequestDigest = models4datatug.PaidSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product)
			return tx.Set(ctx, receiptRecord)
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sBiz.Create(context.Background(), sharedCommand()); err == nil {
			t.Fatal("expected error on owner contact mismatch replay")
		}

		// 8d. Replay: restore mode, but corrupt admission to cause verifyBusinessProjectAdmissionReplay error (line 207)
		err = dbBiz.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			receipt.Mode = string(contract4paymentus.ModeTest)
			receipt.OwnerContact.Role = "role-a"
			receipt.RequestDigest = models4datatug.PaidSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product)
			if err := tx.Set(ctx, receiptRecord); err != nil {
				return err
			}
			rAdm, _ := models4datatug.NewProjectAdmissionRecord("space", receipt.ProjectID)
			return tx.Delete(ctx, rAdm.Key())
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sBiz.Create(context.Background(), sharedCommand()); err == nil {
			t.Fatal("expected error on deleted admission replay")
		}

		// 8e. readNewBusinessProjectAllocation fails (line 230)
		sBizNew := newBusinessTestLinkagePolicyFixture(t).service
		cmdNew := sharedCommand()
		cmdNew.CommandID = "cmd-new-alloc"
		sBizNew.ids = fakeIDGenerator{next: "project-allocated"}
		rExistingAdm, _ := models4datatug.NewProjectAdmissionRecord("space", "project-allocated")
		err = sBizNew.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Insert(ctx, record.NewRecordWithData(rExistingAdm.Key(), map[string]any{"version": 2}))
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sBizNew.Create(context.Background(), cmdNew); !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("expected ErrSharedProjectConflict on duplicate allocation, got %v", err)
		}

		// 8f. verifyBusinessProjectAccessAt expired during create (line 240)
		sBizNew2 := newBusinessTestLinkagePolicyFixture(t).service
		cmdNew2 := sharedCommand()
		cmdNew2.CommandID = "cmd-advance-clock"
		calls := 0
		sBizNew2.now = func() time.Time {
			calls++
			if calls > 1 {
				return sharedTestTime.Add(2 * time.Hour)
			}
			return sharedTestTime
		}
		if _, err := sBizNew2.Create(context.Background(), cmdNew2); !errors.Is(err, ErrBusinessServiceEnded) {
			t.Fatalf("expected ErrBusinessServiceEnded on expired access during create, got %v", err)
		}

		// 8g. writeBusinessProjectAdmission error (line 278)
		sBizFault := newBusinessTestLinkagePolicyFixture(t).service
		cmdFault := sharedCommand()
		cmdFault.CommandID = "cmd-fault-write"
		sBizFault.db = detectivePersistenceFaultDB{
			DB: sBizFault.db, collection: models4datatug.ProjectAdmissionCollection, write: true, err: errors.New("write admission failed"),
		}
		if _, err := sBizFault.Create(context.Background(), cmdFault); err == nil || !strings.Contains(err.Error(), "write admission failed") {
			t.Fatalf("expected write admission failed error, got %v", err)
		}
	})

	// 9. applyExplicitCreateActivation failure on new create (line 244) and replay (line 211)
	t.Run("apply_explicit_activation_failure", func(t *testing.T) {
		_, sAct2, userCtx := activatingPaidCreateFixture(t, const4contactus.SpaceMemberRoleOwner)
		// First, successfully create the project
		if _, err := sAct2.Create(userCtx, sharedCommand()); err != nil {
			t.Fatalf("successful create failed: %v", err)
		}
		// Now inject activator failure on replay (line 211)
		sAct2.activation.activator = &transactionalActivatorProbe{plan: errorActivationProbe{err: errors.New("activation failed")}}
		if _, err := sAct2.Create(userCtx, sharedCommand()); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on replay activation failure, got %v", err)
		}
		// Also failure on new create (line 244)
		cmdNew := sharedCommand()
		cmdNew.CommandID = "cmd-new-activation-fail"
		if _, err := sAct2.Create(userCtx, cmdNew); !errors.Is(err, ErrSharedProjectUnauthorized) {
			t.Fatalf("expected ErrSharedProjectUnauthorized on new create activation failure, got %v", err)
		}
	})
}

type errorActivationProbe struct{ err error }

func (p errorActivationProbe) Apply(context.Context, dal.ReadwriteTransaction) error {
	return p.err
}
