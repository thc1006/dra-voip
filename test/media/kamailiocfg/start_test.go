//go:build g0a && linux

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

package kamailiocfg_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
)

// rpcStructs reads what kamcmd prints of an RPC reply: { key: value }
// blocks. An error reply has none.
func rpcStructs(out []byte) []map[string]string {
	var all []map[string]string
	for l := range strings.Lines(string(out)) {
		l = strings.TrimSpace(l)
		switch {
		case l == "{":
			all = append(all, map[string]string{})
		case l != "}" && len(all) > 0:
			k, v, _ := strings.Cut(l, ":")
			all[len(all)-1][k] = strings.TrimSpace(v)
		}
	}
	return all
}

// g2 is a Kamailio that runs g2.cfg on the host network.
type g2 struct {
	t    *testing.T
	rt   *containers.Runtime
	name string
	db   string          // its PostgreSQL container
	sock string          // the host directory of its PostgreSQL's socket
	spec containers.Spec // how name runs
	sip  netip.AddrPort  // where it listens for SIP over UDP
	ctl  string          // the host directory of its ctl socket
	rpc  *binrpc.Client  // on that socket
	// early holds the 101 to 199 responses to the last INVITE.
	early [][]byte
	// untilEarly makes invite return the first 101 to 199 response, or
	// nothing after 3 s.
	untilEarly bool
	// sent, when set, runs once request has sent its request.
	sent func()
	// requests holds the sockets of request and dial.
	requests []*net.UDPConn
}

// closeRequests closes the sockets of request and dial. It runs once
// Kamailio is gone: until then it may resend a response to their ports.
func (k *g2) closeRequests() {
	for _, c := range k.requests {
		_ = c.Close()
	}
}

// handedOut holds the ports freePort returned in this process.
var handedOut struct {
	sync.Mutex
	ports map[int]bool
}

// pickPort picks freePort's next try among n ports; a variable for tests.
var pickPort = rand.IntN

// holdPort binds an abstract Unix socket named for port. Unlike a file, the
// name goes with the process that holds it. It is a variable for tests.
var holdPort = func(port int) (net.Listener, error) {
	return net.Listen("unix", fmt.Sprintf("@dravoip-kamailiocfg-port-%d", port))
}

// freePort returns a port on 127.0.0.1 that nothing used for UDP or TCP a
// moment ago and that it never returned before. It is below the ephemeral
// range, so that the sockets other tests bind to port 0 meanwhile do not
// take it before Kamailio or PostgreSQL does. It holds the port until the
// test ends, for copies of the suite that share the host's network.
func freePort(t *testing.T) uint16 {
	t.Helper()
	b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range")
	if err != nil {
		t.Fatal(err)
	}
	low, err := strconv.Atoi(strings.Fields(string(b))[0])
	if err != nil {
		t.Fatal(err)
	}
	if low <= 1024 {
		t.Fatalf("ip_local_port_range starts at %d, which leaves no port below it", low)
	}
	handedOut.Lock()
	defer handedOut.Unlock()
	if handedOut.ports == nil {
		handedOut.ports = map[int]bool{}
	}
	for range 100 {
		port := 1024 + pickPort(low-1024)
		if handedOut.ports[port] {
			continue
		}
		hold, err := holdPort(port)
		if err != nil {
			continue
		}
		u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			_ = hold.Close()
			continue
		}
		_ = u.Close()
		l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			_ = hold.Close()
			continue
		}
		_ = l.Close()
		t.Cleanup(func() { _ = hold.Close() })
		handedOut.ports[port] = true
		return uint16(port)
	}
	t.Fatal("no free port below the ephemeral range")
	return 0
}

// readSchema reads the tables of g2.cfg from the Kamailio image's own schema
// files, once per test process. The version table comes first: each
// module's file adds a row to it.
var readSchema = sync.OnceValues(func() ([]byte, error) {
	rt, err := containers.New()
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf("%sg2cfg-schema-%d", containers.Prefix, os.Getpid())
	args := []string{"run", "--rm", "--pull=never", "--network", "none", "--name", name,
		"--label", "io.dravoip.tool=g2cfg-test", "--entrypoint", "cat", kamailiocfg.Image}
	for _, f := range []string{"standard", "rtpengine", "dialog"} {
		args = append(args, "/usr/share/kamailio/postgres/"+f+"-create.sql")
	}
	ctx, cancel := context.WithTimeout(context.Background(), dbLimit)
	defer cancel()
	out, stderr, err := rt.Cmd(ctx, args...)
	if err != nil && ctx.Err() != nil {
		// The container outlives a podman that was killed.
		err = errors.Join(fmt.Errorf("no tables from the Kamailio image within %v: %w\n%s", dbLimit, err, stderr),
			rt.Remove(context.Background(), name))
	}
	return out, err
})

