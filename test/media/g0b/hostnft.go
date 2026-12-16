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

package g0b

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/labctl"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// LabTable is the lab bridge's chains pre and post, where G0b and G3 inject.
var LabTable = g0a.NFTTable{Name: "bridge dravoip_lab", Chain: "pre", OutChain: "post", Host: lab.HostRole, Check: lab.LintInjection}

// The files of a run's host injections, under its injections directory.
const (
	injectionsFile = "injections/injections.json"
	nftclockSum    = "injections/nftclock.sha256"
	nftclockStderr = "injections/nftclock.stderr"
	tableAfter     = "lab/after/nft-table.json"
)

// hostCommand makes the root nftclock's command; tests replace it.
var hostCommand = exec.CommandContext

// mediaMatch selects, on the lab bridge, the UDP that UA ua of call c
// sends to the media ports of the call's relay (11.2).
func mediaMatch(t topology.Topology, c g0a.Call, ua string) (string, error) {
	u, err := t.UA(ua)
	if err != nil {
		return "", err
	}
	relay, err := t.Relay(t.Sets[c.Caller])
	if err != nil {
		return "", err
	}
	vm, err := lab.G0b().HostOf(ua)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`iifname %q ip saddr %s ip daddr %s udp dport %d-%d`, lab.MediaTap(vm.Name), u.IP, relay.IP, relay.MediaMin, relay.MediaMax), nil
}

// portBlockRule drops the media call c's caller sends, under comment id
// (11.2, M20).
func portBlockRule(t topology.Topology, c g0a.Call, id string) (string, error) {
	match, err := mediaMatch(t, c, c.Caller)
	return fmt.Sprintf(`add rule bridge dravoip_lab pre %s counter drop comment "dravoip:%s"`, match, id), err
}

// preBlockRelayRule drops what call c's relay sends the callee from its
// media ports, under T5's pre-block (11.2).
func preBlockRelayRule(t topology.Topology, c g0a.Call) (string, error) {
	callee, err := t.UA(c.Callee)
	if err != nil {
		return "", err
	}
	relay, err := t.Relay(t.Sets[c.Caller])
	if err != nil {
		return "", err
	}
	vm, err := lab.G0b().HostOf(relay.Name)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`add rule bridge dravoip_lab pre iifname %q ip saddr %s ip daddr %s udp sport %d-%d counter drop comment "dravoip:%s"`,
		lab.MediaTap(vm.Name), relay.IP, callee.IP, relay.MediaMin, relay.MediaMax, g0a.PreBlockID), nil
}

// hostNFT is the nftclock of a run that injects on the lab host, with
// what it injected and the command that ends T1's hold.
type hostNFT struct {
	d       Deps
	dir     string
	nft     *g0a.NFT
	ins     []runjson.Injection
	release string
}

// startHostNFT starts nftclock -netlink as root on the lab host, the one
// beside g0run, for run directory dir, once the lab table holds no rule of an
// earlier injection, only its probe and anti-spoofing rules, and keeps
// nftclock's SHA-256.
func startHostNFT(ctx context.Context, d Deps, dir string) (*hostNFT, error) {
	before, err := d.sudo(ctx, "nft", "-s", "list", "table", "bridge", "dravoip_lab")
	if err != nil {
		return nil, err
	}
	for l := range strings.Lines(string(before)) {
		if strings.Contains(l, `comment "dravoip:`) && !strings.Contains(l, `"dravoip:probe"`) && !strings.Contains(l, `"dravoip:spoof-`) {
			return nil, fmt.Errorf("the lab table holds a rule of an earlier run: %s", strings.TrimSpace(l))
		}
	}
	bin, err := lab.Tool("nftclock")
	var sum string
	if err == nil {
		sum, err = lab.FileSHA256(bin)
	}
	if err == nil {
		err = os.MkdirAll(filepath.Join(dir, "injections"), 0o755)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, nftclockSum), []byte(sum+"\n"), 0o644)
	}
	if err != nil {
		return nil, err
	}
	c, err := lab.Sudo(lab.SudoCall{Argv: []string{bin, "-netlink"}}, d.StateDir)
	if err != nil {
		return nil, err
	}
	n, err := g0a.AttachNFT(ctx, func(ctx context.Context, stderr io.Writer) (io.WriteCloser, io.ReadCloser, func() error, error) {
		cmd := hostCommand(ctx, c.Argv[0], c.Argv[1:]...)
		cmd.Stderr = stderr
		in, ierr := cmd.StdinPipe()
		out, oerr := cmd.StdoutPipe()
		if err := errors.Join(ierr, oerr); err != nil {
			return nil, nil, nil, err
		}
		return in, out, cmd.Wait, cmd.Start()
	}, LabTable, dir)
	if n == nil {
		return nil, err
	}
	return &hostNFT{d: d, dir: dir, nft: n}, err
}

