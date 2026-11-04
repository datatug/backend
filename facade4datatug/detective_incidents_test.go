package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/apicontract"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/investigation"
)

type hostedIncidentFixture struct {
	calls     int
	mutations map[string]incidents.CreateMutation
	items     map[string]incidents.Incident
	listErr   error
	readErr   error
	listItems []incidents.Incident
}

func TestIncidentCaseContextKeepsCanonicalScalarIdentityAndIgnoresUnrelatedFacts(t *testing.T) {
	scope := incidents.ProjectRef{StoreID: "firestore", ProjectID: "invoices", Environment: "demo"}
	value := apicontract.NewIntegerValue("7")
	context := map[string]detective.InputValue{"invoice_id": {Scalar: &value}}
	facts, err := caseIncidentFacts(detective.Case{Context: context}, scope)
	if err != nil || len(facts) != 1 || facts[0].ID != "detective:scalar:invoice_id" || facts[0].Entity != "case" || facts[0].Field != "invoice_id" {
		t.Fatalf("server-generated scalar identity: %+v %v", facts, err)
	}
	foreign := facts[0]
	otherScope := scope
	otherScope.ProjectID = "another-project"
	foreign.Scope = &otherScope
	foreign.ID, foreign.Field = "detective:scalar:foreign_id", "foreign_id"
	unrelated := investigation.Fact{ID: "ticket-status", Entity: "ticket", Field: "status", Value: investigation.NewStringValue("open"), Origin: investigation.FactOriginContext, Scope: &scope}
	item := incidents.Incident{CanonicalContext: investigation.Context{Facts: []investigation.Fact{facts[0], unrelated, foreign}}}
	decoded, err := incidentCaseContext(item, scope)
	if err != nil || !reflect.DeepEqual(decoded, context) {
		t.Fatalf("unrelated or foreign Incident fact changed Case context: %+v %v", decoded, err)
	}
	for _, change := range []struct {
		name string
		edit func(*investigation.Fact)
	}{
		{name: "id", edit: func(f *investigation.Fact) { f.ID = "detective:scalar:other_id" }},
		{name: "entity", edit: func(f *investigation.Fact) { f.Entity = "ticket" }},
		{name: "field", edit: func(f *investigation.Fact) { f.Field = "other_id" }},
		{name: "condition", edit: func(f *investigation.Fact) { f.Condition = investigation.FactConditionEqual }},
		{name: "untagged-case-scalar", edit: func(f *investigation.Fact) { f.ID = "invoice_id" }},
	} {
		broken := facts[0]
		change.edit(&broken)
		item.CanonicalContext.Facts = []investigation.Fact{broken}
		if _, err := incidentCaseContext(item, scope); !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("changed scalar %s narrowed cohort: %v", change.name, err)
		}
	}
}

func TestIncidentStartCaseRespectsCaseCatalogCapacity(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "capacity-demo"})
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "capacity-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "capacity-case", Title: "Initial case"}}})
	if err != nil {
		t.Fatal(err)
	}
	linked, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "capacity-incident", Type: "create", CaseID: first.Case.ID, IfMatch: first.Case.Version, Environment: "demo", Title: "Incident"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		for i := 1; i < detectiveCatalogLimit; i++ {
			id := fmt.Sprintf("capacity-%03d", i)
			r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, id)
			if err := writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, id, 1, detective.Case{ID: id, Title: id, Version: 1, Status: "active"}, sharedTestTime); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "capacity-start-case", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "case-over-limit", Title: "Overflow"}})
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("start-case bypassed catalog capacity: %v", err)
	}
}