// dbLimit bounds the runs of readSchema and dataDir and the wait for a
// database to be ready, which can each take over a minute on a busy host.
const dbLimit = 5 * time.Minute

// tarData makes a data directory and prints it as a tar.gz. The image's
// tar -z would wait for any child: as PID 1 it can take the exit of the
// server that ran the init scripts for that of its gzip, and end before gzip
// has written all.
const tarData = `set -eo pipefail; docker-ensure-initdb.sh >&2; tar -c -C "$PGDATA" . | gzip`

// dataDir makes a PostgreSQL data directory with the tables of g2.cfg, from
// the Kamailio image's own schema files, once per test process. It returns
// it as a tar.gz.
var dataDir = sync.OnceValues(func() ([]byte, error) {
	schema, err := readSchema()
	if err != nil {
		return nil, err
	}
	rt, err := containers.New()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "g2schema")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// The image's init script reads the file as the postgres user.
	if err := errors.Join(os.Chmod(dir, 0o755), os.WriteFile(filepath.Join(dir, "g2.sql"), schema, 0o644)); err != nil {
		return nil, err
	}
	// Every test that needs a database waits for this one run.
	ctx, cancel := context.WithTimeout(context.Background(), dbLimit)
	defer cancel()
	name := fmt.Sprintf("%sg2cfg-data-%d", containers.Prefix, os.Getpid())
	out, stderr, err := rt.Cmd(ctx, "run", "--rm", "--pull=never", "--network", "none", "--log-driver", "none",
		"--name", name, "--label", "io.dravoip.tool=g2cfg-test",
		"-v", dir+":/docker-entrypoint-initdb.d:ro", "--tmpfs", pgTmpfs,
		"-e", "POSTGRES_USER=kamailio", "-e", "POSTGRES_DB=kamailio", "-e", "POSTGRES_HOST_AUTH_METHOD=trust",
		kamailiocfg.PostgresImage, "sh", "-c", tarData)
	if err != nil && ctx.Err() != nil {
		// The container outlives a podman that was killed.
		err = errors.Join(fmt.Errorf("no PostgreSQL data directory within %v: %w\n%s", dbLimit, err, stderr),
			rt.Remove(context.Background(), name))
	}
	if err == nil {
		err = readGzip(out)
	}
	return out, err
})

// readGzip reads b to its end, where gzip has the checksum and the length.
func readGzip(b []byte) error {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err == nil {
		_, err = io.Copy(io.Discard, r)
	}
	if err != nil {
		return fmt.Errorf("the PostgreSQL data directory came as a broken tar.gz of %d bytes: %w", len(b), err)
	}
	return nil
}

// pgTmpfs is in place of the PostgreSQL image's volume, which rm -f would
// leave behind.
const pgTmpfs = "/var/lib/postgresql/data:rw,size=512m"

// pgAuth makes the only authentication rule the chart's: peer, with its map.
// The test, which runs as the container's root, is the executor.
const pgAuth = `echo 'local all kamailio peer map=pod' > "$PGDATA/pg_hba.conf"
printf 'pod kamailio kamailio\npod executor kamailio\npod postgres kamailio\n' > "$PGDATA/pg_ident.conf"
printf 'executor:x:0:0::/:\npostgres:x:70:70::/:\nkamailio:x:10002:10002::/:\n' > /etc/passwd
`

