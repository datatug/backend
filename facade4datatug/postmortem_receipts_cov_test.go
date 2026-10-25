package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-cli/pkg/watch"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
)

// postmortemCoverageForeignDB exposes a non-Firestore adapter so native Watch
// store construction fails after authorization has already succeeded.
type postmortemCoverageForeignDB struct{ dal.DB }

func (postmortemCoverageForeignDB) Adapter() dal.Adapter {
	return dal.NewAdapter("git", "postmortem-coverage")
}

func postmortemCoverageCheck() detective.Check {
	one := apicontract.NewIntegerValue("1")
	return detective.Check{
		ID:    "coverage-check",
		Title: "Coverage check",
		Inputs: []detective.Input{{
			Name: "order_id", Type: "integer", Cardinality: "scalar", Required: true,
		}},
		Steps: []detective.Step{{
			ID: "receipt", Kind: "query", QueryID: "shipping/receipt",
			Bindings:   []detective.Binding{{Input: "order_id", FromInput: "order_id"}},
			Validators: []detective.Validator{{ID: "one-receipt", Scope: "set", Kind: "row-count", Severity: "error", Expected: &one}},
		}},
	}
}

func TestPostmortemCoverageNativeReceiptLookup(t *testing.T) {
	cloud := newWatchAuthorityFixture(t)
	native := &NativePostmortemPromoter{Detective: cloud.s.detective}
	item := m.WorkItem{SpaceID: cloud.scope.SpaceID, ProjectID: cloud.scope.ProjectID}
	ctx := context.Background()

	// nil promoter and nil Detective.
	var nilPromoter *NativePostmortemPromoter
	if _, _, _, err := nilPromoter.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "query"}, "coverage-nil-promoter"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("nil promoter: %v", err)
	}
	if _, _, _, err := (&NativePostmortemPromoter{}).Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "query"}, "coverage-nil-detective"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("nil detective: %v", err)
	}

	// Malformed and non-read-only queries are rejected before any receipt read.
	if _, _, _, err := native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "query", DTO: json.RawMessage(`{`)}, "coverage-bad-query"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("malformed query: %v", err)
	}
	unsafe := shippingSQLDefinition("SELECT 1; DELETE FROM requests")
	unsafeJSON, _ := json.Marshal(unsafe)
	if _, _, _, err := native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "query", DTO: unsafeJSON}, "coverage-unsafe-query"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unsafe query: %v", err)
	}

	// Malformed Check DTOs are rejected inside the transaction.
	if _, _, _, err := native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "check", DTO: json.RawMessage(`{`)}, "coverage-bad-check"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("malformed check: %v", err)
	}

	// Unsupported native kinds are invalid rather than silently ignored.
	if _, _, _, err := native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "unsupported", DTO: json.RawMessage(`{}`)}, "coverage-unsupported"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("unsupported kind: %v", err)
	}

	// A receipt read failure propagates instead of being treated as absent.
	originalDB := cloud.s.detective.project.db
	cloud.s.detective.project.db = watchAuthorityFaultDB{originalDB, &watchAuthorityFault{kind: "get", table: m.DetectiveReceiptsCollection, at: 1}}
	requested := postmortemCoverageCheck()
	requestedJSON, _ := json.Marshal(requested)
	_, _, _, err := native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "check", DTO: requestedJSON}, "coverage-read-error")
	cloud.s.detective.project.db = originalDB
	if !errors.Is(err, errWatchAuthority) {
		t.Fatalf("receipt read failure: %v", err)
	}

	seedReceipt := func(operation string, requested detective.Check, accepted detective.Check) {
		t.Helper()
		request := HostedDetectiveAction{Storage: "firestore", SpaceID: item.SpaceID, OperationID: operation, ActionRequest: detective.ActionRequest{Project: item.ProjectID, Type: "save-check", Check: &requested}}
		digest, e := m.DetectiveRequestDigest(item.SpaceID, item.ProjectID, "actor", request.Type, struct {
			IfMatch int64                   `json:"ifMatch"`
			Action  detective.ActionRequest `json:"action"`
		}{request.IfMatch, request.ActionRequest})
		if e != nil {
			t.Fatal(e)
		}
		response, e := json.Marshal(HostedDetectiveResponse{ActionResponse: detective.ActionResponse{Check: &accepted}})
		if e != nil {
			t.Fatal(e)
		}
		if e = cloud.s.detective.project.db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			r, receipt := m.NewDetectiveReceiptRecord(item.SpaceID, item.ProjectID, "actor", operation)
			*receipt = m.DetectiveReceipt{Version: 1, SpaceID: item.SpaceID, ProjectID: item.ProjectID, ActorID: "actor", OperationID: operation, Action: "save-check", RequestDigest: digest, Response: response, CreatedAt: sharedTestTime}
			return tx.Insert(ctx, r)
		}); e != nil {
			t.Fatal(e)
		}
	}

	// An accepted response that no longer validates is a conflict.
	invalid := detective.Check{ID: requested.ID, Version: 4}
	seedReceipt("coverage-invalid-accepted", requested, invalid)
	if _, _, _, err = native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "check", DTO: requestedJSON}, "coverage-invalid-accepted"); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("invalid accepted check: %v", err)
	}

	// A valid accepted response with different content is a conflict.
	requestedForMismatch := requested
	requestedForMismatch.Title = "Coverage requested"
	requestedMismatchJSON, _ := json.Marshal(requestedForMismatch)
	accepted := requestedForMismatch
	accepted.Title = "Coverage accepted"
	accepted.Version = 5
	seedReceipt("coverage-mismatched-accepted", requestedForMismatch, accepted)
	if _, _, _, err = native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "check", DTO: requestedMismatchJSON}, "coverage-mismatched-accepted"); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("mismatched accepted check: %v", err)
	}
}