func TestIncidentCreateRejectsFullCaseBeforeProviderAndReceiptsLaterCapacity(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "incident-ref-capacity-demo"})
	if err != nil {
		t.Fatal(err)
	}
	full, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "incident-full-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "incident-full-case", Title: "Already linked"}}})
	if err != nil || full.Case == nil {
		t.Fatalf("full Case fixture: %+v %v", full, err)
	}
	late, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "incident-later-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "incident-later-case", Title: "Capacity may change"}}})
	if err != nil || late.Case == nil {
		t.Fatalf("later Case fixture: %+v %v", late, err)
	}
	fillCase := func(caseID string) int64 {
		t.Helper()
		var version int64
		if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			r, doc, err := readDetectiveDocument(txCtx, tx, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseID)
			if err != nil {
				return err
			}
			var c detective.Case
			if err := json.Unmarshal(doc.Payload, &c); err != nil {
				return err
			}
			for i := 0; i < 20; i++ {
				c.IncidentRefs = append(c.IncidentRefs, fmt.Sprintf("historic-incident-%02d", i))
			}
			c.Version++
			version = c.Version
			return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseID, c.Version, c, sharedTestTime)
		}); err != nil {
			t.Fatal(err)
		}
		return version
	}
	fullVersion := fillCase(full.Case.ID)
	preflight := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "incident-full-reject", IfMatch: fullVersion, Type: "create", CaseID: full.Case.ID, Environment: "demo", Title: "Should not create"}
	if _, err := service.IncidentAction(ctx, "actor", preflight); !errors.Is(err, ErrDetectiveCapacity) || store.calls != 0 {
		t.Fatalf("full Case created orphan Incident: %v calls=%d", err, store.calls)
	}
	lateRequest := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "incident-capacity-after-accept", IfMatch: late.Case.Version, Type: "create", CaseID: late.Case.ID, Environment: "demo", Title: "Keep created identity"}
	digest, err := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", lateRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.acceptIncidentCreate(ctx, "actor", lateRequest, digest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo")); err != nil {
		t.Fatalf("accept before concurrent capacity change: %v", err)
	}
	fillCase(late.Case.ID)
	pending, err := service.IncidentAction(ctx, "actor", lateRequest)
	if err != nil || pending.Incident.Ref.IncidentID == "" || pending.Case != nil || pending.CaseLinkStatus != "link-pending" || pending.LinkPendingReason != "case-capacity" || pending.Receipt != lateRequest.OperationID || store.calls != 1 {
		t.Fatalf("post-accept capacity lost Incident receipt: %+v %v calls=%d", pending, err, store.calls)
	}
	replayed, err := service.IncidentAction(ctx, "actor", lateRequest)
	if err != nil || replayed.Receipt != pending.Receipt || replayed.Incident.Ref != pending.Incident.Ref || store.calls != 1 {
		t.Fatalf("post-accept capacity retry created duplicate: %+v %v calls=%d", replayed, err, store.calls)
	}
}

func (f *hostedIncidentFixture) Create(_ context.Context, mutation incidents.CreateMutation) (incidents.CreateResult, error) {
	if err := mutation.Validate(); err != nil {
		return incidents.CreateResult{}, err
	}
	f.calls++
	if previous, ok := f.mutations[mutation.MutationID]; ok {
		if !reflect.DeepEqual(previous, mutation) {
			return incidents.CreateResult{}, incidents.ErrMutationConflict
		}
		return incidents.CreateResult{Projection: f.items["INC-1"], Replayed: true}, nil
	}
	f.mutations[mutation.MutationID] = mutation
	item := incidents.Incident{Ref: incidents.IncidentRef{StoreID: mutation.StoreID, IncidentID: "INC-1"}, UID: mutation.UID, Title: mutation.Title, Description: mutation.Description, Status: incidents.StatusOpen, Projects: []incidents.ProjectRef{mutation.PrimaryProject}, CanonicalContext: mutation.CanonicalContext, Participants: []incidents.Participant{{Actor: mutation.Reporter, Role: incidents.ParticipantReporter}}, LastSeq: 1}
	f.items["INC-1"] = item
	return incidents.CreateResult{Projection: item}, nil
}
func (f *hostedIncidentFixture) Projection(_ context.Context, ref incidents.IncidentRef, _ *time.Time) (incidents.Incident, error) {
	if f.readErr != nil {
		return incidents.Incident{}, f.readErr
	}
	item, ok := f.items[ref.IncidentID]
	if !ok || item.Ref != ref {
		return incidents.Incident{}, errors.New("missing incident")
	}
	return item, nil
}
func (*hostedIncidentFixture) Append(context.Context, incidents.Mutation) (incidents.AppendResult, error) {
	return incidents.AppendResult{}, ErrDetectiveUnavailable
}
func (*hostedIncidentFixture) Events(context.Context, incidents.IncidentRef, uint64) ([]incidents.Event, error) {
	return nil, ErrDetectiveUnavailable
}
func (*hostedIncidentFixture) Merge(context.Context, incidents.MergeMutation) (incidents.MergeResult, error) {
	return incidents.MergeResult{}, ErrDetectiveUnavailable
}
func (f *hostedIncidentFixture) List(_ context.Context, query incidents.CandidateListQuery) ([]incidents.Incident, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.listItems != nil {
		return f.listItems, nil
	}
	var result []incidents.Incident
	for _, item := range f.items {
		if len(item.Projects) == 1 && item.Projects[0] == (incidents.ProjectRef{StoreID: query.ProjectStoreID, ProjectID: query.ProjectID, Environment: query.Environment}) {
			result = append(result, item)
		}
	}
	return result, nil
}
func (*hostedIncidentFixture) Watch(context.Context, incidents.WatchQuery) (incidents.EventStream, error) {
	return nil, ErrDetectiveUnavailable
}