// startDB starts the pinned PostgreSQL on a copy of dataDir, on a socket in
// k.sock and without a network, and runs rows, SQL that fills its tables.
func (k *g2) startDB(rows string) {
	t := k.t
	t.Helper()
	data, err := dataDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, b := range map[string][]byte{"data.tar.gz": data, "rows.sql": []byte(rows)} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if k.sock == "" {
		// Not under t.TempDir: the socket's path must fit in 108 bytes.
		if k.sock, err = os.MkdirTemp("", "g2pg"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(k.sock) })
		// As an emptyDir, for the postgres user.
		if err := os.Chmod(k.sock, 0o777); err != nil {
			t.Fatal(err)
		}
	}
	k.db = k.name + "-db"
	t.Cleanup(func() { containertest.Remove(t, k.rt, k.db) })
	err = k.rt.Start(t.Context(), containers.Spec{
		Name:   k.db,
		Image:  kamailiocfg.PostgresImage,
		Labels: map[string]string{"io.dravoip.tool": "g2cfg-test"},
		Mounts: []containers.Mount{{Host: dir, Container: "/start", ReadOnly: true}, k.sockMount()},
		Tmpfs:  []string{pgTmpfs},
		Env:    pgEnv,
		// Not the image's entrypoint, which gives the socket's directory to
		// the postgres user and makes it sticky.
		Args: []string{"sh", "-ec", `tar -xz -f /start/data.tar.gz -C "$PGDATA"
` + pgAuth + `exec gosu postgres postgres -c listen_addresses= -k /run/postgresql`},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), dbLimit)
	defer cancel()
	ready := `until pg_isready -q -U kamailio -d kamailio; do sleep 0.2; done
if [ -s /start/rows.sql ]; then psql -q -v ON_ERROR_STOP=1 -U kamailio -f /start/rows.sql; fi`
	if err := k.rt.Exec(ctx, k.db, "sh", "-c", ready); err != nil {
		log, _ := k.rt.Logs(context.Background(), k.db)
		t.Fatalf("PostgreSQL is not ready: %v\n%s", err, log)
	}
}

// pgEnv points g2.cfg's database URL, which names no host, at the socket
// of sockMount.
var pgEnv = map[string]string{"PGHOST": "/run/postgresql"}

// sockMount is where the chart mounts the volume of PostgreSQL's socket.
func (k *g2) sockMount() containers.Mount {
	return containers.Mount{Host: k.sock, Container: "/run/postgresql"}
}

// database is the executor's, on that socket.
func (k *g2) database() *executor.Postgres {
	return &executor.Postgres{URL: "postgres://kamailio@/kamailio?host=" + k.sock}
}

// uaList is the UA address list of startG2: every port of the host's
// loopback net, where the tests' UAs are.
const uaList = "1 127.0.0.0 8 0\n"

// startG2 starts g2.cfg, with extra appended, in the pinned image, and
// waits for its first SIP worker. The lines of extra that start with
// INSERT INTO go to its database instead. Its test runs in parallel with
// the others: their containers and ports are their own.
func startG2(t *testing.T, extra string) *g2 {
	t.Helper()
	return startCfg(t, kamailio.G2, uaList, extra)
}

// startCfg is startG2 with cfg in place of g2.cfg and list as the UA
// address list.
func startCfg(t *testing.T, cfg []byte, list, extra string) *g2 {
	t.Helper()
	t.Parallel()
	return startSerial(t, cfg, list, extra)
}

// startSerial is startCfg without t.Parallel.
func startSerial(t *testing.T, cfg []byte, list, extra string) *g2 {
	t.Helper()
	// The g0a tag asks for containers, so a missing podman is a failure.
	if _, err := exec.LookPath("podman"); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	k := &g2{t: t, rt: rt, sip: netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), freePort(t)),
		// Unique, so that test runs on one host do not meet.
		name: fmt.Sprintf("%sg2cfg-test-%d-%d", containers.Prefix, os.Getpid(), time.Now().UnixNano())}
	var rows, more strings.Builder
	for l := range strings.Lines(extra) {
		if strings.HasPrefix(l, "INSERT INTO ") {
			rows.WriteString(l)
		} else {
			more.WriteString(l)
		}
	}
	k.startDB(rows.String())
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "g2.cfg"), append(cfg, more.String()...), 0o644); err != nil {
		t.Fatal(err)
	}
	// Not under t.TempDir: the socket's path must fit in 108 bytes.
	if k.ctl, err = os.MkdirTemp("", "g2ctl"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(k.ctl) })
	openCtlDir(t, k.ctl)
	t.Cleanup(func() {
		containertest.Remove(t, rt, k.name)
		k.closeRequests()
		if k.rpc != nil {
			_ = k.rpc.Close()
		}
	})
	k.spec = containers.Spec{
		Name:        k.name,
		Image:       kamailiocfg.Image,
		Labels:      map[string]string{"io.dravoip.tool": "g2cfg-test"},
		HostNetwork: true,
		User:        kamailioUser,
		// WaitLog reads the stream: a podman logs call can outlast its wait (#3036).
		FollowLogs: true,
		// The second is where the executor's volume holds the ctl socket.
		Mounts: []containers.Mount{{Host: dir, Container: "/cfg", ReadOnly: true}, {Host: k.ctl, Container: "/run/kamailio"}, k.sockMount(), listMount(t, list)},
		Args:   append(slices.Clone(g2Args), "-l", "udp:"+k.sip.String()),
		Env:    pgEnv,
	}
	k.start()
	return k
}

