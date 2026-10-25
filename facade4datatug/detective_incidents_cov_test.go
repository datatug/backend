package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func TestCaseIncidentFacts_Coverage(t *testing.T) {
	scope := incidents.ProjectRef{StoreID: "firestore", ProjectID: "invoices", Environment: "demo"}

	// Invalid param name
	{
		val := investigation.NewStringValue("v")
		c := detective.Case{
			Context: map[string]detective.InputValue{
				"bad-name!": {Scalar: &val},
			},
		}
		_, err := caseIncidentFacts(c, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid, got %v", err)
		}
	}

	// input.Validate() != nil
	{
		badRange := detective.ValueRange{Type: "range"} // missing start/end
		c := detective.Case{
			Context: map[string]detective.InputValue{
				"invoice_id": {Range: &badRange},
			},
		}
		_, err := caseIncidentFacts(c, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for bad range, got %v", err)
		}
	}

	// Facts > maxHostedIncidentContextFacts (500)
	{
		largeContext := make(map[string]detective.InputValue)
		for i := 0; i < 501; i++ {
			val := apicontract.NewIntegerValue(fmt.Sprintf("%d", i))
			largeContext[fmt.Sprintf("fact_%04d", i)] = detective.InputValue{Scalar: &val}
		}
		c := detective.Case{Context: largeContext}
		_, err := caseIncidentFacts(c, scope)
		if !errors.Is(err, ErrDetectiveCapacity) {
			t.Fatalf("expected ErrDetectiveCapacity, got %v", err)
		}
	}

	// Valid Set and Range
	{
		v1 := apicontract.NewIntegerValue("1")
		v2 := apicontract.NewIntegerValue("2")
		set := apicontract.TypedValueSet{Values: []apicontract.TypedValue{v1, v2}}
		rng := detective.ValueRange{Type: "range", Start: v1, End: v2}
		c := detective.Case{
			Context: map[string]detective.InputValue{
				"set_val": {Set: &set},
				"rng_val": {Range: &rng},
			},
		}
		facts, err := caseIncidentFacts(c, scope)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(facts) != 4 { // 2 for set, 2 for range
			t.Fatalf("expected 4 facts, got %d", len(facts))
		}
	}

	// ValidateScoped fails (empty environment in scope)
	{
		val := apicontract.NewIntegerValue("1")
		c := detective.Case{
			Context: map[string]detective.InputValue{"fact": {Scalar: &val}},
		}
		badScope := incidents.ProjectRef{StoreID: "firestore", ProjectID: "invoices", Environment: ""}
		_, err := caseIncidentFacts(c, badScope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for bad scope, got %v", err)
		}
	}
}

