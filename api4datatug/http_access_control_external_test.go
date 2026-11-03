package api4datatug_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/dal-go/dalgo/dal"
	"github.com/dal-go/record/update"
	"github.com/datatug/backend/api4datatug"
	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/models4datatug"
	"github.com/datatug/backend/testsupport4datatug"
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"github.com/julienschmidt/httprouter"
	"github.com/sneat-co/sneat-core-modules/spaceus/contract4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/dbo4spaceus"
	"github.com/sneat-co/sneat-core-modules/spaceus/facade4spaceus"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type accessHTTPIDs struct{ next atomic.Int64 }

func (p *accessHTTPIDs) NewID(context.Context) (string, error) {
	return fmt.Sprintf("access-%d", p.next.Add(1)), nil
}

// These are unit-test identity ports. The separate host conformance/E2E lane
// must verify real SDK credentials; these tokens establish no auth assurance.
type accessHTTPIdentity struct{ at time.Time }

func (p accessHTTPIdentity) VerifyAccessActor(_ context.Context, bearer string, decision bool) (facade4datatug.AccessActor, error) {
	actor := facade4datatug.AccessActor{Subject: dataaccess.Subject{Realm: "controlled-unit", Kind: dataaccess.User}, ValidUntil: p.at.Add(time.Hour)}
	switch bearer {
	case "owner":
		actor.Subject.ID = testsupport4datatug.OwnerUID
		actor.CredentialFamily = facade4datatug.AccessCredentialFirebase
		actor.Decision = &facade4datatug.AccessDecisionProof{AuthTime: p.at, ValidUntil: p.at.Add(5 * time.Minute), BindingID: "unit-predelegation-pin", BindingRevision: 1}
	case "sam":
		actor.Subject.ID = testsupport4datatug.MemberUID
		actor.CredentialFamily = facade4datatug.AccessCredentialProductDelegation
		actor.ClientID = "datatug-cli"
	default:
		return facade4datatug.AccessActor{}, facade4datatug.ErrAccessControlDenied
	}
	if decision && actor.Decision == nil {
		return facade4datatug.AccessActor{}, facade4datatug.ErrAccessControlDenied
	}
	return actor, nil
}

// This unit-only binding reads fixture metadata. The host's actual-source
// adapter must instead check trusted catalog configuration and real identity.
type accessHTTPConnections struct{}

func (accessHTTPConnections) ResolveAccessConnection(ctx context.Context, tx dal.ReadTransaction, project models4datatug.SharedProjectRef, id string) (dataaccess.ConnectionRef, error) {
	r, value := models4datatug.NewSharedLinkedProjectRecord(project.SpaceID, project.ProjectID)
	if err := tx.Get(ctx, r); err != nil {
		return dataaccess.ConnectionRef{}, err
	}
	var entry struct {
		ID          string                 `json:"id"`
		Fingerprint dataaccess.Fingerprint `json:"accessFingerprint"`
	}
	if json.Unmarshal([]byte(value.Connections[id]), &entry) != nil || entry.ID != id {
		return dataaccess.ConnectionRef{}, facade4datatug.ErrAccessControlDenied
	}
	return dataaccess.ConnectionRef{Space: project.SpaceID, ID: models4datatug.AccessProtectionID(project.ProjectID, id), Fingerprint: entry.Fingerprint}, nil
}

