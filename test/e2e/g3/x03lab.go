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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// LabRestart is what X03's lab run adds around the restart: the
// ControlTerms before and after, the SetAuthorities after, and Kamailio's
// sets and candidates as kamcmd listed them before and after.
type LabRestart struct {
	TermsBefore, TermsAfter          []v1alpha1.ControlTerm
	Sets                             []v1alpha1.SetAuthority
	KamailioSets, KamailioCandidates KamailioList
}

// KamailioList is one of Kamailio's lists before and after the restart, as
// x03lab.sh wrote it.
type KamailioList struct{ Before, After string }

// TermRaised judges x03-term-raised: the restart raised the ControlTerm's
// term, and the executor acknowledged the new term. kept is why the term
// may stay as it was, if it may. A lower term fails even then.
func TermRaised(l LabRestart, kept string) g1.Observation {
	if len(l.TermsBefore) != 1 || len(l.TermsAfter) != 1 {
		return g1.NewObservation("x03-term-raised", nil, []string{fmt.Sprintf("%d ControlTerms before the restart, %d after, not one each",
			len(l.TermsBefore), len(l.TermsAfter))})
	}
	b, a := l.TermsBefore[0], l.TermsAfter[0]
	if kept != "" && a.Spec.Term >= b.Spec.Term {
		return g1.NewObservation("x03-term-raised", nil, []string{kept})
	}
	var fails []string
	if a.Spec.Term <= b.Spec.Term {
		fails = append(fails, fmt.Sprintf("term %d after the restart, %d before", a.Spec.Term, b.Spec.Term))
	}
	if a.Status.FenceAck.Term != a.Spec.Term {
		fails = append(fails, fmt.Sprintf("the executor acknowledged term %d after the restart, not %d", a.Status.FenceAck.Term, a.Spec.Term))
	}
	return g1.NewObservation("x03-term-raised", fails, nil)
}

// FenceFirst judges x03-fence-first: no set was applied at a term above
// the executor's fence, and none at the fenced term before the fence. It
// sees only each set's last apply and the last fence, to the second they
// record, and voids when no set was applied at the fenced term.
func FenceFirst(l LabRestart) g1.Observation {
	if len(l.TermsAfter) != 1 {
		return g1.NewObservation("x03-fence-first", nil, []string{fmt.Sprintf("%d ControlTerms after the restart, not one", len(l.TermsAfter))})
	}
	ack := l.TermsAfter[0].Status.FenceAck
	fenced, err := time.Parse(time.RFC3339Nano, ack.Time)
	if err != nil {
		return g1.NewObservation("x03-fence-first", nil, []string{"the fence's time: " + err.Error()})
	}
	var fails, voids []string
	applied := false
	for _, s := range l.Sets {
		st := s.Status
		if st.Term > ack.Term {
			fails = append(fails, fmt.Sprintf("set %s was applied at term %d, above the fence at %d", s.Name, st.Term, ack.Term))
			continue
		}
		if st.Term < ack.Term {
			continue
		}
		applied = true
		at, err := time.Parse(time.RFC3339Nano, st.Time)
		switch {
		case err != nil:
			voids = append(voids, fmt.Sprintf("set %s's time: %v", s.Name, err))
		case at.Before(fenced):
			fails = append(fails, fmt.Sprintf("set %s was applied at term %d at %s, before the fence at %s", s.Name, st.Term, st.Time, ack.Time))
		}
	}
	if !applied {
		voids = append(voids, fmt.Sprintf("no set was applied at the fenced term %d", ack.Term))
	}
	return g1.NewObservation("x03-fence-first", fails, voids)
}

