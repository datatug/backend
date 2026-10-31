package template4datatug

import (
	"bytes"
	"errors"
	"testing"
)

func TestCloudDemoSourceHasSeparateLandedProvenance(t *testing.T) {
	files, err := CloudDemoProjectFiles(DemoProjectID)
	if err != nil || len(files) != 810 || CloudDemoProjectCommit != "28cd85774c2b6823ba4ebaec101666903739bf38" || CloudDemoProjectTree != "d6817c06088cd7bf358585aabd5619f780084a99" {
		t.Fatalf("canonical Cloud source files=%d err=%v", len(files), err)
	}
	if !bytes.Contains(files[DemoProjectID+"/datatug-project.json"], []byte(`"version": "0.1.0"`)) || DemoProjectCommit == CloudDemoProjectCommit || DemoProjectFileCount != 750 {
		t.Fatal("Cloud content release or historical GitHub setup identity changed")
	}
}

func TestCloudDemoSourceRefusesMissingOrCorruptEmbeddedInputs(t *testing.T) {
	previous := readFile
	t.Cleanup(func() { readFile = previous })
	if _, err := CloudDemoProjectFiles("../foreign"); !errors.Is(err, ErrInvalidFolder) {
		t.Fatal("unsafe destination accepted", err)
	}
	for _, file := range []string{"assets/cloud-demo-project-1.tar.gz", "assets/cloud-demo-project-1-manifest.json"} {
		for _, corrupt := range []bool{false, true} {
			readFile = func(name string) ([]byte, error) {
				if name == file {
					if corrupt {
						return []byte("corrupted embedded source"), nil
					}
					return nil, errors.New("embedded source unavailable")
				}
				return previous(name)
			}
			if files, err := CloudDemoProjectFiles(DemoProjectID); !errors.Is(err, ErrInvalidTemplate) || files != nil {
				t.Fatal("unverified source returned", err)
			}
		}
	}
}
