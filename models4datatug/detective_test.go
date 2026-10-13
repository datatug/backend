package models4datatug

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDetectivePrivateKeysBindSpaceProjectActorAndOperation(t *testing.T) {
	space, project, actor, operation := "space-a", "project-a", "actor-a", "operation-a"
	base := NewDetectiveDocumentKey(space, project, DetectiveChecksCollection, "check-a").String()
	for _, changed := range []string{
		NewDetectiveDocumentKey("space-b", project, DetectiveChecksCollection, "check-a").String(),
		NewDetectiveDocumentKey(space, "project-b", DetectiveChecksCollection, "check-a").String(),
		NewDetectiveDocumentKey(space, project, DetectiveCasesCollection, "check-a").String(),
	} {
		if changed == base {
			t.Fatal("private record escaped or collided across scope")
		}
	}
	receipt, _ := NewDetectiveReceiptRecord(space, project, actor, operation)
	for _, pair := range []struct{ actor, operation string }{{"actor-b", operation}, {actor, "operation-b"}} {
		foreign, _ := NewDetectiveReceiptRecord(space, project, pair.actor, pair.operation)
		if foreign.Key().String() == receipt.Key().String() {
			t.Fatal("actors or operations share an idempotency receipt")
		}
	}
	query, _ := NewDetectiveQueryAcceptanceRecord(space, project, actor, operation)
	run, _ := NewDetectiveRunAcceptanceRecord(space, project, actor, operation)
	demo, _ := NewDetectiveDemoCreateReceiptRecord(space, project, actor, operation)
	if query.Key().String() == run.Key().String() || run.Key().String() == receipt.Key().String() || demo.Key().String() == receipt.Key().String() {
		t.Fatal("unrelated private operation kinds share a key")
	}
	if strings.Contains(receipt.Key().String(), actor) || strings.Contains(receipt.Key().String(), operation) {
		t.Fatal("private receipt key exposed actor or operation")
	}
	if r, _ := NewDetectiveDemoAdmissionRecord(space, project); r.Key().String() == demo.Key().String() {
		t.Fatal("demo admission and create receipt share a key")
	}
	if r, _ := NewDetectiveAuditRecord(space, project, "event-a"); r.Key().String() == base {
		t.Fatal("audit and definition share a key")
	}
	if r, _ := NewDetectiveDocumentRecord(space, project, DetectiveValidatorsCollection, "validator-a"); r.Key().String() == base {
		t.Fatal("definition kinds share a key")
	}
}

func TestDetectiveReceiptReplayBindsFullRequest(t *testing.T) {
	digest, err := DetectiveRequestDigest("space-a", "project-a", "actor-a", "save-check", map[string]string{"title": "Check A"})
	if err != nil || len(digest) != 64 {
		t.Fatalf("canonical request digest: %s %v", digest, err)
	}
	for _, changed := range []struct {
		space, project, actor, action, title string
	}{
		{"space-b", "project-a", "actor-a", "save-check", "Check A"},
		{"space-a", "project-b", "actor-a", "save-check", "Check A"},
		{"space-a", "project-a", "actor-b", "save-check", "Check A"},
		{"space-a", "project-a", "actor-a", "save-validator", "Check A"},
		{"space-a", "project-a", "actor-a", "save-check", "Check B"},
	} {
		other, err := DetectiveRequestDigest(changed.space, changed.project, changed.actor, changed.action, map[string]string{"title": changed.title})
		if err != nil || other == digest {
			t.Fatalf("request scope or payload was not bound: %+v %v", changed, err)
		}
	}
	receipt := DetectiveReceipt{Version: 1, SpaceID: "space-a", ProjectID: "project-a", ActorID: "actor-a", OperationID: "operation-a", Action: "save-check", RequestDigest: digest, CreatedAt: time.Now().UTC()}
	if !receipt.MatchesReplay("space-a", "project-a", "actor-a", "operation-a", "save-check", digest) {
		t.Fatal("exact replay was rejected")
	}
	for _, changed := range []struct{ space, project, actor, operation, action, digest string }{
		{"space-b", "project-a", "actor-a", "operation-a", "save-check", digest},
		{"space-a", "project-b", "actor-a", "operation-a", "save-check", digest},
		{"space-a", "project-a", "actor-b", "operation-a", "save-check", digest},
		{"space-a", "project-a", "actor-a", "operation-b", "save-check", digest},
		{"space-a", "project-a", "actor-a", "operation-a", "save-validator", digest},
		{"space-a", "project-a", "actor-a", "operation-a", "save-check", "changed"},
	} {
		if receipt.MatchesReplay(changed.space, changed.project, changed.actor, changed.operation, changed.action, changed.digest) {
			t.Fatalf("cross-boundary replay accepted: %+v", changed)
		}
	}
}

func TestDetectiveDocumentRejectsCorruptOrForeignRecord(t *testing.T) {
	valid := DetectiveDocument{Version: 1, SpaceID: "space-a", ProjectID: "project-a", Kind: DetectiveChecksCollection, ID: "check-a", Revision: 1, Payload: json.RawMessage(`{"id":"check-a"}`), UpdatedAt: time.Now().UTC()}
	if err := valid.Validate("space-a", "project-a", DetectiveChecksCollection, "check-a"); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*DetectiveDocument){
		func(v *DetectiveDocument) { v.SpaceID = "other" },
		func(v *DetectiveDocument) { v.ProjectID = "other" },
		func(v *DetectiveDocument) { v.Kind = DetectiveCasesCollection },
		func(v *DetectiveDocument) { v.ID = "other" },
		func(v *DetectiveDocument) { v.Revision = 0 },
		func(v *DetectiveDocument) { v.Payload = []byte("not-json") },
		func(v *DetectiveDocument) { v.Payload = make([]byte, MaxDetectiveRecordBytes+1) },
		func(v *DetectiveDocument) { v.UpdatedAt = time.Time{} },
	} {
		changed := valid
		mutate(&changed)
		if changed.Validate("space-a", "project-a", DetectiveChecksCollection, "check-a") == nil {
			t.Fatalf("foreign or corrupt record accepted: %+v", changed)
		}
	}
}

func TestDetectiveSnapshotDocumentRequiresPhysicalExpiryOnlyForSnapshotCollection(t *testing.T) {
	now := time.Now().UTC()
	snapshot := DetectiveDocument{Version: 1, SpaceID: "space-a", ProjectID: "project-a", Kind: DetectiveQuerySnapshotsCollection, ID: "query-1", Revision: 1, Payload: json.RawMessage(`{"queryID":"example"}`), UpdatedAt: now, ExpiresAt: now.Add(30 * time.Minute)}
	if err := snapshot.Validate("space-a", "project-a", DetectiveQuerySnapshotsCollection, "query-1"); err != nil {
		t.Fatalf("bounded snapshot rejected: %v", err)
	}
	for name, changed := range map[string]DetectiveDocument{
		"missing expiry":   func() DetectiveDocument { v := snapshot; v.ExpiresAt = time.Time{}; return v }(),
		"expired at write": func() DetectiveDocument { v := snapshot; v.ExpiresAt = now; return v }(),
		"non UTC expiry": func() DetectiveDocument {
			v := snapshot
			v.ExpiresAt = v.ExpiresAt.In(time.FixedZone("other", 60))
			return v
		}(),
		"permanent Case with expiry": func() DetectiveDocument { v := snapshot; v.Kind = DetectiveCasesCollection; return v }(),
	} {
		if err := changed.Validate("space-a", "project-a", changed.Kind, changed.ID); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