// kamailioUser is the chart's user for Kamailio. Under rootless podman its
// group is the test's, which dials the ctl socket through it.
const kamailioUser = "10002:0"

// openCtlDir lets Kamailio make its ctl socket in dir.
func openCtlDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
}

// g2Args are the first arguments of the chart's Kamailio.
var g2Args = []string{"-f", "/cfg/g2.cfg", "-M", "16", "-m", "512"}

// listMount mounts list where g2.cfg reads the UA address list.
func listMount(t *testing.T, list string) containers.Mount {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ua.list"), []byte(list), 0o644); err != nil {
		t.Fatal(err)
	}
	return containers.Mount{Host: dir, Container: "/etc/kamailio/dra-voip", ReadOnly: true}
}

// start runs Kamailio and waits for its first SIP worker.
func (k *g2) start() {
	k.t.Helper()
	if err := k.rt.Start(k.t.Context(), k.spec); err != nil {
		k.t.Fatal(err)
	}
	// A Kamailio that exits at startup ends the wait at once.
	ready, exited := context.WithCancelCause(k.t.Context())
	go func() {
		code, err := k.rt.Wait(ready, k.name)
		exited(fmt.Errorf("kamailio exited with %d (%v)", code, err))
	}()
	// Seven times the longest wait measured beside busy loops and three more copies of the suite.
	err := g0a.WaitLog(ready, k.rt, k.name, "G2-READY", 30*time.Second)
	exited(nil)
	if err != nil {
		k.t.Fatal(err)
	}
}

// restart kills Kamailio and starts it again, on the same database.
func (k *g2) restart() {
	k.t.Helper()
	containertest.RemoveEarly(k.t, k.rt, k.name)
	if k.rpc != nil {
		_ = k.rpc.Close()
		k.rpc = nil
	}
	k.start()
}

// restartWithout restarts Kamailio without the define of name, which must
// be the first line of its config.
func (k *g2) restartWithout(name string) {
	k.t.Helper()
	cfg := filepath.Join(k.spec.Mounts[0].Host, "g2.cfg")
	text, err := os.ReadFile(cfg)
	if err != nil {
		k.t.Fatal(err)
	}
	text, ok := bytes.CutPrefix(text, []byte("#!define "+name+"\n"))
	if !ok {
		k.t.Fatalf("%s does not start with the define of %s", cfg, name)
	}
	k.restartWith(text)
}

// restartWith restarts Kamailio on cfg.
func (k *g2) restartWith(cfg []byte) {
	k.t.Helper()
	if err := os.WriteFile(filepath.Join(k.spec.Mounts[0].Host, "g2.cfg"), cfg, 0o644); err != nil {
		k.t.Fatal(err)
	}
	k.restart()
}

// kamcmd calls an RPC over the ctl socket, as the executor does, and returns
// the reply as kamcmd prints it, dialing the socket at its first call after
// a start. As kamcmd does, it sends an argument with the prefix s: as a
// string, a number as an int and any other as a string.
func (k *g2) kamcmd(cmd ...string) []byte {
	k.t.Helper()
	b, err := k.call(cmd...)
	if err != nil {
		k.t.Fatal(err)
	}
	return b
}

