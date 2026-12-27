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

package g2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// TermFence judges term-fence. With voip-controller stopped, the driver
// raised the ControlTerm's term as voip-controller would and wrote a
// withdrawal of a candidate at the term before, then one at an older
// revision: the executor refused the first and the API server the second,
// and Kamailio's sets stayed as they were. The voip-controller that started
// next raised the term once more, and the executor fenced to it before it
// applied a set of it, and then every set.
func TermFence(dir string) error {
	const name = "term-fence"
	var before, raised, last v1alpha1.ControlTerm
	var stale, kept v1alpha1.SetAuthority
	var sets v1alpha1.SetAuthorityList
	object := func(file string, v any) error { return ReadJSON(dir, filepath.Join(name, file), v) }
	err := errors.Join(object("controlterm-before.json", &before), object("controlterm-raised.json", &raised), object("controlterm-after.json", &last),
		object("stale.json", &stale), object("stale-after.json", &kept), object("sets-after.json", &sets))
	file := func(file string) []byte {
		b, ferr := os.ReadFile(filepath.Join(dir, name, file))
		err = errors.Join(err, ferr)
		return b
	}
	log, older := file("executor.log"), file("older.txt")
	was, is := file("cand-before.txt"), file("cand-after.txt")
	terms, seen := file("controlterms-watch.json"), file("sets-watch.json")
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	set := func(sa v1alpha1.SetAuthority) bool { return sa.Name == stale.Name }
	if !slices.ContainsFunc(sets.Items, set) || !strings.Contains(string(was), fmt.Sprint(stale.Spec.SetID)) {
		return fmt.Errorf("setup: sets-after.json has no %s, or Kamailio did not have it before the older writes: %q", stale.Name, was)
	}
	t := raised.Spec.Term
	if t != before.Spec.Term+1 || raised.Status.FenceAck.Term != t || stale.Spec.Term != before.Spec.Term || stale.Spec.Candidate {
		return fmt.Errorf("setup: the term went from %d to %d, fenced to %d, and the stale write has term %d and candidate %v",
			before.Spec.Term, t, raised.Status.FenceAck.Term, stale.Spec.Term, stale.Spec.Candidate)
	}
	var errs []error
	if want := fmt.Sprintf("set %d: refused term %d: the ControlTerm has %d,", stale.Spec.SetID, stale.Spec.Term, t); !strings.Contains(string(log), want) {
		errs = append(errs, fmt.Errorf("the executor's log has no %q", want))
	}
	if kept.Spec != stale.Spec || kept.Status.Revision >= stale.Spec.Revision {
		errs = append(errs, fmt.Errorf("the executor acknowledged revision %d of %s after the write of revision %d at the older term",
			kept.Status.Revision, stale.Name, stale.Spec.Revision))
	}
	if !strings.Contains(string(older), "spec.revision grows with every change of the spec") {
		errs = append(errs, fmt.Errorf("the write of an older revision was not refused for it: %q", older))
	}
	if !bytes.Equal(was, is) {
		errs = append(errs, fmt.Errorf("the sets in Kamailio were %q before the older writes and %q after them", was, is))
	}
	if last.Spec.Term <= t || last.Status.FenceAck.Term != last.Spec.Term {
		errs = append(errs, fmt.Errorf("a new voip-controller left term %d, fenced to %d, want one above %d", last.Spec.Term, last.Status.FenceAck.Term, t))
	}
	for _, sa := range sets.Items {
		if sa.Status.ReadBack != "Matched" || sa.Status.Revision != sa.Spec.Revision || sa.Spec.Term != 0 && sa.Status.Term != last.Spec.Term {
			errs = append(errs, fmt.Errorf("%s has revision %d of term %d, %s, in Kamailio, want revision %d of term %d",
				sa.Name, sa.Status.Revision, sa.Status.Term, sa.Status.ReadBack, sa.Spec.Revision, last.Spec.Term))
		}
	}
	return errors.Join(append(errs, fencedFirst(last.Spec.Term, terms, seen))...)
}

// fencedFirst returns an error unless the first version in terms, a watch
// of the ControlTerm, whose fenceAck has term came before the first one
// in sets, a watch of the SetAuthorities, that acknowledges a set of term.
func fencedFirst(term int64, terms, sets []byte) error {
	fence, err := firstVersion(terms, func(ct *v1alpha1.ControlTerm) bool { return ct.Status.FenceAck.Term >= term })
	if err != nil {
		return fmt.Errorf("the fence to term %d: %w", term, err)
	}
	set, err := firstVersion(sets, func(sa *v1alpha1.SetAuthority) bool { return sa.Status.Term >= term })
	if err != nil {
		return fmt.Errorf("a set of term %d: %w", term, err)
	}
	if set < fence {
		return fmt.Errorf("a set of term %d was applied at version %d, before the fence at %d", term, set, fence)
	}
	return nil
}

// firstVersion returns the resourceVersion of the first object in watch, the
// output of kubectl get --watch --output-watch-events -o json, that match
// takes.
func firstVersion[T metav1.Object](watch []byte, match func(T) bool) (uint64, error) {
	dec := json.NewDecoder(bytes.NewReader(watch))
	for {
		var ev struct{ Object T }
		// The watch was stopped, perhaps in an object.
		if err := dec.Decode(&ev); err == io.EOF || err == io.ErrUnexpectedEOF {
			return 0, errors.New("the watch has none")
		} else if err != nil {
			return 0, err
		}
		if match(ev.Object) {
			return strconv.ParseUint(ev.Object.GetResourceVersion(), 10, 64)
		}
	}
}