func TestHostedIncidentFirstCreateReadAndStartCase(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "incident-first-demo"})
	if err != nil {
		t.Fatal(err)
	}
	value := apicontract.NewIntegerValue("11039")
	request := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "incident-first-create", Type: "create", Environment: "demo", Title: "Order delayed", Description: "Unshipped order", Context: map[string]detective.InputValue{"order_id": {Scalar: &value}}}
	created, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || created.Case != nil || created.CaseLinkStatus != "" || created.Incident.Ref.IncidentID != "INC-1" || store.calls != 1 {
		t.Fatalf("case-free create: %+v, calls=%d, err=%v", created, store.calls, err)
	}
	if got := len(store.mutations[request.OperationID].CanonicalContext.Facts); got != 1 {
		t.Fatalf("stored context facts=%d", got)
	}
	replayed, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || replayed.Receipt != created.Receipt || replayed.Incident.Ref != created.Incident.Ref || store.calls != 1 {
		t.Fatalf("retry allocated another incident: %+v, calls=%d, err=%v", replayed, store.calls, err)
	}
	conflict := request
	conflict.Title = "Different"
	if _, err := service.IncidentAction(ctx, "actor", conflict); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("changed retry: %v", err)
	}
	page, err := service.ProjectIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo")
	if err != nil || len(page.Incidents) != 1 || page.Incidents[0].Ref != created.Incident.Ref {
		t.Fatalf("project list: %+v, err=%v", page, err)
	}
	detail, err := service.ProjectIncident(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", created.Incident.Ref.String())
	if err != nil || detail.Incident.Ref != created.Incident.Ref || len(detail.Incident.CanonicalContext.Facts) != 1 {
		t.Fatalf("project detail: %+v, err=%v", detail, err)
	}
	store.listErr = ErrDetectiveUnavailable
	if _, err := service.ProjectIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("provider list failure: %v", err)
	}
	store.listErr = nil
	store.readErr = ErrDetectiveUnavailable
	if _, err := service.ProjectIncident(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", created.Incident.Ref.String()); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("provider detail failure: %v", err)
	}
	store.readErr = nil
	for _, actor := range []string{"other", ""} {
		if _, err := service.ProjectIncidents(ctx, actor, ref.SpaceID, ref.ProjectID, "demo"); err == nil {
			t.Fatalf("foreign actor %q listed incidents", actor)
		}
		if _, err := service.ProjectIncident(ctx, actor, ref.SpaceID, ref.ProjectID, "demo", created.Incident.Ref.String()); err == nil {
			t.Fatalf("foreign actor %q read incident", actor)
		}
	}
	if _, err := service.ProjectIncident(ctx, "actor", ref.SpaceID, ref.ProjectID, "other", created.Incident.Ref.String()); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign environment: %v", err)
	}
	if _, err := service.ProjectIncident(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", "other-store/INC-1"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign store: %v", err)
	}
	if _, err := service.ProjectIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "other"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign list environment: %v", err)
	}
	if _, err := service.ProjectIncidents(ctx, "actor", ref.SpaceID, "other", "demo"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign project list: %v", err)
	}
	if _, err := service.ProjectIncident(ctx, "actor", ref.SpaceID, "other", "demo", created.Incident.Ref.String()); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign project detail: %v", err)
	}
	// A Space member learns nothing more than a denial here: a missing project
	// reaches authorizeIncidentRead as not-found, not as a project denial.
	seedSpaceDirectoryMember(t, db, ref.SpaceID, "spacemember")
	if _, err := service.ProjectIncidents(ctx, "spacemember", ref.SpaceID, "other", "demo"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("member missing project list: %v", err)
	}
	var absent *DetectiveService
	if _, err := absent.ProjectIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("missing list service: %v", err)
	}
	if _, err := absent.ProjectIncident(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", created.Incident.Ref.String()); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("missing detail service: %v", err)
	}
	if _, err := service.ProjectIncident(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", "bad-ref"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("malformed incident ref: %v", err)
	}
	invalid := request
	invalid.OperationID = "incident-first-if-match"
	invalid.IfMatch = 1
	if _, err := service.IncidentAction(ctx, "actor", invalid); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("case-free create accepted Case revision: %v", err)
	}
	invalid = request
	invalid.OperationID = "incident-first-invalid-context"
	invalid.Context = map[string]detective.InputValue{"bad name": {Scalar: &value}}
	if _, err := service.IncidentAction(ctx, "actor", invalid); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("case-free create accepted invalid context: %v", err)
	}
	invalid = HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "invalid-link-context", Type: "link", CaseID: "some-case", IncidentRef: created.Incident.Ref.String(), Environment: "demo", Context: request.Context}
	if _, err := service.IncidentAction(ctx, "actor", invalid); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("link accepted create context: %v", err)
	}
	invalid = HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "invalid-start-context", Type: "start-case", IncidentRef: created.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "not-created", Title: "No"}, Context: request.Context}
	if _, err := service.IncidentAction(ctx, "actor", invalid); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("start-case accepted create context: %v", err)
	}
	original := store.items["INC-1"]
	foreign := original
	foreign.Projects = []incidents.ProjectRef{{StoreID: "firestore", ProjectID: "other", Environment: "demo"}}
	store.listItems = []incidents.Incident{foreign}
	if _, err := service.ProjectIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo"); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign list projection exposed: %v", err)
	}
	store.listItems = nil
	store.items["INC-1"] = foreign
	if _, err := service.ProjectIncident(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo", created.Incident.Ref.String()); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign projection exposed: %v", err)
	}
	store.items["INC-1"] = original
	previousBound := hostedIncidentListMaxIncidents
	hostedIncidentListMaxIncidents = 0
	defer func() { hostedIncidentListMaxIncidents = previousBound }()
	if _, err := service.ProjectIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "demo"); !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("oversize catalog silently truncated: %v", err)
	}
	hostedIncidentListMaxIncidents = previousBound
	started, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "incident-first-case", Type: "start-case", IncidentRef: created.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "case-after-incident", Title: "Investigate", Context: map[string]detective.InputValue{"forged": {Scalar: &value}}}})
	if err != nil || started.Case == nil || !reflect.DeepEqual(started.Case.Context, request.Context) || len(started.Case.IncidentRefs) != 1 || started.Case.IncidentRefs[0] != created.Incident.Ref.String() {
		t.Fatalf("start case lost context/link: %+v, err=%v", started, err)
	}
	if store.items["INC-1"].LastSeq != 1 {
		t.Fatal("starting Case mutated Incident lifecycle")
	}
}

