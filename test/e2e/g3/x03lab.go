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
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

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

// TermRaised judges x03-term-raised: the restart r raised the ControlTerm's
// term, and the executor acknowledged the term. Without a voip-controller
// that is Ready only a lower term fails, and without a restart one that
// stayed as it was does not.
func TermRaised(l LabRestart, r Restart) g1.Observation {
	if len(l.TermsAfter) != 1 {
		return g1.NewObservation("x03-term-raised", nil, []string{fmt.Sprintf("%d ControlTerms after the restart, not one", len(l.TermsAfter))})
	}
	a, before := l.TermsAfter[0], int64(0)
	if len(l.TermsBefore) == 1 {
		before = l.TermsBefore[0].Spec.Term
	}
	ready := oneReady(r)
	var fails, voids []string
	switch {
	case len(l.TermsBefore) != 1:
		voids = append(voids, fmt.Sprintf("%d ControlTerms before the restart, not one", len(l.TermsBefore)))
	case a.Spec.Term < before, a.Spec.Term == before && ready && restarted(r):
		fails = append(fails, fmt.Sprintf("term %d after the restart, %d before", a.Spec.Term, before))
	case a.Spec.Term == before && ready:
		voids = append(voids, "no restart of voip-controller's one Pod was seen, so no new term is expected")
	}
	switch {
	case !ready:
		voids = append(voids, "no one Pod of voip-controller is Ready after the restart, so no new term is expected")
	case a.Status.FenceAck.Term != a.Spec.Term:
		fails = append(fails, fmt.Sprintf("the executor acknowledged term %d after the restart, not %d", a.Status.FenceAck.Term, a.Spec.Term))
	}
	return g1.NewObservation("x03-term-raised", fails, voids)
}

// oneReady reports whether voip-controller has one Pod after r, and it is Ready.
func oneReady(r Restart) bool {
	return len(r.After.Controllers) == 1 && podReady(r.After.Controllers[0]) == corev1.ConditionTrue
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

// SetsCurrent judges x03-sets-current: each set is at the ControlTerm's
// term, and Kamailio holds its last revision. Unless voip-controller has
// one Pod, and it is Ready, a set that is behind only voids.
func SetsCurrent(l LabRestart, r Restart) g1.Observation {
	const kind = "x03-sets-current"
	if len(l.TermsAfter) != 1 || len(l.Sets) == 0 {
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("%d ControlTerms and %d sets after the restart", len(l.TermsAfter), len(l.Sets))})
	}
	var fails, voids []string
	for _, s := range l.Sets {
		term, want, got := l.TermsAfter[0].Spec.Term, s.Spec, s.Status
		applied := want.Term == term && got.Term == term && got.Revision == want.Revision
		why := fmt.Sprintf("set %s at term %d: spec has term %d, revision %d; status term %d, revision %d, %s",
			s.Name, term, want.Term, want.Revision, got.Term, got.Revision, got.ReadBack)
		switch {
		case applied && got.ReadBack == "Matched":
		case oneReady(r), applied && got.ReadBack == "Mismatched":
			fails = append(fails, why)
		default:
			voids = append(voids, why)
		}
	}
	return g1.NewObservation(kind, fails, voids)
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

// labFiles are the files that x03lab.sh adds.
var labFiles = []string{"controlterms-before.json", "controlterms-after.json", "setauthorities-after.json",
	"kamailio-sets-before.txt", "kamailio-sets-after.txt", "kamailio-candidates-before.txt", "kamailio-candidates-after.txt"}

// readLabRestart reads the files that x03lab.sh adds in dir, and notes
// those that it cannot read in unread.
func readLabRestart(dir string, unread g1.Unread) LabRestart {
	var l LabRestart
	var before, after v1alpha1.ControlTermList
	var sets v1alpha1.SetAuthorityList
	for name, v := range map[string]any{"controlterms-before.json": &before, "controlterms-after.json": &after, "setauthorities-after.json": &sets} {
		unread.Note(name, readJSON(filepath.Join(dir, name), v))
	}
	l.TermsBefore, l.TermsAfter, l.Sets = before.Items, after.Items, sets.Items
	for name, s := range map[string]*string{"kamailio-sets-before.txt": &l.KamailioSets.Before, "kamailio-sets-after.txt": &l.KamailioSets.After,
		"kamailio-candidates-before.txt": &l.KamailioCandidates.Before, "kamailio-candidates-after.txt": &l.KamailioCandidates.After} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		unread.Note(name, err)
		*s = string(b)
	}
	return l
}
