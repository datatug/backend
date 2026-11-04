package facade4datatug

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
)

type HostedCodecEmbedded struct {
	Name string `json:"name"`
}
type hostedCodecExample struct {
	*HostedCodecEmbedded
	Ignored       string `json:"-"`
	NativeIgnored string `json:"-" firestore:"-"`
	hidden        string
	Values        []HostedCodecEmbedded           `json:"values"`
	Array         [1]string                       `json:"array"`
	Labels        map[string]*HostedCodecEmbedded `json:"labels"`
	Bytes         []byte                          `json:"bytes"`
	At            time.Time                       `json:"at"`
	Optional      *HostedCodecEmbedded            `json:"optional,omitempty"`
}
type HostedCodecNumber int
type hostedCodecBadEmbedded struct{ HostedCodecNumber }
type hostedCodecCollision struct {
	One string `firestore:"same"`
	Two string `json:"same"`
}

func TestHostedLifecycleNativeCodecRealFirestoreQueryAndReceipt(t *testing.T) {
	client := newQueryActivityFirestoreCodecClient(t)
	query := sharedQuerySaveRequest("project", "operation").Query
	query.CreatedAt = sharedTestTime.Format(time.RFC3339Nano)
	query.ConnectionID = ""
	query.Federation = &datatug.QueryFederation{OVDBBaseURL: "https://source.example/ovdb", Tables: []datatug.QueryFederationTable{{Database: "external", Name: "Customer", Fields: []string{"customer_id"}}}}
	stored := m.SharedProjectQuery{Version: 1, SpaceID: "space", ProjectID: "project", FolderPath: query.FolderPath, QueryID: query.ID, Query: query, Revision: m.SharedProjectQueryRevision(query), UpdatedAt: dal.NormalizeTime(sharedTestTime)}
	var raw map[string]any
	roundTripQueryActivityFirestoreValue(t, client, "codec/query", stored, &raw)
	var got m.SharedProjectQuery
	if err := decodeHostedLifecycleNative(raw, &got); err != nil || !reflect.DeepEqual(got, stored) {
		t.Fatalf("native query semantics changed: %+v %v", got, err)
	}
	receipt := m.SharedProjectQuerySaveReceipt{Version: 1, ActorID: "actor", SpaceID: "space", ProjectID: "project", OperationID: "operation", Kind: "query_save", RequestDigest: watchHash("digest"), CreatedAtUTC: dal.NormalizeTime(sharedTestTime)}
	receipt.Result.Query, receipt.Result.Revision = query, stored.Revision
	raw = nil
	roundTripQueryActivityFirestoreValue(t, client, "codec/receipt", receipt, &raw)
	var saved m.SharedProjectQuerySaveReceipt
	if err := decodeHostedLifecycleNative(raw, &saved); err != nil || !reflect.DeepEqual(saved, receipt) {
		t.Fatalf("native receipt semantics changed: %+v %v", saved, err)
	}
	raw["unregisteredReference"] = "query/hidden"
	if err := decodeHostedLifecycleNative(raw, &saved); !errors.Is(err, datatug.ErrProjectUsageIncomplete) {
		t.Fatal("native unknown source was discarded", err)
	}
}

func TestHostedLifecycleNativeCodecStrictMembersAndShapes(t *testing.T) {
	raw := map[string]any{"Name": "sample", "Values": []any{map[string]any{"Name": "child"}}, "Array": []any{"one"}, "Labels": map[string]any{"team": map[string]any{"Name": "team"}, "empty": nil}, "Bytes": []byte("opaque"), "At": sharedTestTime, "Optional": nil}
	var got hostedCodecExample
	if err := decodeHostedLifecycleNative(raw, &got); err != nil || got.Name != "sample" || got.Labels["team"].Name != "team" || got.Optional != nil || got.hidden != "" || string(got.Bytes) != "opaque" {
		t.Fatalf("native member conversion: %+v %v", got, err)
	}
	body, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var canonical map[string]any
	if json.Unmarshal(body, &canonical) != nil || decodeHostedLifecycleNative(canonical, &got) != nil {
		t.Fatal("owning JSON representation failed")
	}
	for name, change := range map[string]func(map[string]any){
		"unknown":         func(v map[string]any) { v["Other"] = "bad" },
		"ignored":         func(v map[string]any) { v["Ignored"] = "bad" },
		"native ignored":  func(v map[string]any) { v["NativeIgnored"] = "bad" },
		"private":         func(v map[string]any) { v["hidden"] = "bad" },
		"alias duplicate": func(v map[string]any) { v["name"] = "second" },
		"nested scalar":   func(v map[string]any) { v["Values"] = []any{"bad"} },
		"slice scalar":    func(v map[string]any) { v["Values"] = "bad" },
		"map scalar":      func(v map[string]any) { v["Labels"] = "bad" },
		"map element":     func(v map[string]any) { v["Labels"] = map[string]any{"team": "bad"} },
		"typed scalar":    func(v map[string]any) { v["Name"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			v := map[string]any{}
			for k, x := range raw {
				v[k] = x
			}
			change(v)
			if decodeHostedLifecycleNative(v, &hostedCodecExample{}) == nil {
				t.Fatal("malformed native value accepted")
			}
		})
	}
	for _, dst := range []any{nil, &hostedCodecBadEmbedded{}, &hostedCodecCollision{}} {
		if decodeHostedLifecycleNative(map[string]any{}, dst) == nil {
			t.Fatal("unsupported schema accepted", dst)
		}
	}
	if decodeHostedLifecycleNative(map[string]any{"Value": make(chan int)}, &struct{ Value any }{}) == nil {
		t.Fatal("unencodable native value accepted")
	}
	if _, ok := hostedLifecycleJSONValue(map[string]any{}, reflect.TypeOf(map[int]string{}), 0); ok {
		t.Fatal("non-string native keys accepted")
	}
	if _, ok := hostedLifecycleJSONValue(nil, reflect.TypeOf(""), 33); ok {
		t.Fatal("unbounded native nesting")
	}
}
