package datatugext

import (
	"context"
	"net/http"
	"testing"

	"github.com/datatug/backend/const4datatug"
	"github.com/sneat-co/sneat-go-core/extension"
)

type fakeIDs struct{}

func (fakeIDs) NewID(context.Context) (string, error) { return "proj1234", nil }

// TestExtension asserts the module's identity and that it declares exactly the
// routes we expect, so a dropped or renamed route fails here rather than in
// production.
func TestExtension(t *testing.T) {
	extension.AssertExtension(t, Extension(fakeIDs{}), extension.Expected{
		ExtID:         const4datatug.ExtensionID,
		HandlersCount: 7, // Five project routes (create, register, delete, archive, plan) plus favorites list/set.
	})
	routes := make(map[string]http.HandlerFunc)
	Extension(fakeIDs{}).Register(extension.NewModuleRegistrationArgs(func(method, path string, handler http.HandlerFunc) {
		routes[method+" "+path] = handler
	}, nil))
	for _, path := range []string{"/v0/datatug/favorites/list", "/v0/datatug/favorites/set"} {
		if routes[http.MethodPost+" "+path] == nil {
			t.Fatalf("missing favorites POST route %s", path)
		}
	}
}