// call is kamcmd that returns the error. The call after an error dials again.
func (k *g2) call(cmd ...string) ([]byte, error) {
	var params []any
	for _, a := range cmd[1:] {
		if s, ok := strings.CutPrefix(a, "s:"); ok {
			params = append(params, s)
		} else if n, err := strconv.Atoi(a); err == nil {
			params = append(params, n)
		} else {
			params = append(params, a)
		}
	}
	if k.rpc == nil {
		c, err := binrpc.Dial(k.t.Context(), filepath.Join(k.ctl, "kamailio_ctl"))
		if err != nil {
			return nil, err
		}
		k.rpc = c
	}
	vals, err := k.rpc.Call(k.t.Context(), cmd[0], params...)
	if err != nil {
		_ = k.rpc.Close()
		k.rpc = nil
		return nil, fmt.Errorf("kamcmd %s: %w", strings.Join(cmd, " "), err)
	}
	var b bytes.Buffer
	for _, v := range vals {
		printValue(&b, v)
	}
	return b.Bytes(), nil
}

// eventually calls done every 50 ms until it returns true, for up to 10 s,
// and reports whether it did.
func eventually(done func() bool) bool { return eventuallyWithin(10*time.Second, done) }

// eventuallyWithin is eventually for up to d.
func eventuallyWithin(d time.Duration, done func() bool) bool {
	for end := time.Now().Add(d); !done(); time.Sleep(50 * time.Millisecond) { //nolint:forbidigo // poll interval
		if time.Now().After(end) {
			return false
		}
	}
	return true
}

// printValue writes v as kamcmd prints it: a struct as its members between
// a { and a } line, and a struct's member after its name.
func printValue(b *bytes.Buffer, v binrpc.Value) {
	if v.Name != "" {
		b.WriteString(v.Name + ": ")
	}
	switch v.Kind {
	case binrpc.Struct:
		b.WriteString("{\n")
		for _, m := range v.Members {
			printValue(b, m)
		}
		b.WriteString("}\n")
	case binrpc.Int:
		fmt.Fprintf(b, "%d\n", v.Int)
	case binrpc.Double:
		// kamcmd.c L418 to L423.
		if v.Double == math.Trunc(v.Double) {
			fmt.Fprintf(b, "%d\n", int64(v.Double))
		} else {
			fmt.Fprintf(b, "%f\n", v.Double)
		}
	default:
		b.WriteString(v.Str + "\n")
	}
}

// freePort skips a port that another process holds: a copy of the suite
// beside this one may have picked it before its container binds it. The
// port it returns stays held.
func TestFreePortHeldElsewhere(t *testing.T) {
	l, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	held := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	hold, err := holdPort(held)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Close() }()
	pickFirst(t, held)
	got := freePort(t)
	if int(got) == held {
		t.Errorf("freePort returned %d, which another process holds", got)
	}
	h, err := holdPort(int(got))
	if err == nil {
		_ = h.Close()
	}
	if !errors.Is(err, syscall.EADDRINUSE) {
		t.Errorf("holding port %d after freePort returned it: %v, want EADDRINUSE", got, err)
	}
}