func TestHostedIncidentFirstCreateRetriesAfterReceiptTransactionFailure(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "incident-first-receipt-demo"})
	if err != nil {
		t.Fatal(err)
	}
	request := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "incident-first-receipt", Type: "create", Environment: "demo", Title: "Delayed order"}
	baseDB := project.db
	audits := 0
	project.db = incidentFaultDB{DB: baseDB, wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		return &failSecondIncidentAuditTx{ReadwriteTransaction: tx, audits: &audits}
	}}
	if _, err := service.IncidentAction(ctx, "actor", request); err == nil || store.calls != 1 {
		t.Fatalf("expected finalization failure after Incident creation, calls=%d err=%v", store.calls, err)
	}
	project.db = baseDB
	result, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || result.Incident.Ref.IncidentID != "INC-1" || result.Case != nil || store.calls != 2 || len(store.mutations) != 1 {
		t.Fatalf("retry created new Incident or Case: %+v calls=%d mutations=%d err=%v", result, store.calls, len(store.mutations), err)
	}
}

type failSecondIncidentAuditTx struct {
	dal.ReadwriteTransaction
	audits *int
}

func (tx *failSecondIncidentAuditTx) Insert(ctx context.Context, item record.Record, opts ...dal.InsertOption) error {
	if item.Key() != nil && strings.Contains(item.Key().String(), models4datatug.DetectiveAuditCollection) {
		*tx.audits++
		if *tx.audits == 2 {
			return errors.New("final incident audit failed")
		}
	}
	return tx.ReadwriteTransaction.Insert(ctx, item, opts...)
}

