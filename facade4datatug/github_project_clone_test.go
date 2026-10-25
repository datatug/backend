package facade4datatug

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/datatug/backend/models4datatug"
)

func cloneCommand() GitHubProjectCreateCommand {
	command := githubCommand()
	command.Source.TemplateID = "github-project"
	command.Source.TemplateCommit = createBaseHead
	command.Source.Project = &models4datatug.GitHubProjectCloneSource{Kind: "github-project", RepositoryID: 456, Owner: "source", Name: "repo", Folder: "project", Branch: "main", Commit: createBaseHead, Tree: strings.Repeat("c", 40)}
	command.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"datatug-project.json": []byte(`{"id":"source-project","title":"Source","access":"public","created":{"at":"old","by":"source"},"queries":{"internal-id":{}}}`), "queries/internal-id.query.sql": []byte("SELECT 1")}, nil
	}
	return command
}

func TestGitHubCloneReauthorizesReplayAndBindsSource(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	repo := githubRepo()
	command := cloneCommand()
	first, err := service.CreateGitHubProject(context.Background(), command, repo)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := service.CreateGitHubProject(context.Background(), cloneCommand(), repo)
	if err != nil || replay.SharedProjectID != first.SharedProjectID || repo.commitCount != 1 {
		t.Fatalf("replay %+v %v commits=%d", replay, err, repo.commitCount)
	}
	changed := cloneCommand()
	changed.Source.Project.Tree = strings.Repeat("d", 40)
	if _, err = service.CreateGitHubProject(context.Background(), changed, repo); !errors.Is(err, ErrGitHubProjectConflict) {
		t.Fatalf("changed source: %v", err)
	}
	command.ReadSource = func(context.Context) (map[string][]byte, error) { return nil, ErrSharedProjectUnauthorized }
	if _, err = service.CreateGitHubProject(context.Background(), command, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("revoked read: %v", err)
	}
	if paidQuota(t, db).Allocated != 1 || repo.commitCount != 1 {
		t.Fatal("replay changed allocation or commit count")
	}
}

func TestGitHubCloneDeniesSourceBeforeReservation(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := cloneCommand()
	command.ReadSource = func(context.Context) (map[string][]byte, error) { return nil, ErrSharedProjectUnauthorized }
	if _, err := service.CreateGitHubProject(context.Background(), command, githubRepo()); !errors.Is(err, ErrSharedProjectUnauthorized) {
		t.Fatalf("read denied: %v", err)
	}
	if paidQuota(t, db).Allocated != 0 {
		t.Fatal("reserved quota before source read authorization")
	}
	command.ReadSource = nil
	if command.Validate() == nil {
		t.Fatal("accepted missing source authority")
	}
}

func TestGitHubCloneManifestIdentityAndContentIDs(t *testing.T) {
	command := cloneCommand()
	_, service, _ := paidCreateFixture(t)
	files, err := command.cloneFiles(context.Background(), "destination", service.now())
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]json.RawMessage
	if json.Unmarshal(files["datatug/datatug-project.json"], &manifest) != nil {
		t.Fatal("bad manifest")
	}
	if string(manifest["id"]) != `"destination"` || string(manifest["access"]) != `"protected"` || !strings.Contains(string(manifest["queries"]), "internal-id") || strings.Contains(string(manifest["created"]), "source") {
		t.Fatalf("manifest=%s", files["datatug/datatug-project.json"])
	}
	if string(files["datatug/queries/internal-id.query.sql"]) != "SELECT 1" {
		t.Fatal("query content changed")
	}
}

func TestGitHubCloneUnauthorizedNeverReadsSource(t *testing.T) {
	for _, scenario := range []string{"destination-scope", "payer", "prepared-authority"} {
		t.Run(scenario, func(t *testing.T) {
			_, service, _ := paidCreateFixture(t)
			command := cloneCommand()
			repo := githubRepo()
			reads := 0
			command.ReadSource = func(context.Context) (map[string][]byte, error) {
				reads++
				return nil, errors.New("source read must not occur")
			}
			switch scenario {
			case "destination-scope":
				repo.scope.ActorID = "foreign"
			case "payer":
				command.ActorID = "foreign"
				repo.scope.ActorID = "foreign"
			case "prepared-authority":
				service.authority = &sharedAuthority{prepare: func(SharedProjectCreateBinding) (PreparedSharedProjectCreate, error) {
					return PreparedSharedProjectCreate{}, ErrSharedProjectUnauthorized
				}}
			}
			if _, err := service.CreateGitHubProject(context.Background(), command, repo); !errors.Is(err, ErrSharedProjectUnauthorized) {
				t.Fatalf("authority error=%v", err)
			}
			if reads != 0 {
				t.Fatalf("unauthorized caller fetched source %d times", reads)
			}
		})
	}
}

func TestGitHubProjectClone_FilesErrorBranches(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	// 1. ReadSource fails
	cmdReadErr := cloneCommand()
	readErr := errors.New("read failed")
	cmdReadErr.ReadSource = func(context.Context) (map[string][]byte, error) {
		return nil, readErr
	}
	if _, err := cmdReadErr.cloneFiles(ctx, "new-id", now); !errors.Is(err, readErr) {
		t.Errorf("expected readErr, got %v", err)
	}

	// 2. datatug-project.json is missing or invalid JSON
	cmdBadManifest := cloneCommand()
	cmdBadManifest.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{"datatug-project.json": []byte("{bad json")}, nil
	}
	if _, err := cmdBadManifest.cloneFiles(ctx, "new-id", now); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Errorf("expected ErrGitHubProjectInvalid for bad json manifest, got %v", err)
	}

	// 3. Proof too large (900 KiB including 64 KiB reserve)
	cmdBigProof := cloneCommand()
	cmdBigProof.ReadSource = func(context.Context) (map[string][]byte, error) {
		return map[string][]byte{
			"datatug-project.json": []byte(`{"id":"p"}`),
			"big-file":             make([]byte, 800*1024),
		}, nil
	}
	if _, err := cmdBigProof.cloneFiles(ctx, "new-id", now); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Errorf("expected ErrGitHubProjectInvalid for oversized proof, got %v", err)
	}
}

func TestCloneLongDestinationProofRefusedBeforeReservation(t *testing.T) {
	db, service, _ := paidCreateFixture(t)
	command := cloneCommand()
	command.Source.Binding.Folder = strings.Repeat("f", 128) + "/" + strings.Repeat("g", 127)
	command.ReadSource = func(context.Context) (map[string][]byte, error) {
		files := map[string][]byte{"datatug-project.json": []byte(`{"id":"source","title":"Source","access":"public"}`)}
		// A source within the 600KiB raw budget can exceed the bounded proof after
		// every path is prefixed by a legal, maximum-length destination folder.
		for i := 0; i < 719; i++ {
			files[fmt.Sprintf("data/record-%04d.json", i)] = bytes.Repeat([]byte{'x'}, 728)
		}
		return files, nil
	}
	if command.Validate() != nil {
		t.Fatal("long folder fixture must be valid")
	}
	repo := &fakeGitHubSetupPRRepo{fakeGitHubCreateRepo: githubRepo(), state: "open"}
	if _, err := service.CreateGitHubProject(context.Background(), command, repo); !errors.Is(err, ErrGitHubProjectInvalid) {
		t.Fatalf("long proof error %v", err)
	}
	if paidQuota(t, db).Allocated != 0 || repo.commitCount != 0 {
		t.Fatal("oversize proof reserved capacity or mutated provider")
	}
}
