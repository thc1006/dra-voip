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
// cluster's endpoint IPs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const usage = `usage: dra-voip-plan enroll -realm REALM -ip IP -node NODE
           -machine-uuid-from virsh|file -source DOMAIN|FILE [-incarnation N]
       dra-voip-plan reenroll -realm REALM -ip IP -node NODE
           -machine-uuid UUID -incarnation N

enroll creates the EndpointOwnership REALM.IP, owned by NODE. The machine's
UUID comes from virsh domuuid of a libvirt domain, or from a file such as a
copy of a kind node container's /kind/product_uuid, and must be the Node's
systemUUID. To create a record that disappeared again, give the incarnation
its node reports with -incarnation.

reenroll appends an owner to the record REALM.IP: NODE, with the machine UUID
and incarnation that the node reports in its log or Events; copy them from
there, since reenroll checks only that the UUID is the Node's systemUUID, not
that the node reported these values. The same write acknowledges the record's
conflicts; run again, it appends nothing.

Exit status: 0 on success, 1 on failure, 2 for a usage error.`

func main() { os.Exit(Main(os.Args[1:], os.Stdout, os.Stderr)) }

// newClient connects to the cluster; a seam for tests.
var newClient = func() (plan.Client, error) {
	return nil, errors.New("this build has no cluster client")
}

var subcommands = map[string]func(context.Context, []string, io.Writer) error{
	"enroll":   enroll,
	"reenroll": reenroll,
}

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
		if missing == nil && fl.DefValue == "" && fl.Value.String() == "" {
			missing = usageError{fmt.Errorf("-%s is required", fl.Name)}
		}
	})
	return missing
}

// checkIP checks a record's IP as an endpoint's local IP.
// TODO: check the realm too, with the endpoint package's realm rule once
// that rule is settled and exported.
func checkIP(ip string) error {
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
	if err := parse(f, args); err != nil {
		return err
	}
	if o.Incarnation < 0 {
		return usageError{fmt.Errorf("-incarnation %d is negative", o.Incarnation)}
	}
	if err := checkIP(o.LocalIP); err != nil {
		return err
	}
	m, err := plan.MachineUUID(ctx, from, source)
	if err != nil {
		return err
	}
	o.MachineUUID = m
	c, err := newClient()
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
	f.Int64Var(&o.Incarnation, "incarnation", 0, "")
	if err := parse(f, args); err != nil {
		return err
	}
	if o.Incarnation < 1 {
		return usageError{fmt.Errorf("-incarnation %d is below 1", o.Incarnation)}
	}
	if err := checkIP(o.LocalIP); err != nil {
		return err
	}
	c, err := newClient()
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