func TestHostedIncidentCreateLinkAndStartIndependentCase(t *testing.T) {
	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "incident-demo"})
	if err != nil {
		t.Fatal(err)
	}
	v := apicontract.NewIntegerValue("7")
	set, err := apicontract.NewTypedValueSet(apicontract.NewIntegerValue("7"), apicontract.NewIntegerValue("8"))
	if err != nil {
		t.Fatal(err)
	}
	contextValues := map[string]detective.InputValue{
		"invoice_id":     {Scalar: &v},
		"invoice_ids":    {Set: &set},
		"invoice_window": {Range: &detective.ValueRange{Type: "range", Start: apicontract.NewDateValue("2026-10-01"), End: apicontract.NewDateValue("2026-10-13")}},
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "incident-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "incident-case", Title: "Invoice mismatch", Context: contextValues}}})
	if err != nil || created.Case == nil {
		t.Fatal(err)
	}
	request := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "create-incident", IfMatch: created.Case.Version, Type: "create", CaseID: created.Case.ID, Environment: "demo", Title: "Invoice mismatch"}
	linked, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || linked.Case == nil || linked.CaseLinkStatus != "linked" || len(linked.Case.IncidentRefs) != 1 || linked.Incident.Ref.IncidentID != "INC-1" || store.calls != 1 {
		t.Fatalf("created link %+v calls=%d: %v", linked, store.calls, err)
	}
	if len(store.mutations[request.OperationID].CanonicalContext.Facts) != 5 {
		t.Fatalf("typed Case cohort did not prefill Incidentius: %+v", store.mutations[request.OperationID].CanonicalContext.Facts)
	}
	replayed, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || replayed.Receipt != linked.Receipt || store.calls != 1 {
		t.Fatalf("replay %+v calls=%d: %v", replayed, store.calls, err)
	}
	changedOperation := request
	changedOperation.Title = "Different payload with same operation"
	if _, err := service.IncidentAction(ctx, "actor", changedOperation); !errors.Is(err, ErrDetectiveConflict) || store.calls != 1 {
		t.Fatalf("conflicting replay reached Incidentius: %v calls=%d", err, store.calls)
	}
	for _, invalid := range []HostedIncidentAction{
		{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-operation", Type: "unsupported", Environment: "demo"},
		{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-link", Type: "link", CaseID: created.Case.ID, Environment: "demo"},
		{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-environment", Type: "create", CaseID: created.Case.ID, Environment: " demo", Title: "Invalid"},
	} {
		if _, err := service.IncidentAction(ctx, "actor", invalid); !errors.Is(err, ErrDetectiveInvalid) || store.calls != 1 {
			t.Fatalf("invalid Incident action reached provider: %+v err=%v calls=%d", invalid, err, store.calls)
		}
	}
	if _, err := service.IncidentAction(ctx, "other", request); !errors.Is(err, ErrDetectiveUnauthorized) || store.calls != 1 {
		t.Fatalf("unauthorized actor reached provider: %v calls=%d", err, store.calls)
	}
	duplicateLink := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "duplicate-link", IfMatch: linked.Case.Version, Type: "link", CaseID: created.Case.ID, IncidentRef: linked.Incident.Ref.String(), Environment: "demo"}
	if _, err := service.IncidentAction(ctx, "actor", duplicateLink); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("duplicate link changed Case: %v", err)
	}
	read, err := service.LinkedIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, created.Case.ID)
	if err != nil || len(read.Incidents) != 1 || len(read.Incidents[0].CanonicalContext.Facts) != 5 {
		t.Fatalf("read %+v: %v", read, err)
	}
	if _, err := service.LinkedIncidents(ctx, "other", ref.SpaceID, ref.ProjectID, created.Case.ID); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("foreign reader: %v", err)
	}
	start, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-from-incident", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "second-case", Title: "Independent angle"}})
	if err != nil || start.Case == nil || !reflect.DeepEqual(start.Case.Context, contextValues) || len(start.Case.IncidentRefs) != 1 {
		t.Fatalf("start independent Case %+v: %v", start, err)
	}
	retainedIncident := store.items[linked.Incident.Ref.IncidentID]
	missingBound := retainedIncident
	missingBound.CanonicalContext.Facts = append([]investigation.Fact(nil), retainedIncident.CanonicalContext.Facts[:len(retainedIncident.CanonicalContext.Facts)-1]...)
	store.items[linked.Incident.Ref.IncidentID] = missingBound
	if _, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-missing-range-end", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "missing-range-case", Title: "Incomplete cohort"}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("incomplete range became Case context: %v", err)
	}
	forgedField := retainedIncident
	forgedField.CanonicalContext.Facts = append([]investigation.Fact(nil), retainedIncident.CanonicalContext.Facts...)
	forgedField.CanonicalContext.Facts[1].Field = "other_ids"
	forgedField.CanonicalContext.Facts[2].Field = "other_ids"
	store.items[linked.Incident.Ref.IncidentID] = forgedField
	if _, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-mismatched-set", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "mismatched-set-case", Title: "Forged cohort"}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("mismatched set fact ID silently erased Case cohort: %v", err)
	}
	forgedScalar := retainedIncident
	forgedScalar.CanonicalContext.Facts = append([]investigation.Fact(nil), retainedIncident.CanonicalContext.Facts...)
	forgedScalar.CanonicalContext.Facts[0].Field = "other_id"
	store.items[linked.Incident.Ref.IncidentID] = forgedScalar
	if _, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-mismatched-scalar", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "mismatched-scalar-case", Title: "Forged cohort"}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("mismatched scalar fact ID silently erased Case cohort: %v", err)
	}
	forgedScalar.CanonicalContext.Facts[0].Field = "bad-field"
	store.items[linked.Incident.Ref.IncidentID] = forgedScalar
	if _, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-invalid-scalar-field", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "invalid-scalar-field-case", Title: "Forged cohort"}}); !errors.Is(err, ErrDetectiveInvalid) && !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("invalid scalar field silently erased Case cohort: %v", err)
	}
	forgedScalar.CanonicalContext.Facts[0].Field = "invoice_id"
	forgedScalar.CanonicalContext.Facts[0].Entity = "other"
	store.items[linked.Incident.Ref.IncidentID] = forgedScalar
	if _, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-changed-scalar-entity", Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "changed-scalar-entity-case", Title: "Forged cohort"}}); !errors.Is(err, ErrDetectiveInvalid) && !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("changed scalar entity silently erased Case cohort: %v", err)
	}
	for _, malformed := range []struct {
		name string
		edit func(*investigation.Fact)
	}{
		{name: "invalid-field", edit: func(f *investigation.Fact) { f.Field = "bad-field" }},
		{name: "changed-entity", edit: func(f *investigation.Fact) { f.Entity = "other" }},
		{name: "missing-scope", edit: func(f *investigation.Fact) { f.Scope = nil }},
	} {
		changed := retainedIncident
		changed.CanonicalContext.Facts = append([]investigation.Fact(nil), retainedIncident.CanonicalContext.Facts...)
		malformed.edit(&changed.CanonicalContext.Facts[1])
		store.items[linked.Incident.Ref.IncidentID] = changed
		if _, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-" + malformed.name, Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "case-" + malformed.name, Title: "Forged cohort"}}); !errors.Is(err, ErrDetectiveInvalid) && !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("reserved fact with %s silently erased Case cohort: %v", malformed.name, err)
		}
	}
	for _, malformed := range []struct {
		name string
		edit func(*[]investigation.Fact)
	}{
		{name: "duplicate-scalar", edit: func(f *[]investigation.Fact) { *f = append(*f, (*f)[0]) }},
		{name: "missing-set-index", edit: func(f *[]investigation.Fact) { (*f)[1].ID = "detective:set:invoice_ids:0002" }},
		{name: "duplicate-set-index", edit: func(f *[]investigation.Fact) { *f = append(*f, (*f)[1]) }},
		{name: "wrong-set-condition", edit: func(f *[]investigation.Fact) { (*f)[1].Condition = investigation.FactConditionGreaterThanOrEqual }},
		{name: "wrong-range-condition", edit: func(f *[]investigation.Fact) { (*f)[3].Condition = investigation.FactConditionEqual }},
		{name: "duplicate-range-bound", edit: func(f *[]investigation.Fact) { *f = append(*f, (*f)[3]) }},
		{name: "reversed-range", edit: func(f *[]investigation.Fact) { (*f)[3].Value, (*f)[4].Value = (*f)[4].Value, (*f)[3].Value }},
		{name: "set-and-scalar", edit: func(f *[]investigation.Fact) {
			scalar := (*f)[1]
			scalar.ID, scalar.Condition = "invoice_ids", ""
			*f = append(*f, scalar)
		}},
	} {
		changed := retainedIncident
		changed.CanonicalContext.Facts = append([]investigation.Fact(nil), retainedIncident.CanonicalContext.Facts...)
		malformed.edit(&changed.CanonicalContext.Facts)
		store.items[linked.Incident.Ref.IncidentID] = changed
		if _, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-" + malformed.name, Type: "start-case", IncidentRef: linked.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "case-" + malformed.name, Title: "Forged cohort"}}); !errors.Is(err, ErrDetectiveInvalid) && !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("%s Incident cohort became Case context: %v", malformed.name, err)
		}
	}
	store.items[linked.Incident.Ref.IncidentID] = retainedIncident
	forged := *linked.Case
	forged.IncidentRefs = []string{linked.Incident.Ref.String()}
	forged.IncidentRefs = nil
	if _, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "forged-incident-link", IfMatch: linked.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &forged}}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("raw Case edit bypassed incident authorization: %v", err)
	}
	second, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "incident-recovery-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "recovery-case", Title: "Investigate"}}})
	if err != nil {
		t.Fatal(err)
	}
	recoverRequest := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "recover-create", IfMatch: second.Case.Version, Type: "create", CaseID: second.Case.ID, Environment: "demo", Title: "Investigate"}
	digest, err := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", recoverRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.acceptIncidentCreate(ctx, "actor", recoverRequest, digest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo")); err != nil {
		t.Fatal(err)
	}
	changed := *second.Case
	changed.Title = "Investigate with new note"
	updated, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "concurrent-case-update", IfMatch: second.Case.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &changed}})
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := service.IncidentAction(ctx, "actor", recoverRequest)
	if err != nil || recovered.Case != nil || recovered.CaseLinkStatus != "link-pending" || recovered.LinkPendingReason != "case-changed" || recovered.Incident.Ref.IncidentID == "" || recovered.Receipt != recoverRequest.OperationID {
		t.Fatalf("stale Case link did not retain incident receipt %+v: %v", recovered, err)
	}
	calls := store.calls
	replayedPending, err := service.IncidentAction(ctx, "actor", recoverRequest)
	if err != nil || recovered.Receipt != replayedPending.Receipt || recovered.Incident.Ref != replayedPending.Incident.Ref || recovered.CaseLinkStatus != replayedPending.CaseLinkStatus || recovered.LinkPendingReason != replayedPending.LinkPendingReason || store.calls != calls {
		t.Fatalf("pending receipt replay %+v calls=%d: %v", replayedPending, store.calls, err)
	}
	beforeLink, err := service.LinkedIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, second.Case.ID)
	if err != nil || len(beforeLink.Incidents) != 0 {
		t.Fatalf("stale Incident was linked without current Case consent: %+v %v", beforeLink, err)
	}
	manuallyLinked, err := service.IncidentAction(ctx, "actor", HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "recover-link", IfMatch: updated.Case.Version, Type: "link", CaseID: second.Case.ID, IncidentRef: recovered.Incident.Ref.String(), Environment: "demo"})
	if err != nil || manuallyLinked.Case == nil || manuallyLinked.CaseLinkStatus != "linked" || manuallyLinked.Case.Title != changed.Title || len(manuallyLinked.Case.IncidentRefs) != 1 || store.calls != calls {
		t.Fatalf("explicit recovery link %+v calls=%d: %v", manuallyLinked, store.calls, err)
	}
	third, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "archive-before-incident-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "archive-before-incident", Title: "Later review"}}})
	if err != nil || third.Case == nil {
		t.Fatalf("create Case for archive race: %+v %v", third, err)
	}
	archiveRequest := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "archive-race-create", IfMatch: third.Case.Version, Type: "create", CaseID: third.Case.ID, Environment: "demo", Title: "Later review"}
	archiveDigest, err := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", archiveRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.acceptIncidentCreate(ctx, "actor", archiveRequest, archiveDigest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo")); err != nil {
		t.Fatal(err)
	}
	closed := *third.Case
	closed.Status, closed.ClosureReason = "closed", "No active investigation"
	closeResult, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "archive-before-incident-close", IfMatch: closed.Version, ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "update-case", Case: &closed}})
	if err != nil || closeResult.Case == nil {
		t.Fatalf("close Case: %+v %v", closeResult, err)
	}
	seedLegacyArchivedCase(t, service, ref.SpaceID, ref.ProjectID, *closeResult.Case)
	archivePending, err := service.IncidentAction(ctx, "actor", archiveRequest)
	if err != nil || archivePending.Case != nil || archivePending.CaseLinkStatus != "link-pending" || archivePending.LinkPendingReason != "case-archived" || archivePending.Incident.Ref.IncidentID == "" {
		t.Fatalf("archive race lost created Incident: %+v %v", archivePending, err)
	}
	missing, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "missing-before-incident-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "missing-before-incident", Title: "Later review"}}})
	if err != nil || missing.Case == nil {
		t.Fatalf("create Case for removal race: %+v %v", missing, err)
	}
	missingRequest := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "missing-race-create", IfMatch: missing.Case.Version, Type: "create", CaseID: missing.Case.ID, Environment: "demo", Title: "Later review"}
	missingDigest, err := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", missingRequest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.acceptIncidentCreate(ctx, "actor", missingRequest, missingDigest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo")); err != nil {
		t.Fatal(err)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, missing.Case.ID)
		return tx.Delete(txCtx, r.Key())
	}); err != nil {
		t.Fatal(err)
	}
	missingPending, err := service.IncidentAction(ctx, "actor", missingRequest)
	if err != nil || missingPending.Case != nil || missingPending.CaseLinkStatus != "link-pending" || missingPending.LinkPendingReason != "case-unavailable" || missingPending.Incident.Ref.IncidentID == "" {
		t.Fatalf("removed Case lost created Incident: %+v %v", missingPending, err)
	}
}

