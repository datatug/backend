package api4datatug

import (
	"errors"
	"github.com/datatug/backend/facade4datatug"
	"testing"
)

func TestEnvironmentRouteServiceStartupRebindChecksActualOwner(t *testing.T) {
	old, next, foreign := new(facade4datatug.SharedProjectService), new(facade4datatug.SharedProjectService), new(facade4datatug.SharedProjectService)
	existing := NewEnvironmentRouteService(old, GitHubProjectRouteOptions{Service: old}).(*environmentRouteService)
	rebound, err := RebindEnvironmentRouteService(existing, old, next, GitHubProjectRouteOptions{Service: next})
	if err != nil {
		t.Fatal(err)
	}
	actual := rebound.(*environmentRouteService)
	if actual == existing || actual.hosted != next || actual.github.Service != next || existing.hosted != old || existing.github.Service != old {
		t.Fatal("rebind did not preserve immutable owner copies")
	}
	for _, test := range []struct {
		existing      EnvironmentRouteService
		expected, new *facade4datatug.SharedProjectService
		github        GitHubProjectRouteOptions
	}{
		{nil, old, next, GitHubProjectRouteOptions{Service: next}},
		{&environmentErrorService{}, old, next, GitHubProjectRouteOptions{Service: next}},
		{existing, foreign, next, GitHubProjectRouteOptions{Service: next}},
		{existing, old, nil, GitHubProjectRouteOptions{Service: next}},
		{existing, old, next, GitHubProjectRouteOptions{Service: foreign}},
		{NewEnvironmentRouteService(old, GitHubProjectRouteOptions{Service: foreign}), old, next, GitHubProjectRouteOptions{Service: next}},
	} {
		out, err := RebindEnvironmentRouteService(test.existing, test.expected, test.new, test.github)
		if out != nil || !errors.Is(err, facade4datatug.ErrEnvironmentInvalid) {
			t.Fatal("unknown/mismatched owner acquired rebinding", out, err)
		}
	}
}