func TestAccessControlHTTPDomainJourney(t *testing.T) {
	fixture := testsupport4datatug.NewProtectedProject(t)
	fixture.LinkMemberAsViewer(t)
	fixture.SetControlledConnection(t, "controlled", dataaccess.Fingerprint{Engine: "sqlite", Database: "controlled-data", EngineIdentity: "controlled-unit-database"})
	if err := fixture.DB.RunReadwriteTransaction(context.Background(), func(ctx context.Context, tx dal.ReadwriteTransaction) error {
		return tx.Update(ctx, dbo4spaceus.NewSpaceEntry(testsupport4datatug.SpaceID).Key, []update.Update{update.ByFieldName("dataAccessDecisions", contract4spaceus.DataAccessDecisionState{Enabled: true, Revision: 1}), update.ByFieldName("lifecycleEpoch", "11111111111111111111111111111111")})
	}); err != nil {
		t.Fatal(err)
	}
	service, err := facade4datatug.NewAccessControlService(facade4datatug.AccessControlOptions{SpaceDecisions: facade4spaceus.NewDataAccessDecisionStore(), Project: fixture.Service, IDs: &accessHTTPIDs{}, Connections: accessHTTPConnections{}, Realm: "controlled-unit", MaxReadSeconds: 60, DecisionsEnabled: true, OwnerBootstrapEnabled: true})
	if err != nil {
		t.Fatal(err)
	}
	router := httprouter.New()
	api4datatug.RegisterHttpRoutesWithOptions(router.HandlerFunc, &accessHTTPIDs{}, api4datatug.RouteOptions{AccessControl: api4datatug.AccessControlRouteOptions{Service: service, Verifier: accessHTTPIdentity{at: time.Now().UTC()}}})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	call := func(method, path, token string, body any, result any, want int) {
		t.Helper()
		var encoded string
		if body != nil {
			data, e := json.Marshal(body)
			if e != nil {
				t.Fatal(e)
			}
			encoded = string(data)
		}
		r, e := http.NewRequest(method, server.URL+path, strings.NewReader(encoded))
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		response, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode != want {
			var raw any
			_ = json.NewDecoder(response.Body).Decode(&raw)
			t.Fatalf("%s %s: %d %+v", method, path, response.StatusCode, raw)
		}
		if result != nil {
			if e = json.NewDecoder(response.Body).Decode(result); e != nil {
				t.Fatal(e)
			}
		}
	}
	scope := facade4datatug.AccessProjectScope{SpaceID: testsupport4datatug.SpaceID, ProjectID: fixture.ProjectID}
	connectionScope := facade4datatug.AccessConnectionScope{AccessProjectScope: scope, ConnectionID: "controlled"}
	query := "?spaceID=" + scope.SpaceID + "&projectId=" + scope.ProjectID + "&connectionId=controlled"
	var protection facade4datatug.AccessProtectionView
	call("GET", "/v0/datatug/access/protection"+query, "owner", nil, &protection, 200)
	if !protection.CanConfigure || protection.Protection.Revision != 0 {
		t.Fatal("missing owner bootstrap view")
	}
	command := facade4datatug.AccessProtectionCommand{AccessConnectionScope: connectionScope, ReadPosture: dataaccess.ReadNone, MaxReadSeconds: 60, Delegations: []models4datatug.AccessDelegation{{RoleID: "owner", Permissions: []dataaccess.Permission{dataaccess.DataRead}, MaxReadSeconds: 60}}}
	call("POST", "/v0/datatug/access/protection", "sam", command, nil, 403)
	call("POST", "/v0/datatug/access/protection", "owner", command, &protection, 200)
	var resolution dataaccess.Resolution
	call("POST", "/v0/datatug/access/resolve", "sam", connectionScope, &resolution, 200)
	if len(resolution.Grants) != 0 || resolution.Protection.ReadPosture != dataaccess.ReadNone {
		t.Fatal("read opened before approval")
	}
	request := facade4datatug.AccessRequestCommand{AccessProjectScope: scope, Request: dataaccess.AccessRequest{Permissions: []dataaccess.Permission{dataaccess.DataRead}, Scope: dataaccess.GrantScope{Connection: protection.Connection.ID, Requires: []string{}}, Reason: "Inspect controlled data", ExpiresAt: time.Now().UTC().Add(45 * time.Second)}}
	var grant facade4datatug.AccessGrantView
	call("POST", "/v0/datatug/access/requests", "sam", request, &grant, 200)
	decision := facade4datatug.AccessDecisionCommand{AccessProjectScope: scope, ExpectedRevision: grant.Grant.Revision, Note: "Please add a concrete reason"}
	call("POST", "/v0/datatug/access/grants/"+grant.Grant.ID+"/approve", "sam", decision, nil, 403)
	call("POST", "/v0/datatug/access/grants/"+grant.Grant.ID+"/refuse", "owner", decision, &grant, 200)
	request.Request.PriorGrant = grant.Grant.ID
	call("POST", "/v0/datatug/access/requests", "sam", request, &grant, 200)
	decision.ExpectedRevision = grant.Grant.Revision
	call("POST", "/v0/datatug/access/grants/"+grant.Grant.ID+"/approve", "owner", decision, &grant, 200)
	call("POST", "/v0/datatug/access/resolve", "sam", connectionScope, &resolution, 200)
	if len(resolution.Grants) != 1 {
		t.Fatal("approved grant not resolved")
	}
	decision.ExpectedRevision = grant.Grant.Revision
	call("POST", "/v0/datatug/access/grants/"+grant.Grant.ID+"/revoke", "sam", decision, &grant, 200)
	call("POST", "/v0/datatug/access/resolve", "sam", connectionScope, &resolution, 200)
	if len(resolution.Grants) != 0 {
		t.Fatal("revoked grant remained active")
	}
	request.Request.PriorGrant = grant.Grant.ID
	request.Request.ExpiresAt = time.Now().UTC().Add(time.Second)
	call("POST", "/v0/datatug/access/requests", "sam", request, &grant, 200)
	decision.ExpectedRevision = grant.Grant.Revision
	call("POST", "/v0/datatug/access/grants/"+grant.Grant.ID+"/approve", "owner", decision, &grant, 200)
	timer := time.NewTimer(time.Until(grant.Grant.ExpiresAt) + 20*time.Millisecond)
	defer timer.Stop()
	<-timer.C
	call("POST", "/v0/datatug/access/resolve", "sam", connectionScope, &resolution, 200)
	if len(resolution.Grants) != 0 {
		t.Fatal("wall-clock expiry did not close grant")
	}
	var listed facade4datatug.AccessGrantList
	call("GET", "/v0/datatug/access/requests"+query, "sam", nil, &listed, 200)
	if len(listed.Grants) != 3 {
		t.Fatalf("request history=%d", len(listed.Grants))
	}
}
