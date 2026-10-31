package api4datatug

import (
	"bytes"
	"encoding/json"
	"github.com/datatug/datatug-core/pkg/datatug"
	"testing"
)

func TestGitHubSummaryVisibilityPreservesFullHeadersAndOpaqueSchema(t *testing.T) {
	raw := json.RawMessage(`{"environments":[{"id":"dev"},{"id":"kept"}],"boards":[{"id":"b"}],"cards":[{"id":"c"}],"entities":[{"id":"e"}],"dbModels":[{"id":"m"}],"servers":[{"id":"s"}],"dbServers":[{"id":"postgres/s"}],"opaque":{"maximum":9007199254740993}}`)
	before := append([]byte(nil), raw...)
	flags := map[datatug.ProjectObjectRef]bool{}
	for kind, id := range map[string]string{"environment": "dev", "board": "b", "card": "c", "entity": "e", "data-model": "m", "server": "s"} {
		flags[datatug.ProjectObjectRef{Kind: kind, ID: id}] = true
	}
	flags[datatug.ProjectObjectRef{Kind: "server", ID: "postgres/s"}] = true
	body, err := gitHubSummaryVisibility(raw, flags)
	if err != nil || !bytes.Contains(body, []byte("9007199254740993")) || bytes.Count(body, []byte(`"archived":true`)) != 7 || !bytes.Contains(body, []byte(`"id":"kept"`)) || !bytes.Equal(raw, before) {
		t.Fatal(string(body), err)
	}
	for _, bad := range []string{`{`, `null`, `{"boards":false}`, `{"boards":[null]}`, `{"boards":[{"id":42}]}`, `{"boards":[{}]}`, `{"boards":[{"id":"../invalid"}]}`} {
		if _, err := gitHubSummaryVisibility(json.RawMessage(bad), nil); err == nil {
			t.Fatal("invalid headers accepted", bad)
		}
	}
}