func TestIncidentCaseContext_Coverage(t *testing.T) {
	scope := incidents.ProjectRef{StoreID: "firestore", ProjectID: "invoices", Environment: "demo"}
	otherScope := incidents.ProjectRef{StoreID: "firestore", ProjectID: "other", Environment: "demo"}

	// Scope == nil and reserved prefix
	{
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseScalarFactPrefix + "test", Entity: "case", Field: "test"},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for nil scope with reserved prefix, got %v", err)
		}
	}

	// Scope == nil and unreserved prefix -> ignored
	{
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: "unreserved", Entity: "case", Field: "test"},
				},
			},
		}
		res, err := incidentCaseContext(item, scope)
		if err != nil || len(res) != 0 {
			t.Fatalf("expected empty context and no error, got %v, %v", res, err)
		}
	}

	// Scope != scope -> ignored
	{
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseScalarFactPrefix + "test", Entity: "case", Field: "test", Scope: &otherScope},
				},
			},
		}
		res, err := incidentCaseContext(item, scope)
		if err != nil || len(res) != 0 {
			t.Fatalf("expected empty context and no error, got %v, %v", res, err)
		}
	}

	// Entity != "case" with reserved prefix
	{
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseScalarFactPrefix + "test", Entity: "incident", Field: "test", Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for entity != case, got %v", err)
		}
	}

	// Entity != "case" with unreserved prefix -> ignored
	{
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: "ticket_id", Entity: "incident", Field: "test", Scope: &scope},
				},
			},
		}
		res, err := incidentCaseContext(item, scope)
		if err != nil || len(res) != 0 {
			t.Fatalf("expected empty context and no error, got %v, %v", res, err)
		}
	}

	// Invalid parameter name
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseScalarFactPrefix + "bad name!", Entity: "case", Field: "bad name!", Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for bad parameter name, got %v", err)
		}
	}

	// Value.Validate() != nil
	{
		badVal := investigation.TypedValue{Type: "invalid"}
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseScalarFactPrefix + "fld", Entity: "case", Field: "fld", Value: badVal, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for bad value, got %v", err)
		}
	}

	// Duplicate scalar fact
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseScalarFactPrefix + "fld", Entity: "case", Field: "fld", Value: val, Scope: &scope},
					{ID: caseScalarFactPrefix + "fld", Entity: "case", Field: "fld", Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for duplicate scalar, got %v", err)
		}
	}

	// Set fact condition != equal
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseSetFactPrefix + "fld:0000", Entity: "case", Field: "fld", Condition: ">", Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for set condition != equal, got %v", err)
		}
	}

	// Set fact bad index (e.g. not 4 digits, out of bounds, negative)
	for _, badIdx := range []string{"0", "xyz", "-001", "9999"} {
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseSetFactPrefix + "fld:" + badIdx, Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for bad set index %s, got %v", badIdx, err)
		}
	}

	// Set fact duplicate index
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseSetFactPrefix + "fld:0000", Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: val, Scope: &scope},
					{ID: caseSetFactPrefix + "fld:0000", Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for duplicate set index, got %v", err)
		}
	}

	// Range fact bad part or bad condition
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseRangeFactPrefix + "fld:middle", Entity: "case", Field: "fld", Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for bad range part, got %v", err)
		}
	}

	// Range duplicate part
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseRangeFactPrefix + "fld:start", Entity: "case", Field: "fld", Condition: investigation.FactConditionGreaterThanOrEqual, Value: val, Scope: &scope},
					{ID: caseRangeFactPrefix + "fld:start", Entity: "case", Field: "fld", Condition: investigation.FactConditionGreaterThanOrEqual, Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for duplicate range part, got %v", err)
		}
	}

	// Default unhandled reserved ID prefix
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: "detective:unknown:fld", Entity: "case", Field: "fld", Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for unrecognized fact, got %v", err)
		}
	}

	// Set facts name collision with scalar context
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseScalarFactPrefix + "fld", Entity: "case", Field: "fld", Value: val, Scope: &scope},
					{ID: caseSetFactPrefix + "fld:0000", Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for set/scalar collision, got %v", err)
		}
	}

	// Set facts gap in indices (0000, 0002 without 0001)
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseSetFactPrefix + "fld:0000", Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: val, Scope: &scope},
					{ID: caseSetFactPrefix + "fld:0002", Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for gap in set indices, got %v", err)
		}
	}

	// Set values invalid (set.Validate() != nil)
	{
		badVal := investigation.TypedValue{Type: ""}
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseSetFactPrefix + "fld:0000", Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: badVal, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for invalid set values, got %v", err)
		}
	}

	// Range missing end bound (len(bounds) != 2)
	{
		val := apicontract.NewIntegerValue("1")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseRangeFactPrefix + "fld:start", Entity: "case", Field: "fld", Condition: investigation.FactConditionGreaterThanOrEqual, Value: val, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for range missing end, got %v", err)
		}
	}

	// Range input.Validate() != nil (mismatched types for start and end)
	{
		v1 := apicontract.NewIntegerValue("1")
		v2 := investigation.NewStringValue("not an int")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseRangeFactPrefix + "fld:start", Entity: "case", Field: "fld", Condition: investigation.FactConditionGreaterThanOrEqual, Value: v1, Scope: &scope},
					{ID: caseRangeFactPrefix + "fld:end", Entity: "case", Field: "fld", Condition: investigation.FactConditionLessThanOrEqual, Value: v2, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for invalid range types, got %v", err)
		}
	}

	// Valid Set and Range
	{
		v1 := apicontract.NewIntegerValue("1")
		v2 := apicontract.NewIntegerValue("2")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseSetFactPrefix + "set_fld:0000", Entity: "case", Field: "set_fld", Condition: investigation.FactConditionEqual, Value: v1, Scope: &scope},
					{ID: caseSetFactPrefix + "set_fld:0001", Entity: "case", Field: "set_fld", Condition: investigation.FactConditionEqual, Value: v2, Scope: &scope},
					{ID: caseRangeFactPrefix + "rng_fld:start", Entity: "case", Field: "rng_fld", Condition: investigation.FactConditionGreaterThanOrEqual, Value: v1, Scope: &scope},
					{ID: caseRangeFactPrefix + "rng_fld:end", Entity: "case", Field: "rng_fld", Condition: investigation.FactConditionLessThanOrEqual, Value: v2, Scope: &scope},
				},
			},
		}
		res, err := incidentCaseContext(item, scope)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res["set_fld"].Set == nil || res["rng_fld"].Range == nil {
			t.Fatalf("expected reconstructed set and range, got %+v", res)
		}
	}

	// Set values heterogeneous (set.Validate() != nil)
	{
		vInt := apicontract.NewIntegerValue("1")
		vStr := investigation.NewStringValue("str")
		item := incidents.Incident{
			CanonicalContext: investigation.Context{
				Facts: []investigation.Fact{
					{ID: caseSetFactPrefix + "fld:0000", Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: vInt, Scope: &scope},
					{ID: caseSetFactPrefix + "fld:0001", Entity: "case", Field: "fld", Condition: investigation.FactConditionEqual, Value: vStr, Scope: &scope},
				},
			},
		}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for heterogeneous set, got %v", err)
		}
	}

	// More than 500 facts -> ErrDetectiveCapacity
	{
		facts := make([]investigation.Fact, 501)
		for i := 0; i < 501; i++ {
			val := apicontract.NewIntegerValue(fmt.Sprintf("%d", i))
			name := fmt.Sprintf("field_%04d", i)
			facts[i] = investigation.Fact{
				ID: caseScalarFactPrefix + name, Entity: "case", Field: name, Value: val, Scope: &scope,
			}
		}
		item := incidents.Incident{CanonicalContext: investigation.Context{Facts: facts}}
		_, err := incidentCaseContext(item, scope)
		if !errors.Is(err, ErrDetectiveCapacity) {
			t.Fatalf("expected ErrDetectiveCapacity for >500 facts, got %v", err)
		}
	}
}

