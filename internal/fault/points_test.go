/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package fault

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestPointNamesComplete(t *testing.T) {
	// The crash points of the steps, then those of state.db and of the
	// file writer.
	want := []string{
		"prepare/after-intent",
		"prepare/after-witness",
		"prepare/after-base-read",
		"prepare/after-cas",
		"prepare/cdi-write",
		"prepare/config-write",
		"prepare/readback",
		"prepare/before-commit",
		"prepare/before-reply",
		"unprepare/revoke-write",
		"unprepare/after-revoke",
		"unprepare/after-cdi-delete",
		"unprepare/after-config-delete",
		"authorize/after-intent",
		"authorize/after-cas",
		"confirm/before-write",
		"sync/after-cas",
		"heartbeat/after-cas",
		"reconcile/row5-files",
		"wid/after-chunk-reseal",
		"create/after-open",
		"create/before-rename",
		"files/after-tmp-fsync",
		"files/after-rename",
		"files/after-dir-fsync",
		"start/register-early",
		"files/after-claims-dir-fsync",
		"files/delete-own-after-abandon",
		"corrupt/after-new-db",
		"corrupt/after-swap",
		"corrupt/after-archive-rename",
		"store/commit-error-before",
		"store/commit-error-after",
		"journal/write",
		"journal/sync",
		"gate/offer-admitted",
		"gate/offer-before-exchange",
		"drain/before-close",
		"gate/request-read",
		"gate/offer-reply-lost",
		"gate/offer-reply-held",
		"gate/own-delete-held",
		"relay/before-child",
		"gate/rollback-reply-held",
		"executor/apply-before-write",
		"executor/apply-before-ack",
		"executor/fence-before-ack",
		"executor/fence-after-ack",
	}
	if !slices.Equal(all, want) {
		t.Errorf("points\n%q\nwant\n%q", all, want)
	}
}

// Every point is fired by a call outside the tests, so that faults.json
// cannot name a point that never fires.
func TestPointsCalled(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "points.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	point := map[string]string{} // by constant name
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
			for _, s := range g.Specs {
				v := s.(*ast.ValueSpec)
				point[v.Names[0].Name], _ = strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
			}
		}
	}
	called := map[string]bool{}
	for _, root := range []string{"../../cmd", "../../internal", "../../pkg"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok && slices.Contains([]string{"Point", "PointData", "PointCall"}, faultName(c.Fun)) && len(c.Args) > 0 {
					called[point[faultName(c.Args[0])]] = true
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range all {
		if !called[p] {
			t.Errorf("no call outside the tests fires %s", p)
		}
	}
}

// faultName returns Name of the expression fault.Name, or "".
func faultName(e ast.Expr) string {
	if s, ok := e.(*ast.SelectorExpr); ok {
		if x, ok := s.X.(*ast.Ident); ok && x.Name == "fault" {
			return s.Sel.Name
		}
	}
	return ""
}
