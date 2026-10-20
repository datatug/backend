package githubstore4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/datatug/backend/githubauth4datatug"
)

// ClonePublicDemo reads a fixed public repository at an immutable revision.
// Recomputing Git's folder tree binds every archived path, mode and blob to
// the requested tree without trusting archive ordering or GitHub redirects.
func ClonePublicDemo(ctx context.Context, commit, tree string) (map[string][]byte, error) {
	if !validPublicCloneOID(commit) || !validPublicCloneOID(tree) {
		return nil, ErrInvalidProjectSnapshot
	}
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return clonePublicDemoWithClient(ctx, client, commit, tree)
}

func clonePublicDemoWithClient(ctx context.Context, client *http.Client, commit, tree string) (map[string][]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://codeload.github.com/datatug/datatug-demo-project/tar.gz/"+commit, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, &githubauth4datatug.RequestFailure{Stage: "public_source_http", Status: response.StatusCode, Cause: ErrInvalidProjectSnapshot}
	}
	compressed, err := io.ReadAll(io.LimitReader(response.Body, 8<<20))
	if err != nil {
		return nil, publicCloneCause("public_source_body", err)
	}
	if len(compressed) >= 8<<20 {
		return nil, ErrInvalidProjectSnapshot
	}
	return clonePublicDemoArchive(ctx, compressed, commit, tree)
}

func validPublicCloneOID(oid string) bool {
	if len(oid) != 40 {
		return false
	}
	_, err := hex.DecodeString(oid)
	return err == nil
}

func clonePublicDemoArchive(ctx context.Context, compressed []byte, commit, tree string) (map[string][]byte, error) {
	gzipReader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, publicCloneCause("public_source_gzip", err)
	}
	defer func() { _ = gzipReader.Close() }()
	expanded, err := io.ReadAll(io.LimitReader(gzipReader, 32<<20))
	if err != nil {
		return nil, publicCloneCause("public_source_gzip", err)
	}
	if len(expanded) >= 32<<20 {
		return nil, ErrInvalidProjectSnapshot
	}
	reader := tar.NewReader(bytes.NewReader(expanded))
	files := map[string][]byte{}
	prefix := "datatug-demo-project-" + commit + "/demo-project-1/"
	for count := 0; ; count++ {
		entry, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, publicCloneCause("public_source_archive", err)
		}
		if count > 4096 {
			return nil, ErrInvalidProjectSnapshot
		}
		if !strings.HasPrefix(entry.Name, prefix) {
			continue
		}
		if entry.Typeflag == tar.TypeDir {
			continue
		}
		if entry.Typeflag != tar.TypeReg || (entry.Mode != 0644 && entry.Mode != 0664) || entry.Size < 0 || entry.Size > 4<<20 {
			return nil, ErrInvalidProjectSnapshot
		}
		name := strings.TrimPrefix(entry.Name, prefix)
		if name == "" || len(name) > 1024 || strings.Count(name, "/") > 32 || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.Contains(name, "\\") {
			return nil, ErrInvalidProjectSnapshot
		}
		if _, exists := files[name]; exists {
			return nil, ErrInvalidProjectSnapshot
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			return nil, publicCloneCause("public_source_entry", err)
		}
		if int64(len(content)) != entry.Size {
			return nil, ErrInvalidProjectSnapshot
		}
		files[name] = content
	}
	if !strings.EqualFold(cloneGitTree(files), tree) {
		return nil, ErrInvalidProjectSnapshot
	}
	memory := &cloneMemoryClient{files: map[string][]byte{}}
	snapshot := &ProjectSnapshot{client: memory, Folder: "demo-project-1", Branch: "main", Head: commit, tree: tree, files: map[string]githubauth4datatug.GitHubTreeEntry{}}
	for name, content := range files {
		oid := gitObjectSHA1OID("blob", content)
		memory.files[oid] = content
		snapshot.files[name] = githubauth4datatug.GitHubTreeEntry{Path: name, Type: "blob", Mode: "100644", Size: int64(len(content)), OID: oid}
	}
	return snapshot.CloneFiles(ctx, tree)
}

func cloneGitTree(files map[string][]byte) string {
	blobs := map[string]string{}
	folders := map[string]map[string][]byte{}
	for name, content := range files {
		head, tail, nested := strings.Cut(name, "/")
		if nested {
			if folders[head] == nil {
				folders[head] = map[string][]byte{}
			}
			folders[head][tail] = content
		} else {
			blobs[head] = gitObjectSHA1OID("blob", content)
		}
	}
	names := make([]string, 0, len(blobs)+len(folders))
	for name := range blobs {
		names = append(names, name)
	}
	for name := range folders {
		names = append(names, name+"/")
	}
	sort.Strings(names)
	var data bytes.Buffer
	for _, name := range names {
		mode, oid := "100644", blobs[name]
		if strings.HasSuffix(name, "/") {
			name = strings.TrimSuffix(name, "/")
			mode, oid = "40000", cloneGitTree(folders[name])
		}
		fmt.Fprintf(&data, "%s %s\x00", mode, name)
		raw, _ := hex.DecodeString(oid)
		data.Write(raw)
	}
	return gitObjectSHA1OID("tree", data.Bytes())
}

type cloneMemoryClient struct{ files map[string][]byte }

func (*cloneMemoryClient) GetRef(context.Context, string) (githubauth4datatug.GitHubRef, error) {
	return githubauth4datatug.GitHubRef{}, ErrInvalidProjectSnapshot
}
func (*cloneMemoryClient) GetCommit(context.Context, string) (githubauth4datatug.GitHubCommit, error) {
	return githubauth4datatug.GitHubCommit{}, ErrInvalidProjectSnapshot
}
func (*cloneMemoryClient) GetTree(context.Context, string) ([]githubauth4datatug.GitHubTreeEntry, error) {
	return nil, ErrInvalidProjectSnapshot
}
func (c *cloneMemoryClient) GetBlob(_ context.Context, oid string) ([]byte, error) {
	return c.files[oid], nil
}

func publicCloneCause(stage string, cause error) error {
	return &githubauth4datatug.RequestFailure{Stage: stage, Cause: errors.Join(ErrInvalidProjectSnapshot, cause)}
}
