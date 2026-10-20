// Copyright 2026 Sneat.co
package facade4datatug

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
	"github.com/sneat-co/sneat-core-modules/linkage/contract4linkage"
	"github.com/sneat-co/sneat-go-core/coretypes"
)

type mockHostedProjectEnvironmentProvider struct {
	fn func(ctx context.Context, tx dal.ReadTransaction, spaceID, projectID string) ([]HostedProjectEnvironmentBinding, error)
}

func (m mockHostedProjectEnvironmentProvider) ReadProjectEnvironments(ctx context.Context, tx dal.ReadTransaction, spaceID, projectID string) ([]HostedProjectEnvironmentBinding, error) {
	if m.fn != nil {
		return m.fn(ctx, tx, spaceID, projectID)
	}
	return nil, nil
}

func TestDetective_ConfigurationAndScope(t *testing.T) {
	// 1. ConfigurePaidEnvironments nil checks (line 92)
	if err := (*DetectiveService)(nil).ConfigurePaidEnvironments(nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil service, got %v", err)
	}
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigurePaidEnvironments(nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil provider, got %v", err)
	}

	// 2. ConfigureIncidents nil and invalid checks (lines 103, 108)
	if err := (*DetectiveService)(nil).ConfigureIncidents(nil, ""); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil service, got %v", err)
	}
	if err := service.ConfigureIncidents(nil, "store-1"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil store, got %v", err)
	}
	incStore, err := NewHostedIncidentStore(project, "store-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureIncidents(incStore, "-bad-id"); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for bad storeID, got %v", err)
	}
	// HostedIncidentStore with mismatched project or storeID (line 108)
	hostedStore := &HostedIncidentStore{project: nil, storeID: "store-other"}
	if err := service.ConfigureIncidents(hostedStore, "store-1"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for mismatched hosted store, got %v", err)
	}

	// 3. NewDetectiveService nil checks (line 144)
	if _, err := NewDetectiveService(nil, nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil project, got %v", err)
	}
	badProj := *project
	badProj.db = nil
	if _, err := NewDetectiveService(&badProj, nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil project.db, got %v", err)
	}
	badProj = *project
	badProj.ownerLinks = nil
	if _, err := NewDetectiveService(&badProj, nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil project.ownerLinks, got %v", err)
	}
	badProj = *project
	badProj.now = nil
	if _, err := NewDetectiveService(&badProj, nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil project.now, got %v", err)
	}

	// 4. ConfigureDemo nil checks (line 151)
	if err := (*DetectiveService)(nil).ConfigureDemo(nil, nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil service, got %v", err)
	}
	if err := service.ConfigureDemo(nil, nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil demoSpace, got %v", err)
	}
	if err := service.ConfigureDemo(detectiveDemoSpace{id: "space"}, nil); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil authority, got %v", err)
	}

	// 5. ConfigureDemoWithActivation nil checks (line 170)
	if err := (*DetectiveService)(nil).ConfigureDemoWithActivation(nil, nil, DetectivePersonalActivationOptions{}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil service, got %v", err)
	}
	if err := service.ConfigureDemoWithActivation(nil, nil, DetectivePersonalActivationOptions{}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable for nil space, got %v", err)
	}

	// 6. detectorError coverage (lines 544-553)
	if got := detectorError(detective.ErrInvalid); !errors.Is(got, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid, got %v", got)
	}
	if got := detectorError(detective.ErrNotFound); !errors.Is(got, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid, got %v", got)
	}
	if got := detectorError(detective.ErrConflict); !errors.Is(got, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict, got %v", got)
	}
	if got := detectorError(detective.ErrCapacity); !errors.Is(got, ErrDetectiveCapacity) {
		t.Fatalf("expected ErrDetectiveCapacity, got %v", got)
	}
	customErr := errors.New("custom error")
	if got := detectorError(customErr); !errors.Is(got, customErr) {
		t.Fatalf("expected custom error, got %v", got)
	}

	// 7. writeDetectiveDocumentWithExpiry JSON error (line 531)
	unmarshalable := func() {}
	docRec, doc := models4datatug.NewDetectiveDocumentRecord("space", "proj", models4datatug.DetectiveChecksCollection, "check-1")
	err = project.db.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveDocumentWithExpiry(ctx, tx, docRec, doc, "space", "proj", models4datatug.DetectiveChecksCollection, "check-1", 1, unmarshalable, time.Now().UTC(), time.Time{})
	})
	if err == nil {
		t.Fatal("expected error on unmarshalable JSON in writeDetectiveDocumentWithExpiry")
	}
}

