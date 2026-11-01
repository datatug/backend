package api4datatug

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"github.com/sneat-co/sneat-go-core/apicore/verify"
	"github.com/sneat-co/sneat-go-core/facade"
)

type discoveryServerRouteFixture struct{ sharedQueryRouteServiceFake }

func (f *discoveryServerRouteFixture) ReadProjectServerDiscoveryRefs(_ context.Context, actor, space, project string) ([]datatug.ProjectObjectRef, error) {
	f.capture(actor, space, project)
	return []datatug.ProjectObjectRef{{Kind: "server", ID: "postgres/warehouse"}}, f.err
}

type discoveryMeaningRouteFixture struct{ meaningRouteFixture }

func (f *discoveryMeaningRouteFixture) ReadProjectMeaningDiscovery(ctx context.Context, actor, space, project string) (datatug.ProjectMeaningsCatalog, error) {
	return f.ReadProjectMeanings(ctx, actor, space, project)
}

func TestOrdinaryHostedDiscoveryHTTPUsesVerifiedActorAndStrictScope(t *testing.T) {
	assetRouteAuth(t)
	servers := &discoveryServerRouteFixture{}
	meanings := &discoveryMeaningRouteFixture{}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		calls   func() int
	}{
		{"servers", httpGetProjectServerDiscoveryRefs(SharedProjectQueryRouteOptions{Service: servers}, GitHubProjectRouteOptions{}), func() int { return servers.calls }},
		{"meanings", httpGetProjectMeaningDiscovery(SharedProjectMeaningRouteOptions{Service: meanings}), func() int { return meanings.calls }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := "storage=firestore&spaceID=space&project=project"
			response := httptest.NewRecorder()
			tc.handler(response, httptest.NewRequest("GET", "/?"+query, nil))
			if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store, no-transform" {
				t.Fatalf("valid read %d %s", response.Code, response.Body)
			}
			for _, invalid := range []string{"", query + "&spaceID=foreign", query + "&project=foreign", query + "&actor=forged", query + "&branch=foreign", query + "&environment=foreign", query + "&bad=%zz", "storage=unknown&spaceID=space&project=project"} {
				before := tc.calls()
				response = httptest.NewRecorder()
				tc.handler(response, httptest.NewRequest("GET", "/?"+invalid, nil))
				if response.Code != http.StatusBadRequest || tc.calls() != before {
					t.Fatalf("scope reached provider %q %d", invalid, response.Code)
				}
			}
		})
	}
	if servers.actorID != "verified-actor" || servers.spaceID != "space" || servers.projectID != "project" || meanings.actor != "verified-actor" {
		t.Fatal("caller identity replaced verified actor")
	}
	for _, err := range []error{facade4datatug.ErrSharedProjectUnauthorized, errors.New("private source detail")} {
		servers.err, meanings.err = err, err
		for _, handler := range []http.HandlerFunc{httpGetProjectServerDiscoveryRefs(SharedProjectQueryRouteOptions{Service: servers}, GitHubProjectRouteOptions{}), httpGetProjectMeaningDiscovery(SharedProjectMeaningRouteOptions{Service: meanings})} {
			response := httptest.NewRecorder()
			handler(response, httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project", nil))
			if response.Code < 400 || strings.Contains(response.Body.String(), "private source detail") || strings.Contains(response.Body.String(), "warehouse") {
				t.Fatalf("failed provider released data %d %s", response.Code, response.Body)
			}
		}
	}
}

