package models4datatug

import (
	"github.com/datatug/datatug-core/pkg/dataaccess"
	"testing"
	"time"
)

func TestAccessControlKeysArePrivateSpaceBoundedAndUnambiguous(t *testing.T) {
	first := AccessProtectionID("a-b", "c")
	if first == AccessProtectionID("a", "b-c") || first != AccessProtectionID("a-b", "c") {
		t.Fatal("ambiguous or unstable binding")
	}
	protection, _ := NewAccessProtectionRecord("space", first)
	grant, _ := NewAccessGrantRecord("space", "grant")
	event, _ := NewAccessEventRecord("space", "event")
	for i, item := range []struct{ got, want string }{
		{protection.Key().String(), "spaces/space/ext/datatug/accessProtections/" + first},
		{grant.Key().String(), "spaces/space/ext/datatug/accessGrants/grant"},
		{event.Key().String(), "spaces/space/ext/datatug/accessEvents/event"},
	} {
		if item.got != item.want {
			t.Fatalf("key%d=%s want%s", i, item.got, item.want)
		}
	}
	if AccessGrantsCollection("space").Parent().String() != "spaces/space/ext/datatug" {
		t.Fatal("wrong parent")
	}
}

func TestAccessControlStoragePreservesStrictGrantAndCopiesCorePolicy(t *testing.T) {
	policy := AccessProtectionData{ID: "connection", MaxDuration: map[string]int{"data.read": 15}, Revision: 1, ReadOnly: true}
	core := policy.CoreProtection()
	core.MaxDuration[dataaccess.DataRead] = 100
	if policy.MaxDuration["data.read"] != 15 || core.ID != policy.ID {
		t.Fatal("core policy aliases private storage")
	}
	subject := dataaccess.Subject{Realm: "realm", Kind: dataaccess.User, ID: "uid"}
	g := AccessGrant{Grant: dataaccess.Grant{ID: "grant", Subject: subject, RequestedBy: subject, Permissions: []dataaccess.Permission{dataaccess.DataRead},
		Scope: dataaccess.GrantScope{Connection: "connection", Requires: []string{}}, Reason: "inspect", ExpiresAt: time.Now().UTC().Add(time.Minute), State: dataaccess.Requested, Revision: 1}}
	if err := g.EncodeGrant(); err != nil {
		t.Fatal(err)
	}
	g.Grant = dataaccess.Grant{}
	if err := g.DecodeGrant(); err != nil || g.Grant.Scope.Requires == nil {
		t.Fatalf("required empty array lost: %+v %v", g, err)
	}
	for _, payload := range []string{`{}`, `{"scope":{"requires":null}}`, `{"notBefore":null}`} {
		g.GrantJSON = payload
		if err := g.DecodeGrant(); err == nil {
			t.Fatal("malformed grant accepted")
		}
	}
	g.Grant.ExpiresAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := g.EncodeGrant(); err == nil {
		t.Fatal("unencodable grant accepted")
	}
}

func TestAccessAgentRecordLivesUnderTheDataTugSpaceExtension(t *testing.T) {
	r, value := NewAccessAgentRecord("space-1", "agent-1")
	if value == nil || r.Key().String() != "spaces/space-1/ext/datatug/accessAgents/agent-1" {
		t.Fatalf("agent key %s", r.Key())
	}
	collection := AccessAgentsCollection("space-1")
	if collection.Name() != "accessAgents" || collection.Parent().String() != "spaces/space-1/ext/datatug" {
		t.Fatalf("agent collection %s/%s", collection.Parent(), collection.Name())
	}
}

func TestAccessAgentSessionRecordLivesUnderTheDataTugSpaceExtension(t *testing.T) {
	r, value := NewAccessAgentSessionRecord("space-1", "as-1")
	if value == nil || r.Key().String() != "spaces/space-1/ext/datatug/accessAgentSessions/as-1" {
		t.Fatalf("session key %s", r.Key())
	}
	collection := AccessAgentSessionsCollection("space-1")
	if collection.Name() != "accessAgentSessions" || collection.Parent().String() != "spaces/space-1/ext/datatug" {
		t.Fatalf("session collection %s/%s", collection.Parent(), collection.Name())
	}
}
