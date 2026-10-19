//go:build integration

package googlecloudlogs4datatug

import (
	"context"
	"errors"
	"testing"

	logs "github.com/datatug/backend/personalcloudlogs4datatug"
)

type serviceOAuth struct{ start logs.Authorization }

func (o *serviceOAuth) AuthorizationURL(a logs.Authorization) (string, error) {
	o.start = a
	return "https://accounts.example.test/consent", nil
}
func (*serviceOAuth) Exchange(_ context.Context, e logs.Exchange) (logs.GoogleIdentity, error) {
	if e.Code != "code" || e.Verifier == "" || e.Nonce == "" {
		return logs.GoogleIdentity{}, logs.ErrInvalid
	}
	return logs.GoogleIdentity{Subject: "service-subject", Email: "person@example.test", RefreshToken: "secret"}, nil
}

type serviceVault struct{}

func (serviceVault) Seal(_ context.Context, _ logs.Grant, token string) ([]byte, error) {
	if token != "secret" {
		return nil, logs.ErrInvalid
	}
	return []byte("sealed-test-token"), nil
}

type serviceReader struct{}

func (serviceReader) Probe(context.Context, logs.Grant, logs.Connection) error { return nil }
func (serviceReader) Query(context.Context, logs.Grant, logs.Connection, logs.Query) (logs.Result, error) {
	return logs.Result{}, nil
}

func TestRealServiceBeginCompleteFinishWithFirestore(t *testing.T) {
	ctx, r1, r2, o1, _ := emulatorAdapters(t)
	oauth := &serviceOAuth{}
	service, err := logs.New(logs.Config{
		OAuthProject: "isolated-oauth", RedirectURI: "https://api.example.test/callback",
		Registry: r1, OAuth: oauth, Vault: serviceVault{}, Operations: o1, Reader: serviceReader{},
	})
	if err != nil {
		t.Fatal(err)
	}
	identity := logs.Identity{UID: "alice", Browser: true}
	start, err := service.Begin(ctx, identity)
	if err != nil || len(start.FinishKey) != 43 || len(oauth.start.State) != 43 {
		t.Fatalf("begin with real registry: %+v %v", start, err)
	}
	receipt, err := service.Complete(ctx, oauth.start.State, "code")
	if err != nil || len(receipt) != 43 {
		t.Fatalf("complete with real registry: %q %v", receipt, err)
	}
	if _, err = service.Finish(ctx, logs.Identity{UID: "bob", Browser: true}, receipt, start.FinishKey); !errors.Is(err, logs.ErrUnauthorized) {
		t.Fatalf("foreign finish: %v", err)
	}
	grant, err := service.Finish(ctx, identity, receipt, start.FinishKey)
	if err != nil || grant.State != logs.Active {
		t.Fatalf("finish with real registry: %+v %v", grant, err)
	}
	listing, err := r2.List(ctx, identity.UID)
	if err != nil || len(listing.Grants) != 1 || listing.Grants[0].ID != grant.ID {
		t.Fatalf("cross-client activation: %+v %v", listing, err)
	}
}