// TestFreePortBindFails has freePort first pick a port whose UDP or TCP
// side the test holds: freePort must let go of that port's name.
func TestFreePortBindFails(t *testing.T) {
	for _, network := range []string{"udp4", "tcp4"} {
		t.Run(network, func(t *testing.T) {
			var s io.Closer
			var port int
			if network == "udp4" {
				u, err := net.ListenUDP(network, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				s, port = u, u.LocalAddr().(*net.UDPAddr).Port
			} else {
				l, err := net.ListenTCP(network, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
				if err != nil {
					t.Fatal(err)
				}
				s, port = l, l.Addr().(*net.TCPAddr).Port
			}
			pickFirst(t, port)
			// Another copy may hold port's name, so a listener stands in for it.
			var hold net.Listener
			byName := holdPort
			t.Cleanup(func() { holdPort = byName })
			holdPort = func(p int) (_ net.Listener, err error) {
				if p != port {
					return byName(p)
				}
				hold, err = net.Listen("tcp4", "127.0.0.1:0")
				return hold, err
			}
			if got := freePort(t); int(got) == port {
				t.Errorf("freePort returned %d, whose %s side the test holds", got, network)
			}
			_ = s.Close()
			if hold == nil {
				t.Fatalf("freePort did not try port %d", port)
			}
			if err := hold.Close(); !errors.Is(err, net.ErrClosed) {
				t.Errorf("closing the name of port %d after its %s bind failed: %v, want it closed by freePort", port, network, err)
			}
		})
	}
}

// pickFirst makes freePort's first pick port and the later ones random.
func pickFirst(t *testing.T, port int) {
	first := true
	pickPort = func(n int) int {
		if first {
			first = false
			return port - 1024
		}
		return rand.IntN(n)
	}
	t.Cleanup(func() { pickPort = rand.IntN })
}

// TestDataDirBroken checks that dataDir refuses a tar.gz that podman cut,
// though podman exited 0. Each case has a test process, which reads it once.
func TestDataDirBroken(t *testing.T) {
	if os.Getenv("DRAVOIP_DATADIR_CHILD") != "" {
		b, err := dataDir()
		fmt.Printf("dataDir: %d bytes, %v\n", len(b), err)
		return
	}
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, err := w.Write([]byte("a data directory"))
	if err := errors.Join(err, w.Close()); err != nil {
		t.Fatal(err)
	}
	n := gz.Len()
	dir := t.TempDir()
	podman := "#!/bin/sh\ncat \"$DRAVOIP_DATADIR_CHILD\"\n"
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(podman), 0o755); err != nil {
		t.Fatal(err)
	}
	for size, want := range map[int]string{
		n:     fmt.Sprintf("dataDir: %d bytes, <nil>\n", n),
		n - 1: fmt.Sprintf("broken tar.gz of %d bytes: unexpected EOF\n", n-1),
		0:     "broken tar.gz of 0 bytes: EOF\n",
	} {
		file := filepath.Join(dir, "data.tar.gz")
		if err := os.WriteFile(file, gz.Bytes()[:size], 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestDataDirBroken$")
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "CONTAINER_RUNTIME=podman", "DRAVOIP_DATADIR_CHILD="+file)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), want) {
			t.Errorf("with %d of %d bytes: %v, output:\n%s\nwant %q", size, n, err, out, want)
		}
	}
}

// TestTarDataOrphan runs tarData with an init script that leaves a process
// behind, which ends while tar runs.
func TestTarDataOrphan(t *testing.T) {
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "init.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nsleep 0.3 &\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("%sg2cfg-orphan-%d", containers.Prefix, os.Getpid())
	t.Cleanup(func() { _ = rt.Remove(context.Background(), name) })
	// PGDATA is a directory of the image that takes tar over a second.
	out, stderr, err := rt.Cmd(t.Context(), "run", "--pull=never", "--network", "none", "--log-driver", "none",
		"--name", name, "--label", "io.dravoip.tool=g2cfg-test",
		"-v", script+":/usr/local/bin/docker-ensure-initdb.sh:ro", "-e", "PGDATA=/usr/local",
		kamailiocfg.PostgresImage, "sh", "-c", tarData)
	if err != nil {
		t.Fatalf("%v\n%s", err, stderr)
	}
	if err := readGzip(out); err != nil {
		t.Error(err)
	}
}

// TestG2Start starts g2.cfg in the pinned image. Unlike kamailio -c, that
// runs every module's init and the fixups.
func TestG2Start(t *testing.T) {
	k := startG2(t, "")
	// The gate starts closed and with no counter fault.
	for _, v := range []string{"auth_ready", "admfault"} {
		if got := rpcStructs(k.kamcmd("pv.shvGet", v)); len(got) != 1 || got[0]["type"] != "int" || got[0]["value"] != "0" {
			t.Errorf("pv.shvGet %s: %v, want the int 0", v, got)
		}
	}
	tables := map[string]map[string]string{}
	for _, tb := range rpcStructs(k.kamcmd("htable.listTables")) {
		tables[tb["name"]] = tb
	}
	for _, n := range []string{"cand", "tok", "admb", "adme"} {
		tb := tables[n]
		if tb == nil || tb["dbtable"] != "" || tb["dbmode"] != "0" || tb["expire"] != "0" || tb["dmqreplicate"] != "0" {
			t.Errorf("htable %s: %v, want one without a database, expiry or replication", n, tb)
		}
	}

	st, err := k.rt.State(t.Context(), k.name)
	if err != nil || !st.Running {
		t.Errorf("kamailio is not running: %+v, %v", st, err)
	}
	for l := range strings.Lines(k.settledLog(" ERROR: ", " CRITICAL: ", " ALERT: ")) {
		// At init the module looks for the default set, and there is no set.
		if strings.Contains(l, "select_rtpp_set(): no rtpp_set_list->rset_first") {
			continue
		}
		t.Errorf("kamailio logged %s", l)
	}
}
