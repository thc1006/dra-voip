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

package executor

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// Executor holds the executor's flock on its directory, so that one
// executor at a time writes the record there and talks to Kamailio.
type Executor struct {
	// UAList is the file of Kamailio's UA list; empty, Run reloads none.
	UAList string

	// mu runs Fence, Apply, Reopen, Recover, Reenable and Witness one at a
	// time: an apply that read an older term must not write Kamailio after
	// a fence.
	mu   sync.Mutex
	dir  string
	lock *os.File
	ctl  Ctl
	db   Database
	kube Kube
	// connect fails if this host cannot connect to a member's URL.
	connect func(member string) error
	// lost is the error that found the record lost, at term lostTerm of the
	// ControlTerm lostUID, whose recovery nonce was lostNonce, if any. Once
	// set, the executor applies nothing until Kamailio restarts or an
	// administrator recovers it.
	lost      error
	lostTerm  int64
	lostUID   types.UID
	lostNonce string
	// foundLost is the ControlTerm that markLost first read for this loss,
	// or nil.
	foundLost *v1alpha1.ControlTerm
	// behind is the ControlTerm when checkTerm first found it behind this
	// record.
	behind *v1alpha1.ControlTerm
	// acked and ackedUID are the term and ControlTerm of a fenceAck that the
	// record does not say yet.
	acked    int64
	ackedUID types.UID
	// admission is the reason the ControlTerm's status last gave, and
	// warned the reason of the last Warning Event.
	admission, warned string
	// clockWarned says that the last evidence reading found evt's now late.
	clockWarned bool
	// readInc and readErr are the result of the last read of Kamailio's
	// incarnation; ctlDown is when those reads began to fail and ctlTicks
	// how many ticks failed since. unknownWhy is the reason of the last
	// Unknown this executor wrote or found, and checked says whether it
	// knows the ControlTerm's admission: not at its start, nor after a
	// failed write of Unknown or its end. closed says whether a close left
	// Closed or ClosedUnconfirmed there after the last answered read of a
	// tick and the last setGate.
	readInc    string
	readErr    error
	ctlDown    time.Time
	ctlTicks   int
	unknownWhy string
	checked    bool
	closed     bool
	// gateClosed is when setGate first confirmed auth_ready 0 since its last 1.
	gateClosed time.Time
	// loaded is the incarnation that reloaded the set database since a row was added.
	loaded string
	// used is the incarnation that unused found with a dialog.
	used    string
	retries map[Row]retry
	// unread says that closeUnread could not confirm its mark in Kamailio.
	unread bool
	// lowest is the ControlTerm of the lowest term read since the record could
	// not be read, or nil. lowRead says that it has what an earlier executor
	// left in Kamailio.
	lowest  *v1alpha1.ControlTerm
	lowRead bool
	// ping fails if the relay of a member does not answer, and relays has
	// what the last round found of each member's URL.
	ping   func(ctx context.Context, member string) error
	relays map[string]heard
	// rows is the set database as writeRows last read and wrote it.
	rows []Row
	// marked says that Mark is done since the executor's start, and
	// recordMarked that it is for the relays of the record.
	marked, recordMarked bool
	// noRelay is the number of calls in the last CallWithoutRelay Warning.
	noRelay int64
	// unlisted has the rows without a SetAuthority at the last Reenable.
	unlisted map[Row]bool
	// refused is the reason of each record's last refusal Warning.
	refused map[string]string
	uas     uaList
	// snapped is when Snapshot last tried a count, snapErr its error, and
	// snapLast the last RelayEpoch it tried to write.
	snapped  time.Time
	snapErr  error
	snapLast string
	// reinvitesRead is when countReinvites last read Kamailio's counts.
	reinvitesRead time.Time
}

// Open takes the flock on dir/lock for an executor that calls Kamailio
// through ctl, writes its set database db and uses the API through k. The
// lock file is never removed: a second executor that removed and made it
// again would hold a lock of its own.
func Open(dir string, ctl Ctl, db Database, k Kube) (*Executor, error) {
	l, err := state.LockFile(filepath.Join(dir, "lock"))
	if err != nil {
		return nil, err
	}
	return &Executor{dir: dir, lock: l, ctl: ctl, db: db, kube: k, connect: connectUDP, ping: pingUDP, retries: map[Row]retry{}, relays: map[string]heard{}, refused: map[string]string{}}, nil
}

// Close releases the flock.
func (e *Executor) Close() error { return e.lock.Close() }