func TestLinkedIncidents_Coverage(t *testing.T) {
	ctx := context.Background()

	// nil service or nil incidentStore
	var nilS *DetectiveService
	_, err := nilS.LinkedIncidents(ctx, "actor", "space", "project", "case-1")
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil service, got %v", err)
	}

	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.LinkedIncidents(ctx, "actor", "space", "project", "case-1")
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil incidentStore, got %v", err)
	}

	store := &hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}

	// invalid scope or invalid case ID
	_, err = service.LinkedIncidents(ctx, "actor", "space", "project", "invalid case! id")
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for invalid case ID, got %v", err)
	}

	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "link-cov-demo"})
	if err != nil {
		t.Fatal(err)
	}

	// Case with > 20 IncidentRefs
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "over-limit-case")
		refs := make([]string, 21)
		for i := range refs {
			refs[i] = fmt.Sprintf("ref-%d", i)
		}
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "over-limit-case", 1, detective.Case{ID: "over-limit-case", Version: 1, Status: "active", IncidentRefs: refs}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}

	_, err = service.LinkedIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "over-limit-case")
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity for >20 refs, got %v", err)
	}

	// Case with bad storeID in IncidentRef
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "bad-ref-case")
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "bad-ref-case", 1, detective.Case{ID: "bad-ref-case", Version: 1, Status: "active", IncidentRefs: []string{"bad-store:123"}}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.LinkedIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "bad-ref-case")
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized for bad storeID ref, got %v", err)
	}

	// Case with unmatched incident (not in store)
	validStoreID := hostedIncidentStoreID("detective-incidents", ref.SpaceID, ref.ProjectID)
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "unmatched-case")
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "unmatched-case", 1, detective.Case{ID: "unmatched-case", Version: 1, Status: "active", IncidentRefs: []string{validStoreID + "/999"}}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.LinkedIncidents(ctx, "actor", ref.SpaceID, ref.ProjectID, "unmatched-case")
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized for unmatched incident, got %v", err)
	}
}

type errIncidentFixture struct {
	failCreate     bool
	failProjection bool
	reuseIncID     bool
	hostedIncidentFixture
}

func (f *errIncidentFixture) Create(ctx context.Context, mutation incidents.CreateMutation) (incidents.CreateResult, error) {
	if f.failCreate {
		return incidents.CreateResult{}, errors.New("injected create error")
	}
	res, err := f.hostedIncidentFixture.Create(ctx, mutation)
	if err != nil {
		return res, err
	}
	if !f.reuseIncID {
		id := fmt.Sprintf("INC-%d", len(f.mutations))
		res.Projection.Ref.IncidentID = id
		f.items[id] = res.Projection
	}
	return res, nil
}

func (f *errIncidentFixture) Projection(ctx context.Context, ref incidents.IncidentRef, at *time.Time) (incidents.Incident, error) {
	if f.failProjection {
		return incidents.Incident{}, errors.New("injected projection error")
	}
	return f.hostedIncidentFixture.Projection(ctx, ref, at)
}

type receiptInjectingTx struct {
	dal.ReadwriteTransaction
	spaceID, projectID, opID, digest string
	response                         []byte
}

