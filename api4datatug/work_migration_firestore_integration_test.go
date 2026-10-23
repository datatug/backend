//go:build integration

package api4datatug

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/facade4datatug"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/detective"
)

func TestWorkMigrationFirestoreHTTPResumeAndPersistence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	f := newWorkFirestoreFixture(t, ctx, false)
	f.installAttestationSeam()
	for n := 0; n < 21; n++ {
		id := fmt.Sprintf("legacy-%02d", n)
		c := detective.Case{ID: id, Title: "Existing investigation", Status: "active", Version: 7, CreatedAt: f.now, UpdatedAt: f.now, Evidence: []detective.EvidenceRef{{ID: "evidence", Kind: "external", Ref: "https://example.test/proof"}}}
		payload, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		doc := m.DetectiveDocument{Version: 1, SpaceID: "space", ProjectID: "project", Kind: m.DetectiveCasesCollection, ID: id, Revision: 7, Payload: payload, UpdatedAt: f.now}
		if _, err = f.client.Doc(m.NewDetectiveDocumentKey("space", "project", m.DetectiveCasesCollection, id).String()).Set(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	request := func(plan bool, digest string, want int) facade4datatug.WorkMigrationReport {
		t.Helper()
		method, target, body := http.MethodGet, "/?spaceID=space&projectID=project", ""
		if !plan {
			method, target = http.MethodPost, "/"
			b, _ := json.Marshal(workMigrationRequest{SpaceID: "space", ProjectID: "project", Digest: digest})
			body = string(b)
		}
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		workMigrationHandler(f.service, plan)(res, req)
		if res.Code != want {
			t.Fatalf("migration HTTP=%d want=%d: %s", res.Code, want, res.Body.String())
		}
		var report facade4datatug.WorkMigrationReport
		if want == http.StatusOK && json.Unmarshal(res.Body.Bytes(), &report) != nil {
			t.Fatal("invalid report")
		}
		return report
	}
	f.actor = "outsider"
	request(true, "", http.StatusForbidden)
	f.actor = "alice"
	plan := request(true, "", http.StatusOK)
	if plan.Cases != 21 || plan.Imported != 0 || plan.State != "planned" {
		t.Fatalf("plan=%+v", plan)
	}
	request(false, strings.Repeat("0", 64), http.StatusConflict)
	first := request(false, plan.Digest, http.StatusOK)
	if first.Imported != 20 || first.State != "migrating" {
		t.Fatalf("first=%+v", first)
	}
	// New database/client/service objects emulate a process restart between batches.
	if err := f.client.Close(); err != nil {
		t.Fatal(err)
	}
	f.open()
	f.configure()
	progress := request(true, "", http.StatusOK)
	if progress.Imported != 20 || progress.State != "migrating" || progress.Digest != plan.Digest {
		t.Fatalf("resumed plan=%+v", progress)
	}
	last := request(false, plan.Digest, http.StatusOK)
	if last.Imported != 21 || last.State != "ready" {
		t.Fatalf("last=%+v", last)
	}
	again := request(false, plan.Digest, http.StatusOK)
	if again.Imported != 21 || again.Cases != 21 {
		t.Fatalf("replay=%+v", again)
	}
	item := f.detail(facade4datatug.WorkLegacyID("case", "legacy-00"))
	bag := f.context(item.Item.ID)
	if item.Item.OwnerID != "alice" || bag.Session.WorkItemID != item.Item.ID || len(bag.Bags) != 1 {
		t.Fatalf("missing durable canonical bag: %+v", item.Item)
	}
	doc, err := f.client.Doc(m.NewDetectiveDocumentKey("space", "project", m.DetectiveCasesCollection, "legacy-00").String()).Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var extension m.DetectiveDocument
	if err = doc.DataTo(&extension); err != nil {
		t.Fatal(err)
	}
	var stored detective.Case
	if json.Unmarshal(extension.Payload, &stored) != nil {
		t.Fatal("malformed specialised case")
	}
	if extension.WorkItemID != item.Item.ID || extension.Revision != 7 || stored.Version != 7 || stored.Title != "" || len(stored.Evidence) != 1 {
		t.Fatalf("shared authority or evidence lost: %+v %+v", extension, stored)
	}
}
