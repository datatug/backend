// Command backfill-project-storage sets the storage field on existing project
// records and on the project briefs in users/{uid}/ext/datatug. It only ever
// adds the missing field, so a second run changes nothing. Without -apply it
// reports what it would write. The Firestore runner is behind a build tag:
//
//	go run -tags backfill ./cmd/backfill-project-storage -project <id> [-apply]
package main

import (
	"errors"
	"fmt"
	"os"
)

var (
	run  = func() error { return errors.New("build with -tags backfill") }
	exit = os.Exit
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		exit(1)
	}
}
