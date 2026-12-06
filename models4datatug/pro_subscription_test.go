package models4datatug

import (
	"testing"
	"time"
)

func TestProSubscriptionKeysAndObservation(t *testing.T) {
	startKey := NewProStartKey("space-1", "start-1")
	if got, want := startKey.String(), "spaces/space-1/ext/datatug/proStarts/start-1"; got != want {
		t.Fatalf("start key = %q, want %q", got, want)
	}
	liveKey := NewProSubscriptionKey("space-1", true)
	if got, want := liveKey.String(), "spaces/space-1/ext/datatug/proSubscription/live"; got != want {
		t.Fatalf("live key = %q, want %q", got, want)
	}
	testKey := NewProSubscriptionKey("space-1", false)
	if got, want := testKey.String(), "spaces/space-1/ext/datatug/proSubscription/test"; got != want {
		t.Fatalf("test key = %q, want %q", got, want)
	}
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	sub := ProSubscription{StripeObservedAt: at}
	if !sub.ObservedAt().Equal(at) {
		t.Fatalf("ObservedAt = %v, want %v", sub.ObservedAt(), at)
	}
	if !QueryActivityEdit.Valid() || !QueryActivityExecutionDispatched.Valid() || QueryActivityKind("other").Valid() {
		t.Fatal("QueryActivityKind.Valid returned unexpected result")
	}
	if validActivityDigest("short") || validActivityDigest("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA") {
		t.Fatal("validActivityDigest accepted invalid digest")
	}
}
