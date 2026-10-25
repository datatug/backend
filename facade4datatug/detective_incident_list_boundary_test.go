package facade4datatug

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/datatug/datatug-core/pkg/incidents"
)

func TestHostedIncidentListRetainsAdmittedCrossEnvironmentRecordsPastFirstPage(t *testing.T) {
	_, project := sharedProjectQueryServiceFixture(t)
	ctx := context.Background()
	ref, err := project.Create(ctx, sharedCommand())
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewDetectiveService(project, nil)
	if err != nil {
		t.Fatal(err)
	}
	bindings := make([]HostedProjectEnvironmentBinding, 0, 2)
	for _, environment := range []string{"prod", "qa"} {
		bindings = append(bindings, HostedProjectEnvironmentBinding{SpaceID: ref.SpaceID, ProjectID: ref.ProjectID, Name: environment, Sources: []HostedProjectSourceBinding{{Origin: HostedEmbeddedDemoOrigin, Database: "invoices-db", Collection: "Invoice"}}})
	}
	if err := service.ConfigurePaidEnvironments(paidEnvironmentFixture{bindings: bindings}); err != nil {
		t.Fatal(err)
	}
	store, err := NewHostedIncidentStore(project, "detective-incidents")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.ConfigureIncidents(store, "detective-incidents"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 201; i++ {
		environment := "prod"
		if i%2 == 1 {
			environment = "qa"
		}
		scope := withHostedIncidentScope(ctx, "actor", ref.SpaceID, ref.ProjectID, environment)
		mutation := incidents.CreateMutation{
			MutationID: fmt.Sprintf("list-incident-%03d", i),
			StoreID:    store.scopedStoreID(hostedIncidentScope{actor: "actor", space: ref.SpaceID, project: ref.ProjectID, environment: environment}),
			UID:        fmt.Sprintf("incident-%03d", i), Title: "Review invoice", At: time.Now().UTC(),
			Reporter:       incidents.Actor{Kind: incidents.ActorHuman, ID: "actor", Via: incidents.ActorViaWeb},
			PrimaryProject: hostedIncidentProject(ref.SpaceID, ref.ProjectID, environment),
		}
		if _, err := store.Create(scope, mutation); err != nil {
			t.Fatalf("create %d in %s: %v", i, environment, err)
		}
	}
	for _, test := range []struct {
		environment string
		want        int
	}{{"prod", 101}, {"qa", 100}} {
		scope := withHostedIncidentScope(ctx, "actor", ref.SpaceID, ref.ProjectID, test.environment)
		projectRef := hostedIncidentProject(ref.SpaceID, ref.ProjectID, test.environment)
		listed, err := store.List(scope, incidents.CandidateListQuery{ProjectStoreID: projectRef.StoreID, ProjectID: projectRef.ProjectID, Environment: test.environment})
		if err != nil || len(listed) != test.want {
			t.Fatalf("list %s: count=%d want=%d err=%v", test.environment, len(listed), test.want, err)
		}
		for _, item := range listed {
			if len(item.Projects) != 1 || item.Projects[0] != projectRef {
				t.Fatalf("list %s exposed foreign environment: %+v", test.environment, item.Projects)
			}
		}
	}
}