func TestDetective_StateAndAccess(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	spaceID := ref.SpaceID
	projectID := ref.ProjectID

	// 1. State validation errors (line 349)
	if _, err := (*DetectiveService)(nil).State(ctx, "actor", spaceID, projectID, ""); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for nil service, got %v", err)
	}
	if _, err := service.State(ctx, "", spaceID, projectID, ""); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for empty actor, got %v", err)
	}
	if _, err := service.State(ctx, "actor", "", projectID, ""); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for empty space, got %v", err)
	}
	if _, err := service.State(ctx, "actor", spaceID, "", ""); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for empty project, got %v", err)
	}
	if _, err := service.State(ctx, "actor", spaceID, projectID, "bad/cursor"); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for bad runsBefore cursor, got %v", err)
	}

	// 1b. detectiveAccess scope error (line 190)
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := service.detectiveAccess(txCtx, tx, "", spaceID, projectID, false)
		if !errors.Is(err, ErrDetectiveInvalid) {
			t.Fatalf("expected ErrDetectiveInvalid on empty actor, got %v", err)
		}
		return nil
	})

	// 2. detectiveAccess with paidEnvironments error paths (lines 208, 213, 216, 219, 225)
	pEnv := &mockHostedProjectEnvironmentProvider{}
	if err := service.ConfigurePaidEnvironments(pEnv); err != nil {
		t.Fatal(err)
	}

	// Provider error (line 208)
	pEnv.fn = func(ctx context.Context, tx dal.ReadTransaction, sID, pID string) ([]HostedProjectEnvironmentBinding, error) {
		return nil, errors.New("read environments error")
	}
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := service.detectiveAccess(txCtx, tx, "actor", spaceID, projectID, false)
		if !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on env provider error, got %v", err)
		}
		return nil
	})

	// Space/project mismatch (line 213)
	pEnv.fn = func(ctx context.Context, tx dal.ReadTransaction, sID, pID string) ([]HostedProjectEnvironmentBinding, error) {
		return []HostedProjectEnvironmentBinding{{SpaceID: "other-space", ProjectID: pID, Name: "prod", Sources: []HostedProjectSourceBinding{{Origin: "https://db.com", Database: "db", Collection: "col"}}}}, nil
	}
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := service.detectiveAccess(txCtx, tx, "actor", spaceID, projectID, false)
		if !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("expected ErrDetectiveUnauthorized on env space mismatch, got %v", err)
		}
		return nil
	})

	// Bad name or empty sources (line 216)
	pEnv.fn = func(ctx context.Context, tx dal.ReadTransaction, sID, pID string) ([]HostedProjectEnvironmentBinding, error) {
		return []HostedProjectEnvironmentBinding{{SpaceID: sID, ProjectID: pID, Name: "-bad", Sources: nil}}, nil
	}
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := service.detectiveAccess(txCtx, tx, "actor", spaceID, projectID, false)
		if !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on bad env name, got %v", err)
		}
		return nil
	})

	// Duplicate env name (line 219)
	pEnv.fn = func(ctx context.Context, tx dal.ReadTransaction, sID, pID string) ([]HostedProjectEnvironmentBinding, error) {
		src := []HostedProjectSourceBinding{{Origin: "https://db.com", Database: "db", Collection: "col"}}
		return []HostedProjectEnvironmentBinding{
			{SpaceID: sID, ProjectID: pID, Name: "prod", Sources: src},
			{SpaceID: sID, ProjectID: pID, Name: "prod", Sources: src},
		}, nil
	}
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := service.detectiveAccess(txCtx, tx, "actor", spaceID, projectID, false)
		if !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on duplicate env name, got %v", err)
		}
		return nil
	})

	// Bad origin scheme or missing database or duplicate source (line 225)
	pEnv.fn = func(ctx context.Context, tx dal.ReadTransaction, sID, pID string) ([]HostedProjectEnvironmentBinding, error) {
		return []HostedProjectEnvironmentBinding{{
			SpaceID: sID, ProjectID: pID, Name: "prod",
			Sources: []HostedProjectSourceBinding{{Origin: "http://insecure.com", Database: "db", Collection: "col"}},
		}}, nil
	}
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := service.detectiveAccess(txCtx, tx, "actor", spaceID, projectID, false)
		if !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on insecure origin, got %v", err)
		}
		return nil
	})

	// 3. admittedHostedQuerySource error paths (lines 241, 246, 252)
	access := sharedProjectQueryAccess{
		EnvironmentSources: map[string][]HostedProjectSourceBinding{
			"prod": {{Origin: "https://db.com", Database: "db", Collection: "col"}},
		},
	}
	if err := admittedHostedQuerySource(access, "unknown-env", nil); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized for unknown environment, got %v", err)
	}
	if err := admittedHostedQuerySource(access, "prod", []byte("invalid-json")); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for invalid json, got %v", err)
	}
	if err := admittedHostedQuerySource(access, "prod", []byte(`{"federation":{"tables":[]}}`)); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid for empty tables, got %v", err)
	}
	// Table source not in bindings
	if err := admittedHostedQuerySource(access, "prod", []byte(`{"federation":{"tables":[{"database":"other_db","name":"t1"}]}}`)); !errors.Is(err, ErrDetectiveUnauthorized) {
		t.Fatalf("expected ErrDetectiveUnauthorized for unmatched table, got %v", err)
	}
}

