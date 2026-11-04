# Agent rules for datatug/backend

## No DALgo adapter module imports

Backend code talks to databases through the DALgo core module (`github.com/dal-go/dalgo`).
It must not import a separate adapter module, `github.com/dal-go/dalgo2<anything>` (for
example `dalgo2firestore`, `dalgo2logs`), in production code or in tests. Adapters bundled in
the DALgo core module, such as `github.com/dal-go/dalgo/adapters/dalgo2memory` and
`.../dalgo2fs`, are fine: their paths do not start with `github.com/dal-go/dalgo2`.

Founder, 2026-11-04: "Can we also add CIcheck we do not import any dalgo2* adapters?
Somethings simple like maybe regex or just text search?" — "We are OK to import from core
but not from other modules/repos" — "Core has memory and file system adapters I believe".

Enforced by `internal/architecture/no_adapter_imports_test.go`, which plain `go test ./...`
runs in CI. It text-searches every `.go` file outside `testdata/` and `vendor/` and fails
when:

- a file imports a separate adapter module and is not on `adapterImportDebt`;
- a file on `adapterImportDebt` no longer imports one (delete the entry);
- go.mod's direct `dalgo2*` requirements differ from the modules the listed files import.

`adapterImportDebt` records the files that already imported adapters when the check was
added. It is debt to remove: never add an entry, only delete them as files move off the
adapters.
