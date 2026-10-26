package models4datatug

import "github.com/dal-go/record"

// GlobalExtensionKey owns private DataTug records and deployment-wide indexes.
// Space-owned project and usage authority use their existing Space extension.
func GlobalExtensionKey() *record.Key { return record.NewKeyWithID("ext", "datatug") }
