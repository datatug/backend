package facade4datatug

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/sneat-co/paymentus/backend/contract4paymentus"
	"github.com/sneat-co/paymentus/backend/subscriptions"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/sneatcoretesting"
)

type activityActorVerifierFunc func(context.Context, dal.ReadTransaction, string) error

func (f activityActorVerifierFunc) VerifyBusinessActivityActor(ctx context.Context, tx dal.ReadTransaction, actor string) error {
	return f(ctx, tx, actor)
}

type initialServiceStartReaderFunc func(context.Context, dal.ReadTransaction, contract4paymentus.ServicePurchaseScope) (contract4paymentus.ServiceInitialServiceStart, error)

func (f initialServiceStartReaderFunc) ReadInitialServiceStart(ctx context.Context, tx dal.ReadTransaction, scope contract4paymentus.ServicePurchaseScope) (contract4paymentus.ServiceInitialServiceStart, error) {
	return f(ctx, tx, scope)
}

type businessActivityContactReaderFunc func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error)

func (f businessActivityContactReaderFunc) ReadCurrentProjectContact(ctx context.Context, tx dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
	return f(ctx, tx, ref)
}

type malformedBusinessActivityGraphTx struct{ dal.ReadTransaction }

func (tx malformedBusinessActivityGraphTx) Get(ctx context.Context, r record.Record) error {
	if err := tx.ReadTransaction.Get(ctx, r); err != nil {
		return err
	}
	if graph, ok := r.Data().(*contract4linkage.WithRelatedAndIDs); ok {
		graph.RelatedIDs = []string{""}
	}
	return nil
}

