package githubstore4datatug

import (
	"context"
	"errors"
	"fmt"

	"github.com/datatug/backend/facade4datatug"
	"github.com/datatug/backend/githubauth4datatug"
	"strings"
	"testing"
)

type countedSetupReader struct {
	*setupPRFake
	blobReads []string
	afterTree func()
}

func (f *countedSetupReader) GetTree(ctx context.Context, oid string) ([]githubauth4datatug.GitHubTreeEntry, error) {
	entries, err := f.setupPRFake.GetTree(ctx, oid)
	if f.afterTree != nil {
		f.afterTree()
	}
	return entries, err
}

func (f *countedSetupReader) GetBlob(ctx context.Context, oid string) ([]byte, error) {
	f.blobReads = append(f.blobReads, oid)
	return f.setupPRFake.GetBlob(ctx, oid)
}

func TestVerifySetupFilesLargeCopyReadsOnlySharedREADME(t *testing.T) {
	f := &countedSetupReader{setupPRFake: newSetupPRFake()}
	files := map[string][]byte{"README.md": []byte("datatug-readme-entry:- [demo](demo/) <!-- datatug:setup:large-copy -->")}
	for i := 0; i < 687; i++ {
		files[fmt.Sprintf("demo/file-%03d.json", i)] = []byte(fmt.Sprintf("{\"index\":%d}\n", i))
	}
	for path, content := range files {
		f.files[path] = content
	}
	f.files["README.md"] = []byte("## DataTug projects\n- [demo](demo/) <!-- datatug:setup:large-copy -->\n")
	commit := strings.Repeat("c", 40)
	f.addCommit("merged", commit, "merged copy", nil)
	repo := &createRepository{client: f}
	if err := repo.VerifySetupFiles(context.Background(), commit, files); err != nil {
		t.Fatal(err)
	}
	if len(f.blobReads) != 1 {
		t.Fatalf("688-file proof used %d blob GETs, want only the shared README", len(f.blobReads))
	}
	entries := f.trees[f.commits[commit].TreeOID]
	for _, entry := range entries {
		if entry.Path == "README.md" && f.blobReads[0] != entry.OID {
			t.Fatal("fetched a non-README blob")
		}
	}
}

func TestVerifySetupFilesTreeProofRejectsChangedEntries(t *testing.T) {
	for _, field := range []string{"missing", "type", "mode", "size", "oid", "malformed_oid"} {
		t.Run(field, func(t *testing.T) {
			f := newSetupPRFake()
			files := map[string][]byte{"demo/a.json": []byte("{}"), "demo/b.json": []byte("[]")}
			for path, content := range files {
				f.files[path] = content
			}
			commit := strings.Repeat("c", 40)
			f.addCommit("merged", commit, "merged", nil)
			treeOID := f.commits[commit].TreeOID
			entries := f.trees[treeOID]
			for i, entry := range entries {
				if entry.Path != "demo/a.json" {
					continue
				}
				switch field {
				case "missing":
					entries = append(entries[:i], entries[i+1:]...)
				case "type":
					entries[i].Type = "tree"
				case "mode":
					entries[i].Mode = "120000"
				case "size":
					entries[i].Size++
				case "oid":
					entries[i].OID = strings.Repeat("e", 40)
				case "malformed_oid":
					entries[i].OID = "invalid"
				}
				break
			}
			f.trees[treeOID] = entries
			if err := (&createRepository{client: f}).VerifySetupFiles(context.Background(), commit, files); !errors.Is(err, facade4datatug.ErrGitHubSetupFilesMismatch) {
				t.Fatalf("changed %s accepted: %v", field, err)
			}
		})
	}
}

func TestVerifySetupFilesCancelledAfterTreeDoesNotFetchBlobs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &countedSetupReader{setupPRFake: newSetupPRFake(), afterTree: cancel}
	files := map[string][]byte{"demo/a.json": []byte("{}"), "demo/b.json": []byte("[]")}
	for path, content := range files {
		f.files[path] = content
	}
	commit := strings.Repeat("c", 40)
	f.addCommit("merged", commit, "merged", nil)
	if err := (&createRepository{client: f}).VerifySetupFiles(ctx, commit, files); !errors.Is(err, facade4datatug.ErrGitHubSetupVerificationUnavailable) || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled proof accepted: %v", err)
	}
	if len(f.blobReads) != 0 {
		t.Fatal("cancelled proof fetched blobs")
	}
}
