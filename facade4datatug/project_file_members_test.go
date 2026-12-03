package facade4datatug

import (
	"testing"

	"github.com/datatug/datatug-core/pkg/datatug"
)

func environmentsOf(briefs ...[2]string) datatug.Environments {
	out := make(datatug.Environments, len(briefs))
	for i, b := range briefs {
		out[i] = &datatug.Environment{ProjectItem: datatug.ProjectItem{ProjItemBrief: datatug.ProjItemBrief{ID: b[0], Title: b[1]}}}
	}
	return out
}

func TestSetProjectFileMemberKeepsLayout(t *testing.T) {
	for name, tc := range map[string]struct{ body, value, want string }{
		"replace indented": {"{\n\t\"a\": 1,\n\t\"b\": [\n\t\t1\n\t]\n}\n", `["x","y"]`, "{\n\t\"a\": 1,\n\t\"b\": [\n\t\t\"x\",\n\t\t\"y\"\n\t]\n}\n"},
		"append indented":  {"{\n  \"a\": {\"keep\": true}\n}", `[1]`, "{\n  \"a\": {\"keep\": true},\n  \"b\": [\n    1\n  ]\n}"},
		"replace compact":  {`{"b":0,"a":1}`, `[ 1, 2 ]`, `{"b":[1,2],"a":1}`},
		"append compact":   {`{"a":1}`, `[1]`, `{"a":1,"b":[1]}`},
		"empty object":     {`{}`, `[1]`, `{"b":[1]}`},
		"other case":       {`{"B":0}`, `1`, `{"B":1}`},
	} {
		if got := string(SetProjectFileMember([]byte(tc.body), "b", []byte(tc.value))); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
}

func TestRemoveProjectFileMemberKeepsLayout(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"middle": {"{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": 3\n}", "{\n  \"a\": 1,\n  \"c\": 3\n}"},
		"last":   {`{"a":1,"b":2}`, `{"a":1}`},
		"first":  {"{\n  \"b\": 2,\n  \"c\": 3\n}", "{\n  \"c\": 3\n}"},
		"only":   {"{\n  \"b\": 2\n}\n", "{\n}\n"},
		"absent": {`{"a":1}`, `{"a":1}`},
	} {
		if got := string(RemoveProjectFileMember([]byte(tc.body), "b")); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, tc.want)
		}
	}
}

func TestSyncProjectFileEnvironmentsSummary(t *testing.T) {
	envs := environmentsOf([2]string{"prod", "Prod"}, [2]string{"dev", ""})
	for name, tc := range map[string]struct {
		body    string
		envs    datatug.Environments
		want    string
		changed bool
	}{
		"added":          {`{"id":"p","environmentOrder":["prod"]}`, envs, `{"id":"p","environmentOrder":["prod"],"environments":[{"id":"prod","title":"Prod"},{"id":"dev"}]}`, true},
		"replaced":       {`{"environments":[{"id":"gone"}],"id":"p"}`, envs, `{"environments":[{"id":"dev"},{"id":"prod","title":"Prod"}],"id":"p"}`, true},
		"in sync":        {"{\n  \"environments\": [\n    {\"id\": \"dev\"},\n    {\"id\": \"prod\", \"title\": \"Prod\"}\n  ]\n}", envs, "{\n  \"environments\": [\n    {\"id\": \"dev\"},\n    {\"id\": \"prod\", \"title\": \"Prod\"}\n  ]\n}", false},
		"removed":        {`{"id":"p","environments":[{"id":"gone"}]}`, nil, `{"id":"p"}`, true},
		"none, no field": {`{"id":"p"}`, nil, `{"id":"p"}`, false},
		"opaque members": {`{"title":7,"dataModels":{"version":99}}`, envs[1:], `{"title":7,"dataModels":{"version":99},"environments":[{"id":"dev"}]}`, true},
	} {
		got, changed, err := SyncProjectFileEnvironmentsSummary([]byte(tc.body), tc.envs)
		if err != nil || string(got) != tc.want || changed != tc.changed {
			t.Errorf("%s: %s %v %v", name, got, changed, err)
		}
	}
	if _, _, err := SyncProjectFileEnvironmentsSummary([]byte(`{"environmentOrder":"dev"}`), envs); err == nil {
		t.Error("malformed environmentOrder accepted")
	}
	if _, _, err := SyncProjectFileEnvironmentsSummary([]byte(`{}`), environmentsOf([2]string{"dev", ""}, [2]string{"dev", ""})); err == nil {
		t.Error("duplicate environment IDs accepted")
	}
}