func TestDetective_StateAndAccessExtended(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	spaceID := ref.SpaceID
	projectID := ref.ProjectID

	// 1. detectiveExecutionAccess on non-demo
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		acc, err := service.detectiveExecutionAccess(txCtx, tx, "actor", spaceID, projectID)
		if err != nil {
			t.Fatalf("detectiveExecutionAccess error: %v", err)
		}
		if acc.Demo {
			t.Fatal("expected non-demo")
		}
		return nil
	})
	// Expired service in detectiveExecutionAccess
	oldNow := service.now
	service.now = func() time.Time { return sharedTestTime.Add(365 * 24 * time.Hour) }
	service.project.now = service.now
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, err := service.detectiveExecutionAccess(txCtx, tx, "actor", spaceID, projectID)
		if err == nil {
			t.Fatal("expected error on expired service in detectiveExecutionAccess")
		}
		return nil
	})
	service.now = oldNow
	service.project.now = oldNow

	// 2. Demo project and readDemoProjectAccess
	embedded, err := NewHostedEmbeddedDemoExecutor(func() time.Time { return time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = embedded.Close() })
	demoService, err := NewDetectiveService(project, &HostedDemoExecutor{Embedded: embedded})
	if err != nil {
		t.Fatal(err)
	}
	if err := demoService.ConfigureDemo(detectiveDemoSpace{id: "space"}, &sharedAuthority{}); err != nil {
		t.Fatal(err)
	}
	demoRef, err := demoService.CreateOrResumeDemo(ctx, "actor", DetectiveDemoProjectRequest{OperationID: "test-demo"})
	if err != nil {
		t.Fatal(err)
	}

	// Execution access on demo
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		acc, err := demoService.detectiveExecutionAccess(txCtx, tx, "actor", demoRef.SpaceID, demoRef.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		if !acc.Demo {
			t.Fatal("expected acc.Demo == true")
		}
		return nil
	})

	// readDemoProjectAccess error paths
	// a. Mutate demo admission record version
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		dRec, dVal := models4datatug.NewDetectiveDemoAdmissionRecord(demoRef.SpaceID, demoRef.ProjectID)
		if err := tx.Get(txCtx, dRec); err != nil {
			return err
		}
		dVal.Version = 2
		return tx.Set(txCtx, dRec)
	})
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, tx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("expected ErrDetectiveUnauthorized on demo.Version != 1, got found=%v, err=%v", found, err)
		}
		return nil
	})
	// Restore demo admission record
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		dRec, dVal := models4datatug.NewDetectiveDemoAdmissionRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, dRec)
		dVal.Version = 1
		return tx.Set(txCtx, dRec)
	})

	// b. Mutate linked project record access
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		pVal.Access = models4datatug.AccessPrivate
		return tx.Set(txCtx, pRec)
	})
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, tx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("expected ErrDetectiveUnauthorized on invalid Access, got found=%v, err=%v", found, err)
		}
		return nil
	})
	// Restore access
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		pVal.Access = models4datatug.AccessProtected
		return tx.Set(txCtx, pRec)
	})

	// c. Contacts provider error (line 306)
	oldContacts := demoService.project.ownerLinks.contacts
	demoService.project.ownerLinks.contacts = businessActivityContactReaderFunc(func(context.Context, dal.ReadTransaction, contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		return ProjectContactState{}, errors.New("contacts read err")
	})
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, tx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on contacts error, got found=%v, err=%v", found, err)
		}
		return nil
	})
	demoService.project.ownerLinks.contacts = oldContacts

	// d. readProjectContactRoles error (line 297)
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		for _, item := range pVal.Related["contactus"]["contacts"] {
			item.RolesOfItem["disallowed-role"] = &contract4linkage.RelationshipRole{}
		}
		return tx.Set(txCtx, pRec)
	})
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, tx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on graph validation error, got found=%v, err=%v", found, err)
		}
		return nil
	})
	// Remove disallowed-role
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		for _, item := range pVal.Related["contactus"]["contacts"] {
			delete(item.RolesOfItem, "disallowed-role")
		}
		return tx.Set(txCtx, pRec)
	})

	// e. Unknown actor -> access == nil (line 333)
	// Restore WithRelatedAndIDs
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		pVal.RelatedIDs = []string{contract4linkage.NoRelatedID}
		return tx.Set(txCtx, pRec)
	})
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, tx, "unknown-actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("expected ErrDetectiveUnauthorized for unknown actor, got found=%v, err=%v", found, err)
		}
		return nil
	})

	// e1. Line 302: contact with empty assigned roles
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		pVal.Related["contactus"]["contacts"]["empty-contact"] = &contract4linkage.RelatedItem{
			RolesOfItem: map[string]*contract4linkage.RelationshipRole{},
		}
		return tx.Set(txCtx, pRec)
	})
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, tx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || err != nil {
			t.Fatalf("expected success with empty-contact skipped, got found=%v, err=%v", found, err)
		}
		return nil
	})
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		delete(pVal.Related["contactus"]["contacts"], "empty-contact")
		return tx.Set(txCtx, pRec)
	})

	// e2. Line 313: contact linkage record Get error
	var cRef contract4linkage.RelationshipEntityRef
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		for k := range pVal.Related["contactus"]["contacts"] {
			cRef, _ = contactRefFromGraphKey(coretypes.SpaceID(demoRef.SpaceID), k)
			break
		}
		return nil
	})
	cRec, _ := models4datatug.NewProjectContactLinkageRecord(cRef)
	targetKey := cRec.Key().String()
	demoService.project.ownerLinks.contacts = staticContactPort{state: ProjectContactState{
		Ref: cRef, Exists: true, Active: true, UserID: "actor",
	}}
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		failTx := failContactTx{ReadTransaction: tx, failOnKey: targetKey}
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, failTx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on contact linkage get error, got found=%v, err=%v", found, err)
		}
		return nil
	})
	demoService.project.ownerLinks.contacts = oldContacts

	// e3. Line 317: mismatched roles on edge
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		misTx := mismatchRoleTx{ReadTransaction: tx, targetKey: targetKey}
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, misTx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("expected ErrDetectiveUnauthorized on mismatched roles, got found=%v, err=%v", found, err)
		}
		return nil
	})

	// e4. Line 329: multiple contacts matching actor
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		pVal.Related["contactus"]["contacts"]["owner-contact-2"] = &contract4linkage.RelatedItem{
			RolesOfItem: map[string]*contract4linkage.RelationshipRole{"owner": {}},
		}
		return tx.Set(txCtx, pRec)
	})
	demoService.project.ownerLinks.contacts = businessActivityContactReaderFunc(func(_ context.Context, _ dal.ReadTransaction, ref contract4linkage.RelationshipEntityRef) (ProjectContactState, error) {
		return ProjectContactState{Ref: ref, Exists: true, Active: true, UserID: "actor"}, nil
	})
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		dupTx := duplicateContactTx{ReadTransaction: tx, cRef: cRef}
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, dupTx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || !errors.Is(err, ErrDetectiveUnauthorized) {
			t.Fatalf("expected ErrDetectiveUnauthorized on duplicate contact, got found=%v, err=%v", found, err)
		}
		return nil
	})
	demoService.project.ownerLinks.contacts = oldContacts
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, pVal := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		_ = tx.Get(txCtx, pRec)
		delete(pVal.Related["contactus"]["contacts"], "owner-contact-2")
		return tx.Set(txCtx, pRec)
	})

	// f. Delete linked project record
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		pRec, _ := models4datatug.NewSharedLinkedProjectRecord(demoRef.SpaceID, demoRef.ProjectID)
		return tx.Delete(txCtx, pRec.Key())
	})
	_ = project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		_, found, err := demoService.project.readDemoProjectAccess(txCtx, tx, "actor", demoRef.SpaceID, demoRef.ProjectID, false)
		if !found || err == nil {
			t.Fatalf("expected error on deleted projectRecord, got found=%v, err=%v", found, err)
		}
		return nil
	})

	// 3. State pagination and pending lease expiration
	// Seed run with expired lease (name sorted first)
	expiredRun := detective.CheckRun{
		ID:              "run-000-expired",
		CheckID:         "check-1",
		Environment:     "demo",
		ExecutionStatus: "pending",
		StartedAt:       service.now().UTC().Add(-2 * detectiveRunLease),
	}
	rExp, docExp := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, "run-000-expired")
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveDocument(txCtx, tx, rExp, docExp, spaceID, projectID, models4datatug.DetectiveRunsCollection, "run-000-expired", 1, expiredRun, expiredRun.StartedAt)
	})
	// Seed detectiveRunPageSize + 1 runs for pagination
	for i := 1; i <= detectiveRunPageSize+1; i++ {
		id := fmt.Sprintf("run-%03d", i)
		r, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, id)
		runObj := detective.CheckRun{
			ID:              id,
			CheckID:         "check-1",
			Environment:     "demo",
			ExecutionStatus: "completed",
			Outcome:         "pass",
			StartedAt:       service.now().UTC(),
		}
		_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return writeDetectiveDocument(txCtx, tx, r, doc, spaceID, projectID, models4datatug.DetectiveRunsCollection, id, 1, runObj, runObj.StartedAt)
		})
	}
	// Seed check and scenario with nil steps to test State nil steps handling (lines 375, 413)
	rChkNil, docChkNil := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "check-nil")
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveDocument(txCtx, tx, rChkNil, docChkNil, spaceID, projectID, models4datatug.DetectiveChecksCollection, "check-nil", 1, detective.Check{ID: "check-nil"}, service.now().UTC())
	})
	rScenNil, docScenNil := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveScenariosCollection, "scen-nil")
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveDocument(txCtx, tx, rScenNil, docScenNil, spaceID, projectID, models4datatug.DetectiveScenariosCollection, "scen-nil", 1, detective.Scenario{ID: "scen-nil"}, service.now().UTC())
	})

	st, err := service.State(ctx, "actor", spaceID, projectID, "")
	if err != nil {
		t.Fatal(err)
	}
	if !st.RunsHasMore || st.RunsNextCursor == "" {
		t.Fatalf("expected RunsHasMore and RunsNextCursor set, got hasMore=%v, cursor=%s", st.RunsHasMore, st.RunsNextCursor)
	}
	// Verify expired run was converted
	foundExpired := false
	for _, r := range st.Runs {
		if r.ID == "run-000-expired" {
			foundExpired = true
			if r.ExecutionStatus != "error" || r.Outcome != "unknown" {
				t.Fatalf("expected expired run status=error outcome=unknown, got status=%s outcome=%s", r.ExecutionStatus, r.Outcome)
			}
		}
	}
	if !foundExpired {
		t.Fatal("expected run-000-expired in runs")
	}

	// Bad check document json in State
	rBad, docBad := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveChecksCollection, "bad-check")
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		docBad.Version = 1
		docBad.Payload = []byte("not-json")
		return tx.Set(txCtx, rBad)
	})
	if _, err := service.State(ctx, "actor", spaceID, projectID, ""); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on bad check doc json, got %v", err)
	}
	_ = project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Delete(txCtx, rBad.Key())
	})

	// 4. listDetectiveDocumentsWithID limit, decode error, query error, and reader error
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		err = listDetectiveDocumentsWithID(txCtx, tx, spaceID, projectID, models4datatug.DetectiveRunsCollection, "", 0, func(id string, b []byte) error {
			return nil
		})
		if !errors.Is(err, ErrDetectiveCapacity) {
			t.Fatalf("expected ErrDetectiveCapacity, got %v", err)
		}
		err = listDetectiveDocumentsWithID(txCtx, tx, spaceID, projectID, models4datatug.DetectiveRunsCollection, "", 10, func(id string, b []byte) error {
			return errors.New("decode failed")
		})
		if err == nil || err.Error() != "decode failed" {
			t.Fatalf("expected decode failed, got %v", err)
		}
		// Query error (line 471)
		err = listDetectiveDocumentsWithID(txCtx, mockListTx{ReadTransaction: tx, execErr: errors.New("query exec err")}, spaceID, projectID, models4datatug.DetectiveRunsCollection, "", 10, func(id string, b []byte) error {
			return nil
		})
		if err == nil || err.Error() != "query exec err" {
			t.Fatalf("expected query exec err, got %v", err)
		}
		// Reader Next error (line 481)
		err = listDetectiveDocumentsWithID(txCtx, mockListTx{ReadTransaction: tx, reader: failReader{err: errors.New("reader next err")}}, spaceID, projectID, models4datatug.DetectiveRunsCollection, "", 10, func(id string, b []byte) error {
			return nil
		})
		if err == nil || err.Error() != "reader next err" {
			t.Fatalf("expected reader next err, got %v", err)
		}
		return nil
	})
}