func TestOrdinaryHostedDiscoveryHTTPRefusesMissingCapabilities(t *testing.T) {
	assetRouteAuth(t)
	github, _, _ := routeOptions(t, githubauth4datatug.RepositoryRead)
	response := httptest.NewRecorder()
	httpGetProjectMeaningDiscovery(SharedProjectMeaningRouteOptions{}, github)(response, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@demo&branch=work", nil))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatal("missing authoritative archive provider accepted", response.Code)
	}
	for _, query := range []string{"storage=github.com&project=repo@owner@project", "storage=github.com&project=repo@owner@project&branch="} {
		response := httptest.NewRecorder()
		httpGetProjectServerDiscoveryRefs(SharedProjectQueryRouteOptions{}, GitHubProjectRouteOptions{})(response, httptest.NewRequest("GET", "/?"+query, nil))
		if response.Code != http.StatusBadRequest {
			t.Fatal("implicit GitHub branch accepted", response.Code)
		}
	}
	for _, handler := range []http.HandlerFunc{
		httpGetProjectServerDiscoveryRefs(SharedProjectQueryRouteOptions{}, GitHubProjectRouteOptions{}),
		httpGetProjectServerDiscoveryRefs(SharedProjectQueryRouteOptions{Service: &sharedQueryRouteServiceFake{}}, GitHubProjectRouteOptions{}),
		httpGetProjectMeaningDiscovery(SharedProjectMeaningRouteOptions{}),
		httpGetProjectMeaningDiscovery(SharedProjectMeaningRouteOptions{Service: &meaningRouteFixture{}}),
	} {
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project", nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Fatalf("missing projection did not fail closed: %d %s", response.Code, response.Body)
		}
	}
	for _, handler := range []http.HandlerFunc{
		httpGetProjectServerDiscoveryRefs(SharedProjectQueryRouteOptions{}, GitHubProjectRouteOptions{}),
		httpGetProjectMeaningDiscovery(SharedProjectMeaningRouteOptions{}, GitHubProjectRouteOptions{}),
	} {
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest("GET", "/?storage=github.com&project=repo@owner@project&branch=main", nil))
		if response.Code != http.StatusServiceUnavailable {
			t.Fatal("missing registered source became empty/all-active", response.Code)
		}
	}
}

func TestOrdinaryHostedDiscoveryHTTPAuthenticationIsMandatory(t *testing.T) {
	servers := &discoveryServerRouteFixture{}
	meanings := &discoveryMeaningRouteFixture{}
	for _, nilActor := range []bool{false, true} {
		setQueryActivityVerifier(t, func(w http.ResponseWriter, _ *http.Request, _ verify.RequestOptions) (facade.ContextWithUser, error) {
			if nilActor {
				return nil, nil
			}
			w.WriteHeader(http.StatusUnauthorized)
			return nil, errors.New("authentication refused")
		})
		for _, handler := range []http.HandlerFunc{httpGetProjectServerDiscoveryRefs(SharedProjectQueryRouteOptions{Service: servers}, GitHubProjectRouteOptions{}), httpGetProjectMeaningDiscovery(SharedProjectMeaningRouteOptions{Service: meanings})} {
			response := httptest.NewRecorder()
			handler(response, httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project", nil))
			if response.Code < 400 || servers.calls != 0 || meanings.calls != 0 {
				t.Fatal("anonymous request reached provider", response.Code)
			}
		}
	}
}

func TestOrdinaryHostedDiscoveryRoutesAreRegistered(t *testing.T) {
	routes := map[string]bool{}
	RegisterHttpRoutesWithOptions(func(method, path string, _ http.HandlerFunc) { routes[method+" "+path] = true }, nil, RouteOptions{})
	for _, path := range []string{"GET /v0/datatug/dbservers/discovery_refs", "GET /v0/datatug/meanings/discovery"} {
		if !routes[path] {
			t.Fatal("missing discovery route", path)
		}
	}
}

func TestHostedServerDiscoveryScopeLimitationIsExplicit(t *testing.T) {
	assetRouteAuth(t)
	service := &discoveryServerRouteFixture{}
	service.err = dto.ErrUnsupportedCapability
	response := httptest.NewRecorder()
	httpGetProjectServerDiscoveryRefs(SharedProjectQueryRouteOptions{Service: service}, GitHubProjectRouteOptions{})(response, httptest.NewRequest("GET", "/?storage=firestore&spaceID=space&project=project", nil))
	if response.Code != http.StatusNotImplemented || !strings.Contains(response.Body.String(), "server_discovery_scope_unsupported") || strings.Contains(response.Body.String(), "warehouse") || service.calls != 1 {
		t.Fatal("scope limitation became success or leaked partial identities", response.Code, response.Body)
	}
}
