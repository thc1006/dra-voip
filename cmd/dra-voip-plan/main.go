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

// Command dra-voip-plan writes the EndpointOwnership records of the
// cluster's endpoint IPs and the administrator's requests to the nodes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const usage = `usage: dra-voip-plan enroll -realm REALM -ip IP -node NODE
           -machine-uuid-from virsh|file -source DOMAIN|FILE
           -statement TEXT|-incarnation N [-kubeconfig FILE]
       dra-voip-plan reenroll -realm REALM -ip IP -node NODE
           -machine-uuid UUID -incarnation N [-fencing-ref REF]
           [-kubeconfig FILE]
       dra-voip-plan preflight -exec podman|ssh
           [-inventory FILE [-node-metrics-port N]] [-kubeconfig FILE]
       dra-voip-plan postinstall-check -exec podman|ssh
           [-inventory FILE [-node-metrics-port N]] [-kubeconfig FILE]
       dra-voip-plan plan -inventory FILE -o FILE
       dra-voip-plan add-block -plan FILE -record NAME -witness-source kamailio|none
           [-address-partitions [-revocation-ref REF]] [-kubeconfig FILE]
       dra-voip-plan retire -record NAME -block DEVICE -witness-source kamailio|none
           [-kubeconfig FILE]
       dra-voip-plan release-range -record NAME -advertised-ip IP -first PORT
           [-kubeconfig FILE]
       dra-voip-plan ack-conflicts -record NAME [-kubeconfig FILE]
       dra-voip-plan transfer -realm REALM -ip IP -node NODE -machine-uuid UUID
           [-fencing-ref REF] -statement TEXT [-kubeconfig FILE]
       dra-voip-plan clear-holder -node NODE -block DEVICE -claim-uid UID
           [-kubeconfig FILE]
       dra-voip-plan drain|end-calls|force-stop -relay NAMESPACE/NAME|-node NODE
           [-kubeconfig FILE]

enroll creates the EndpointOwnership REALM.IP, owned by NODE. The machine's
UUID comes from virsh domuuid of a libvirt domain, or from a file such as a
copy of a kind node container's /kind/product_uuid, and must be the Node's
systemUUID. TEXT states that no other machine served the address, or that the
one that did is fenced; the record keeps it as the fencing reference. With
TEXT, enroll refuses while a relay runs on a block that no record has. To
create a record that disappeared again, give the incarnation its node reports
with -incarnation; enroll checks that the node sent it in a ReenrollNeeded
Event on its Node. enroll, reenroll and transfer refuse a record that a node
reports in such an Event at a later incarnation than N, or at N for another
machine, and quote the Event; for transfer, N is that of the last owner.
Without -incarnation, enroll refuses any record that a node so reports.

reenroll appends an owner to the record REALM.IP: NODE, with the machine UUID
and incarnation that the node reports in its log and in a ReenrollNeeded Event
on its Node. It checks that the UUID is the Node's systemUUID and that the
node sent such an Event with these values. When the record's last owner is
another machine, REF names the record of that one's fencing. The same write
acknowledges the record's conflicts; it refuses while another machine has an
OlderOwner conflict that is not acknowledged. Run again, it writes nothing,
and fails if the record has more conflicts since.

preflight checks a cluster before dra-voip is installed or upgraded, running
a copy of itself on each node: with podman exec in the kind node container,
or with ssh and sudo on the host, of the node's name. It checks the ports and
nft counters of the recorded blocks and, with -inventory, of those that the
inventory FILE adds. A node that has no recorded block and is not in FILE gets
a warning. With -inventory, it also checks that the cluster has each node of
FILE, that ip_unprivileged_port_start on it is the one in FILE, and with
-node-metrics-port that FILE lists, under the node's metrics, the listener of
the chart value node.metricsPort N: TCP on the Node's first InternalIP.
It does not check the cluster's DeviceClasses: helm install does, except for
those listed in uncheckedDeviceClasses.

postinstall-check checks the cluster after dra-voip is installed or upgraded
and before it is used, the same way: the node items of preflight again, with
/readyz held by dra-voip-node, and that dra-voip-node and voip-controller are
Ready with one witness source. With -inventory, and -node-metrics-port, it
checks the inventory as preflight does. It also checks the relay ledger of
each managed namespace. It does not try the state directory again:
dra-voip-node uses it, and checks it at each start. A warning says that it
does not check the nodes' Pod log directories.

