// Package template4datatug holds a reviewed, immutable DataTug demo template.
// The provider adapter supplies the selected repository and branch; this
// package only returns bounded regular-file bytes for one project folder.
package template4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	DemoProjectID     = "demo-project-1"
	DemoProjectSource = "datatug/datatug-demo-project"
	maxTemplateFile   = 1 << 20
)

var (
	ErrInvalidTemplate = errors.New("invalid DataTug demo template")
	ErrInvalidFolder   = errors.New("invalid project folder")
	folderSegment      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

//go:embed assets/demo-project-1.tar.gz assets/demo-project-1-manifest.json assets/cloud-demo-project-1.tar.gz assets/cloud-demo-project-1-manifest.json
var assets embed.FS

type manifestFile struct {
	Path   string `json:"path"`
	Mode   string `json:"mode"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type manifest struct {
	Source     string         `json:"source"`
	TemplateID string         `json:"templateID"`
	Commit     string         `json:"commit"`
	Files      []manifestFile `json:"files"`
}

// ValidateFolder rejects path traversal and ambiguous external-key delimiters.
// Nested folders are supported only as clean, bounded relative paths.
func ValidateFolder(folder string) error {
	if folder == "" || len(folder) > 256 || strings.ContainsAny(folder, "\\@") || path.IsAbs(folder) || path.Clean(folder) != folder {
		return ErrInvalidFolder
	}
	for _, segment := range strings.Split(folder, "/") {
		if segment == "." || segment == ".." || !folderSegment.MatchString(segment) {
			return ErrInvalidFolder
		}
	}
	return nil
}

var (
	readFile          = assets.ReadFile
	demoProjectFiles  = DemoProjectFiles
	jsonMarshal       = func(v any) ([]byte, error) { return json.Marshal(v, json.Deterministic(true)) }
	jsonMarshalIndent = func(v any, prefix, indent string) ([]byte, error) {
		return json.Marshal(v, json.Deterministic(true), jsontext.WithIndent(indent))
	}
)

// DemoProjectFiles verifies the embedded archive against its independently
// recorded manifest, then returns a clone beneath folder. Every non-manifest
// file keeps its source bytes. Callers may replace datatug-project.json with
// a new identity/title/access/created object before a single Git commit.
func DemoProjectFiles(folder string) (map[string][]byte, error) {
	if err := ValidateFolder(folder); err != nil {
		return nil, err
	}
	archive, err := readFile("assets/demo-project-1.tar.gz")
	if err != nil || !hasSHA256(archive, archiveSHA256) {
		return nil, ErrInvalidTemplate
	}
	manifestBytes, err := readFile("assets/demo-project-1-manifest.json")
	if err != nil || !hasSHA256(manifestBytes, manifestSHA256) {
		return nil, ErrInvalidTemplate
	}
	return decodeDemoProject(archive, manifestBytes, folder)
}

// CloneDemoProject assigns destination identity and saved-query creation metadata. The
// manifest's other JSON members and all other template files survive.
func CloneDemoProject(folder, projectID, title string, created time.Time) (map[string][]byte, error) {
	if projectID == "" || len(projectID) > 256 || title == "" || len(title) > 400 || created.IsZero() {
		return nil, ErrInvalidTemplate
	}
	files, err := demoProjectFiles(folder)
	if err != nil {
		return nil, err
	}
	manifestPath := path.Join(folder, "datatug-project.json")
	var original map[string]jsontext.Value
	if err := json.Unmarshal(files[manifestPath], &original); err != nil || original == nil {
		return nil, ErrInvalidTemplate
	}
	fields := map[string]any{
		"id": projectID, "title": title, "access": "protected",
		"created": map[string]string{"at": created.UTC().Format(time.RFC3339Nano)},
	}
	for key, value := range fields {
		encoded, err := jsonMarshal(value)
		if err != nil {
			return nil, ErrInvalidTemplate
		}
		original[key] = encoded
	}
	encoded, err := jsonMarshalIndent(original, "", "  ")
	if err != nil {
		return nil, ErrInvalidTemplate
	}
	files[manifestPath] = append(encoded, '\n')
	if err := StampClonedQueryCreation(files, created); err != nil {
		return nil, err
	}
	return files, nil
}

func decodeDemoProject(archive, manifestBytes []byte, folder string) (out map[string][]byte, resultErr error) {
	return decodePinnedDemoProject(archive, manifestBytes, folder, DemoProjectCommit, maxTemplateFiles, maxTemplateBytes)
}

func decodePinnedDemoProject(archive, manifestBytes []byte, folder, commit string, fileCount int, totalBytes int64) (out map[string][]byte, resultErr error) {
	var expected manifest
	if err := json.Unmarshal(manifestBytes, &expected); err != nil || expected.Source != DemoProjectSource || expected.TemplateID != DemoProjectID || expected.Commit != commit || len(expected.Files) != fileCount {
		return nil, ErrInvalidTemplate
	}
	entries := make(map[string]manifestFile, len(expected.Files))
	var declaredBytes int64
	for _, file := range expected.Files {
		if !validArchivePath(file.Path) || file.Mode != "100644" || file.Size < 0 || file.Size > maxTemplateFile || len(file.SHA256) != 64 {
			return nil, ErrInvalidTemplate
		}
		if _, exists := entries[file.Path]; exists {
			return nil, ErrInvalidTemplate
		}
		entries[file.Path] = file
		declaredBytes += file.Size
	}
	if declaredBytes != totalBytes {
		return nil, ErrInvalidTemplate
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("%w: gzip: %v", ErrInvalidTemplate, err)
	}
	defer func() { _ = gz.Close() }()
	reader := tar.NewReader(gz)
	files := make(map[string][]byte, len(entries))
	var readBytes int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || header == nil || header.Typeflag != tar.TypeReg || !validArchivePath(header.Name) || header.Mode != 0644 {
			return nil, ErrInvalidTemplate
		}
		want, exists := entries[header.Name]
		if !exists || header.Size != want.Size || header.Size > maxTemplateFile {
			return nil, ErrInvalidTemplate
		}
		relative := strings.TrimPrefix(header.Name, DemoProjectID+"/")
		targetPath := path.Join(folder, relative)
		if _, duplicate := files[targetPath]; duplicate {
			return nil, ErrInvalidTemplate
		}
		content, err := io.ReadAll(io.LimitReader(reader, header.Size+1))
		if err != nil || int64(len(content)) != header.Size || !hasSHA256(content, want.SHA256) {
			return nil, ErrInvalidTemplate
		}
		readBytes += int64(len(content))
		files[targetPath] = content
	}
	if len(files) != len(entries) || readBytes != totalBytes {
		return nil, ErrInvalidTemplate
	}
	return files, nil
}

func validArchivePath(file string) bool {
	return strings.HasPrefix(file, DemoProjectID+"/") && !strings.ContainsAny(file, "\\@") && path.Clean(file) == file
}

func hasSHA256(b []byte, expected string) bool {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]) == expected
}