func (tx *receiptInjectingTx) Get(ctx context.Context, r record.Record) error {
	if r.Key() != nil && strings.Contains(r.Key().String(), models4datatug.DetectiveReceiptsCollection) {
		if data, ok := r.Data().(*models4datatug.DetectiveReceipt); ok {
			*data = models4datatug.DetectiveReceipt{
				Version:       1,
				SpaceID:       tx.spaceID,
				ProjectID:     tx.projectID,
				ActorID:       "actor",
				OperationID:   tx.opID,
				Action:        "incident:link",
				RequestDigest: tx.digest,
				Response:      tx.response,
				CreatedAt:     time.Now().UTC(),
			}
			r.SetError(record.ErrNoError)
			return nil
		}
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func TestIncidentAction_Coverage(t *testing.T) {
	ctx := context.Background()

	// 1. s == nil or s.incidentStore == nil
	var nilS *DetectiveService
	_, err := nilS.IncidentAction(ctx, "actor", HostedIncidentAction{})
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil service, got %v", err)
	}

	db, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.IncidentAction(ctx, "actor", HostedIncidentAction{})
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil incidentStore, got %v", err)
	}

	store := &errIncidentFixture{hostedIncidentFixture: hostedIncidentFixture{mutations: make(map[string]incidents.CreateMutation), items: make(map[string]incidents.Incident)}}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}

	// 2. Invalid shape
	for _, bad := range []HostedIncidentAction{
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "create", Description: string(make([]byte, 4001))},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "create", Title: string(make([]byte, 201))},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: " bad-env ", Type: "create", Title: "t"},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "create", Title: "t", IncidentRef: "inc-1"},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "create", Title: "   "},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "link", CaseID: "c1", IncidentRef: ""},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "start-case", CaseID: "c1"},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "start-case", IncidentRef: "ref", Case: nil},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "start-case", IncidentRef: "ref", Case: &detective.Case{ID: "c1", IncidentRefs: []string{"ref"}}},
		{Storage: "firestore", SpaceID: "s", Project: "p", OperationID: "op1", Environment: "demo", Type: "unknown", Title: "t"},
	} {
		_, err := service.IncidentAction(ctx, "actor", bad)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid for bad shape %+v, got %v", bad, err)
		}
	}

	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	ref, err := service.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "action-cov-demo"})
	if err != nil {
		t.Fatal(err)
	}

	// 3. Unauthorized environment
	unauthReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "unauth-op", Type: "create", CaseID: "case-1", Environment: "unauthorized-env", Title: "T"}
	_, err = service.IncidentAction(ctx, "actor", unauthReq)
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized, got %v", err)
	}

	// 4. Create case first
	caseRes, err := service.Action(ctx, "actor", HostedDetectiveAction{Storage: "firestore", SpaceID: ref.SpaceID, OperationID: "cov-case-create", ActionRequest: detective.ActionRequest{Project: ref.ProjectID, Type: "create-case", Case: &detective.Case{ID: "cov-case", Title: "Cov Case"}}})
	if err != nil {
		t.Fatal(err)
	}

	// Injected create failure
	store.failCreate = true
	failCreateReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "fail-create-op", Type: "create", CaseID: caseRes.Case.ID, IfMatch: caseRes.Case.Version, Environment: "demo", Title: "Fail create"}
	_, err = service.IncidentAction(ctx, "actor", failCreateReq)
	store.failCreate = false
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for failCreate, got %v", err)
	}

	// Successful create
	successCreateReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "succ-create-op", Type: "create", CaseID: caseRes.Case.ID, IfMatch: caseRes.Case.Version, Environment: "demo", Title: "Succ create"}
	createdInc, err := service.IncidentAction(ctx, "actor", successCreateReq)
	if err != nil {
		t.Fatal(err)
	}

	// Replay receipt
	replayInc, err := service.IncidentAction(ctx, "actor", successCreateReq)
	if err != nil || replayInc.Receipt != successCreateReq.OperationID {
		t.Fatalf("expected successful replay receipt, got %+v %v", replayInc, err)
	}

	// Replay receipt with conflict (different Title)
	conflictReq := successCreateReq
	conflictReq.Title = "Different title"
	_, err = service.IncidentAction(ctx, "actor", conflictReq)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on conflicting replay, got %v", err)
	}

	// Link: invalid IncidentRef or bad storeID
	badStoreLink := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-store-link", Type: "link", CaseID: caseRes.Case.ID, IncidentRef: "bad-store:123", Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", badStoreLink)
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized for bad store ref, got %v", err)
	}

	// Link: projection failure
	store.failProjection = true
	projFailLink := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "proj-fail-link", Type: "link", CaseID: caseRes.Case.ID, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", projFailLink)
	store.failProjection = false
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for projection failure, got %v", err)
	}

	otherProj := incidents.ProjectRef{StoreID: "firestore", ProjectID: "other-proj", Environment: "demo"}
	otherProjInc := incidents.Incident{
		Ref:          incidents.IncidentRef{StoreID: hostedIncidentStoreID("detective-incidents", ref.SpaceID, ref.ProjectID), IncidentID: "other-inc"},
		UID:          "other-uid",
		Title:        "other title",
		Status:       incidents.StatusOpen,
		Projects:     []incidents.ProjectRef{otherProj},
		Participants: []incidents.Participant{{Actor: incidents.Actor{ID: "actor"}, Role: incidents.ParticipantReporter}},
		LastSeq:      1,
	}
	store.items[otherProjInc.Ref.IncidentID] = otherProjInc
	otherProjLink := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "other-proj-link", Type: "link", CaseID: caseRes.Case.ID, IncidentRef: otherProjInc.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", otherProjLink)
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized for other project incident, got %v", err)
	}

	// Link: !caseRecord.Exists()
	missingCaseLink := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "missing-case-link", Type: "link", CaseID: "non-existent-case", IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", missingCaseLink)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for non existent case on link, got %v", err)
	}

	// Link: caseDoc.Revision != IfMatch
	badIfMatchLink := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-ifmatch-link", Type: "link", CaseID: caseRes.Case.ID, IfMatch: 999, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", badIfMatchLink)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for bad IfMatch on link, got %v", err)
	}

	// Link: already linked -> ErrDetectiveConflict
	st, _ := service.State(ctx, "actor", ref.SpaceID, ref.ProjectID, "")
	curVer := st.Cases[0].Version
	alreadyLinked := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "already-link-op", Type: "link", CaseID: caseRes.Case.ID, IfMatch: curVer, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", alreadyLinked)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for already-linked on link, got %v", err)
	}

	// Start-case: case already exists -> ErrDetectiveConflict
	startExisting := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-exist-op", Type: "start-case", IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: caseRes.Case.ID, Title: "Existing"}}
	_, err = service.IncidentAction(ctx, "actor", startExisting)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for start-case with existing case, got %v", err)
	}

	// Start-case: IfMatch != 0 -> ErrDetectiveConflict
	startBadIfMatch := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-ifmatch-op", Type: "start-case", IfMatch: 1, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "new-case-1", Title: "New"}}
	_, err = service.IncidentAction(ctx, "actor", startBadIfMatch)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for start-case with IfMatch != 0, got %v", err)
	}

	// acceptIncidentCreate: conflicting existing intent
	intentKey := models4datatug.DetectiveProjectScopeKey("incident-intent", "actor", "conflict-intent-op")
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, intentKey)
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, intentKey, 1, hostedIncidentIntent{Version: 1, ActorID: "other-actor"}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	conflictIntentReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "conflict-intent-op", Type: "create", CaseID: caseRes.Case.ID, IfMatch: curVer, Environment: "demo", Title: "Conflict Intent"}
	_, err = service.IncidentAction(ctx, "actor", conflictIntentReq)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for conflicting intent, got %v", err)
	}

	// acceptIncidentCreate: c.Version != request.IfMatch
	badMatchCreate := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-match-create-op", Type: "create", CaseID: caseRes.Case.ID, IfMatch: 9999, Environment: "demo", Title: "Bad Match"}
	_, err = service.IncidentAction(ctx, "actor", badMatchCreate)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for bad IfMatch on create, got %v", err)
	}

	// Test already-linked on create
	store.reuseIncID = true
	alreadyLinkedCreate := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "already-link-create", IfMatch: curVer, Type: "create", CaseID: caseRes.Case.ID, Environment: "demo", Title: "Already linked create"}
	alreadyCreateRes, err := service.IncidentAction(ctx, "actor", alreadyLinkedCreate)
	store.reuseIncID = false
	if err != nil || alreadyCreateRes.CaseLinkStatus != "already-linked" {
		t.Fatalf("expected already-linked, got %+v %v", alreadyCreateRes, err)
	}

	// Link-pending: case-changed
	// We accept an intent first, then mutate the case revision, then call IncidentAction!
	changedReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "changed-race-create", IfMatch: curVer, Type: "create", CaseID: caseRes.Case.ID, Environment: "demo", Title: "Changed race"}
	changedDigest, _ := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", changedReq)
	if _, err := service.acceptIncidentCreate(ctx, "actor", changedReq, changedDigest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo")); err != nil {
		t.Fatal(err)
	}
	// Bump case revision in db
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc, _ := readDetectiveDocument(txCtx, tx, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseRes.Case.ID)
		var c detective.Case
		_ = json.Unmarshal(doc.Payload, &c)
		c.Version++
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, caseRes.Case.ID, c.Version, c, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	changedRes, err := service.IncidentAction(ctx, "actor", changedReq)
	if err != nil || changedRes.CaseLinkStatus != "link-pending" || changedRes.LinkPendingReason != "case-changed" {
		t.Fatalf("expected case-changed link pending, got %+v %v", changedRes, err)
	}

	// Corrupt case payload
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "corrupt-case")
		doc.Version = 1
		doc.Revision = 1
		doc.Payload = []byte("invalid-json")
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	corruptLinkReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "corrupt-link-op", Type: "link", CaseID: "corrupt-case", IfMatch: 1, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", corruptLinkReq)
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for corrupt case, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "corrupt-case")
		return tx.Delete(txCtx, r.Key())
	})

	// Link to archived case -> detectorError (ErrCaseArchived -> ErrDetectiveInvalid)
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "archived-link-case")
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "archived-link-case", 1, detective.Case{ID: "archived-link-case", Version: 1, Status: "archived"}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	archivedLinkReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "archived-link-op", Type: "link", CaseID: "archived-link-case", IfMatch: 1, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", archivedLinkReq)
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for link on archived case, got %v", err)
	}

	// Successful start-case
	startSuccessReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "start-case-success-op", Type: "start-case", IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: "started-case-1", Title: "Started case"}}
	startRes, err := service.IncidentAction(ctx, "actor", startSuccessReq)
	if err != nil || startRes.Case == nil || startRes.CaseLinkStatus != "linked" {
		t.Fatalf("expected successful start-case, got %+v %v", startRes, err)
	}

	// acceptIncidentCreate with missing case -> error
	nonExistCreateReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "non-exist-create-op", Type: "create", CaseID: "non-existent-case-id", IfMatch: 1, Environment: "demo", Title: "Missing case"}
	_, err = service.IncidentAction(ctx, "actor", nonExistCreateReq)
	if err == nil {
		t.Fatal("expected error for non-existent case on create")
	}

	// Link on case with 20 refs -> ErrDetectiveCapacity
	refs20 := make([]string, 20)
	for i := range refs20 {
		refs20[i] = fmt.Sprintf("ref-%d", i)
	}
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "twenty-refs-case")
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "twenty-refs-case", 1, detective.Case{ID: "twenty-refs-case", Version: 1, Status: "active", IncidentRefs: refs20}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	twentyLinkReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "twenty-link-op", Type: "link", CaseID: "twenty-refs-case", IfMatch: 1, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", twentyLinkReq)
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity for link on 20 refs, got %v", err)
	}

	// acceptIncidentCreate on case with 20 refs -> ErrDetectiveCapacity
	twentyCreateReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "twenty-create-op", Type: "create", CaseID: "twenty-refs-case", IfMatch: 1, Environment: "demo", Title: "Twenty create"}
	_, err = service.IncidentAction(ctx, "actor", twentyCreateReq)
	if !errors.Is(err, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity for create on 20 refs, got %v", err)
	}

	// Case with invalid context parameter name in acceptIncidentCreate -> ErrDetectiveInvalid
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "bad-ctx-case")
		v := investigation.NewStringValue("val")
		return writeDetectiveDocument(txCtx, tx, r, doc, ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "bad-ctx-case", 1, detective.Case{ID: "bad-ctx-case", Version: 1, Status: "active", Context: map[string]detective.InputValue{"bad-param!": {Scalar: &v}}}, time.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	badCtxCreateReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-ctx-create-op", Type: "create", CaseID: "bad-ctx-case", IfMatch: 1, Environment: "demo", Title: "Bad ctx create"}
	_, err = service.IncidentAction(ctx, "actor", badCtxCreateReq)
	if !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for bad ctx param, got %v", err)
	}

	// mutation.Validate() error in acceptIncidentCreate (invalid store ID)
	savedStoreID := service.incidentStoreID
	service.incidentStoreID = "bad/store"
	badStoreCreateReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-store-create-op", Type: "create", CaseID: caseRes.Case.ID, IfMatch: curVer + 1, Environment: "demo", Title: "Bad store create"}
	_, err = service.IncidentAction(ctx, "actor", badStoreCreateReq)
	service.incidentStoreID = savedStoreID
	if !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for bad store ID in mutation, got %v", err)
	}

	// In write transaction, rr.Exists() with matching replay and conflicting replay
	// We can use sharedFaultDB to intercept the write transaction
	baseDB := project.db
	matchingRespBytes, _ := json.Marshal(HostedIncidentResponse{Receipt: "receipt-tx-op"})
	project.db = sharedFaultDB{
		DB: baseDB,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &receiptInjectingTx{ReadwriteTransaction: tx, spaceID: ref.SpaceID, projectID: ref.ProjectID, opID: "receipt-tx-op", digest: "matching", response: matchingRespBytes}
		},
	}
	// Call with matching digest
	receiptReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "receipt-tx-op", Type: "link", CaseID: caseRes.Case.ID, IfMatch: curVer + 1, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	// Compute matching digest
	rDigest, _ := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:link", receiptReq)
	project.db = sharedFaultDB{
		DB: baseDB,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &receiptInjectingTx{ReadwriteTransaction: tx, spaceID: ref.SpaceID, projectID: ref.ProjectID, opID: "receipt-tx-op", digest: rDigest, response: matchingRespBytes}
		},
	}
	recRes, err := service.IncidentAction(ctx, "actor", receiptReq)
	if err != nil || recRes.Receipt != "receipt-tx-op" {
		t.Fatalf("expected replayed receipt in write tx, got %+v %v", recRes, err)
	}

	// Now conflicting digest in write tx
	project.db = sharedFaultDB{
		DB: baseDB,
		wrap: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &receiptInjectingTx{ReadwriteTransaction: tx, spaceID: ref.SpaceID, projectID: ref.ProjectID, opID: "receipt-tx-op", digest: "wrong-digest", response: matchingRespBytes}
		},
	}
	_, err = service.IncidentAction(ctx, "actor", receiptReq)
	project.db = baseDB
	if !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict for conflicting receipt in write tx, got %v", err)
	}

	// Read tx Get failure on receipt (line 162)
	project.db = incidentFaultDB{
		DB: baseDB,
		wrapRO: func(tx dal.ReadTransaction) dal.ReadTransaction {
			return &incidentFaultROTx{ReadTransaction: tx, failReceiptGet: true}
		},
	}
	_, err = service.IncidentAction(ctx, "actor", receiptReq)
	project.db = baseDB
	if err == nil {
		t.Fatal("expected error from read tx failReceiptGet")
	}

	// Write tx Get failure on detectiveAccess (line 209)
	project.db = incidentFaultDB{
		DB: baseDB,
		wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &incidentFaultRWTx{ReadwriteTransaction: tx, failAccessGet: true}
		},
	}
	_, err = service.IncidentAction(ctx, "actor", receiptReq)
	project.db = baseDB
	if err == nil {
		t.Fatal("expected error from write tx failAccessGet")
	}

	// Write tx Get failure on receipt (line 213)
	project.db = incidentFaultDB{
		DB: baseDB,
		wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &incidentFaultRWTx{ReadwriteTransaction: tx, failReceiptGet: true}
		},
	}
	_, err = service.IncidentAction(ctx, "actor", receiptReq)
	project.db = baseDB
	if err == nil {
		t.Fatal("expected error from write tx failReceiptGet")
	}

	// Case payload with valid JSON (number "123") that cannot unmarshal into detective.Case struct -> ErrDetectiveUnavailable (line 256)
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "bad-json-case")
		doc.Version = 1
		doc.Revision = 1
		doc.Kind = models4datatug.DetectiveCasesCollection
		doc.ID = "bad-json-case"
		doc.SpaceID = ref.SpaceID
		doc.ProjectID = ref.ProjectID
		doc.Payload = []byte("123")
		doc.UpdatedAt = time.Now().UTC()
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	badJsonLinkReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-json-link-op", Type: "link", CaseID: "bad-json-case", IfMatch: 1, IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo"}
	_, err = service.IncidentAction(ctx, "actor", badJsonLinkReq)
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for bad json case, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveCasesCollection, "bad-json-case")
		return tx.Delete(txCtx, r.Key())
	})

	// start-case insert failures (lines 301, 309)
	for i, failFlags := range []struct {
		failCases, failAudits bool
	}{
		{failCases: true},
		{failAudits: true},
	} {
		project.db = incidentFaultDB{
			DB: baseDB,
			wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
				return &incidentFaultRWTx{
					ReadwriteTransaction: tx,
					failCasesInsert:      failFlags.failCases,
					failAuditsInsert:     failFlags.failAudits,
				}
			},
		}
		failStartReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: fmt.Sprintf("fail-start-%d", i), Type: "start-case", IncidentRef: createdInc.Incident.Ref.String(), Environment: "demo", Case: &detective.Case{ID: fmt.Sprintf("fail-start-case-%d", i), Title: "Fail start"}}
		_, err = service.IncidentAction(ctx, "actor", failStartReq)
		project.db = baseDB
		if err == nil {
			t.Fatalf("expected error from write tx failure case %d", i)
		}
	}

	// acceptIncidentCreate with unauth actor (line 322)
	validCreateReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "accept-unauth-op", Type: "create", CaseID: caseRes.Case.ID, IfMatch: curVer + 1, Environment: "demo", Title: "Valid title"}
	validDigest, _ := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "unauth", "incident:create", validCreateReq)
	_, err = service.acceptIncidentCreate(ctx, "unauth", validCreateReq, validDigest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo"))
	if !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized, got %v", err)
	}

	// acceptIncidentCreate with bad intent doc (line 327)
	intentID := models4datatug.DetectiveProjectScopeKey("incident-intent", "actor", "bad-intent-doc-op")
	if err := db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, doc := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, intentID)
		doc.Version = 1
		doc.Revision = 1
		doc.Kind = models4datatug.DetectiveIncidentIntentsCollection
		doc.ID = intentID
		doc.SpaceID = ref.SpaceID
		doc.ProjectID = ref.ProjectID
		doc.Payload = []byte("invalid-json")
		doc.UpdatedAt = time.Now().UTC()
		return tx.Set(txCtx, r)
	}); err != nil {
		t.Fatal(err)
	}
	badIntentReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "bad-intent-doc-op", Type: "create", CaseID: caseRes.Case.ID, IfMatch: curVer + 1, Environment: "demo", Title: "Bad intent doc"}
	badIntentDigest, _ := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", badIntentReq)
	_, err = service.acceptIncidentCreate(ctx, "actor", badIntentReq, badIntentDigest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo"))
	if !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for bad intent doc, got %v", err)
	}
	_ = db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		r, _ := models4datatug.NewDetectiveDocumentRecord(ref.SpaceID, ref.ProjectID, models4datatug.DetectiveIncidentIntentsCollection, intentID)
		return tx.Delete(txCtx, r.Key())
	})

	// acceptIncidentCreate with intent write failure (line 358)
	project.db = incidentFaultDB{
		DB: baseDB,
		wrapRW: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
			return &incidentFaultRWTx{ReadwriteTransaction: tx, failIntentsInsert: true}
		},
	}
	failWriteIntentReq := HostedIncidentAction{Storage: "firestore", SpaceID: ref.SpaceID, Project: ref.ProjectID, OperationID: "fail-write-intent-op", Type: "create", CaseID: caseRes.Case.ID, IfMatch: curVer + 1, Environment: "demo", Title: "Fail write intent"}
	failWriteDigest, _ := models4datatug.DetectiveRequestDigest(ref.SpaceID, ref.ProjectID, "actor", "incident:create", failWriteIntentReq)
	_, err = service.acceptIncidentCreate(ctx, "actor", failWriteIntentReq, failWriteDigest, hostedIncidentProject(ref.SpaceID, ref.ProjectID, "demo"))
	project.db = baseDB
	if err == nil {
		t.Fatal("expected insert error in acceptIncidentCreate")
	}
}

