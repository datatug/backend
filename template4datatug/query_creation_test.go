package template4datatug

import (
	"errors"
	"testing"
	"time"
)

func TestStampClonedQueryCreationRejectsInvalidDestinationMetadata(t *testing.T) {
	if err := StampClonedQueryCreation(nil, time.Time{}); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("zero creation time: %v", err)
	}
	for _, body := range []string{"null", "{", "[]"} {
		t.Run(body, func(t *testing.T) {
			files := map[string][]byte{"destination/queries/q.query.json": []byte(body)}
			if err := StampClonedQueryCreation(files, time.Now()); !errors.Is(err, ErrInvalidTemplate) {
				t.Fatalf("malformed source query accepted: %v", err)
			}
			if string(files["destination/queries/q.query.json"]) != body {
				t.Fatal("invalid source was overwritten")
			}
		})
	}
}

func TestCloneDemoProjectRejectsInvalidQueryDefinition(t *testing.T) {
	original := demoProjectFiles
	t.Cleanup(func() { demoProjectFiles = original })
	demoProjectFiles = func(string) (map[string][]byte, error) {
		return map[string][]byte{"work/datatug-project.json": []byte(`{"id":"source"}`), "work/queries/q.query.json": []byte(`null`)}, nil
	}
	if _, err := CloneDemoProject("work", "destination", "Title", time.Now()); !errors.Is(err, ErrInvalidTemplate) {
		t.Fatalf("invalid cloned query accepted: %v", err)
	}
}
