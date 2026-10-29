package models4datatug

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSharedProjectPathsAndSafePayload(t *testing.T) {
	projectRecord, project := NewSharedProjectRecord("space-A", "project-A")
	if got := projectRecord.Key().String(); got != "spaces/space-A/ext/datatug/projects/project-A" {
		t.Fatal(got)
	}
	project.Title, project.Access = "Shared", AccessProtected
	b, err := json.Marshal(project)
	if err != nil || strings.Contains(string(b), "userIDs") || string(b) != `{"title":"Shared","access":"protected"}` {
		t.Fatalf("payload %s, err %v", b, err)
	}
	a, _ := NewSharedProjectCreateReceiptRecord("space-A", "command-A")
	bRecord, _ := NewSharedProjectCreateReceiptRecord("space-B", "command-A")
	if !strings.HasPrefix(a.Key().String(), "spaces/space-A/ext/datatug/projectCreates/") || a.Key().String() == bRecord.Key().String() || strings.HasSuffix(a.Key().String(), "command-A") {
		t.Fatalf("receipt keys %s / %s", a.Key(), bRecord.Key())
	}
}

func TestSharedProjectReceiptIntegrity(t *testing.T) {
	r := SharedProjectCreateReceipt{Version: 1, ActorID: "actor", SpaceID: "space", CommandID: "command", Title: "Title", ProjectID: "project", CreatedAt: time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)}
	r.RequestDigest = SharedProjectCreateDigest(r.ActorID, r.SpaceID, r.CommandID, r.Title)
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*SharedProjectCreateReceipt){
		func(v *SharedProjectCreateReceipt) { v.Version = 2 },
		func(v *SharedProjectCreateReceipt) { v.ActorID = "other" },
		func(v *SharedProjectCreateReceipt) { v.SpaceID = "other" },
		func(v *SharedProjectCreateReceipt) { v.CommandID = "other" },
		func(v *SharedProjectCreateReceipt) { v.Title = "other" },
		func(v *SharedProjectCreateReceipt) { v.ProjectID = "../escape" },
		func(v *SharedProjectCreateReceipt) { v.CreatedAt = time.Time{} },
		func(v *SharedProjectCreateReceipt) { v.ActorID = "" },
		func(v *SharedProjectCreateReceipt) { v.ActorID = strings.Repeat("x", 129) },
		func(v *SharedProjectCreateReceipt) { v.ActorID = " leading" },
		func(v *SharedProjectCreateReceipt) { v.ActorID = string([]byte{0xff}) },
		func(v *SharedProjectCreateReceipt) { v.Title = "" },
		func(v *SharedProjectCreateReceipt) { v.RequestDigest = "wrong" },
		func(v *SharedProjectCreateReceipt) {
			v.OwnerContact = ProjectOwnerContactProof{Version: 1} // invalid owner contact
		},
		func(v *SharedProjectCreateReceipt) {
			v.PayerID = "invalid payer!"
		},
		func(v *SharedProjectCreateReceipt) {
			v.PayerID = "payer"
			v.Product = "invalid product!"
		},
		func(v *SharedProjectCreateReceipt) {
			v.PayerID = "payer"
			v.Product = "datatug"
			v.Mode = "unknown"
		},
		func(v *SharedProjectCreateReceipt) {
			v.Version = 1
			v.GitHub = &GitHubCreateSource{}
		},
	} {
		copy := r
		mutate(&copy)
		if err := copy.Validate(); err == nil {
			t.Fatalf("accepted corrupt receipt %+v", copy)
		}
	}

	// Valid paid receipt
	paidReceipt := r
	paidReceipt.PayerID = "payer"
	paidReceipt.Mode = "live"
	paidReceipt.Product = "datatug"
	paidReceipt.RequestDigest = PaidSharedProjectCreateDigest(paidReceipt.ActorID, paidReceipt.SpaceID, paidReceipt.CommandID, paidReceipt.Title, paidReceipt.PayerID, paidReceipt.Mode, paidReceipt.Product)
	if err := paidReceipt.Validate(); err != nil {
		t.Fatalf("valid paid receipt rejected: %v", err)
	}

	// Valid GitHub v2 receipt
	ghSource := GitHubCreateSource{
		Binding:        GitHubProjectBinding{RepositoryID: 123, Owner: "owner", Name: "repo", Folder: "datatug", Branch: "feature/work"},
		ExpectedHead:   "head",
		TemplateID:     "tpl",
		TemplateCommit: "commit",
	}
	ghReceipt := r
	ghReceipt.Version = 2
	ghReceipt.PayerID = "payer"
	ghReceipt.Mode = "live"
	ghReceipt.Product = "datatug"
	ghReceipt.GitHub = &ghSource
	ghReceipt.RequestDigest = GitHubSharedProjectCreateDigest(ghReceipt.ActorID, ghReceipt.SpaceID, ghReceipt.CommandID, ghReceipt.Title, ghReceipt.PayerID, ghReceipt.Mode, ghReceipt.Product, ghSource)
	if err := ghReceipt.Validate(); err != nil {
		t.Fatalf("valid v2 GitHub receipt rejected: %v", err)
	}

	// Test business-usage v2 receipt (PayerID == SpaceID)
	bizReceipt := ghReceipt
	bizReceipt.PayerID = bizReceipt.SpaceID
	bizReceipt.Mode = "test"
	bizReceipt.Product = "datatug-business-usage"
	bizReceipt.RequestDigest = GitHubSharedProjectCreateDigest(bizReceipt.ActorID, bizReceipt.SpaceID, bizReceipt.CommandID, bizReceipt.Title, bizReceipt.PayerID, bizReceipt.Mode, bizReceipt.Product, ghSource)
	if err := bizReceipt.Validate(); err != nil {
		t.Fatalf("valid business v2 receipt rejected: %v", err)
	}

	// Invalid v2 GitHub mutations
	for name, mutate := range map[string]func(*SharedProjectCreateReceipt){
		"nil GitHub":            func(v *SharedProjectCreateReceipt) { v.GitHub = nil },
		"bad binding":           func(v *SharedProjectCreateReceipt) { v.GitHub.Binding.RepositoryID = 0 },
		"empty expected head":   func(v *SharedProjectCreateReceipt) { v.GitHub.ExpectedHead = "" },
		"empty template id":     func(v *SharedProjectCreateReceipt) { v.GitHub.TemplateID = "" },
		"empty template commit": func(v *SharedProjectCreateReceipt) { v.GitHub.TemplateCommit = "" },
		"disallowed mode":       func(v *SharedProjectCreateReceipt) { v.Mode = "test" }, // test not allowed for product="datatug"
		"unknown product":       func(v *SharedProjectCreateReceipt) { v.Product = "unknown" },
		"business payer mismatch": func(v *SharedProjectCreateReceipt) {
			v.Product = "datatug-business-usage"
			v.PayerID = "different-payer"
		},
	} {
		t.Run("v2 "+name, func(t *testing.T) {
			copy := ghReceipt
			sourceCopy := ghSource
			copy.GitHub = &sourceCopy
			mutate(&copy)
			if err := copy.Validate(); err == nil {
				t.Fatalf("accepted invalid v2 receipt for %s", name)
			}
		})
	}
}

func TestSharedProjectBoundedInput(t *testing.T) {
	for _, id := range []string{"", ".", "..", "a/b", "a%2Fb", " a", "a\x00", strings.Repeat("x", 129)} {
		if err := ValidateSharedProjectIdentifier(id); err == nil {
			t.Fatalf("accepted unsafe id %q", id)
		}
	}
	for _, title := range []string{"", " ", " title", "title\n", "x\x00", string([]byte{0xff}), strings.Repeat("界", 201)} {
		if err := ValidateSharedProjectTitle(title); err == nil {
			t.Fatalf("accepted title %q", title)
		}
	}
}

func TestSharedProjectExtensionKeyAndReceiptsCollection(t *testing.T) {
	if got := SharedProjectExtensionKey("s1").String(); got != "spaces/s1/ext/datatug" {
		t.Fatalf("SharedProjectExtensionKey = %s", got)
	}
	r, _ := NewSharedProjectCreateReceiptRecord("s1", "c1")
	if r.Key().Collection() != SharedProjectCreateReceiptsCollection || r.Key().Parent().String() != "spaces/s1/ext/datatug" {
		t.Fatalf("receipt key = %s", r.Key())
	}
}
