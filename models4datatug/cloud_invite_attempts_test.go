// Copyright 2026 Sneat.co
package models4datatug

import (
	"strings"
	"testing"
)

func TestNewCloudInviteAttemptsRecordKey(t *testing.T) {
	r, attempts := NewCloudInviteAttemptsRecord("space1", "proj1", "friend", "inv1")
	if attempts == nil || r.Data() != any(attempts) {
		t.Fatalf("record data = %v, want the returned attempts", r.Data())
	}
	key := r.Key()
	if key.Collection() != CloudInviteAttemptsCollection || len(key.ID.(string)) != 64 {
		t.Fatalf("key = %s", key)
	}
	path := key.String()
	if !strings.HasPrefix(path, "spaces/space1/ext/datatug/detectiveProjects/") {
		t.Fatalf("path = %s, want below the project's private root", path)
	}
	if strings.Contains(path, "friend") || strings.Contains(path, "inv1") {
		t.Fatalf("path %s names the caller or the invite", path)
	}
	// One record per caller and invite, with no way to shift the separator.
	for _, other := range [][2]string{{"friend2", "inv1"}, {"friend", "inv2"}, {"friendi", "nv1"}} {
		o, _ := NewCloudInviteAttemptsRecord("space1", "proj1", other[0], other[1])
		if o.Key().String() == path {
			t.Fatalf("%v shares the record of friend+inv1", other)
		}
	}
}