func newBusinessActivityFixture(t *testing.T, actorID string, githubProject ...bool) (dal.DB, contract4linkage.RelationshipEntityRef, contract4linkage.RelationshipEntityRef, *NativeBusinessActivityBindingReader, *businessCurrentServiceReader, *contract4paymentus.ServiceInitialServiceStart) {
	t.Helper()
	db := sneatcoretesting.NewMemoryDB()
	seedPaidOwnerContact(t, db, "space")
	serviceAccess := validPaymentusBusinessAccess(sharedTestTime)
	serviceAccess.Scope.SpaceID = "space"
	serviceAccess.PayerSpaceID = "space"
	currentReader := &businessCurrentServiceReader{access: serviceAccess}
	contactLinks := &PaidProjectOwnerLinksOptions{
		Roles: ProjectRoleCatalog{Version: "business-query-roles-v1", Roles: []string{"viewer", "contributor", "owner"}, OwnerRole: "owner"},
		Owner: projectContactFixturePort{}, Contacts: projectContactFixturePort{},
	}
	service, err := NewBusinessSharedProjectService(db, &sharedCounterIDs{}, &sharedAuthority{}, func() time.Time { return sharedTestTime }, BusinessSharedProjectOptions{
		AccessPolicy:  BusinessProjectAccessPolicy{GrantVersion: "business-project-v1", Mode: contract4paymentus.ModeLive},
		ServiceReader: currentReader,
		ContactLinks:  contactLinks,
	})
	if err != nil {
		t.Fatal(err)
	}
	const spaceID = "space"
	var projectRef contract4linkage.RelationshipEntityRef
	if len(githubProject) > 0 && githubProject[0] {
		command := githubCommand()
		command.BillingIntent = BillingIntentSpaceBusiness
		created, err := service.CreateGitHubProject(context.Background(), command, githubRepo())
		if err != nil {
			t.Fatal(err)
		}
		projectRef = projectFixtureRef(created.SpaceID, created.SharedProjectID)
	} else {
		command := sharedCommand()
		command.BillingIntent = BillingIntentSpaceBusiness
		created, err := service.Create(context.Background(), command)
		if err != nil {
			t.Fatal(err)
		}
		projectRef = projectFixtureRef(created.SpaceID, created.ProjectID)
	}
	contactRef := contactFixtureRef(spaceID, "external-contact")
	seedProjectContact(t, db, contactRef, actorID, true)
	linkActivityContact(t, db, projectRef, contactRef, string(models4datatug.ProjectRoleViewer))

	scope := contract4paymentus.ServicePurchaseScope{
		Mode: contract4paymentus.ModeLive, SpaceID: spaceID, ServiceID: BusinessProjectServiceID,
	}
	anchor := &contract4paymentus.ServiceInitialServiceStart{
		Version: 1, Scope: scope, PayerID: spaceID, InitiatingActorID: "original-buyer",
		LineageID: "initial-lineage", QuoteID: "initial-quote", QuoteFingerprint: "initial-fingerprint",
		ProviderAccountID: "provider-account", CustomerID: "original-customer", SessionID: "original-session",
		SubscriptionID: "original-subscription", InvoiceID: "initial-invoice", InvoiceLineID: "initial-line",
		PaymentID: "initial-payment", PriceID: "business-price", Currency: "eur", PaymentType: "new_subscription",
		ExecutionGeneration: 1, CashMinor: 19900, CashConfirmed: true, RefundsKnown: true, NoRefunds: true, DisputeResolved: true,
		AnchorUTC:           time.Date(2026, 10, 1, 9, 30, 0, 0, time.UTC),
		InitialPeriodEndUTC: time.Date(2026, 11, 1, 9, 30, 0, 0, time.UTC),
		ObservedAtUTC:       time.Date(2026, 10, 1, 9, 31, 0, 0, time.UTC),
	}
	usageScope := contract4paymentus.UsageScope{
		Mode: scope.Mode, SpaceID: spaceID, ProductID: BusinessProjectProductID,
		PayerID: spaceID, ServiceID: BusinessProjectServiceID,
	}
	periods := &businessUsagePeriodStateReader{states: make(map[contract4paymentus.UsagePeriodRef]contract4paymentus.UsagePeriodState)}
	period, err := contract4paymentus.UsagePeriodForAnchor(usageScope, contract4paymentus.DataTugBusinessUsagePricing(), anchor.AnchorUTC, sharedTestTime)
	if err != nil {
		t.Fatal(err)
	}
	periods.states[period.Ref] = contract4paymentus.UsagePeriodState{Snapshot: period, PayerBinding: contract4paymentus.UsagePeriodPayerBinding{
		Digest: strings.Repeat("a", 64), Scope: period.Ref.Scope, PayerSpaceID: spaceID,
		AccountKind: BusinessProjectAccountKind, OwnerFamily: BusinessProjectOwnerFamily, ProductID: BusinessProjectProductID,
		ProviderAccountID: "provider-account", CustomerID: "original-customer", LineageID: "initial-lineage",
	}}
	access := newBusinessVerifier(t, currentReader, func() time.Time { return sharedTestTime })
	reader, err := NewNativeBusinessActivityBindingReader(BusinessActivityBindingReaderOptions{
		Access:  access,
		Periods: periods,
		InitialStarts: initialServiceStartReaderFunc(func(_ context.Context, tx dal.ReadTransaction, got contract4paymentus.ServicePurchaseScope) (contract4paymentus.ServiceInitialServiceStart, error) {
			if _, writable := tx.(dal.ReadwriteTransaction); writable {
				t.Fatal("initial-service reader received a write transaction")
			}
			if got != scope {
				t.Fatalf("initial-service scope = %+v, want %+v", got, scope)
			}
			return *anchor, nil
		}),
		Contacts: projectContactFixturePort{},
		Actors: activityActorVerifierFunc(func(_ context.Context, tx dal.ReadTransaction, got string) error {
			if _, writable := tx.(dal.ReadwriteTransaction); writable {
				t.Fatal("actor verifier received a write transaction")
			}
			if got != actorID {
				return ErrQueryActivityUnauthorized
			}
			return nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return db, projectRef, contactRef, reader, currentReader, anchor
}

func TestBusinessGitHubMetadataSupportsNativeActivityIssueAndReport(t *testing.T) {
	db, projectRef, _, binding, _, anchor := newBusinessActivityFixture(t, "external-uid", true)
	usageScope := contract4paymentus.UsageScope{
		Mode: contract4paymentus.ModeLive, SpaceID: string(projectRef.SpaceID), ProductID: BusinessProjectProductID,
		PayerID: string(projectRef.SpaceID), ServiceID: BusinessProjectServiceID,
	}
	period, err := contract4paymentus.UsagePeriodForAnchor(usageScope, contract4paymentus.DataTugBusinessUsagePricing(), anchor.AnchorUTC, sharedTestTime)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), queryActivityAuthorityContextKey{}, true)
	ledger, err := subscriptions.NewDalgoUsageLedger(db, queryActivityTestPeriodAuthority{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Open(ctx, period); err != nil {
		t.Fatalf("open activity period: %v", err)
	}
	checkpointRecord, checkpoint := models4datatug.NewQueryActivityPeriodCheckpointRecord(period.Ref)
	*checkpoint = models4datatug.QueryActivityPeriodCheckpoint{
		Version: 1, Period: period.Ref, Snapshot: period, AnchorUTC: anchor.AnchorUTC,
		AnchorProofDigest: strings.Repeat("b", 64), State: models4datatug.QueryActivityCheckpointReady,
		UpdatedAtUTC: dal.NormalizeTime(sharedTestTime),
	}
	if err := checkpoint.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Insert(txCtx, checkpointRecord)
	}); err != nil {
		t.Fatalf("seed ready activity checkpoint: %v", err)
	}
	inbox, err := subscriptions.NewDalgoUsageCorrectionInbox(db, queryActivityTestPeriodAuthority{})
	if err != nil {
		t.Fatal(err)
	}
	activity, err := NewQueryActivityService(contract4paymentus.ModeLive, db, binding, ledger, inbox, func() time.Time { return sharedTestTime })
	if err != nil {
		t.Fatal(err)
	}
	issued, err := activity.IssueContext(ctx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID)
	if err != nil || issued.ContextID == "" {
		t.Fatalf("registered GitHub Business activity context %+v: %v", issued, err)
	}
	reported, err := activity.Report(ctx, "external-uid", string(projectRef.SpaceID), QueryActivityReport{
		ContextID: issued.ContextID, OperationID: "github-query-run-1", Kind: models4datatug.QueryActivityExecutionDispatched,
	})
	if err != nil || !reported.Accepted || reported.ReceiptID == "" {
		t.Fatalf("registered GitHub Business activity report %+v: %v", reported, err)
	}
}

func linkActivityContact(t *testing.T, db dal.DB, projectRef, contactRef contract4linkage.RelationshipEntityRef, role string) {
	t.Helper()
	projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(string(projectRef.SpaceID), projectRef.ItemRef.ItemID)
	contactKeyRecord, _ := models4datatug.NewProjectContactLinkageRecord(contactRef)
	contactValue := new(projectContactFixture)
	contactRecord := record.NewRecordWithData(contactKeyRecord.Key(), contactValue)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Get(ctx, projectRecord); err != nil {
			return err
		}
		if err := tx.Get(ctx, contactRecord); err != nil {
			return err
		}
		projectCommand := contract4linkage.RelationshipItemRolesCommand{
			ItemRef: contactRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesOfItem: []string{role}},
		}
		contactCommand := contract4linkage.RelationshipItemRolesCommand{
			ItemRef: projectRef.ItemRef, Add: &contract4linkage.RolesCommand{RolesToItem: []string{role}},
		}
		if _, err := project.ApplyDirectedRelationshipAndID(sharedTestTime, "linker", projectRef.SpaceID, projectCommand); err != nil {
			return err
		}
		if _, err := contactValue.ApplyDirectedRelationshipAndID(sharedTestTime, "linker", contactRef.SpaceID, contactCommand); err != nil {
			return err
		}
		if err := tx.Set(ctx, projectRecord); err != nil {
			return err
		}
		return tx.Set(ctx, contactRecord)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBusinessActivityBindingUsesExternalProjectContactAndOriginalStart(t *testing.T) {
	db, projectRef, _, reader, current, anchor := newBusinessActivityFixture(t, "external-uid")
	current.access.OwnerSubscriptionID = "replacement-subscription"
	current.access.OwnerGeneration = 5
	current.access.OwnerRevision = 1
	current.access.PaidServiceProofID = "renewal-paid-proof"
	at := sharedTestTime.Add(10 * time.Minute)
	var got BusinessActivityBinding
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		got, err = reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantScope := contract4paymentus.UsageScope{
		Mode: contract4paymentus.ModeLive, SpaceID: string(projectRef.SpaceID), ProductID: BusinessProjectProductID,
		PayerID: string(projectRef.SpaceID), ServiceID: BusinessProjectServiceID,
	}
	wantPeriod, err := contract4paymentus.UsagePeriodForAnchor(wantScope, contract4paymentus.DataTugBusinessUsagePricing(), anchor.AnchorUTC, at)
	if err != nil {
		t.Fatal(err)
	}
	if !got.QueryUseAllowed || got.QueryUseProofID == "" || got.PaidBindingProofID != "renewal-paid-proof" ||
		got.Period != wantPeriod.Ref || got.PeriodStartUTC != wantPeriod.StartUTC || got.PeriodEndUTC != wantPeriod.EndUTC ||
		got.PaidUntilUTC != current.access.EvidenceValidUntilUTC {
		t.Fatalf("Business activity binding = %+v, expected original anchor %s and current paid proof", got, anchor.AnchorUTC)
	}
}

func TestBusinessActivityBindingKeepsNativeFrozenPeriodAcrossPricingRevision(t *testing.T) {
	db, projectRef, _, reader, _, anchor := newBusinessActivityFixture(t, "external-uid")
	at := sharedTestTime.Add(10 * time.Minute)
	usageScope := contract4paymentus.UsageScope{
		Mode: contract4paymentus.ModeLive, SpaceID: string(projectRef.SpaceID), ProductID: BusinessProjectProductID,
		PayerID: string(projectRef.SpaceID), ServiceID: BusinessProjectServiceID,
	}
	current := contract4paymentus.DataTugBusinessUsagePricing()
	currentPeriod, err := contract4paymentus.UsagePeriodForAnchor(usageScope, current, anchor.AnchorUTC, at)
	if err != nil {
		t.Fatal(err)
	}
	frozen := current
	frozen.Version = "2026-11-10"
	frozen.ConfigID = "datatug-business-usage-next"
	frozen.MonthlyOverageUnitMinor += 100
	frozenPeriod, err := contract4paymentus.UsagePeriodForAnchor(usageScope, frozen, anchor.AnchorUTC, at)
	if err != nil {
		t.Fatal(err)
	}
	if !sameBusinessUsageWindow(currentPeriod, frozenPeriod) {
		t.Fatal("test snapshots changed the monthly identity instead of only pricing")
	}
	periods := reader.periods.(*businessUsagePeriodStateReader)
	periods.mu.Lock()
	periods.states[frozenPeriod.Ref] = contract4paymentus.UsagePeriodState{
		Snapshot: frozenPeriod, DistinctMAU: 1,
		PayerBinding: contract4paymentus.UsagePeriodPayerBinding{
			Digest: strings.Repeat("a", 64), Scope: frozenPeriod.Ref.Scope, PayerSpaceID: string(projectRef.SpaceID),
			AccountKind: BusinessProjectAccountKind, OwnerFamily: BusinessProjectOwnerFamily,
			ProductID: BusinessProjectProductID, ProviderAccountID: "provider-account", CustomerID: "original-customer",
			LineageID: "initial-lineage",
		},
	}
	periods.mu.Unlock()
	var got BusinessActivityBinding
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		var err error
		got, err = reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, at)
		return err
	}); err != nil {
		t.Fatalf("binding rejected the native period's frozen config after revision: %v", err)
	}
	if got.Period != frozenPeriod.Ref || got.PeriodStartUTC != frozenPeriod.StartUTC || got.PeriodEndUTC != frozenPeriod.EndUTC {
		t.Fatalf("binding diverged from the native frozen period: %+v / %+v", got, frozenPeriod)
	}
	periods.mu.Lock()
	state := periods.states[frozenPeriod.Ref]
	state.Closed = true
	periods.states[frozenPeriod.Ref] = state
	periods.mu.Unlock()
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, at)
		return err
	}); err == nil {
		t.Fatal("binding admitted new activity to a natively closed period")
	}
	periods.mu.Lock()
	periods.err = errors.New("native period read failed")
	periods.mu.Unlock()
	if err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, at)
		return err
	}); err == nil {
		t.Fatal("binding treated an unreadable native period as an unopened period")
	}
}