type failReader struct {
	err error
}

func (f failReader) Cursor() (string, error) { return "", nil }
func (f failReader) Close() error            { return nil }
func (f failReader) Next() (record.Record, error) {
	return nil, f.err
}

type mockListTx struct {
	dal.ReadTransaction
	execErr error
	reader  dal.RecordsReader
}

func (m mockListTx) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	if m.execErr != nil {
		return nil, m.execErr
	}
	if m.reader != nil {
		return m.reader, nil
	}
	return m.ReadTransaction.ExecuteQueryToRecordsReader(ctx, query)
}

type mockListRwTx struct {
	dal.ReadwriteTransaction
	listTx mockListTx
}

func (m mockListRwTx) ExecuteQueryToRecordsReader(ctx context.Context, query dal.Query) (dal.RecordsReader, error) {
	return m.listTx.ExecuteQueryToRecordsReader(ctx, query)
}

type failContactTx struct {
	dal.ReadTransaction
	failOnKey string
}

func (t failContactTx) Get(ctx context.Context, r record.Record) error {
	if r != nil && r.Key() != nil && r.Key().String() == t.failOnKey {
		return errors.New("contact record get error")
	}
	return t.ReadTransaction.Get(ctx, r)
}

type mockErrRwTx struct {
	dal.ReadwriteTransaction
	failOnKey func(*record.Key) bool
}

