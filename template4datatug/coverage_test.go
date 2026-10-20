package template4datatug

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"testing"
	"time"
)

func TestDemoProjectFiles_ReadFileErrorsAndTamperedHash(t *testing.T) {
	origReadFile := readFile
	defer func() { readFile = origReadFile }()

	// Error reading tar.gz
	readFile = func(name string) ([]byte, error) {
		if name == "assets/demo-project-1.tar.gz" {
			return nil, errors.New("read error")
		}
		return origReadFile(name)
	}
	if _, err := DemoProjectFiles("demo-project-1"); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate on archive read error, got: %v", err)
	}

	// Tampered archive hash
	readFile = func(name string) ([]byte, error) {
		if name == "assets/demo-project-1.tar.gz" {
			return []byte("corrupt archive"), nil
		}
		return origReadFile(name)
	}
	if _, err := DemoProjectFiles("demo-project-1"); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate on bad archive hash, got: %v", err)
	}

	// Error reading manifest
	readFile = func(name string) ([]byte, error) {
		if name == "assets/demo-project-1-manifest.json" {
			return nil, errors.New("manifest read error")
		}
		return origReadFile(name)
	}
	if _, err := DemoProjectFiles("demo-project-1"); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate on manifest read error, got: %v", err)
	}

	// Tampered manifest hash
	readFile = func(name string) ([]byte, error) {
		if name == "assets/demo-project-1-manifest.json" {
			return []byte("corrupt manifest"), nil
		}
		return origReadFile(name)
	}
	if _, err := DemoProjectFiles("demo-project-1"); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate on bad manifest hash, got: %v", err)
	}
}

func TestCloneDemoProject_ValidationAndMarshalErrors(t *testing.T) {
	validCreated := time.Date(2026, 10, 7, 14, 30, 0, 0, time.UTC)

	// Validation branches
	tooLongID := string(make([]byte, 257))
	if _, err := CloneDemoProject("work", tooLongID, "title", validCreated); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate for too long projectID, got %v", err)
	}

	if _, err := CloneDemoProject("work", "proj", "", validCreated); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate for empty title, got %v", err)
	}

	tooLongTitle := string(make([]byte, 401))
	if _, err := CloneDemoProject("work", "proj", tooLongTitle, validCreated); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate for too long title, got %v", err)
	}

	if _, err := CloneDemoProject("work", "proj", "title", time.Time{}); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate for zero created, got %v", err)
	}

	// Folder validation error in CloneDemoProject
	if _, err := CloneDemoProject("..//invalid", "proj", "title", validCreated); !errors.Is(err, ErrInvalidFolder) {
		t.Fatalf("expected ErrInvalidFolder for invalid folder, got %v", err)
	}

	// DemoProjectFiles returns error via hook
	origDemoProjectFiles := demoProjectFiles
	defer func() { demoProjectFiles = origDemoProjectFiles }()

	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return nil, errors.New("underlying failure")
	}
	if _, err := CloneDemoProject("work", "proj", "title", validCreated); err == nil {
		t.Fatal("expected error when demoProjectFiles fails")
	}

	// Corrupt manifest file in DemoProjectFiles output
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return map[string][]byte{
			"work/datatug-project.json": []byte("not valid json"),
		}, nil
	}
	if _, err := CloneDemoProject("work", "proj", "title", validCreated); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate when manifest is invalid json, got %v", err)
	}

	// Null JSON
	demoProjectFiles = func(folder string) (map[string][]byte, error) {
		return map[string][]byte{
			"work/datatug-project.json": []byte("null"),
		}, nil
	}
	if _, err := CloneDemoProject("work", "proj", "title", validCreated); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate when manifest is null json, got %v", err)
	}

	// jsonMarshal error
	origMarshal := jsonMarshal
	defer func() { jsonMarshal = origMarshal }()
	jsonMarshal = func(v any) ([]byte, error) {
		return nil, errors.New("marshal error")
	}
	demoProjectFiles = origDemoProjectFiles
	if _, err := CloneDemoProject("work", "proj", "title", validCreated); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate when jsonMarshal fails, got %v", err)
	}

	// jsonMarshalIndent error
	jsonMarshal = origMarshal
	origMarshalIndent := jsonMarshalIndent
	defer func() { jsonMarshalIndent = origMarshalIndent }()
	jsonMarshalIndent = func(v any, prefix, indent string) ([]byte, error) {
		return nil, errors.New("marshal indent error")
	}
	if _, err := CloneDemoProject("work", "proj", "title", validCreated); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate when jsonMarshalIndent fails, got %v", err)
	}
}

func TestDecodeDemoProject_DuplicateArchiveEntry(t *testing.T) {
	manifestBytes, err := assets.ReadFile("assets/demo-project-1-manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	files, err := DemoProjectFiles(DemoProjectID)
	if err != nil {
		t.Fatal(err)
	}

	var packed bytes.Buffer
	gz := gzip.NewWriter(&packed)
	tw := tar.NewWriter(gz)

	// Write first file twice
	firstPath := "demo-project-1/datatug-project.json"
	firstContent := files[firstPath]
	for i := 0; i < 2; i++ {
		header := &tar.Header{
			Name:     firstPath,
			Mode:     0644,
			Typeflag: tar.TypeReg,
			Size:     int64(len(firstContent)),
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(firstContent); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := decodeDemoProject(packed.Bytes(), manifestBytes, "work"); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("expected ErrInvalidTemplate on duplicate tar entry, got %v", err)
	}
}

func TestValidArchivePath_EdgeCases(t *testing.T) {
	if validArchivePath("wrong-prefix/file.json") {
		t.Error("expected false for missing DemoProjectID prefix")
	}
	if validArchivePath("demo-project-1/@special") {
		t.Error("expected false for @ character")
	}
	if validArchivePath("demo-project-1\\backslash") {
		t.Error("expected false for backslash")
	}
	if validArchivePath("demo-project-1/../escape") {
		t.Error("expected false for uncleaned path")
	}
	if !validArchivePath("demo-project-1/datatug-project.json") {
		t.Error("expected true for valid path")
	}
}