func TestBusinessActivityBindingReaderRequiresEveryAuthority(t *testing.T) {
	_, _, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
	base := BusinessActivityBindingReaderOptions{
		Access: reader.access, InitialStarts: reader.initialStarts, Periods: reader.periods, Contacts: reader.contacts, Actors: reader.actors,
	}
	for _, tc := range []struct {
		name   string
		mutate func(*BusinessActivityBindingReaderOptions)
	}{
		{"current service reader", func(o *BusinessActivityBindingReaderOptions) { o.Access = nil }},
		{"initial service start reader", func(o *BusinessActivityBindingReaderOptions) { o.InitialStarts = nil }},
		{"native usage period reader", func(o *BusinessActivityBindingReaderOptions) { o.Periods = nil }},
		{"current contact reader", func(o *BusinessActivityBindingReaderOptions) { o.Contacts = nil }},
		{"authenticated actor verifier", func(o *BusinessActivityBindingReaderOptions) { o.Actors = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			options := base
			tc.mutate(&options)
			if reader, err := NewNativeBusinessActivityBindingReader(options); reader != nil || !errors.Is(err, ErrBusinessActivityBindingUnavailable) {
				t.Fatalf("reader = %v, error = %v; want unavailable", reader, err)
			}
		})
	}
}

func TestBusinessActivityBindingRequiresCurrentProjectAndPaidInterval(t *testing.T) {
	t.Run("missing project", func(t *testing.T) {
		_, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		emptyDB := sneatcoretesting.NewMemoryDB()
		err := emptyDB.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), "missing-project", sharedTestTime)
			return err
		})
		if err == nil {
			t.Fatal("missing project was accepted")
		}
	})

	t.Run("non-protected project", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(string(projectRef.SpaceID), projectRef.ItemRef.ItemID)
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Get(ctx, projectRecord); err != nil {
				return err
			}
			project.Access = "public"
			return tx.Set(ctx, projectRecord)
		}); err != nil {
			t.Fatal(err)
		}
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
			return err
		})
		if !errors.Is(err, ErrQueryActivityUnauthorized) {
			t.Fatalf("non-protected project error = %v, want unauthorized", err)
		}
	})

	t.Run("missing immutable admission", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		admissionRecord, _ := models4datatug.NewProjectAdmissionRecord(string(projectRef.SpaceID), projectRef.ItemRef.ItemID)
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			return tx.Delete(ctx, admissionRecord.Key())
		}); err != nil {
			t.Fatal(err)
		}
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
			return err
		})
		if err == nil {
			t.Fatal("missing immutable admission was accepted")
		}
	})

	t.Run("paid evidence expired at occurrence time", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		at := sharedTestTime.Add(40 * time.Minute)
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, at)
			return err
		})
		if !errors.Is(err, ErrBusinessServiceUnproved) {
			t.Fatalf("binding after paid evidence expiry = %v, want unproved", err)
		}
	})
}

