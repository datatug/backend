package api4datatug_test

import (
	"context"
	"encoding/json"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/julienschmidt/httprouter"
)

// This closed unit verifier deliberately separates family admission from the
// REAL service's membership, role, grant ownership and revision checks.
type aliasHTTPIdentity struct{ at time.Time }

func (v aliasHTTPIdentity) VerifyAccessActor(_ context.Context, b string, native bool) (facade4datatug.AccessActor, error) {
	a := facade4datatug.AccessActor{Subject: dataaccess.Subject{Realm: "controlled-unit", Kind: dataaccess.User}, ValidUntil: v.at.Add(time.Hour)}
	switch b {
	case "native-owner", "native-outsider", "native-expired":
		if !native {
			return a, facade4datatug.ErrAccessControlDenied
		}
		a.Subject.ID = testsupport4datatug.OwnerUID
		if b == "native-outsider" {
			a.Subject.ID = "not-a-member"
		}
		a.CredentialFamily = facade4datatug.AccessCredentialFirebase
		until := v.at.Add(5 * time.Minute)
		if b == "native-expired" {
			return a, facade4datatug.ErrAccessControlDenied
		}
		a.Decision = &facade4datatug.AccessDecisionProof{AuthTime: v.at, ValidUntil: until, BindingID: "fixture-pin", BindingRevision: 1}
	case "product-owner", "product-member":
		if native {
			return a, facade4datatug.ErrAccessControlDenied
		}
		a.Subject.ID = testsupport4datatug.OwnerUID
		if b == "product-member" {
			a.Subject.ID = testsupport4datatug.MemberUID
		}
		a.CredentialFamily = facade4datatug.AccessCredentialProductDelegation
		a.ClientID = "datatug-cli"
	default:
		return a, facade4datatug.ErrAccessControlDenied
	}
	return a, nil
}