func TestPostmortemCoverageNativeReceiptLookupWatch(t *testing.T) {
	cloud := newWatchAuthorityFixture(t)
	ctx := context.Background()
	item := m.WorkItem{SpaceID: cloud.scope.SpaceID, ProjectID: cloud.scope.ProjectID}
	definition := cloud.definition
	definition.ID = "coverage-watch"
	definitionJSON, _ := json.Marshal(definition)
	proposal := m.PostmortemRecommendation{Kind: "watch", DTO: definitionJSON}
	native := &NativePostmortemPromoter{Detective: cloud.s.detective, Watch: cloud.s}

	// No Watch coordinator configured.
	if _, _, _, err := (&NativePostmortemPromoter{Detective: cloud.s.detective}).Lookup(ctx, "actor", item, proposal, "coverage-watch-offline"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("offline watch: %v", err)
	}

	// Malformed definition JSON.
	if _, _, _, err := native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "watch", DTO: json.RawMessage(`{`)}, "coverage-watch-malformed"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("malformed watch: %v", err)
	}

	// Authorization failure for an environment the actor cannot read.
	unavailable := definition
	unavailable.Environment = "warehouse"
	unavailableJSON, _ := json.Marshal(unavailable)
	if _, _, _, err := native.Lookup(ctx, "actor", item, m.PostmortemRecommendation{Kind: "watch", DTO: unavailableJSON}, "coverage-watch-forbidden"); !errors.Is(err, watch.ErrForbidden) {
		t.Fatalf("forbidden environment: %v", err)
	}

	// Store construction fails when the host database is not Firestore.
	foreignDB := *cloud.s
	foreignDB.db = postmortemCoverageForeignDB{cloud.s.db}
	foreign := &NativePostmortemPromoter{Detective: cloud.s.detective, Watch: &foreignDB}
	if _, _, _, err := foreign.Lookup(ctx, "actor", item, proposal, "coverage-watch-store"); !errors.Is(err, watch.ErrInvalid) {
		t.Fatalf("non-firestore store: %v", err)
	}

	// A currently paid identity is admitted without activating the saved Watch.
	paid := *cloud.s
	paid.now = func() time.Time { return sharedTestTime }
	paidPromoter := &NativePostmortemPromoter{Detective: cloud.s.detective, Watch: &paid}
	if _, _, err := paidPromoter.Save(ctx, "actor", item, proposal, "coverage-watch-save"); err != nil {
		t.Fatal(err)
	}
	target, version, found, err := paidPromoter.Lookup(ctx, "actor", item, proposal, "coverage-watch-save")
	if err != nil || !found || target.ID != definition.ID || target.Environment != "demo" || version != "1" {
		t.Fatalf("paid receipt lookup: target=%+v version=%q found=%v err=%v", target, version, found, err)
	}

	// A missing operation receipt is not proof of a save.
	if _, _, found, err = paidPromoter.Lookup(ctx, "actor", item, proposal, "coverage-watch-missing"); err != nil || found {
		t.Fatalf("missing watch receipt: found=%v err=%v", found, err)
	}

	// A receipt whose sources no longer admit is rejected.
	denying := *cloud.s
	denying.bundleCodec = &watchBundleCodec{
		marshal: json.Marshal,
		catalog: func(context.Context, string, string, detective.CatalogReader) (detective.Catalog, error) {
			return detective.Catalog{}, errWatchAuthority
		},
		sources: watchQuerySources,
	}
	denyingPromoter := &NativePostmortemPromoter{Detective: cloud.s.detective, Watch: &denying}
	if _, _, found, err = denyingPromoter.Lookup(ctx, "actor", item, proposal, "coverage-watch-save"); err == nil || found {
		t.Fatalf("unadmitted watch receipt: found=%v err=%v", found, err)
	}
}

