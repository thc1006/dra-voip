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

package x04

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stepsLog is the driver's steps.txt for steps, each a row's number or
// the word after "row", and the line done.
func stepsLog(steps ...string) string {
	var b strings.Builder
	for _, s := range steps {
		b.WriteString("2026-12-22T01:00:00.000Z row " + s + "\n")
	}
	return b.String() + "2026-12-22T01:00:09.000Z done\n"
}

func TestRecords(t *testing.T) {
	all := rows(0, 20)
	for _, tc := range []struct {
		name, variant, log, want string
	}{
		{"main", "main", stepsLog(all...), "holds"},
		{"other lines", "main", "2026-12-22T01:00:00.000Z up\n2026-12-22T01:00:00.000Z relay-a Pending\n2026-12-22T01:00:00.000Z drain of relay-a done\n" + stepsLog(all...), "holds"},
		{"refuse", "refuse", stepsLog("0", "1", "2", "3", "refuse", "5", "6", "7", "8", "9", "10", "11", "12", "13", "14", "confirm-refused", "20"), "holds"},
		{"row missing", "main", stepsLog(append(rows(0, 6), rows(8, 20)...)...), "void"},
		{"rows swapped", "main", stepsLog(append(append(rows(0, 4), "6", "5"), rows(7, 20)...)...), "void"},
		{"no done", "main", strings.TrimSuffix(stepsLog(all...), "2026-12-22T01:00:09.000Z done\n"), "void"},
		{"other variant", "restart-before-drain", stepsLog(all...), "void"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "steps.txt"), []byte(tc.log), 0o644); err != nil {
				t.Fatal(err)
			}
			o, err := Records(dir, tc.variant)
			if err != nil || o.Kind != "x04-records" || string(o.Result) != tc.want {
				t.Errorf("Records(%s) = %+v, %v; want x04-records %s", tc.variant, o, err, tc.want)
			}
		})
	}
	if o, err := Records(t.TempDir(), "main"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Records() without steps.txt = %+v, %v; want %v", o, err, fs.ErrNotExist)
	}
	if o, err := Records(t.TempDir(), "hold"); err == nil {
		t.Errorf("Records() of variant hold = %+v, nil; want an error", o)
	}
}
