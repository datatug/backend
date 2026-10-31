package facade4datatug

import (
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
)

func TestDetectiveStateVisibilityRejectsInvalidScopeAndCurrentReadFailures(t *testing.T) {
	db, project, _ := cloudProjectServiceFixture(t)
	ref := mustCreateCloudProject(t, project)
	service, _ := NewDetectiveService(project, nil)
	ctx := context.Background()
	value := detective.State{}
	var missing *DetectiveService
	if _, err := missing.DetectiveStateVisibilityJSON(ctx, "actor", ref.SpaceID, ref.ProjectID, value); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal(err)
	}
	//nolint:staticcheck // SA1012: intentionally verifies refusal of an invalid nil context.
	if _, err := service.DetectiveStateVisibilityJSON(nil, "actor", ref.SpaceID, ref.ProjectID, value); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatal(err)
	}
	if _, err := service.DetectiveStateVisibilityJSON(ctx, "", ref.SpaceID, ref.ProjectID, value); err == nil {
		t.Fatal("invalid scope accepted")
	}
	if _, err := service.DetectiveStateVisibilityJSON(ctx, "stranger", ref.SpaceID, ref.ProjectID, value); err == nil {
		t.Fatal("stranger annotated private state")
	}
	value.Checks = []detective.Check{{ID: "c", UpdatedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}}
	if _, err := service.DetectiveStateVisibilityJSON(ctx, "actor", ref.SpaceID, ref.ProjectID, value); err == nil {
		t.Fatal("unencodable state accepted")
	}
	value.Checks = []detective.Check{{ID: "../invalid"}}
	if _, err := service.DetectiveStateVisibilityJSON(ctx, "actor", ref.SpaceID, ref.ProjectID, value); err == nil {
		t.Fatal("invalid definition identity annotated")
	}
	sentinel := errors.New("metadata storage failed")
	project.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool { return key.Collection() == projectLifecycleCollection }, err: sentinel}
	}}
	if _, err := service.DetectiveStateVisibilityJSON(ctx, "actor", ref.SpaceID, ref.ProjectID, detective.State{}); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	project.db = visibilityGuardReadDB{DB: db, wrap: func(tx dal.ReadTransaction) dal.ReadTransaction {
		return visibilityGetFaultTx{ReadTransaction: tx, match: func(key *record.Key) bool { return key.Collection() == m.DetectiveCasesCollection }, err: sentinel}
	}}
	value = detective.State{Cases: []detective.Case{{ID: "case"}}}
	if _, err := service.DetectiveStateVisibilityJSON(ctx, "actor", ref.SpaceID, ref.ProjectID, value); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
}
func TestDetectiveStateVisibilityKeepsWorkLinkedCaseAndQueryValidatorDefinitions(t *testing.T) {
	f := newWorkTestFixture(t)
	item := f.create("case").Item
	db, project := f.db, f.s.project
	ref := CloudProjectRef{SpaceID: f.space, ProjectID: f.project}
	service, _ := NewDetectiveService(project, nil)
	ctx := context.Background()
	var caseValue detective.Case
	if err := db.RunReadonlyTransaction(ctx, func(ctx context.Context, tx dal.ReadTransaction) error {
		_, doc, err := readDetectiveDocument(ctx, tx, ref.SpaceID, ref.ProjectID, m.DetectiveCasesCollection, item.Case.LegacyCaseID)
		if err != nil {
			return err
		}
		return json.Unmarshal(doc.Payload, &caseValue)
	}); err != nil {
		t.Fatal(err)
	}
	scope := datatug.ProjectLifecycleScope{ActorID: "actor", Storage: m.FirestoreStoreID, SpaceID: ref.SpaceID, Project: ref.ProjectID}
	if err := db.RunReadwriteTransaction(ctx, func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		state, err := readProjectLifecycleState(ctx, tx, scope, nil)
		if err != nil {
			return err
		}
		persist, err := state.prepareArchive(ctx, tx, scope, datatug.ProjectObjectRef{Kind: "work", ID: item.ID}, true, projectLifecycleHash("history"), sharedTestTime)
		if err != nil {
			return err
		}
		return persist()
	}); err != nil {
		t.Fatal(err)
	}
	value := detective.State{Cases: []detective.Case{caseValue}, QueryValidators: []detective.QueryValidators{{QueryID: "reports/orders", Version: 1}}}
	raw, err := service.DetectiveStateVisibilityJSON(ctx, "actor", ref.SpaceID, ref.ProjectID, value)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Cases []struct {
			ID       string
			Archived bool
		}
		QueryValidators []struct {
			QueryID  string `json:"queryId"`
			Archived bool
		}
	}
	if err = json.Unmarshal(raw, &wire); err != nil || len(wire.Cases) != 1 || !wire.Cases[0].Archived || len(wire.QueryValidators) != 1 || wire.QueryValidators[0].QueryID != "reports/orders" || wire.QueryValidators[0].Archived {
		t.Fatal(string(raw), err)
	}
	if value.Cases[0].Status != "active" {
		t.Fatal("annotation changed resolver state")
	}
}