func TestPostmortemCoverageNativeGuardRejections(t *testing.T) {
	f, s, d := postmortemFixture(t)
	item := d.Work.Item
	chosen := m.PostmortemRecommendation{ID: "coverage-proposal", Kind: "query", Revision: 1}
	operation := "coverage-promotion"

	// A viewer has readable access but no write capability.
	ref := contactFixtureRef(f.space, "coverage-reader")
	seedProjectContact(t, f.db, ref, "coverage-reader", true)
	linkActivityContact(t, f.db, projectFixtureRef(f.space, f.project), ref, "viewer")

	runGuard := func(promotionCtx context.Context, actor, kind, op string) error {
		t.Helper()
		return f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
			return guardNativePostmortemWrite(promotionCtx, tx, actor, f.space, f.project, kind, op)
		})
	}
	action := func(actor, op string, version int64) m.PostmortemAction {
		return m.PostmortemAction{SpaceID: f.space, ProjectID: f.project, ItemID: item.ID, ExpectedVersion: version, OperationID: op, Action: "promote", ProposalID: chosen.ID}
	}

	// The guard only admits the exact write it was created for.
	actorAction := action("actor", "coverage-client", item.Version)
	promotionCtx := s.nativePromotionContext(f.ctx, "actor", actorAction, chosen, operation)
	if err := runGuard(promotionCtx, "actor", "check", operation); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("guard kind mismatch: %v", err)
	}

	// A non-editor is rejected after access reads succeed.
	if e := f.db.RunReadonlyTransaction(f.ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		access, e := f.s.access(ctx, tx, "coverage-reader", f.space, f.project)
		if e != nil {
			return e
		}
		if access.capabilities("coverage-reader", &item).CanEdit {
			return errors.New("coverage reader unexpectedly has edit capability")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	readerAction := action("coverage-reader", "coverage-reader-client", item.Version)
	readerCtx := s.nativePromotionContext(f.ctx, "coverage-reader", readerAction, chosen, operation)
	if err := runGuard(readerCtx, "coverage-reader", "query", operation); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("guard unauthorized: %v", err)
	}

	// A stale expected work version is a conflict.
	staleAction := action("actor", "coverage-client", item.Version+1)
	staleCtx := s.nativePromotionContext(f.ctx, "actor", staleAction, chosen, operation)
	if err := runGuard(staleCtx, "actor", "query", operation); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("guard stale version: %v", err)
	}

	// A missing promotion intent is a conflict, not an unconfirmed effect.
	if err := runGuard(promotionCtx, "actor", "query", operation); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("guard missing intent: %v", err)
	}

	seedIntent := func(itemID string, workVersion int64, rec m.PostmortemRecommendation, r m.PostmortemAction, op string, revision int64) {
		t.Helper()
		intent := postmortemPromotionIntent{
			WorkItemID: itemID, Actor: "actor", Digest: workHash(rec), Operation: op,
			State: "pending", ProposalID: rec.ID, ProposalRevision: rec.Revision,
			WorkVersion: workVersion, ClientOperationID: r.OperationID,
			RequestDigest: workHash(r), ReportRevision: revision,
		}
		if e := f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
			u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
			if e := u.put(ctx, "postmortemPromotions", itemID, 1, intent); e != nil {
				return e
			}
			return u.flush(ctx)
		}); e != nil {
			t.Fatal(e)
		}
	}

	// A pending intent without an approved recommendation is a conflict.
	seedIntent(item.ID, item.Version, chosen, actorAction, operation, 0)
	if err := runGuard(promotionCtx, "actor", "query", operation); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("guard unapproved recommendation: %v", err)
	}

	// Capacity is refreshed from the current report revision inside the guard.
	// One postmortem per parent: the capacity report needs its own closed case.
	parent := f.create("case")
	parent = f.action(m.WorkAction{Action: "transition", ItemID: parent.Item.ID, ExpectedVersion: parent.Item.Version, Status: "closed", Summary: "Closed"})
	created := f.action(m.WorkAction{Action: "create", ParentID: parent.Item.ID, ParentVersion: parent.Item.Version, Inheritance: "snapshot", Draft: &m.WorkDraft{Type: "postmortem", Title: "Coverage capacity report", Priority: "normal"}})
	detail, e := s.Get(f.ctx, "actor", f.space, f.project, created.Item.ID)
	if e != nil {
		t.Fatal(e)
	}
	detail = postmortemCommand(t, f, s, detail, "coverage-capacity-save", m.PostmortemAction{Action: "save", Draft: &m.PostmortemDraft{Sections: []m.PostmortemSection{{Name: "root-cause", Text: "Unknown", Classification: "unknown"}}, Recommendations: []m.PostmortemRecommendation{}}})
	e = f.db.RunReadwriteTransaction(f.ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		w, err := readWork(ctx, tx, f.space, f.project, detail.Work.Item.ID)
		if err != nil {
			return err
		}
		report, err := currentPostmortem(ctx, tx, w)
		if err != nil {
			return err
		}
		report.Revision = 50
		w.Postmortem.Revision = 50
		u := &workUnit{tx: tx, space: f.space, project: f.project, at: sharedTestTime}
		if err = putPostmortemRevision(ctx, u, report); err != nil {
			return err
		}
		if err = u.put(ctx, m.WorkItemsCollection, w.ID, w.Version, w); err != nil {
			return err
		}
		return u.flush(ctx)
	})
	if e != nil {
		t.Fatal(e)
	}
	capacityAction := action("actor", "coverage-capacity-client", detail.Work.Item.Version)
	capacityAction.ItemID = detail.Work.Item.ID
	seedIntent(detail.Work.Item.ID, detail.Work.Item.Version, chosen, capacityAction, "coverage-capacity", 50)
	capacityCtx := s.nativePromotionContext(f.ctx, "actor", capacityAction, chosen, "coverage-capacity")
	if err := runGuard(capacityCtx, "actor", "query", "coverage-capacity"); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("guard capacity: %v", err)
	}
}
