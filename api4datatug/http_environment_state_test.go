package api4datatug

import (
	"context"
	"github.com/datatug/datatug-core/pkg/dto"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type environmentRouteFake struct {
	calls   int
	actor   string
	scope   dto.EnvironmentScope
	readErr error
}

func (s *environmentRouteFake) ReadEnvironmentState(_ context.Context, actor string, scope dto.EnvironmentScope) (*dto.EnvironmentState, error) {
	s.calls++
	s.actor = actor
	s.scope = scope
	if s.readErr != nil {
		return nil, s.readErr
	}
	return &dto.EnvironmentState{Contract: "environment-state/1", Scope: scope}, nil
}
func (s *environmentRouteFake) CreateEnvironment(_ context.Context, actor string, r dto.CreateEnvironmentRequest) (*dto.EnvironmentOperationResult, error) {
	s.calls++
	s.actor = actor
	s.scope = r.Scope
	return &dto.EnvironmentOperationResult{OperationID: r.OperationID}, nil
}
func (s *environmentRouteFake) SaveEnvironmentOrder(_ context.Context, actor string, r dto.SaveEnvironmentOrderRequest) (*dto.EnvironmentOperationResult, error) {
	s.calls++
	s.actor = actor
	s.scope = r.Scope
	return &dto.EnvironmentOperationResult{OperationID: r.OperationID}, nil
}
func (s *environmentRouteFake) EnvironmentOperationStatus(_ context.Context, actor string, r dto.EnvironmentOperationStatusRequest) (*dto.EnvironmentOperationResult, error) {
	s.calls++
	s.actor = actor
	s.scope = r.Scope
	return &dto.EnvironmentOperationResult{OperationID: r.OperationID}, nil
}
func TestEnvironmentHTTPStrictScopeAndVerifiedActor(t *testing.T) {
	verifySharedQueryActor(t)
	service := &environmentRouteFake{}
	options := EnvironmentRouteOptions{Service: service}
	for _, target := range []string{"/?storage=firestore&project=p&spaceID=s&branch=b&projectApi=https%3A%2F%2Fa.test", "/?storage=firestore&storage=github.com&project=p", "/?storage=firestore&project=p&unknown=1"} {
		w := httptest.NewRecorder()
		before := service.calls
		httpGetEnvironmentState(options)(w, httptest.NewRequest(http.MethodGet, target, nil))
		if strings.Contains(target, "unknown") || strings.Contains(target, "storage=firestore&storage") {
			if w.Code != 400 || service.calls != before {
				t.Fatalf("ambiguous scope accepted %s: %d", target, w.Code)
			}
		} else if w.Code != 200 || service.actor != "verified-actor" || service.scope.Branch == nil || service.scope.ProjectAPI == nil {
			t.Fatalf("qualifiers lost %+v %d", service, w.Code)
		}
	}
	valid := `{"scope":{"storeId":"firestore","projectId":"p","spaceID":"s","authorityId":"cloud"},"ifRevision":"r","operationId":"id","name":"QA"}`
	for _, body := range []string{valid, strings.Replace(valid, `"name":"QA"`, `"name":"QA","name":"DEV"`, 1), strings.Replace(valid, `"name":"QA"`, `"name":"QA","actorID":"spoof"`, 1), strings.Replace(valid, `"name":"QA"`, `"name":"\uD800"`, 1)} {
		w := httptest.NewRecorder()
		before := service.calls
		httpPostEnvironmentCreate(options)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
		if body == valid {
			if w.Code != 200 || service.actor != "verified-actor" {
				t.Fatal("verified actor lost")
			}
		} else if w.Code != 400 || service.calls != before {
			t.Fatalf("invalid JSON accepted: %d %s", w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	httpPostEnvironmentCreate(options)(w, httptest.NewRequest(http.MethodPost, "/?spaceID=other", strings.NewReader(valid)))
	if w.Code != 400 {
		t.Fatal("mixed query/body scope accepted")
	}
}