plan checks the blocks of an inventory FILE and writes each record's blocks,
named by device name, to a new file -o. It prints a line for each wrong field
or collision and then writes nothing.

add-block appends to the record NAME the blocks that the plan FILE, written by
plan, has for it after the ones it has, unless one collides with a block of any
record in the cluster, or a relay runs on a block that neither a record nor the
plan has, or on one of these blocks on another node or machine than the
record's owner, or at a later incarnation. It checks all this again after the
write and fails on any; run again, it does not report a relay of an earlier
owner. Run one add-block at a time in a cluster. With -witness-source kamailio,
the cluster's witness source, it first creates the SetAuthority of each planned
block's set and waits for the Kamailio executor to load the sets, one each 10
seconds: up to two minutes, and 12 seconds more for each set. Run it again to
finish one that timed out. Run the nft install script on the record's node
again before relays use the new blocks. With -address-partitions, for a cluster
with the chart value node.addressPartitions, it first gives the media ports of
each planned block that is not retired to the record in the AddressPartition of
the block's advertised address, and stops if another record has one of them.
Run it so for every record before that value is set; it then writes only the
ranges. Ports that another record had need -revocation-ref REF, which names the
evidence that the ingress no longer forwards them there.

retire sets retired on the block DEVICE of the record NAME. With
-witness-source kamailio, once the record's node reports the block Retired,
it also disables the block's set and waits up to two minutes for the
Kamailio executor; until then the set stays enabled for the calls still on
it, so run retire again after the node reports it. ack-conflicts sets the
record's conflictAck to its number of conflicts.

release-range takes the media ports that start at PORT of the advertised
address IP from the record NAME, once the node reports that the record's
blocks on them retired clean, so that another record can have them. It fails
and names the ports if the record has some of them in effect again.

transfer hands the record REALM.IP to NODE on the machine UUID after the old
machine was fenced: REF names the record of its fencing, such as the
hypervisor's destroy, and TEXT states that it has no other copy. Back to the
same machine, TEXT alone will do; each further transfer needs a new REF. It
retires the claims the old node's relays held in the record's blocks, refuses
while a Pod uses one, and acknowledges the record's conflicts in the same
write, except an OlderOwner conflict: it refuses until the record is
reenrolled or ack-conflicts has acknowledged that one.

clear-holder creates a HolderRelease that asks the dra-voip-node of NODE to
clear the claim UID holding the block DEVICE, for when kubelet will never
unprepare it, as after kubelet lost its checkpoint. The node clears it only
when the block is Prepared, Cleaning or Cooling, or when the claim's grant of
it has no known outcome yet. In both cases neither the API nor kubelet's
checkpoint may have the claim, and no socket may hold the block's ports;
otherwise the node refuses with the reason. Run again, it prints the result
the node wrote; delete a refused HolderRelease to ask again.

drain creates a RelayDrain that asks voip-controller to drain the relay Pod
NAME, or every relay on NODE, also those that start there later, with you as
its requester. Cordon the node first. Run again, it prints the request's
conditions. end-calls asks voip-controller in that request to end the calls
still on the draining relays once more, and force-stop to stop them.

The subcommands that reach the cluster use -kubeconfig, or else
$KUBECONFIG, ~/.kube/config or the in-cluster configuration.