// InjectOnHost runs inject with nftclock -netlink as root on the lab
// host for run directory dir, as a G0b run injects, and then ends
// nftclock as stop does: the lab table is kept with its counters and the
// build's table loaded again, which drops what inject loaded.
func InjectOnHost(ctx context.Context, d Deps, dir string, inject func(*g0a.NFT) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// nftclock outlives ctx, so that inject can still read its drops'
	// counts after SIGINT or SIGTERM; stop ends it by closing its input.
	// Canceling would kill only sudo, not the nftclock it runs.
	h, err := startHostNFT(context.WithoutCancel(ctx), d, dir)
	if h == nil {
		return err
	}
	if err == nil {
		err = inject(h.nft)
	}
	// The table is restored also after SIGINT or SIGTERM canceled ctx.
	sctx, cancel := stopContext(ctx)
	defer cancel()
	_, serr := h.stop(sctx)
	return errors.Join(err, serr)
}

// hold drops what match selects from now on, until an unblock (T1).
func (h *hostNFT) hold(match string) (err error) {
	h.release, err = h.nft.Hold(g0a.UnblockID, match)
	return err
}

// atTimes waits for the connect and does each of ts at its time after it.
func atTimes(ctx context.Context, d Deps, connect func(context.Context) (time.Time, error), ts []g0a.Timed, do func(g0a.Timed) error) error {
	at, err := connect(ctx)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if err := d.Sleep(ctx, at.Add(t.After).Sub(d.Now())); err != nil {
			return err
		}
		if err := do(t); err != nil {
			return err
		}
	}
	return nil
}

// load loads t's rule, an unblock as the release of the hold. A rule nft
// did not take is recorded, not an error.
func (h *hostNFT) load(t g0a.Timed) error {
	rule := t.Rule
	if t.Kind == "unblock" {
		// The release resets the count, which Counter keeps in the
		// readings.
		_, _ = h.nft.Counter(t.ID)
		rule = h.release
	}
	in, err := h.nft.Inject(t.ID, t.Kind, rule)
	h.ins = append(h.ins, in)
	return err
}

// stop reads the counter of each injected rule, which did not exist before
// the call, and ends nftclock. It then keeps the lab table with its
// counters and loads the table of the build again, which drops the
// injected rules: the table must list as loaded. It returns the
// injections.
func (h *hostNFT) stop(ctx context.Context) ([]runjson.Injection, error) {
	var errs []error
	for i, in := range h.ins {
		if in.Kind == "unblock" {
			continue // its rule has counted only since the release
		}
		n, err := h.nft.Counter(string(in.ID))
		if err != nil {
			errs = append(errs, fmt.Errorf("counter of injection %s: %w", in.ID, err))
			continue
		}
		h.ins[i].NFTCounter = &runjson.NFTCounter{After: n}
	}
	stderr, err := h.nft.Close()
	errs = append(errs, err, os.WriteFile(filepath.Join(h.dir, nftclockStderr), []byte(stderr), 0o644))
	after, err := h.d.sudo(ctx, "nft", "-j", "list", "table", "bridge", "dravoip_lab")
	if err == nil {
		err = os.MkdirAll(filepath.Join(h.dir, "lab", "after"), 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(h.dir, tableAfter), after, 0o600)
	}
	errs = append(errs, err)
	if err := labctl.RestoreTable(ctx, h.d.env(), h.d.Build.BuildID); err != nil {
		errs = append(errs, fmt.Errorf("restore the lab table: %w", err))
	}
	return h.ins, errors.Join(errs...)
}