func TestBusinessActivityBindingFailsClosedOnAuthorityReadErrors(t *testing.T) {
	t.Run("contact lookup error", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		reader.contacts = businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			return ProjectContactState{}, errors.New("contact lookup failed")
		})
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
			return err
		})
		if !errors.Is(err, ErrQueryActivityUnavailable) {
			t.Fatalf("contact lookup error = %v, want unavailable", err)
		}
	})

	t.Run("mismatched contact reference", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		reader.contacts = businessActivityContactReaderFunc(func(_ context.Context, _ dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
			ref.ItemRef.ItemID = "different-contact"
			return ProjectContactState{Ref: ref, Exists: true, Active: true, UserID: "external-uid"}, nil
		})
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
			return err
		})
		if !errors.Is(err, ErrSharedProjectConflict) {
			t.Fatalf("mismatched contact reference error = %v, want conflict", err)
		}
	})

	t.Run("initial start read error", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		want := errors.New("initial service proof unavailable")
		reader.initialStarts = initialServiceStartReaderFunc(func(context.Context, dal.ReadTransaction, contract4paymentus.ServicePurchaseScope) (contract4paymentus.ServiceInitialServiceStart, error) {
			return contract4paymentus.ServiceInitialServiceStart{}, want
		})
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
			return err
		})
		if !errors.Is(err, want) {
			t.Fatalf("initial start read error = %v, want original failure", err)
		}
	})
}

