package api4datatug

import (
	"context"
	"net/http"
	"testing"

	"github.com/datatug/backend/facade4datatug"
	"github.com/stretchr/testify/require"
)

func (s *accessRouteRecorder) ReadAccessDecisionActivation(ctx context.Context, a facade4datatug.AccessActor, space string) (facade4datatug.AccessDecisionActivationView, error) {
	return facade4datatug.AccessDecisionActivationView{}, s.called(ctx, a, "activation-read", space)
}
func (s *accessRouteRecorder) SetAccessDecisionActivation(ctx context.Context, a facade4datatug.AccessActor, c facade4datatug.AccessDecisionActivationCommand) (facade4datatug.AccessDecisionActivationView, error) {
	return facade4datatug.AccessDecisionActivationView{}, s.called(ctx, a, "activation-set", c)
}

func TestAccessActivationHTTPStrictNativeRoutes(t *testing.T) {
	for _, read := range []bool{true, false} {
		service := new(accessRouteRecorder)
		options := accessRouteTestOptions(service)
		options.Activation = service
		action, body, path := "decision-activation-set", `{"spaceID":"space","enabled":false,"expectedRevision":2}`, "/v0/datatug/access/decision/activation"
		if read {
			action, body, path = "decision-activation-read", "", path+"?spaceID=space"
		}
		w := accessTestHTTP(t, options, action, path, body, func(r *http.Request) {
			if read {
				r.Method = http.MethodGet
			}
		})
		require.Equal(t, 200, w.Code)
		require.Equal(t, 1, service.calls)
		require.NotNil(t, service.actor.Decision)
		require.Equal(t, service.actor.Decision.ValidUntil, service.deadline)
		if read {
			require.Equal(t, "space", service.command)
		} else {
			require.Equal(t, facade4datatug.AccessDecisionActivationCommand{SpaceID: "space", ExpectedRevision: 2}, service.command)
		}
	}
	for _, test := range []struct {
		action, path, body string
		mutate             func(*http.Request)
	}{
		{"decision-activation-read", "/?spaceID=space&extra=x", "", nil},
		{"decision-activation-read", "/?spaceID=space&spaceID=other", "", nil},
		{"decision-activation-read", "/?spaceID=space", "body", nil},
		{"decision-activation-read", "/?spaceID=space", "", func(r *http.Request) { r.TransferEncoding = []string{"chunked"} }},
		{"decision-activation-set", "/", `{"spaceID":"space","expectedRevision":1}`, nil},
		{"decision-activation-set", "/", `{"spaceID":"space","enabled":true}`, nil},
		{"decision-activation-set", "/", `{"spaceID":"space","enabled":true,"expectedRevision":1,"operator":"uid"}`, nil},
		{"decision-activation-set", "/?spaceID=space", `{}`, nil},
	} {
		service := new(accessRouteRecorder)
		options := accessRouteTestOptions(service)
		options.Activation = service
		w := accessTestHTTP(t, options, test.action, test.path, test.body, test.mutate)
		require.Equal(t, 400, w.Code)
		require.Zero(t, service.calls)
	}
	service := new(accessRouteRecorder)
	options := accessRouteTestOptions(service)
	w := accessTestHTTP(t, options, "decision-activation-read", "/?spaceID=space", "", nil)
	require.Equal(t, 503, w.Code)
	options.Activation = service
	w = accessTestHTTP(t, options, "decision-activation-set", "/", `{}`, func(r *http.Request) { r.URL.RawPath = "/encoded" })
	require.Equal(t, 400, w.Code)
}