type incidentFaultDB struct {
	dal.DB
	wrapRO func(dal.ReadTransaction) dal.ReadTransaction
	wrapRW func(dal.ReadwriteTransaction) dal.ReadwriteTransaction
}

func (db incidentFaultDB) RunReadonlyTransaction(ctx context.Context, f dal.ROTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		if db.wrapRO != nil {
			tx = db.wrapRO(tx)
		}
		return f(ctx, tx)
	}, opts...)
}

func (db incidentFaultDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, opts ...dal.TransactionOption) error {
	return db.DB.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		if db.wrapRW != nil {
			tx = db.wrapRW(tx)
		}
		return f(ctx, tx)
	}, opts...)
}

type incidentFaultROTx struct {
	dal.ReadTransaction
	failReceiptGet bool
}

func (tx *incidentFaultROTx) Get(ctx context.Context, r record.Record) error {
	if tx.failReceiptGet && r.Key() != nil && strings.Contains(r.Key().String(), models4datatug.DetectiveReceiptsCollection) {
		return errors.New("receipt read failed")
	}
	return tx.ReadTransaction.Get(ctx, r)
}

type incidentFaultRWTx struct {
	dal.ReadwriteTransaction
	failAccessGet        bool
	failReceiptGet       bool
	failCaseEventsInsert bool
	failCasesInsert      bool
	failAuditsInsert     bool
	failIntentsInsert    bool
}