func (m mockErrRwTx) Get(ctx context.Context, r record.Record) error {
	if m.failOnKey != nil && r != nil && m.failOnKey(r.Key()) {
		return errors.New("mock get err")
	}
	return m.ReadwriteTransaction.Get(ctx, r)
}

func (m mockErrRwTx) Set(ctx context.Context, r record.Record) error {
	if m.failOnKey != nil && r != nil && m.failOnKey(r.Key()) {
		return errors.New("mock set err")
	}
	return m.ReadwriteTransaction.Set(ctx, r)
}

func (m mockErrRwTx) Insert(ctx context.Context, r record.Record, options ...dal.InsertOption) error {
	if m.failOnKey != nil && r != nil && m.failOnKey(r.Key()) {
		return errors.New("mock insert err")
	}
	return m.ReadwriteTransaction.Insert(ctx, r, options...)
}

type mockDB struct {
	dal.DB
	rwTxWrapper func(dal.ReadwriteTransaction) dal.ReadwriteTransaction
}

func (m mockDB) RunReadwriteTransaction(ctx context.Context, f dal.RWTxWorker, options ...dal.TransactionOption) error {
	if m.rwTxWrapper != nil {
		return m.DB.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
			return f(txCtx, m.rwTxWrapper(tx))
		}, options...)
	}
	return m.DB.RunReadwriteTransaction(ctx, f, options...)
}

type mismatchRoleTx struct {
	dal.ReadTransaction
	targetKey string
}

func (t mismatchRoleTx) Get(ctx context.Context, r record.Record) error {
	if err := t.ReadTransaction.Get(ctx, r); err != nil {
		return err
	}
	if r != nil && r.Key() != nil && r.Key().String() == t.targetKey {
		if g, ok := r.Data().(*contract4linkage.WithRelatedAndIDs); ok {
			for _, edgeMap := range g.Related["datatug"] {
				for _, item := range edgeMap {
					item.RolesToItem = map[string]*contract4linkage.RelationshipRole{"viewer": {}}
				}
			}
		}
	}
	return nil
}

type duplicateContactTx struct {
	dal.ReadTransaction
	cRef contract4linkage.RelationshipEntityRef
}

func (t duplicateContactTx) Get(ctx context.Context, r record.Record) error {
	if r != nil && r.Key() != nil && strings.Contains(r.Key().String(), "owner-contact-2") {
		primaryRec, primaryGraph := models4datatug.NewProjectContactLinkageRecord(t.cRef)
		if err := t.ReadTransaction.Get(ctx, primaryRec); err != nil {
			return err
		}
		if targetGraph, ok := r.Data().(*contract4linkage.WithRelatedAndIDs); ok {
			*targetGraph = *primaryGraph
		}
		return nil
	}
	return t.ReadTransaction.Get(ctx, r)
}