func TestHostedIncidentCreateRetriesAfterCaseLinkTransactionFailure(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "incident-finalize-retry-demo"})
	if err != nil {
		t.Fatal(err)
	}
	created, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "incident-finalize-retry-case", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "incident-finalize-retry-case", Title: "Invoice review"}}})
	if err != nil || created.Case == nil {
		t.Fatalf("Case: %+v %v", created, err)
	}
	request := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "incident-finalize-retry", IfMatch: created.Case.Version, Type: "create", CaseID: created.Case.ID, Environment: "demo", Title: "Invoice review"}
	base := project.db
	writeTransactions := 0
	project.db = sharedFaultDB{DB: base, wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
		writeTransactions++
		if writeTransactions == 2 {
			return &sharedFaultTx{ReadwriteTransaction: tx, failInsert: 2}
		}
		return tx
	}}
	_, failed := service.IncidentAction(ctx, "actor", request)
	project.db = base
	if failed == nil || store.calls != 1 {
		t.Fatalf("injected finalization failure did not reach Incidentius: %v calls=%d", failed, store.calls)
	}
	state, err := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	if err != nil || len(state.Cases) != 1 || len(state.Cases[0].IncidentRefs) != 0 {
		t.Fatalf("failed transaction partially linked Case: %+v %v", state.Cases, err)
	}
	recovered, err := service.IncidentAction(ctx, "actor", request)
	if err != nil || recovered.Case == nil || recovered.CaseLinkStatus != "linked" || len(recovered.Case.IncidentRefs) != 1 || store.calls != 2 || len(store.mutations) != 1 {
		t.Fatalf("idempotent provider replay and Case link: %+v calls=%d mutations=%d err=%v", recovered, store.calls, len(store.mutations), err)
	}
}