func (tx *incidentFaultRWTx) Get(ctx context.Context, r record.Record) error {
	if tx.failAccessGet {
		return errors.New("access read failed")
	}
	if tx.failReceiptGet && r.Key() != nil && strings.Contains(r.Key().String(), models4datatug.DetectiveReceiptsCollection) {
		return errors.New("receipt read failed")
	}
	return tx.ReadwriteTransaction.Get(ctx, r)
}

func (tx *incidentFaultRWTx) Insert(ctx context.Context, r record.Record, opts ...dal.InsertOption) error {
	if r.Key() != nil {
		s := r.Key().String()
		if tx.failCaseEventsInsert && strings.Contains(s, models4datatug.DetectiveCaseEventsCollection) {
			return errors.New("case events insert failed")
		}
		if tx.failCasesInsert && strings.Contains(s, models4datatug.DetectiveCasesCollection) {
			return errors.New("cases insert failed")
		}
		if tx.failAuditsInsert && strings.Contains(s, models4datatug.DetectiveAuditCollection) {
			return errors.New("audits insert failed")
		}
		if tx.failIntentsInsert && strings.Contains(s, models4datatug.DetectiveIncidentIntentsCollection) {
			return errors.New("intents insert failed")
		}
	}
	return tx.ReadwriteTransaction.Insert(ctx, r, opts...)
}