func TestBusinessActivityBindingRejectsInvalidOccurrenceAndPreAnchorTime(t *testing.T) {
	t.Run("non-UTC occurrence time", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		localTime := time.Date(2026, 10, 10, 12, 0, 0, 0, time.FixedZone("UTC", 0))
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, localTime)
			return err
		})
		if !errors.Is(err, ErrQueryActivityInvalid) {
			t.Fatalf("non-UTC occurrence error = %v, want invalid", err)
		}
	})

	t.Run("occurrence before original service start", func(t *testing.T) {
		db, projectRef, _, reader, _, anchor := newBusinessActivityFixture(t, "external-uid")
		at := anchor.AnchorUTC.Add(-time.Minute)
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, at)
			return err
		})
		if err == nil {
			t.Fatal("activity before immutable service start was accepted")
		}
	})
}

func TestBusinessActivityBindingRejectsAmbiguousAndMalformedContactEvidence(t *testing.T) {
	t.Run("two contacts for the authenticated UID", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		second := contactFixtureRef(string(projectRef.SpaceID), "second-external-contact")
		seedProjectContact(t, db, second, "external-uid", true)
		linkActivityContact(t, db, projectRef, second, string(models4datatug.ProjectRoleViewer))
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
			return err
		})
		if !errors.Is(err, ErrQueryActivityUnauthorized) {
			t.Fatalf("ambiguous contact evidence error = %v, want unauthorized", err)
		}
	})

	t.Run("empty assignment is not query permission", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		projectRecord, project := models4datatug.NewSharedLinkedProjectRecord(string(projectRef.SpaceID), projectRef.ItemRef.ItemID)
		if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			if err := tx.Get(ctx, projectRecord); err != nil {
				return err
			}
			for _, collections := range project.Related {
				for _, items := range collections {
					for _, item := range items {
						if item != nil {
							item.RolesOfItem = nil
						}
					}
				}
			}
			return tx.Set(ctx, projectRecord)
		}); err != nil {
			t.Fatal(err)
		}
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
			return err
		})
		if !errors.Is(err, ErrQueryActivityUnauthorized) {
			t.Fatalf("empty role assignment error = %v, want unauthorized", err)
		}
	})

	t.Run("corrupt linkage index", func(t *testing.T) {
		db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
		err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
			corruptingTx := malformedBusinessActivityGraphTx{ReadTransaction: tx}
			_, err := reader.ReadCurrentBusinessActivityBinding(ctx, corruptingTx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
			return err
		})
		if !errors.Is(err, ErrQueryActivityUnavailable) {
			t.Fatalf("corrupt linkage index error = %v, want unavailable", err)
		}
	})
}