// KamailioKept judges x03-kamailio-kept: Kamailio lists the same sets and
// candidates after the restart as before. The new term raises each set's
// revision, so a set's cand value is compared without it. When one of two
// lists is not whole, a block that it has more often is a change too.
func KamailioKept(l LabRestart) g1.Observation {
	var fails, voids []string
	for _, c := range []struct {
		what string
		KamailioList
	}{{"sets", l.KamailioSets}, {"candidates", l.KamailioCandidates}} {
		before, wholeBefore := kamailioBlocks(c.Before)
		after, wholeAfter := kamailioBlocks(c.After)
		if !wholeBefore {
			voids = append(voids, "kamailio-"+c.what+"-before.txt is not a whole list")
		}
		if !wholeAfter {
			voids = append(voids, "kamailio-"+c.what+"-after.txt is not a whole list")
		}
		changed := false
		switch {
		case wholeBefore && len(before) == 0:
			voids = append(voids, "Kamailio listed no "+c.what+" before the restart")
		case wholeBefore && wholeAfter:
			changed = !slices.Equal(before, after)
		case wholeBefore:
			changed = hasMore(after, before)
		case wholeAfter:
			changed = hasMore(before, after)
		}
		if changed {
			fails = append(fails, fmt.Sprintf("Kamailio listed the %s %q before the restart, %q after", c.what, before, after))
		}
	}
	return g1.NewObservation("x03-kamailio-kept", fails, voids)
}

// hasMore reports whether part has a block more often than whole.
func hasMore(part, whole []string) bool {
	left := slices.Clone(whole)
	for _, b := range part {
		i := slices.Index(left, b)
		if i < 0 {
			return true
		}
		left = slices.Delete(left, i, i+1)
	}
	return false
}

// kamailioBlock is a set or an entry of the cand htable as kamcmd prints it.
var kamailioBlock = regexp.MustCompile(`(?m)^\{\n(?:\t.*\n)*\}\n`)

// kamailioBlocks returns the blocks of a list, without the revisions, and
// whether the list is whole: nothing but blocks and x03lab.sh's last line.
// kamcmd exits 0 for an error too, and prints it instead of the list.
func kamailioBlocks(list string) (blocks []string, whole bool) {
	list, whole = strings.CutSuffix(withoutRevisions(list), "listed\n")
	blocks = kamailioBlock.FindAllString(list, -1)
	return blocks, whole && strings.Join(blocks, "") == list
}

// withoutRevisions drops the revision, the first field, from the value of
// each set's item in kamcmd's listing: "value: REV:CAND:CLAIM:EPOCH" after
// a numeric "name:".
func withoutRevisions(s string) string {
	var b strings.Builder
	set := false
	for l := range strings.Lines(s) {
		t := strings.TrimSpace(l)
		if v, ok := strings.CutPrefix(t, "value: "); ok && set {
			_, rest, _ := strings.Cut(v, ":")
			l = strings.Replace(l, v, rest, 1)
		}
		if n, ok := strings.CutPrefix(t, "name: "); ok {
			_, err := strconv.Atoi(n)
			set = err == nil
		}
		b.WriteString(l)
	}
	return b.String()
}

// readLabRestart reads the files that x03lab.sh adds in dir.
func readLabRestart(dir string) (LabRestart, error) {
	var l LabRestart
	var before, after v1alpha1.ControlTermList
	var sets v1alpha1.SetAuthorityList
	for name, v := range map[string]any{"controlterms-before.json": &before, "controlterms-after.json": &after, "setauthorities-after.json": &sets} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return l, err
		}
	}
	l.TermsBefore, l.TermsAfter, l.Sets = before.Items, after.Items, sets.Items
	for name, s := range map[string]*string{"sets-before": &l.KamailioSets.Before, "sets-after": &l.KamailioSets.After,
		"candidates-before": &l.KamailioCandidates.Before, "candidates-after": &l.KamailioCandidates.After} {
		// KamailioKept voids a list that is not there.
		b, err := os.ReadFile(filepath.Join(dir, "kamailio-"+name+".txt"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return l, err
		}
		*s = string(b)
	}
	return l, nil
}
