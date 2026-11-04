// Package architecture holds tests that keep the backend's module boundaries: see AGENTS.md,
// "No DALgo adapter module imports".
package architecture

import (
	"bufio"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// moduleRoot is the repository root, relative to this package.
const moduleRoot = "../.."

// adapterImportPrefix opens a quoted import path naming a separate DALgo adapter module
// (dal-go/dalgo2<engine>). Built by concatenation so this file does not match itself.
// Adapters bundled in the DALgo core module, such as dal-go/dalgo/adapters/dalgo2memory,
// do not start with it and stay allowed.
const adapterImportPrefix = `"github.com/dal-go/` + `dalgo2`

// adapterImportDebt lists the files that imported a separate DALgo adapter module when this
// check was added (git grep on origin/main 891ce1c, 2026-11-04). It is DEBT TO REMOVE, not an
// exemption to extend: never add an entry. When a file stops importing an adapter, the test
// fails until its entry is deleted, so the list can only shrink.
var adapterImportDebt = []string{
	"api4datatug/http_session_context_firestore_integration_test.go",
	"api4datatug/http_shipping_native_context_firestore_integration_test.go",
	"api4datatug/watch_native_integration_test.go",
	"api4datatug/work_firestore_integration_test.go",
	"facade4datatug/criterion_original_log_owner_test.go",
	"facade4datatug/detective_ai_firestore_integration_test.go",
	"facade4datatug/hosted_project_lifecycle_firestore_integration_test.go",
	"facade4datatug/native_semantic_firestore_integration_test.go",
	"facade4datatug/query_activity_drain_test.go",
	"facade4datatug/shared_project_admission_firestore_integration_test.go",
	"facade4datatug/shipping_component_firestore_integration_test.go",
	"facade4datatug/shipping_firestore_integration_test.go",
	"facade4datatug/shipping_original_log.go",
	"facade4datatug/shipping_sql_firestore_integration_test.go",
	"facade4datatug/space_access_envelope_firestore_integration_test.go",
	"facade4datatug/watch_queue_firestore_integration_test.go",
	"googlecloudlogs4datatug/reader.go",
	"googlecloudlogs4datatug/reader_result.go",
	"googlecloudlogs4datatug/reader_test.go",
	"googlecloudlogs4datatug/registry_integration_test.go",
	"infrastructureroots/persistence_firestore_integration_test.go",
}

// adapterImports returns the separate DALgo adapter import paths in src. It is a plain text
// search, so single, grouped and aliased imports all match, whatever the build tags.
func adapterImports(src string) []string {
	var paths []string
	for _, line := range strings.Split(src, "\n") {
		i := strings.Index(line, adapterImportPrefix)
		if i < 0 {
			continue
		}
		rest := line[i+1:]
		if end := strings.IndexByte(rest, '"'); end >= 0 {
			rest = rest[:end]
		}
		paths = append(paths, rest)
	}
	return paths
}

// moduleOf returns the module path of a github.com/dal-go/<module>[/package] import path.
func moduleOf(importPath string) string {
	parts := strings.SplitN(importPath, "/", 4)
	if len(parts) < 3 {
		return importPath
	}
	return strings.Join(parts[:3], "/")
}

// checkAdapterImports compares the adapter imports of files (repository-relative path to
// content) with the debt list. It returns the problems found and the adapter modules imported.
func checkAdapterImports(files map[string]string, debt []string) (problems []string, modules map[string]bool) {
	listed := make(map[string]bool, len(debt))
	for _, f := range debt {
		listed[f] = true
	}
	modules = map[string]bool{}
	importing := map[string]bool{}
	for path, src := range files {
		imports := adapterImports(src)
		if len(imports) == 0 {
			continue
		}
		importing[path] = true
		for _, imp := range imports {
			modules[moduleOf(imp)] = true
		}
		if !listed[path] {
			problems = append(problems, fmt.Sprintf("%s imports %s, a separate DALgo adapter module: import the DALgo core module only (AGENTS.md)", path, strings.Join(imports, ", ")))
		}
	}
	for _, f := range debt {
		if !importing[f] {
			problems = append(problems, fmt.Sprintf("%s no longer imports a DALgo adapter module (or is gone): delete its adapterImportDebt entry", f))
		}
	}
	sort.Strings(problems)
	return problems, modules
}

// directAdapterRequirements returns the separate DALgo adapter modules go.mod requires
// directly, that is without a "// indirect" marker.
func directAdapterRequirements(goMod string) []string {
	modulePrefix := strings.Trim(adapterImportPrefix, `"`)
	var modules []string
	inBlock := false
	sc := bufio.NewScanner(strings.NewReader(goMod))
	for sc.Scan() {
		line := sc.Text()
		fields := strings.Fields(line)
		var module string
		switch {
		case len(fields) == 0:
		case inBlock && fields[0] == ")":
			inBlock = false
		case inBlock:
			module = fields[0]
		case fields[0] == "require" && len(fields) > 1 && fields[1] == "(":
			inBlock = true
		case fields[0] == "require" && len(fields) > 1:
			module = fields[1]
		}
		if strings.HasPrefix(module, modulePrefix) && !strings.Contains(line, "// indirect") {
			modules = append(modules, module)
		}
	}
	return modules
}

// checkGoModAdapters reports direct go.mod adapter requirements that no debt-listed file
// imports, and imported adapter modules go.mod does not require directly.
func checkGoModAdapters(goMod string, imported map[string]bool) []string {
	var problems []string
	required := map[string]bool{}
	for _, m := range directAdapterRequirements(goMod) {
		required[m] = true
		if !imported[m] {
			problems = append(problems, fmt.Sprintf("go.mod requires %s directly but no listed file imports it: run go mod tidy", m))
		}
	}
	for m := range imported {
		if !required[m] {
			problems = append(problems, fmt.Sprintf("%s is imported but not a direct go.mod requirement", m))
		}
	}
	sort.Strings(problems)
	return problems
}

func TestNoDALgoAdapterModuleImports(t *testing.T) {
	files := map[string]string{}
	err := filepath.WalkDir(moduleRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata":
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) != ".go" {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(moduleRoot, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = string(content)
		return nil
	})
	if err != nil {
		t.Fatalf("walk module: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("scanned no .go files: the walk is broken, so the check would pass vacuously")
	}
	problems, modules := checkAdapterImports(files, adapterImportDebt)
	goMod, err := os.ReadFile(filepath.Join(moduleRoot, "go.mod"))
	if err != nil {
		t.Fatalf("read go.mod: %v", err)
	}
	problems = append(problems, checkGoModAdapters(string(goMod), modules)...)
	for _, p := range problems {
		t.Error(p)
	}
}

func TestAdapterImportCheckCatchesKnownViolations(t *testing.T) {
	// Positive controls, so a broken prefix or parser cannot make the scan pass vacuously.
	files := map[string]string{
		"a/new.go":    "package a\n\nimport (\n\t\"fmt\"\n\tfs " + adapterImportPrefix + "firestore\"\n)\n",
		"a/listed.go": "package a\n\nimport " + adapterImportPrefix + "logs/cloudlogging\"\n",
		"a/stale.go":  "package a\n\nimport \"github.com/dal-go/dalgo/dal\"\n",
		"a/core.go":   "package a\n\nimport (\n\t\"github.com/dal-go/dalgo/adapters/dalgo2memory\"\n\t\"github.com/dal-go/dalgo/adapters/dalgo2fs\"\n)\n",
	}
	problems, modules := checkAdapterImports(files, []string{"a/listed.go", "a/stale.go", "a/gone.go"})
	want := []string{"a/gone.go no longer", "a/new.go imports", "a/stale.go no longer"}
	if len(problems) != len(want) {
		t.Fatalf("problems = %q, want %d starting with %q", problems, len(want), want)
	}
	for i, w := range want {
		if !strings.HasPrefix(problems[i], w) {
			t.Errorf("problem %d = %q, want prefix %q", i, problems[i], w)
		}
	}
	modulePrefix := strings.Trim(adapterImportPrefix, `"`)
	if !modules[modulePrefix+"firestore"] || !modules[modulePrefix+"logs"] || len(modules) != 2 {
		t.Errorf("modules = %v, want the firestore and logs adapters", modules)
	}

	goMod := "module m\n\nrequire " + modulePrefix + "logs v0.1.0\n\nrequire (\n\tgithub.com/dal-go/dalgo v0.99.0\n\t" +
		modulePrefix + "firestore v0.10.45\n\t" + modulePrefix + "sql v0.32.2 // indirect\n\t" + modulePrefix + "unused v1.0.0\n)\n"
	if got := strings.Join(directAdapterRequirements(goMod), ","); got != modulePrefix+"logs,"+modulePrefix+"firestore,"+modulePrefix+"unused" {
		t.Errorf("direct adapter requirements = %s", got)
	}
	gm := checkGoModAdapters(goMod, map[string]bool{modulePrefix + "firestore": true, modulePrefix + "logs": true, modulePrefix + "missing": true})
	if len(gm) != 2 || !strings.HasPrefix(gm[0], modulePrefix+"missing is imported") || !strings.HasPrefix(gm[1], "go.mod requires "+modulePrefix+"unused") {
		t.Errorf("go.mod problems = %q, want the missing and the unused adapter", gm)
	}
	if moduleOf("x") != "x" {
		t.Error("moduleOf must return a short path unchanged")
	}
}