func TestBusinessActivityBindingRejectsUnverifiedOrBrokenProjectAccess(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, db dal.DB, ref contract4linkage.RelationshipEntityRef, contact contract4linkage.RelationshipEntityRef, current *businessCurrentServiceReader, anchor *contract4paymentus.ServiceInitialServiceStart)
		want  error
	}{
		{
			name: "inactive assigned contact",
			setup: func(t *testing.T, db dal.DB, _ contract4linkage.RelationshipEntityRef, contact contract4linkage.RelationshipEntityRef, _ *businessCurrentServiceReader, _ *contract4paymentus.ServiceInitialServiceStart) {
				r, _ := models4datatug.NewProjectContactLinkageRecord(contact)
				value := &projectContactFixture{WithRelatedAndIDs: emptyProjectLinkage(), UserID: "external-uid", Active: true}
				contactRecord := record.NewRecordWithData(r.Key(), value)
				if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if err := tx.Get(ctx, contactRecord); err != nil {
						return err
					}
					value.Active = false
					return tx.Set(ctx, contactRecord)
				}); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrQueryActivityUnauthorized,
		},
		{
			name: "unapproved role",
			setup: func(t *testing.T, db dal.DB, ref contract4linkage.RelationshipEntityRef, contact contract4linkage.RelationshipEntityRef, _ *businessCurrentServiceReader, _ *contract4paymentus.ServiceInitialServiceStart) {
				linkActivityContact(t, db, ref, contact, "unapproved-role")
			},
			want: ErrSharedProjectUnauthorized,
		},
		{
			name: "missing current grant",
			setup: func(_ *testing.T, _ dal.DB, _ contract4linkage.RelationshipEntityRef, _ contract4linkage.RelationshipEntityRef, current *businessCurrentServiceReader, _ *contract4paymentus.ServiceInitialServiceStart) {
				current.err = ErrBusinessServiceUnproved
			},
			want: ErrBusinessServiceUnproved,
		},
		{
			name: "missing original anchor",
			setup: func(_ *testing.T, _ dal.DB, _ contract4linkage.RelationshipEntityRef, _ contract4linkage.RelationshipEntityRef, _ *businessCurrentServiceReader, anchor *contract4paymentus.ServiceInitialServiceStart) {
				*anchor = contract4paymentus.ServiceInitialServiceStart{}
			},
			want: ErrBusinessServiceUnproved,
		},
		{
			name: "invalid admission record version",
			setup: func(t *testing.T, db dal.DB, ref contract4linkage.RelationshipEntityRef, _ contract4linkage.RelationshipEntityRef, _ *businessCurrentServiceReader, _ *contract4paymentus.ServiceInitialServiceStart) {
				admissionRecord, admission := models4datatug.NewProjectAdmissionRecord(string(ref.SpaceID), ref.ItemRef.ItemID)
				if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
					if err := tx.Get(ctx, admissionRecord); err != nil {
						return err
					}
					receiptRecord, receipt := models4datatug.NewSharedProjectCreateReceiptRecord(admission.SpaceID, admission.CommandID)
					if err := tx.Get(ctx, receiptRecord); err != nil {
						return err
					}
					admission.Version = 1
					admission.Product = "datatug"
					admission.ServiceID = ""
					admission.PlanID = ""
					admission.PaidServiceProofID = ""
					admission.OwnerRevision = 0
					admission.UnlimitedProjects = false
					admission.UnlimitedContacts = false
					admission.LimitsVersion = "limits-v1"
					admission.QuotaBasisDigest = "basis-digest"
					admission.QuotaRevision = 1
					admission.ProtectedProjectsLimit = 5
					admission.ProtectedUsersLimit = 5
					receipt.Version = 1
					receipt.Product = "datatug"
					d := models4datatug.PaidSharedProjectCreateDigest(receipt.ActorID, receipt.SpaceID, receipt.CommandID, receipt.Title, receipt.PayerID, receipt.Mode, receipt.Product)
					receipt.RequestDigest = d
					admission.RequestDigest = d

					if err := tx.Set(ctx, admissionRecord); err != nil {
						return err
					}
					return tx.Set(ctx, receiptRecord)
				}); err != nil {
					t.Fatal(err)
				}
			},
			want: ErrQueryActivityUnauthorized,
		},
		{
			name: "missing paid service proof",
			setup: func(_ *testing.T, _ dal.DB, _ contract4linkage.RelationshipEntityRef, _ contract4linkage.RelationshipEntityRef, current *businessCurrentServiceReader, _ *contract4paymentus.ServiceInitialServiceStart) {
				current.access.PaidServiceProofID = ""
			},
			want: ErrBusinessServiceUnproved,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, projectRef, contactRef, reader, current, anchor := newBusinessActivityFixture(t, "external-uid")
			tc.setup(t, db, projectRef, contactRef, current, anchor)
			err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
				_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
				return err
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("reader error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestBusinessActivityBindingRejectsNonReciprocalProjectGraph(t *testing.T) {
	db, projectRef, contactRef, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
	r, _ := models4datatug.NewProjectContactLinkageRecord(contactRef)
	value := new(projectContactFixture)
	contactRecord := record.NewRecordWithData(r.Key(), value)
	if err := db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if err := tx.Get(ctx, contactRecord); err != nil {
			return err
		}
		value.Related = nil
		value.RelatedIDs = []string{contract4linkage.NoRelatedID}
		return tx.Set(ctx, contactRecord)
	}); err != nil {
		t.Fatal(err)
	}
	err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "external-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
		return err
	})
	if !errors.Is(err, ErrSharedProjectConflict) {
		t.Fatalf("broken reciprocal link error = %v, want conflict", err)
	}
}