Exit status: 0 on success, 1 on failure, 2 for a usage error.`

func main() { os.Exit(Main(os.Args[1:], os.Stdout, os.Stderr)) }

// newClient connects to the cluster; a seam for tests.
var newClient = func(kubeconfig string) (plan.Client, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	eo, err := kube.NewEO(cfg)
	if err != nil {
		return nil, err
	}
	re, err := kube.NewRelayEpochs(cfg)
	if err != nil {
		return nil, err
	}
	return plan.NewClient(kc, eo, re), nil
}

// newKube connects to the cluster; a seam for tests.
var newKube = func(kubeconfig string) (kubernetes.Interface, plan.Records, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, nil, err
	}
	kc, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, err
	}
	eo, err := kube.NewEO(cfg)
	return kc, eo, err
}

// newSets connects to the cluster; a seam for tests.
var newSets = func(kubeconfig string) (plan.Sets, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	// voip-controller's limits: at 5 QPS add-block to a record of 101
	// blocks takes 39 s.
	cfg.QPS, cfg.Burst = 50, 100
	return kube.NewSetAuthorities(cfg)
}

// setsOf returns the SetAuthorities that dra-voip-plan writes with witness
// source source: none without Kamailio.
func setsOf(source, kubeconfig string) (plan.Sets, error) {
	switch source {
	case v1alpha1.WitnessSourceNone:
		return nil, nil
	case v1alpha1.WitnessSourceKamailio:
		return newSets(kubeconfig)
	}
	return nil, usageError{fmt.Errorf("-witness-source %q is not %s or %s", source, v1alpha1.WitnessSourceKamailio, v1alpha1.WitnessSourceNone)}
}

// newPartitions connects to the cluster; a seam for tests.
var newPartitions = func(kubeconfig string) (plan.Partitions, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	return kube.NewAddressPartitions(cfg)
}

// releases creates and reads HolderReleases; *kube.HolderReleases is one.
type releases interface {
	Create(ctx context.Context, hr *v1alpha1.HolderRelease) (*v1alpha1.HolderRelease, error)
	Get(ctx context.Context, name string) (*v1alpha1.HolderRelease, error)
}

// newReleases connects to the cluster; a seam for tests.
var newReleases = func(kubeconfig string) (releases, error) {
	cfg, err := kube.RESTConfig(kubeconfig)
	if err != nil {
		return nil, err
	}
	return kube.NewHolderReleases(cfg)
}

// nodeExec reaches the nodes and collectHost probes the node it runs on;
// seams for tests.
var (
	nodeExec    = plan.NodeExec
	collectHost = plan.CollectHost
)

// self returns the binary that preflight runs on the nodes; a seam for tests.
var self = func() ([]byte, error) {
	p, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return os.ReadFile(p)
}

var subcommands = map[string]func(context.Context, []string, io.Writer) error{
	"enroll":            enroll,
	"reenroll":          reenroll,
	"preflight":         preflight,
	"postinstall-check": postinstallCheck,
	"plan":              planBlocks,
	"add-block":         addBlock,
	"retire":            retire,
	"release-range":     releaseRange,
	"ack-conflicts":     ackConflicts,
	"transfer":          transfer,
	"clear-holder":      clearHolder,
	"drain":             drain,
	"end-calls":         endCalls,
	"force-stop":        forceStop,
	"node-facts":        nodeFacts,
}

// optional marks a string flag that may be left empty.
const optional = "optional"

type usageError struct{ error }

// Main runs the subcommand named in args and returns the exit status.
func Main(args []string, stdout, stderr io.Writer) int {
	prefix := "dra-voip-plan"
	var err error
	switch {
	case len(args) == 0:
		err = usageError{errors.New("no subcommand")}
	case subcommands[args[0]] == nil:
		err = usageError{fmt.Errorf("unknown subcommand %q", args[0])}
	default:
		prefix += " " + args[0]
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err = subcommands[args[0]](ctx, args[1:], stdout)
	}
	if err == nil {
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
	if _, ok := errors.AsType[usageError](err); ok {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	return 1
}

// parse parses args into f. String flags without a default are required.
func parse(f *flag.FlagSet, args []string) error {
	f.SetOutput(io.Discard)
	if err := f.Parse(args); err != nil {
		return usageError{err}
	}
	if f.NArg() > 0 {
		return usageError{fmt.Errorf("unexpected argument %q", f.Arg(0))}
	}
	var missing error
	f.VisitAll(func(fl *flag.Flag) {
		if missing == nil && fl.DefValue == "" && fl.Value.String() == "" && fl.Usage != optional {
			missing = usageError{fmt.Errorf("-%s is required", fl.Name)}
		}
	})
	return missing
}

// checkName checks a record's realm and IP as an endpoint's realm and
// local IP.
func checkName(realm, ip string) error {
	if err := endpoint.ParseRealm(realm); err != nil {
		return usageError{fmt.Errorf("-realm %q: %w", realm, err)}
	}
	if _, err := endpoint.ParseIPv4(ip); err != nil {
		return usageError{fmt.Errorf("-ip %q: %w", ip, err)}
	}
	return nil
}

func enroll(ctx context.Context, args []string, stdout io.Writer) error {
	var o plan.EnrollOptions
	var from, source string
	f := flag.NewFlagSet("enroll", flag.ContinueOnError)
	f.StringVar(&o.Realm, "realm", "", "")
	f.StringVar(&o.LocalIP, "ip", "", "")
	f.StringVar(&o.Node, "node", "", "")
	f.StringVar(&from, "machine-uuid-from", "", "")
	f.StringVar(&source, "source", "", "")
	f.Int64Var(&o.Incarnation, "incarnation", 0, "")
	f.StringVar(&o.Statement, "statement", "", optional)
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	if o.Incarnation < 0 {
		return usageError{fmt.Errorf("-incarnation %d is negative", o.Incarnation)}
	}
	if err := checkName(o.Realm, o.LocalIP); err != nil {
		return err
	}
	m, err := plan.MachineUUID(ctx, from, source)
	if err != nil {
		return err
	}
	o.MachineUUID = m
	c, err := newClient(*kubeconfig)
	if err != nil {
		return err
	}
	if err := plan.Enroll(ctx, c, o); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "enrolled %s.%s\n", o.Realm, o.LocalIP)
	return err
}

func reenroll(ctx context.Context, args []string, stdout io.Writer) error {
	var o plan.ReenrollOptions
	f := flag.NewFlagSet("reenroll", flag.ContinueOnError)
	f.StringVar(&o.Realm, "realm", "", "")
	f.StringVar(&o.LocalIP, "ip", "", "")
	f.StringVar(&o.Node, "node", "", "")
	f.StringVar(&o.MachineUUID, "machine-uuid", "", "")
	f.StringVar(&o.FencingRef, "fencing-ref", "", optional)
	f.Int64Var(&o.Incarnation, "incarnation", 0, "")
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	if o.Incarnation < 1 {
		return usageError{fmt.Errorf("-incarnation %d is below 1", o.Incarnation)}
	}
	if err := checkName(o.Realm, o.LocalIP); err != nil {
		return err
	}
	c, err := newClient(*kubeconfig)
	if err != nil {
		return err
	}
	a, err := plan.Reenroll(ctx, c, o)
	if err != nil {
		return err
	}
	did := "appended"
	if !a.Appended {
		did = "already the last owner:"
	}
	_, err = fmt.Fprintf(stdout, "reenrolled %s.%s: %s node %s at incarnation %d; conflictAck %d to %d (%d conflicts acknowledged)\n",
		o.Realm, o.LocalIP, did, o.Node, o.Incarnation, a.From, a.To, a.To-a.From)
	return err
}

func preflight(ctx context.Context, args []string, stdout io.Writer) error {
	return checkCluster(ctx, "preflight", plan.Preflight, "installed", args, stdout)
}

func postinstallCheck(ctx context.Context, args []string, stdout io.Writer) error {
	return checkCluster(ctx, "postinstall-check", plan.PostinstallCheck, "used", args, stdout)
}

// checkCluster runs check, preflight's or postinstall-check's, and prints
// its report; on a failure dra-voip must not be what.
func checkCluster(ctx context.Context, name string,
	check func(context.Context, kubernetes.Interface, plan.Records, plan.Exec, []byte, *plan.Inventory) (plan.Report, error),
	what string, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	via := f.String("exec", "", "")
	in := f.String("inventory", "", optional)
	port := f.Uint("node-metrics-port", 0, optional)
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	ex, err := nodeExec(*via)
	if err != nil {
		return usageError{err}
	}
	if *port > 65535 || *port != 0 && *in == "" {
		return usageError{errors.New("-node-metrics-port is a port, and needs -inventory")}
	}
	var inv *plan.Inventory
	if *in != "" {
		if inv, err = plan.Load(*in); err != nil {
			return err
		}
	}
	probe, err := self()
	if err != nil {
		return err
	}
	kc, rs, err := newKube(*kubeconfig)
	if err != nil {
		return err
	}
	r, err := check(ctx, kc, rs, ex, probe, inv)
	if err != nil {
		return err
	}
	if inv != nil {
		m, err := plan.MetricsAddress(ctx, kc, inv, uint16(*port))
		if err != nil {
			return err
		}
		r = append(r, m...)
	}
	if err := r.Write(stdout); err != nil {
		return err
	}
	if !r.OK() {
		return fmt.Errorf("an item failed; dra-voip must not be %s", what)
	}
	return nil
}

func planBlocks(_ context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("plan", flag.ContinueOnError)
	in := f.String("inventory", "", "")
	out := f.String("o", "", "")
	if err := parse(f, args); err != nil {
		return err
	}
	inv, err := plan.Load(*in)
	if err != nil {
		return err
	}
	o, err := plan.Plan(inv)
	if err != nil {
		return err
	}
	if err := plan.WriteOutput(*out, o); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "planned %d records into %s\n", len(o.Records), *out)
	return err
}

func addBlock(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("add-block", flag.ContinueOnError)
	planFile := f.String("plan", "", "")
	name := f.String("record", "", "")
	source := f.String("witness-source", "", "")
	partitions := f.Bool("address-partitions", false, "")
	ref := f.String("revocation-ref", "", optional)
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	if *ref != "" && !*partitions {
		return usageError{errors.New("-revocation-ref needs -address-partitions")}
	}
	sets, err := setsOf(*source, *kubeconfig)
	if err != nil {
		return err
	}
	var claims *plan.Claimer
	if *partitions {
		parts, err := newPartitions(*kubeconfig)
		if err != nil {
			return err
		}
		claims = &plan.Claimer{Partitions: parts, RevocationRef: *ref}
	}
	out, sum, err := plan.LoadOutput(*planFile)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "plan %s sha256 %x\n", *planFile, sum); err != nil {
		return err
	}
	c, err := newClient(*kubeconfig)
	if err != nil {
		return err
	}
	added, err := plan.AddBlock(ctx, c, sets, claims, out, *name)
	if err != nil {
		return err
	}
	if len(added) == 0 {
		if _, err := fmt.Fprintf(stdout, "%s has every block of the plan\n", *name); err != nil {
			return err
		}
	}
	for _, b := range added {
		if _, err := fmt.Fprintf(stdout, "added %s to %s\n", b.Name, *name); err != nil {
			return err
		}
	}
	if err := printAcks(ctx, stdout, sets, out, *name); err != nil {
		return err
	}
	if len(added) == 0 {
		return nil
	}
	_, err = fmt.Fprintln(stdout, "install the nft counters of the new blocks on the record's node before relays use them")
	return err
}

// printAcks prints the Kamailio executor's acknowledgement of the set of
// each block that the plan gives record name.
func printAcks(ctx context.Context, stdout io.Writer, sets plan.Sets, out *plan.Output, name string) error {
	if sets == nil {
		return nil
	}
	acks, err := plan.Acks(ctx, sets, out, name)
	if err != nil {
		return err
	}
	for _, sa := range acks {
		s := sa.Status
		if _, err := fmt.Fprintf(stdout, "%s acknowledged revision %d, incarnation %s, read back %s at %s\n",
			sa.Name, s.Revision, s.Incarnation, s.ReadBack, s.Time); err != nil {
			return err
		}
	}
	return nil
}

func retire(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("retire", flag.ContinueOnError)
	name := f.String("record", "", "")
	block := f.String("block", "", "")
	source := f.String("witness-source", "", "")
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	sets, err := setsOf(*source, *kubeconfig)
	if err != nil {
		return err
	}
	c, err := newClient(*kubeconfig)
	if err != nil {
		return err
	}
	did, err := plan.Retire(ctx, c, *name, *block)
	if err != nil {
		return err
	}
	was := "retired"
	if !did {
		was = "was retired already:"
	}
	if _, err := fmt.Fprintf(stdout, "%s block %s of %s\n", was, *block, *name); err != nil || sets == nil {
		return err
	}
	did, err = plan.DisableSet(ctx, c, sets, *name, *block)
	switch {
	case errors.Is(err, plan.ErrNotRetired):
		_, err = fmt.Fprintf(stdout, "the set of block %s stays enabled until its node reports the block Retired; run retire again then\n", *block)
	case err != nil:
	case did:
		_, err = fmt.Fprintf(stdout, "disabled the set of block %s\n", *block)
	default:
		_, err = fmt.Fprintf(stdout, "the set of block %s was disabled already\n", *block)
	}
	return err
}

func releaseRange(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("release-range", flag.ContinueOnError)
	name := f.String("record", "", "")
	ip := f.String("advertised-ip", "", "")
	first := f.Int64("first", 0, "")
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	if *first == 0 {
		return usageError{errors.New("-first is required")}
	}
	c, err := newClient(*kubeconfig)
	if err != nil {
		return err
	}
	parts, err := newPartitions(*kubeconfig)
	if err != nil {
		return err
	}
	did, err := plan.ReleaseRange(ctx, c, parts, *name, *ip, *first)
	if err != nil {
		return err
	}
	was := "released"
	if !did {
		was = "was released already:"
	}
	_, err = fmt.Fprintf(stdout, "%s the range of %s that starts at %s port %d\n", was, *name, *ip, *first)
	return err
}

func ackConflicts(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("ack-conflicts", flag.ContinueOnError)
	name := f.String("record", "", "")
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	c, err := newClient(*kubeconfig)
	if err != nil {
		return err
	}
	a, err := plan.AckConflicts(ctx, c, *name)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s: conflictAck %d to %d (%d conflicts acknowledged)\n", *name, a.From, a.To, a.To-a.From)
	return err
}

func transfer(ctx context.Context, args []string, stdout io.Writer) error {
	var o plan.TransferOptions
	f := flag.NewFlagSet("transfer", flag.ContinueOnError)
	f.StringVar(&o.Realm, "realm", "", "")
	f.StringVar(&o.LocalIP, "ip", "", "")
	f.StringVar(&o.Node, "node", "", "")
	f.StringVar(&o.MachineUUID, "machine-uuid", "", "")
	f.StringVar(&o.FencingRef, "fencing-ref", "", optional)
	f.StringVar(&o.Statement, "statement", "", "")
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	if err := checkName(o.Realm, o.LocalIP); err != nil {
		return err
	}
	c, err := newClient(*kubeconfig)
	if err != nil {
		return err
	}
	a, err := plan.Transfer(ctx, c, o)
	if err != nil {
		return err
	}
	did := "transferred"
	if !a.Appended {
		did = "was transferred already:"
	}
	_, err = fmt.Fprintf(stdout, "%s %s.%s to node %s; conflictAck %d to %d (%d conflicts acknowledged)\n",
		did, o.Realm, o.LocalIP, o.Node, a.From, a.To, a.To-a.From)
	return err
}

func clearHolder(ctx context.Context, args []string, stdout io.Writer) error {
	var s v1alpha1.HolderReleaseSpec
	f := flag.NewFlagSet("clear-holder", flag.ContinueOnError)
	f.StringVar(&s.Node, "node", "", "")
	f.StringVar(&s.Block, "block", "", "")
	f.StringVar(&s.ClaimUID, "claim-uid", "", "")
	kubeconfig := f.String("kubeconfig", "", optional)
	if err := parse(f, args); err != nil {
		return err
	}
	if !endpoint.IsDeviceName(s.Block) {
		return usageError{fmt.Errorf("-block %q is not a device name", s.Block)}
	}
	c, err := newReleases(*kubeconfig)
	if err != nil {
		return err
	}
	name := v1alpha1.HolderReleaseName(s.Node, s.Block, s.ClaimUID)
	hr, err := c.Create(ctx, &v1alpha1.HolderRelease{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: s})
	if apierrors.IsAlreadyExists(err) {
		hr, err = c.Get(ctx, name)
	}
	if err != nil {
		return err
	}
	if hr.Spec != s {
		return fmt.Errorf("HolderRelease %s asks for claim %s on block %s of node %s", name, hr.Spec.ClaimUID, hr.Spec.Block, hr.Spec.Node)
	}
	switch hr.Status.Result {
	case "":
		_, err = fmt.Fprintf(stdout, "HolderRelease %s asks dra-voip-node on %s to clear claim %s from block %s; no result yet\n",
			name, s.Node, s.ClaimUID, s.Block)
	case "Cleared":
		_, err = fmt.Fprintf(stdout, "HolderRelease %s: dra-voip-node on %s cleared claim %s from block %s\n", name, s.Node, s.ClaimUID, s.Block)
	default:
		err = fmt.Errorf("HolderRelease %s: %s: %s; delete it to ask again", name, hr.Status.Result, hr.Status.Reason)
	}
	return err
}

// nodeFacts is what preflight runs on each node; it prints JSON.
func nodeFacts(ctx context.Context, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("node-facts", flag.ContinueOnError)
	counters := f.String("counters", "", optional)
	var ports []plan.Ports
	f.Func("ports", optional, func(s string) error {
		for v := range strings.SplitSeq(s, ",") {
			p, err := plan.ParsePorts(v)
			if err != nil {
				return err
			}
			ports = append(ports, p)
		}
		return nil
	})
	installed := f.Bool("installed", false, "")
	if err := parse(f, args); err != nil {
		return err
	}
	h, err := collectHost(ctx, strings.FieldsFunc(*counters, func(r rune) bool { return r == ',' }), ports, *installed)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(h)
}