func TestDetective_ActionCoverage(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	spaceID := ref.SpaceID
	projectID := ref.ProjectID
	actor := "actor"

	// 1. Validation errors in Action (lines 25-29)
	var nilService *DetectiveService
	if _, err := nilService.Action(ctx, actor, HostedDetectiveAction{}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on nil service, got %v", err)
	}
	// Bad storage
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{Storage: "bad-store"}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on bad storage, got %v", err)
	}
	// Invalid operation ID
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID, OperationID: ""}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on empty operation ID, got %v", err)
	}
	// Non-empty SecurityContextID
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID, OperationID: "op1", SecurityContextID: "ctx"}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on security context, got %v", err)
	}
	// IfMatch < 0
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID, OperationID: "op1", IfMatch: -1}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on IfMatch < 0, got %v", err)
	}
	// Empty Type
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID, OperationID: "op1"}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on empty Type, got %v", err)
	}

	// 2. Action with zero time (line 56)
	serviceZeroTime := *service
	callCount := 0
	serviceZeroTime.now = func() time.Time {
		callCount++
		if callCount == 1 {
			return sharedTestTime
		}
		return time.Time{}
	}
	if _, err := serviceZeroTime.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-zero-time", Type: "save-check", Check: &detective.Check{ID: "c1"},
	}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on zero time, got %v", err)
	}

	// 3. ensureDetectiveCatalogCapacity (lines 244, 247)
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		// existing = true -> returns nil immediately (line 239)
		if err := ensureDetectiveCatalogCapacity(txCtx, tx, spaceID, projectID, models4datatug.DetectiveChecksCollection, true); err != nil {
			t.Fatal(err)
		}
		// List error (line 244)
		if err := ensureDetectiveCatalogCapacity(txCtx, mockListTx{ReadTransaction: tx, execErr: errors.New("list err")}, spaceID, projectID, models4datatug.DetectiveChecksCollection, false); err == nil {
			t.Fatal("expected error from ensureDetectiveCatalogCapacity on list error")
		}
		return nil
	})

	// 4. splitDetectiveQueryID (lines 590, 595, 597)
	// Invalid query ID (line 590)
	if _, _, err := splitDetectiveQueryID("bad//id"); err == nil {
		t.Fatal("expected error on invalid query id")
	}
	// Single part without slash (line 595)
	if folder, qID, err := splitDetectiveQueryID("simple-query"); err != nil || folder != "~" || qID != "simple-query" {
		t.Fatalf("expected (~, simple-query, nil), got (%v, %v, %v)", folder, qID, err)
	}
	// Multi-part with slash (line 597)
	if folder, qID, err := splitDetectiveQueryID("folder/sub/query-2"); err != nil || folder != "folder/sub" || qID != "query-2" {
		t.Fatalf("expected (folder/sub, query-2, nil), got (%v, %v, %v)", folder, qID, err)
	}

	// 5. detectiveCatalogReader
	docRec, doc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveQueryValidatorsCollection, queryDocumentID("valid-query"))
	_ = project.db.RunReadwriteTransaction(ctx, func(rwCtx context.Context, rwTx dal.ReadwriteTransaction) error {
		return writeDetectiveDocument(rwCtx, rwTx, docRec, doc, spaceID, projectID, models4datatug.DetectiveQueryValidatorsCollection, queryDocumentID("valid-query"), 1, detective.QueryValidators{QueryID: "different-query"}, time.Now().UTC())
	})
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		reader := detectiveCatalogReader{tx: tx, space: spaceID, project: projectID}
		// QueryExists error on invalid ID (line 580)
		if _, err := reader.QueryExists(txCtx, "invalid//query"); err == nil {
			t.Fatal("expected error from QueryExists on invalid query ID")
		}
		// GetQueryValidators with invalid ID (line 566)
		if _, _, err := reader.GetQueryValidators(txCtx, "invalid//query"); !errors.Is(err, detective.ErrInvalid) {
			t.Fatalf("expected ErrInvalid from GetQueryValidators, got %v", err)
		}
		// GetQueryValidators with mismatch query ID in payload (line 573)
		if _, _, err := reader.GetQueryValidators(txCtx, "valid-query"); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on query ID mismatch in payload, got %v", err)
		}
		return nil
	})

	// 6. hasDetectiveCaseRunLink & writeDetectiveCaseRunLink
	// writeDetectiveCaseRunLink conflict if already exists (line 448)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveCaseRunLink(txCtx, tx, spaceID, projectID, "case-1", "run-1", actor, time.Now().UTC())
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := writeDetectiveCaseRunLink(txCtx, tx, spaceID, projectID, "case-1", "run-1", actor, time.Now().UTC()); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("expected ErrDetectiveConflict on existing case run link, got %v", err)
		}
		return nil
	})
	// hasDetectiveCaseRunLink corrupt/mismatch link (line 436)
	lRec, lDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCaseRunLinksCollection, detectiveCaseRunLinkID("case-corrupt", "run-corrupt"))
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveDocument(txCtx, tx, lRec, lDoc, spaceID, projectID, models4datatug.DetectiveCaseRunLinksCollection, detectiveCaseRunLinkID("case-corrupt", "run-corrupt"), 1, "corrupted json payload", time.Now().UTC())
	})
	_ = service.project.db.RunReadonlyTransaction(ctx, func(txCtx context.Context, tx dal.ReadTransaction) error {
		if _, err := hasDetectiveCaseRunLink(txCtx, tx, spaceID, projectID, "case-corrupt", "run-corrupt"); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on corrupt link, got %v", err)
		}
		return nil
	})

	// 7. writeNewCaseEvents error when len(next.Timeline) < len(old.Timeline) (line 461)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		oldCase := detective.Case{ID: "case-shrink", Timeline: []detective.CaseEvent{{ID: "e1"}, {ID: "e2"}}}
		shrunkCase := detective.Case{ID: "case-shrink", Timeline: []detective.CaseEvent{{ID: "e1"}}}
		if err := writeNewCaseEvents(txCtx, tx, spaceID, projectID, oldCase, &shrunkCase); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("expected ErrDetectiveConflict on shrunk timeline, got %v", err)
		}
		return nil
	})

	// 8. caseActionInTransaction edge branches:
	// a. Invalid Case ID (line 261)
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-bad-case", Type: "create-case", Case: &detective.Case{ID: "bad//id"},
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on invalid case ID, got %v", err)
	}

	// b. Corrupted existing Case JSON (line 269)
	cRec, cDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCasesCollection, "case-corrupt")
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveDocument(txCtx, tx, cRec, cDoc, spaceID, projectID, models4datatug.DetectiveCasesCollection, "case-corrupt", 1, "corrupted-json", time.Now().UTC())
	})
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-corrupt-case", Type: "update-case", IfMatch: 1, Case: &detective.Case{ID: "case-corrupt"},
	}); !errors.Is(err, ErrDetectiveUnavailable) {
		t.Fatalf("expected ErrDetectiveUnavailable on corrupt case payload, got %v", err)
	}

	// c. create-case with incident refs (line 278) or bad IfMatch (line 275)
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-c-inc", Type: "create-case", IfMatch: 1, Case: &detective.Case{ID: "case-new"},
	}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on create-case with IfMatch != 0, got %v", err)
	}
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-c-inc2", Type: "create-case", IfMatch: 0, Case: &detective.Case{ID: "case-new", IncidentRefs: []string{"inc-1"}},
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on create-case with incident refs, got %v", err)
	}

	// d. append-event when not exists or event is nil (line 294)
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-app-none", Type: "append-event", IfMatch: 1, CaseID: "non-existent",
	}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on append-event to non-existent case, got %v", err)
	}

	// e. apply-scenario when not exists or bad IfMatch (line 314)
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-sc-none", Type: "apply-scenario", IfMatch: 1, CaseID: "non-existent",
	}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on apply-scenario to non-existent case, got %v", err)
	}

	// f. record-scenario-step when not exists (line 323)
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-rec-none", Type: "record-scenario-step", IfMatch: 1, CaseID: "non-existent",
	}); !errors.Is(err, ErrDetectiveConflict) {
		t.Fatalf("expected ErrDetectiveConflict on record-scenario-step to non-existent case, got %v", err)
	}

	// 9. applyActionInTransaction edge branches:
	// a. save-query-validators with nil or invalid query ID (lines 151, 156)
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-qv-nil", Type: "save-query-validators",
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on nil query validators, got %v", err)
	}
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-qv-bad", Type: "save-query-validators", QueryValidators: &detective.QueryValidators{QueryID: "bad//query"},
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on bad query ID, got %v", err)
	}

	// b. save-scenario with nil or invalid scenario ID (line 184)
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-sc-nil", Type: "save-scenario",
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on nil scenario, got %v", err)
	}
	if _, err := service.Action(ctx, actor, HostedDetectiveAction{
		Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
		OperationID: "op-sc-bad", Type: "save-scenario", Scenario: &detective.Scenario{ID: "bad//id"},
	}); !errors.Is(err, ErrDetectiveInvalid) {
		t.Fatalf("expected ErrDetectiveInvalid on bad scenario ID, got %v", err)
	}

	// 10. Catalog capacity error in applyActionInTransaction and caseActionInTransaction
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rwFail := mockListRwTx{ReadwriteTransaction: tx, listTx: mockListTx{ReadTransaction: tx, execErr: errors.New("list err")}}
		// save-check capacity error (line 97)
		if _, _, err := service.applyActionInTransaction(txCtx, rwFail, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "save-check", Check: &detective.Check{ID: "c-cap-fail"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected error on save-check capacity failure")
		}
		// save-validator capacity error (line 123)
		if _, _, err := service.applyActionInTransaction(txCtx, rwFail, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "save-validator", Validator: &detective.PublishedValidator{ID: "v-cap-fail"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected error on save-validator capacity failure")
		}
		// save-query-validators capacity error (line 158)
		if _, _, err := service.applyActionInTransaction(txCtx, rwFail, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "save-query-validators", QueryValidators: &detective.QueryValidators{QueryID: "q-cap-fail"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected error on save-query-validators capacity failure")
		}
		// save-scenario capacity error (line 187)
		if _, _, err := service.applyActionInTransaction(txCtx, rwFail, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "save-scenario", Scenario: &detective.Scenario{ID: "s-cap-fail"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected error on save-scenario capacity failure")
		}
		// create-case capacity error (line 272)
		if _, _, err := service.caseActionInTransaction(txCtx, rwFail, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "create-case", Case: &detective.Case{ID: "case-cap-fail"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected error on create-case capacity failure")
		}
		return nil
	})

	// 11. IfMatch error on save-query-validators (line 155) and save-scenario (line 184)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if _, _, err := service.applyActionInTransaction(txCtx, tx, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "save-query-validators", IfMatch: 999, QueryValidators: &detective.QueryValidators{QueryID: "qv-ifmatch"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected IfMatch error on save-query-validators")
		}
		if _, _, err := service.applyActionInTransaction(txCtx, tx, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "save-scenario", IfMatch: 999, Scenario: &detective.Scenario{ID: "sc-ifmatch"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected IfMatch error on save-scenario")
		}
		return nil
	})

	// 12. caseActionInTransaction edge branches:
	// a. append-event with link-evidence to missing run (line 291)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		_, _, err := service.caseActionInTransaction(txCtx, tx, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "create-case",
			Case: &detective.Case{ID: "case-for-link", Title: "Case for link"},
		}, time.Now().UTC())
		return err
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if _, _, err := service.caseActionInTransaction(txCtx, tx, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "append-event", IfMatch: 1, CaseID: "case-for-link",
			Event: &detective.CaseEvent{Type: "link-evidence", Ref: "non-existent-run"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected error on link-evidence to non-existent run")
		}
		return nil
	})

	// b. append-event with link-evidence where link already exists (line 352)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rRec, rDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, "run-dup-link")
		return writeDetectiveDocument(txCtx, tx, rRec, rDoc, spaceID, projectID, models4datatug.DetectiveRunsCollection, "run-dup-link", 1, detective.CheckRun{
			ID: "run-dup-link", Kind: "check", CheckID: "check-1", Environment: "demo",
			ExecutionStatus: "completed", Outcome: "passed",
			StartedAt: time.Now().UTC(), Actor: actor,
		}, time.Now().UTC())
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		return writeDetectiveCaseRunLink(txCtx, tx, spaceID, projectID, "case-for-link", "run-dup-link", actor, time.Now().UTC())
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if _, _, err := service.caseActionInTransaction(txCtx, tx, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, OperationID: "op-dup-link", Type: "append-event", IfMatch: 1, CaseID: "case-for-link",
			Event: &detective.CaseEvent{Type: "link-evidence", Ref: "run-dup-link"},
		}, time.Now().UTC()); !errors.Is(err, ErrDetectiveConflict) {
			t.Fatalf("expected ErrDetectiveConflict on already linked evidence, got %v", err)
		}
		return nil
	})

	// c. record-scenario-step with corrupt link (line 342) and writeDetectiveCaseRunLink with corrupt link (line 434)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		rRec, rDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveRunsCollection, "run-corrupt-link")
		_ = writeDetectiveDocument(txCtx, tx, rRec, rDoc, spaceID, projectID, models4datatug.DetectiveRunsCollection, "run-corrupt-link", 1, detective.CheckRun{ID: "run-corrupt-link", ExecutionStatus: "completed"}, time.Now().UTC())
		badLinkID := detectiveCaseRunLinkID("case-for-link", "run-corrupt-link")
		lRec, lDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCaseRunLinksCollection, badLinkID)
		return writeDetectiveDocument(txCtx, tx, lRec, lDoc, spaceID, projectID, models4datatug.DetectiveCaseRunLinksCollection, badLinkID, 1, "corrupted payload", time.Now().UTC())
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if _, _, err := service.caseActionInTransaction(txCtx, tx, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "record-scenario-step", IfMatch: 1, CaseID: "case-for-link",
			ApplicationID: "app1", StepID: "step1", StepStatus: "completed", RunID: "run-corrupt-link",
		}, time.Now().UTC()); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on corrupt link in record-scenario-step, got %v", err)
		}
		return nil
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		badDocID := detectiveCaseRunLinkID("case-for-link", "run-corrupt-doc")
		lRec, lDoc := models4datatug.NewDetectiveDocumentRecord(spaceID, projectID, models4datatug.DetectiveCaseRunLinksCollection, badDocID)
		*lDoc = models4datatug.DetectiveDocument{Version: 99}
		return tx.Insert(txCtx, lRec)
	})
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if err := writeDetectiveCaseRunLink(txCtx, tx, spaceID, projectID, "case-for-link", "run-corrupt-doc", actor, time.Now().UTC()); !errors.Is(err, ErrDetectiveUnavailable) {
			t.Fatalf("expected ErrDetectiveUnavailable on corrupt link in writeDetectiveCaseRunLink, got %v", err)
		}
		return nil
	})

	// d. save-query-validators where LoadCatalog fails (line 164)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		if _, _, err := service.applyActionInTransaction(txCtx, tx, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "save-query-validators", QueryValidators: &detective.QueryValidators{
				QueryID:    "folder/missing-query",
				Validators: []detective.Validator{{ID: "v1", Scope: "row", Kind: "non-null", Severity: "error", Field: "col"}},
			},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected error on save-query-validators when LoadCatalog fails")
		}
		return nil
	})

	// e. writeNewCaseEvents error (line 356)
	_ = service.project.db.RunReadwriteTransaction(ctx, func(txCtx context.Context, tx dal.ReadwriteTransaction) error {
		txFailCaseEvent := mockErrRwTx{
			ReadwriteTransaction: tx,
			failOnKey: func(k *record.Key) bool {
				return k != nil && strings.Contains(k.String(), models4datatug.DetectiveCaseEventsCollection)
			},
		}
		if _, _, err := service.caseActionInTransaction(txCtx, txFailCaseEvent, actor, HostedDetectiveAction{
			SpaceID: spaceID, Project: projectID, Type: "create-case",
			Case: &detective.Case{ID: "case-set-fail", Title: "Set fail"},
		}, time.Now().UTC()); err == nil {
			t.Fatal("expected error on create-case when writeNewCaseEvents fails")
		}
		return nil
	})

	// f. tx.Get error on receipt in Action (line 43)
	{
		serviceErr := *service
		projErr := *service.project
		projErr.db = mockDB{
			DB: service.project.db,
			rwTxWrapper: func(tx dal.ReadwriteTransaction) dal.ReadwriteTransaction {
				return mockErrRwTx{
					ReadwriteTransaction: tx,
					failOnKey: func(k *record.Key) bool {
						return k != nil && strings.Contains(k.String(), models4datatug.DetectiveReceiptsCollection)
					},
				}
			},
		}
		serviceErr.project = &projErr
		if _, err := serviceErr.Action(ctx, actor, HostedDetectiveAction{
			Storage: models4datatug.FirestoreStoreID, SpaceID: spaceID, Project: projectID,
			OperationID: "op-rcpt-err", Type: "save-check", Check: &detective.Check{ID: "c-rcpt-err"},
		}); err == nil {
			t.Fatal("expected error on receipt Get failure in Action")
		}
	}
}