func TestAccessDecisionAliasesKeepDomainAuthority(t *testing.T) {
	f := testsupport4datatug.NewProtectedProject(t)
	f.LinkMemberAsViewer(t)
	f.SetControlledConnection(t, "controlled", dataaccess.Fingerprint{Engine: "sqlite", Database: "controlled", EngineIdentity: "fixture"})
	if err := f.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, dbo4spaceus.NewSpaceEntry(testsupport4datatug.SpaceID).Key, []update.Update{update.ByFieldName("dataAccessDecisions", contract4spaceus.DataAccessDecisionState{Enabled: true, Revision: 1}), update.ByFieldName("lifecycleEpoch", "11111111111111111111111111111111")})
	}); err != nil {
		t.Fatal(err)
	}
	service, err := facade4datatug.NewAccessControlService(facade4datatug.AccessControlOptions{SpaceDecisions: facade4spaceus.NewDataAccessDecisionStore(), Project: f.Service, IDs: &accessHTTPIDs{}, Connections: accessHTTPConnections{}, Realm: "controlled-unit", MaxReadSeconds: 60, DecisionsEnabled: true, OwnerBootstrapEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	router := httprouter.New()
	api4datatug.RegisterHttpRoutesWithOptions(router.HandlerFunc, &accessHTTPIDs{}, api4datatug.RouteOptions{AccessControl: api4datatug.AccessControlRouteOptions{Service: service, Verifier: aliasHTTPIdentity{time.Now().UTC()}}})
	call := func(method, path, bearer string, body, out any, want int) {
		t.Helper()
		var encoded []byte
		if body != nil {
			encoded, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, path, strings.NewReader(string(encoded)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("route result: status=%d want=%d", w.Code, want)
		}
		if out != nil && json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatal("invalid service response")
		}
	}
	scope := facade4datatug.AccessConnectionScope{AccessProjectScope: facade4datatug.AccessProjectScope{SpaceID: testsupport4datatug.SpaceID, ProjectID: f.ProjectID}, ConnectionID: "controlled"}
	query := "?spaceID=" + scope.SpaceID + "&projectId=" + scope.ProjectID + "&connectionId=controlled"
	var view facade4datatug.AccessProtectionView
	call("GET", "/v0/datatug/access/protection"+query, "product-owner", nil, &view, 200)
	if view.CanConfigure || view.CanApprove {
		t.Fatal("product owner gained native capability")
	}
	call("GET", "/v0/datatug/access/decision/protection"+query, "native-owner", nil, &view, 200)
	if !view.CanConfigure {
		t.Fatal("native owner capability inaccessible")
	}
	for _, b := range []string{"native-outsider", "native-expired", "product-owner"} {
		call("GET", "/v0/datatug/access/decision/protection"+query, b, nil, nil, 403)
	}
	command := facade4datatug.AccessProtectionCommand{AccessConnectionScope: scope, ReadPosture: dataaccess.ReadNone, MaxReadSeconds: 60, Delegations: []models4datatug.AccessDelegation{{RoleID: "owner", Permissions: []dataaccess.Permission{dataaccess.DataRead}, MaxReadSeconds: 60}}}
	call("POST", "/v0/datatug/access/protection", "native-owner", command, &view, 200)
	request := facade4datatug.AccessRequestCommand{AccessProjectScope: scope.AccessProjectScope, Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: dataaccess.GrantScope{Connection: view.Connection.ID, Requires: []string{}}, Reason: "inspect", ExpiresAt: time.Now().Add(45 * time.Second)}}
	var grant facade4datatug.AccessGrantView
	call("POST", "/v0/datatug/access/requests", "product-member", request, &grant, 200)
	var list facade4datatug.AccessGrantList
	call("GET", "/v0/datatug/access/requests"+query, "product-owner", nil, &list, 200)
	if len(list.Grants) != 0 {
		t.Fatal("product owner read another subject's requests")
	}
	call("GET", "/v0/datatug/access/decision/requests"+query, "native-owner", nil, &list, 200)
	if len(list.Grants) != 1 || !list.Grants[0].CanApprove {
		t.Fatal("native reviewer list lost delegated authority")
	}
	call("GET", "/v0/datatug/access/decision/requests"+query, "native-outsider", nil, nil, 403)
	decision := facade4datatug.AccessDecisionCommand{AccessProjectScope: scope.AccessProjectScope, ExpectedRevision: grant.Grant.Revision}
	path := "/v0/datatug/access/grants/" + grant.Grant.ID
	call("POST", path+"/approve", "native-owner", decision, &grant, 200)
	decision.ExpectedRevision = grant.Grant.Revision
	call("POST", path+"/revoke", "product-owner", decision, nil, 403)
	nativeRevoke := "/v0/datatug/access/decision/grants/" + grant.Grant.ID + "/revoke"
	call("POST", nativeRevoke, "product-owner", decision, nil, 403)
	call("POST", nativeRevoke, "native-outsider", decision, nil, 403)
	call("POST", nativeRevoke, "native-expired", decision, nil, 403)
	invalidExpiry := decision
	expires := time.Now().Add(30 * time.Second)
	invalidExpiry.ExpiresAt = &expires
	call("POST", nativeRevoke, "native-owner", invalidExpiry, nil, 400)
	stale := decision
	stale.ExpectedRevision--
	call("POST", nativeRevoke, "native-owner", stale, nil, 409)
	call("POST", nativeRevoke, "native-owner", decision, &grant, 200)
	if grant.Grant.State != dataaccess.Revoked {
		t.Fatal("native owner revoke did not reach existing transition")
	}
	request.Request.PriorGrant = grant.Grant.ID
	call("POST", "/v0/datatug/access/requests", "product-member", request, &grant, 200)
	decision.ExpectedRevision = grant.Grant.Revision
	call("POST", "/v0/datatug/access/grants/"+grant.Grant.ID+"/revoke", "product-member", decision, &grant, 200)
	if grant.Grant.State != dataaccess.Withdrawn {
		t.Fatal("normal product self-withdrawal regressed")
	}
	request.Request.PriorGrant = grant.Grant.ID
	call("POST", "/v0/datatug/access/requests", "product-member", request, &grant, 200)
	decision.ExpectedRevision = grant.Grant.Revision
	path = "/v0/datatug/access/grants/" + grant.Grant.ID
	call("POST", path+"/approve", "native-owner", decision, &grant, 200)
	decision.ExpectedRevision = grant.Grant.Revision
	call("POST", path+"/revoke", "product-member", decision, &grant, 200)
	if grant.Grant.State != dataaccess.Revoked {
		t.Fatal("normal product self-revocation regressed")
	}
}
