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

// Command dra-voip-node is the DRA driver of VoIP endpoint blocks on one
// node: it publishes the blocks of the record the node owns and prepares
// them for relay Pods.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// terminationLog is where the kubelet reads why the container ended.
var terminationLog = "/dev/termination-log"

// options are the command line.
type options struct {
	node, source, kubeconfig string
	namespaces               []string
	metrics                  netip.AddrPort // the metrics listener's, if valid
	handoverWait             time.Duration
	phaseFile, podUID        string
}

// commitErrorExit is the exit status of a node that stopped on a commit
// whose outcome is unknown; its next start settles the commit.
const commitErrorExit = 90

// run returns 2 for a usage error and exitStatus when the node stops on
// an error, which also goes to the termination log.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "state" {
		return state.Command(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "probe" {
		return probe(args[1:], stderr)
	}
	f := flag.NewFlagSet("dra-voip-node", flag.ContinueOnError)
	f.SetOutput(stderr)
	nodeName := f.String("node-name", os.Getenv("NODE_NAME"), "the Node this runs on (default $NODE_NAME)")
	source := f.String("witness-source", "", "kamailio, or none for witnesses without Kamailio (required)")
	namespaces := f.String("managed-namespaces", "", "comma-separated namespaces whose relay Pods get blocks (required)")
	kubeconfig := f.String("kubeconfig", "", "kubeconfig file; in a Pod, the in-cluster config")
	metricsAddr := f.String("metrics-address", "", "IP:port of the metrics listener, the node's address the inventory names; none if empty")
	handoverWait := f.Duration("handover-wait", 0, "how long to wait for another dra-voip-node on the node to release its lock; 0 fails at once")
	phaseFile := f.String("phase-file", "", "file for dra-voip-node probe: waiting, then holding once the node has opened state.db; none if empty")
	podUID := f.String("pod-uid", os.Getenv("POD_UID"), "this Pod's UID, named in each /readyz answer (default $POD_UID)")
	if err := f.Parse(args); err != nil {
		return 2
	}
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "dra-voip-node: %v\n", err) }
	switch {
	case f.NArg() > 0:
		warn(fmt.Errorf("unexpected argument %q", f.Arg(0)))
		return 2
	case *nodeName == "":
		warn(fmt.Errorf("no --node-name and no $NODE_NAME"))
		return 2
	case !slices.Contains([]string{v1alpha1.WitnessSourceKamailio, v1alpha1.WitnessSourceNone}, *source):
		warn(fmt.Errorf("--witness-source %q is not %s or %s", *source, v1alpha1.WitnessSourceKamailio, v1alpha1.WitnessSourceNone))
		return 2
	case *namespaces == "":
		warn(fmt.Errorf("no --managed-namespaces"))
		return 2
	case *handoverWait < 0:
		warn(fmt.Errorf("--handover-wait %v is negative", *handoverWait))
		return 2
	case *phaseFile != "" && *podUID == "":
		warn(fmt.Errorf("--phase-file needs --pod-uid or $POD_UID, which its probe checks"))
		return 2
	}
	managed, err := kube.ParseManagedNamespaces(*namespaces)
	if err != nil {
		warn(err)
		return 2
	}
	var metrics netip.AddrPort
	if *metricsAddr != "" {
		metrics, err = netip.ParseAddrPort(*metricsAddr)
		// One of the node's addresses, so that no media address serves it.
		if err == nil && (metrics.Addr().Unmap().IsUnspecified() || metrics.Addr().Zone() != "" || metrics.Port() == 0) {
			err = errors.New("not one address and port")
		}
		if err != nil {
			warn(fmt.Errorf("--metrics-address %q: %w", *metricsAddr, err))
			return 2
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	o := options{node: *nodeName, source: *source, kubeconfig: *kubeconfig, namespaces: managed, metrics: metrics,
		handoverWait: *handoverWait, phaseFile: *phaseFile, podUID: *podUID}
	if err := serve(ctx, o, stdout); err != nil {
		warn(err)
		_ = os.WriteFile(terminationLog, []byte(err.Error()), 0o644)
		return exitStatus(err)
	}
	return 0
}

// exitStatus is the exit status of a node that stopped on err.
func exitStatus(err error) int {
	if ce, ok := errors.AsType[*state.CommitError](err); ok && ce.Unknown {
		return commitErrorExit
	}
	if re, ok := errors.AsType[*state.RefusalError](err); ok {
		return re.Report.Verdict.ExitCode()
	}
	return 1
}
