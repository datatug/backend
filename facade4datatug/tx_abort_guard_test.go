// Copyright 2026 Sneat.co
package facade4datatug

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// txAbortGuardNames are the identifiers this package gives a transaction.
var txAbortGuardNames = map[string]bool{"tx": true, "rwTx": true}

var txAbortGuardSentinel = regexp.MustCompile(`^Err[A-Z]\w*$`)

// TestTransactionErrorsKeepTheirAbort guards against masking a transaction
// read's error with a bare sentinel. A sentinel returned in place of a
// contention abort (Firestore ABORTED, dalgo2memory ErrTransactionConflict)
// hides it from the transaction runner, which then fails the call instead of
// retrying it. It flags `if err != nil … { return …, ErrX }` where err came
// from a call given the transaction; such a site returns keepTxAbort(ErrX, err).
func TestTransactionErrorsKeepTheirAbort(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found = append(found, txAbortMaskingSites(fset, file)...)
	}
	sort.Strings(found)
	for _, site := range found {
		t.Errorf("%s masks a transaction error with a bare sentinel: return keepTxAbort(sentinel, err)", site)
	}
}

// txAbortMaskingSites lists every masking site in file.
func txAbortMaskingSites(fset *token.FileSet, file *ast.File) (found []string) {
	ast.Inspect(file, func(n ast.Node) bool {
		var list []ast.Stmt
		switch block := n.(type) {
		case *ast.BlockStmt:
			list = block.List
		case *ast.CaseClause:
			list = block.Body
		case *ast.CommClause:
			list = block.Body
		default:
			return true
		}
		for i, stmt := range list {
			var previous ast.Stmt
			if i > 0 {
				previous = list[i-1]
			}
			for ifStmt, ok := stmt.(*ast.IfStmt); ok; ifStmt, ok = ifStmt.Else.(*ast.IfStmt) {
				if sentinel := txAbortMaskedSentinel(ifStmt, previous); sentinel != "" {
					found = append(found, fset.Position(ifStmt.Pos()).String()+" "+sentinel)
				}
				previous = nil // An else-if's own Init is the only assignment it can test.
			}
		}
		return true
	})
	return found
}

// txAbortMaskedSentinel names the bare sentinel ifStmt returns in place of a
// transaction call's error, and that error, or "".
func txAbortMaskedSentinel(ifStmt *ast.IfStmt, previous ast.Stmt) string {
	if len(ifStmt.Body.List) == 0 {
		return ""
	}
	ret, ok := ifStmt.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) == 0 {
		return ""
	}
	last, ok := ret.Results[len(ret.Results)-1].(*ast.Ident)
	if !ok || !txAbortGuardSentinel.MatchString(last.Name) {
		return ""
	}
	for _, source := range []ast.Stmt{ifStmt.Init, previous} {
		assign, ok := source.(*ast.AssignStmt)
		if !ok {
			continue
		}
		for _, errName := range txAbortCallErrors(assign) {
			if txAbortTestsNotNil(ifStmt.Cond, errName) {
				return last.Name + " " + errName
			}
		}
	}
	return ""
}

// txAbortCallErrors names the error variables assign sets from a call that is
// given a transaction.
func txAbortCallErrors(assign *ast.AssignStmt) (names []string) {
	if len(assign.Rhs) != 1 {
		return nil
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok || !txAbortTouchesTx(call) {
		return nil
	}
	for _, lhs := range assign.Lhs {
		if id, ok := lhs.(*ast.Ident); ok && strings.HasSuffix(strings.ToLower(id.Name), "err") {
			names = append(names, id.Name)
		}
	}
	return names
}

// txAbortTouchesTx reports whether call is a transaction method or is passed
// the transaction, directly or inside an argument expression.
func txAbortTouchesTx(call *ast.CallExpr) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok && txAbortGuardNames[id.Name] {
			return true
		}
	}
	touches := false
	for _, arg := range call.Args {
		ast.Inspect(arg, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false
			}
			if id, ok := n.(*ast.Ident); ok && txAbortGuardNames[id.Name] {
				touches = true
			}
			return !touches
		})
	}
	return touches
}

// txAbortTestsNotNil reports whether cond contains `name != nil`.
func txAbortTestsNotNil(cond ast.Expr, name string) (tests bool) {
	ast.Inspect(cond, func(n ast.Node) bool {
		if b, ok := n.(*ast.BinaryExpr); ok && b.Op == token.NEQ {
			if id, ok := b.X.(*ast.Ident); ok && id.Name == name {
				if nilID, ok := b.Y.(*ast.Ident); ok && nilID.Name == "nil" {
					tests = true
				}
			}
		}
		return !tests
	})
	return tests
}
