package models4datatug

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEnvironmentOperationUsesServerPrivateDomain(t *testing.T) {
	a, _ := NewEnvironmentOperationRecord("actor", "operation")
	b, _ := NewEnvironmentOperationRecord("actor", "operation")
	c, _ := NewEnvironmentOperationRecord("other", "operation")
	d, _ := NewEnvironmentOperationRecord("actor", "other")
	q, _ := NewGitHubQueryOperationRecord("actor", "operation")
	if !strings.HasPrefix(a.Key().String(), "ext/datatug/githubQueryOperations/") {
		t.Fatalf("public receipt key: %s", a.Key())
	}
	if a.Key().String() != b.Key().String() || a.Key().String() == c.Key().String() || a.Key().String() == d.Key().String() || a.Key().String() == q.Key().String() {
		t.Fatal("receipt hash domains collide")
	}
}

func TestEnvironmentEvidenceCannotValidateAsQueryOperation(t *testing.T) {
	// Even a wrongly addressed decode lacks the mandatory query request and locator.
	raw, err := json.Marshal(EnvironmentOperation{Version: 1, ActorID: "actor"})
	if err != nil {
		t.Fatal(err)
	}
	var query GitHubQueryOperation
	if err = json.Unmarshal(raw, &query); err != nil {
		t.Fatal(err)
	}
	if query.Validate() == nil {
		t.Fatal("environment evidence accepted as query intent")
	}
}
