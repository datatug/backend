package api4datatug

import (
	"context"
	m "github.com/datatug/backend/models4datatug"
	"testing"
)

type postmortemWatchRouteRecorder struct {
	*workRouteRecorder
	environment string
}

func (s *postmortemWatchRouteRecorder) WatchArtifactLinks(_ context.Context, actor, space, project, environment, id string) (m.WorkArtifactLinks, error) {
	s.capture(actor, space, project, id)
	s.environment = environment
	return m.WorkArtifactLinks{Items: []m.WorkItem{}, Links: []m.WorkLink{}}, s.err
}
func TestPostmortemWorkHTTPWatchReferencesKeepEnvironmentAuthority(t *testing.T) {
	verifySharedQueryActor(t)
	plain := &workRouteRecorder{}
	path := "/?spaceID=s&projectID=p&kind=watch&environment=uat&id=watch"
	if w := workRouteRequest(plain, "artifact-links", path, ""); w.Code != 503 || plain.calls != 0 {
		t.Fatalf("missing Watch port admitted read status=%d calls=%d", w.Code, plain.calls)
	}
	scoped := &postmortemWatchRouteRecorder{workRouteRecorder: &workRouteRecorder{}}
	if w := workRouteRequest(scoped, "artifact-links", path, ""); w.Code != 200 || scoped.calls != 1 || scoped.actor != "verified-actor" || scoped.environment != "uat" || scoped.id != "watch" {
		t.Fatalf("Watch scope changed status=%d actor=%s env=%s id=%s", w.Code, scoped.actor, scoped.environment, scoped.id)
	}
	if w := workRouteRequest(plain, "artifact-links", "/?spaceID=s&projectID=p&kind=query&environment=uat&id=query", ""); w.Code != 400 || plain.calls != 0 {
		t.Fatalf("non-Watch environment admitted status=%d calls=%d", w.Code, plain.calls)
	}
}
