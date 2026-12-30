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

package g3

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// readJSON decodes the file into v.
func readJSON(file string, v any) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

// readList decodes the list that kubectl get -o json left in the file into
// v. Without a list and its items, as in {} or a Status, it is an error,
// which leaves the file's directory out.
func readList(file string, v any) error {
	var l struct {
		Kind  string
		Items []json.RawMessage
	}
	err := readJSON(file, &l)
	if err == nil && (!strings.HasSuffix(l.Kind, "List") || l.Items == nil) {
		err = fmt.Errorf("%s has no list, but kind %q", file, l.Kind)
	}
	if err == nil {
		err = readJSON(file, v)
	}
	if err != nil {
		return errors.New(g0a.MaskText(filepath.Dir(file), err.Error()))
	}
	return nil
}

// readReturn reads what nodes_watch and nodes_unwatch left in dir of node,
// or nil if they did not run. pod says whether the component that was to
// come back has a Pod there. A watch that cannot be read did not run
// throughout.
func readReturn(dir, node string, pod bool) (*g1.Return, error) {
	images, err := os.ReadFile(filepath.Join(dir, "image-nodes.txt"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	r := &g1.Return{Pod: pod, Image: slices.Contains(strings.Fields(string(images)), node)}
	nodes, err := g1.Watched[corev1.Node](filepath.Join(dir, "nodes-watch.json"))
	_, werr := os.Stat(filepath.Join(dir, "nodes-whole"))
	r.Whole = err == nil && werr == nil
	for _, n := range nodes {
		if n.Name == node {
			r.Nodes = append(r.Nodes, n)
		}
	}
	return r, nil
}

// decodeCall reads the run.json of a call. What Decode says can be of many
// lines, and a reason has one.
func decodeCall(file string) (runjson.Run, error) {
	f, err := os.Open(file)
	if err != nil {
		return runjson.Run{}, err
	}
	defer func() { _ = f.Close() }() // read-only
	r, err := runjson.Decode(f)
	if err != nil {
		return runjson.Run{}, errors.New(strconv.QuoteToASCII(err.Error()))
	}
	return r, nil
}

// callRun is decodeCall, but a file that is missing or refused gives a
// call whose run check failed, as such a call has no usable evidence.
func callRun(file string) runjson.Run {
	r, err := decodeCall(file)
	if err != nil {
		return runjson.Run{Smoke: []runjson.SmokeCheck{{Name: "run", Error: err.Error()}}}
	}
	return r
}
