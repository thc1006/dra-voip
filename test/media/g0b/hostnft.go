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
	"bytes"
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
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// labTable is where G0b injects: chain pre of the lab's bridge table, on
// the lab host's clock, the main timeline. Each command must pass
// lab.LintInjection.
var labTable = g0a.NFTTable{Name: "bridge dravoip_lab", Chain: "pre", Host: lab.HostRole, Check: lab.LintInjection}

// The files of a run's host injections, under its injections directory.
const (
	injectionsFile = "injections/injections.json"
	nftclockSum    = "injections/nftclock.sha256"
	nftclockStderr = "injections/nftclock.stderr"
	tableAfter     = "lab/after/nft-table.json"
)

// hostCommand makes the root nftclock's command; tests replace it.
var hostCommand = exec.CommandContext

// portBlockRule drops, on the lab bridge, the UDP that call c's caller
// sends to the media ports of its relay, under comment id (11.2, M20).
func portBlockRule(t topology.Topology, c g0a.Call, id string) (string, error) {
	caller, err := t.UA(c.Caller)
	if err != nil {
		return "", err
	}
	relay, err := t.Relay(t.Sets[c.Caller])
	if err != nil {
		return "", err
	}
	vm, err := lab.G0b().HostOf(c.Caller)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`add rule bridge dravoip_lab pre iifname %q ip saddr %s ip daddr %s udp dport %d-%d counter drop comment "dravoip:%s"`,
		lab.MediaTap(vm.Name), caller.IP, relay.IP, relay.MediaMin, relay.MediaMax, id), nil
}

// hostNFT is the nftclock of a run that injects on the lab host, with
// the lab table's stateless listing from before it and what it injected.
type hostNFT struct {
	d      Deps
	dir    string
	nft    *g0a.NFT
	before []byte
	ins    []runjson.Injection
}

// startHostNFT starts nftclock as root on the lab host, the one beside
// g0run, for run directory dir, once the lab table holds no rule of an
// earlier injection, and keeps nftclock's SHA-256.
func startHostNFT(ctx context.Context, d Deps, dir string) (*hostNFT, error) {
	before, err := d.sudo(ctx, "nft", "-s", "list", "table", "bridge", "dravoip_lab")
	if err != nil {
		return nil, err
	}
	for l := range strings.Lines(string(before)) {
		if strings.Contains(l, `comment "dravoip:`) && !strings.Contains(l, `"dravoip:probe"`) {
			return nil, fmt.Errorf("the lab table holds a rule of an earlier run: %s", strings.TrimSpace(l))
		}
	}
	bin, err := lab.Nftclock()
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
	c, err := lab.Sudo(lab.SudoCall{Argv: []string{bin, "-a", "-nft", "/usr/sbin/nft"}}, d.StateDir)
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
	}, labTable, dir)
	if n == nil {
		return nil, err
	}
	return &hostNFT{d: d, dir: dir, nft: n, before: before}, err
}

// inject waits for the connect and loads each of ts at its time after
// it. A rule nft did not take is recorded, not an error.
func (h *hostNFT) inject(ctx context.Context, connect func(context.Context) (time.Time, error), ts []g0a.Timed) error {
	at, err := connect(ctx)
	if err != nil {
		return err
	}
	for _, t := range ts {
		if err := h.d.Sleep(ctx, at.Add(t.After).Sub(h.d.Now())); err != nil {
			return err
		}
		in, err := h.nft.Inject(t.ID, t.Kind, t.Rule)
		h.ins = append(h.ins, in)
		if err != nil {
			return err
		}
	}
	return nil
}

// stop reads the counter of each injected rule, which did not exist before
// the call, ends nftclock and keeps the injections. It then keeps the lab
// table with its counters and loads the table of the build again, which
// drops the injected rules: the table must list as it did before.
func (h *hostNFT) stop(ctx context.Context) error {
	var errs []error
	for i, in := range h.ins {
		n, err := h.nft.Counter(string(in.ID))
		if err != nil {
			errs = append(errs, fmt.Errorf("counter of injection %s: %w", in.ID, err))
			continue
		}
		h.ins[i].NFTCounter = &runjson.NFTCounter{After: n}
	}
	stderr, err := h.nft.Close()
	errs = append(errs, err, os.WriteFile(filepath.Join(h.dir, nftclockStderr), []byte(stderr), 0o644),
		lab.WriteRecord(filepath.Join(h.dir, injectionsFile), h.ins))
	after, err := h.d.sudo(ctx, "nft", "-j", "list", "table", "bridge", "dravoip_lab")
	if err == nil {
		err = os.MkdirAll(filepath.Join(h.dir, "lab", "after"), 0o700)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(h.dir, tableAfter), after, 0o600)
	}
	errs = append(errs, err)
	text, err := os.ReadFile(filepath.Join(h.d.StateDir, "builds", h.d.Build.BuildID, "table.nft"))
	var c lab.SudoCall
	if err == nil {
		c, err = lab.Sudo(lab.SudoCall{Argv: []string{"nft", "-f", "-"}, Stdin: text}, h.d.StateDir)
	}
	if err == nil {
		_, _, err = h.d.Exec(ctx, c.Argv, c.Stdin)
	}
	var now []byte
	if err == nil {
		now, err = h.d.sudo(ctx, "nft", "-s", "list", "table", "bridge", "dravoip_lab")
	}
	if err == nil && !bytes.Equal(now, h.before) {
		err = errors.New("the lab table lists otherwise after its reload than before the run")
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("restore the lab table: %w", err))
	}
	return errors.Join(errs...)
}
