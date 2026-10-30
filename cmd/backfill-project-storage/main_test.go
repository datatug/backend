//go:build !backfill

package main

import "testing"

func TestMain_refusesWithoutTheBuildTag(t *testing.T) {
	code := 0
	exit = func(c int) { code = c }
	main()
	if code != 1 {
		t.Fatalf("exit code = %d", code)
	}
}

func TestMain_success(t *testing.T) {
	previous := run
	defer func() { run = previous }()
	run = func() error { return nil }
	exit = func(int) { t.Fatal("exit called") }
	main()
}