func TestBusinessActivityBindingRequiresVerifiedActorIdentity(t *testing.T) {
	db, projectRef, _, reader, _, _ := newBusinessActivityFixture(t, "external-uid")
	err := db.RunReadonlyTransaction(context.Background(), func(ctx context.Context, tx dal.ReadTransaction) error {
		_, err := reader.ReadCurrentBusinessActivityBinding(ctx, tx, "different-uid", string(projectRef.SpaceID), projectRef.ItemRef.ItemID, sharedTestTime)
		return err
	})
	if !errors.Is(err, ErrQueryActivityUnauthorized) {
		t.Fatalf("wrong verified actor error = %v, want unauthorized", err)
	}
}

func TestBusinessActivityQueryRolePermissionMustBeExplicit(t *testing.T) {
	if hasQueryUseRole([]string{"reader", "runner"}, map[string]bool{"reader": false, "runner": true}) != true ||
		hasQueryUseRole([]string{"reader"}, map[string]bool{"reader": false}) ||
		hasQueryUseRole([]string{"unknown"}, map[string]bool{"reader": true}) {
		t.Fatal("query-use role resolution did not require an explicit permitted role")
	}
	if !slices.Equal([]string{"runner"}, queryUseRoles([]string{"reader", "runner"}, map[string]bool{"reader": false, "runner": true})) {
		t.Fatal("query-use permission projection returned unexpected roles")
	}
}

func TestValidBusinessPayerDigest(t *testing.T) {
	if validBusinessPayerDigest("short") {
		t.Fatal("expected false for short digest")
	}
	if validBusinessPayerDigest(strings.Repeat("z", 64)) {
		t.Fatal("expected false for invalid hex")
	}
	if !validBusinessPayerDigest(strings.Repeat("a", 64)) {
		t.Fatal("expected true for valid hex")
	}
}
