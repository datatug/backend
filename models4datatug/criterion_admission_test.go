package models4datatug

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/datatug/datatug-core/pkg/incidents"
	"github.com/datatug/datatug-core/pkg/investigation"
)

func TestDetectiveAcceptedCriterionLosslessSignedStorage(t *testing.T) {
	at := time.Date(2026, 10, 25, 12, 0, 0, 123456789, time.UTC)
	original := incidents.ResolutionCriterion{FinalizedAt: &at, Version: math.MaxInt64, Finalized: true, Enforcement: "required", Scope: incidents.ResolutionScope{Project: incidents.ProjectRef{StoreID: "firestore", ProjectID: "project", Environment: "demo"}, SourceID: "source", Generation: "generation", AffectedInputs: map[string]investigation.TypedValue{"order_id": {Type: "integer", Str: "11045"}}, SessionRef: "session", BagID: "bag", AppliedManifestRef: "manifest"}, CheckID: "check", CheckVersion: math.MaxInt64, DefinitionDigest: "digest", MaxAgeSeconds: 3600}
	stored, err := NewDetectiveAcceptedCriterion(original)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := stored.Core()
	if err != nil || !reflect.DeepEqual(restored, original) {
		t.Fatalf("lossy criterion storage: %v", err)
	}
	before, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("criterion wire shape changed: %s != %s", before, after)
	}
	var cold DetectiveAcceptedCriterion
	if err = json.Unmarshal(after, &cold); err != nil {
		t.Fatal(err)
	}
	restored, err = cold.Core()
	if err != nil || !reflect.DeepEqual(restored, original) {
		t.Fatalf("cold signed criterion lost fields: %v", err)
	}
	for _, tc := range []struct {
		name                  string
		version, checkVersion uint64
	}{{"zero-version", 0, 1}, {"zero-check-version", 1, 0}, {"version-overflow", uint64(math.MaxInt64) + 1, 1}, {"check-version-overflow", 1, uint64(math.MaxInt64) + 1}} {
		t.Run(tc.name, func(t *testing.T) {
			c := original
			c.Version, c.CheckVersion = tc.version, tc.checkVersion
			out, err := NewDetectiveAcceptedCriterion(c)
			if err == nil || out != nil {
				t.Fatal("invalid criterion narrowed into storage")
			}
		})
	}
	for _, tc := range []struct {
		name  string
		value *DetectiveAcceptedCriterion
	}{{"nil", nil}, {"negative-version", &DetectiveAcceptedCriterion{Version: -1, CheckVersion: 1}}, {"zero-version", &DetectiveAcceptedCriterion{Version: 0, CheckVersion: 1}}, {"negative-check-version", &DetectiveAcceptedCriterion{Version: 1, CheckVersion: -1}}, {"zero-check-version", &DetectiveAcceptedCriterion{Version: 1, CheckVersion: 0}}} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tc.value.Core()
			if err == nil || !reflect.DeepEqual(out, incidents.ResolutionCriterion{}) {
				t.Fatal("corrupt signed criterion expanded into authority")
			}
		})
	}
}
