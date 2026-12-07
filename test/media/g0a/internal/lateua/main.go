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

// Command lateua is the two UAs of the G0a test of an INVITE 2xx that
// comes after the call's media is deleted. The caller makes a call through
// a proxy and ends it with a BYE; the callee answers, takes the BYE, then
// sends its 2xx for the INVITE again, with the same Via, CSeq and To tag.
// Neither sends RTP. Both log what they send and receive on stdout.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a/internal/sipua"
)

func main() {
	role := flag.String("role", "", "caller or callee")
	addr := flag.String("addr", "", "local ip:port")
	proxy := flag.String("proxy", "", "the caller's proxy, ip:port")
	to := flag.String("to", "", "the caller's request URI")
	user := flag.String("from", "", "the caller's user")
	flag.Parse()
	err := func() error {
		local, err := net.ResolveUDPAddr("udp4", *addr)
		if err != nil {
			return err
		}
		conn, err := net.ListenUDP("udp4", local)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close() }()
		switch *role {
		case "callee":
			return callee(conn, os.Stdout)
		case "caller":
			p, err := net.ResolveUDPAddr("udp4", *proxy)
			if err != nil {
				return err
			}
			return caller(conn, p, *to, *user, os.Stdout)
		}
		return fmt.Errorf("unknown role %q", *role)
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, "lateua:", err)
		os.Exit(1)
	}
}

// caller calls to as user through proxy, then ends the call, and logs
// what comes after the 200 for its BYE.
func caller(conn *net.UDPConn, proxy *net.UDPAddr, to, user string, log io.Writer) error {
	u := sipua.UA{Conn: conn, Log: log}
	local := conn.LocalAddr().(*net.UDPAddr)
	ip := local.IP.String()
	from := fmt.Sprintf("<sip:%s@%s>;tag=a1", user, ip)
	callID := fmt.Sprintf("late-%d@%s", time.Now().UnixNano(), ip)
	req := func(start, branch, cseq string) sipua.Msg {
		return sipua.Msg{Start: start, Hdrs: [][2]string{{"via", "SIP/2.0/UDP " + local.String() + ";branch=z9hG4bK" + branch},
			{"max-forwards", "70"}, {"from", from}, {"to", "<" + to + ">"}, {"call-id", callID}, {"cseq", cseq}}}
	}
	invite := req("INVITE "+to+" SIP/2.0", "inv1", "1 INVITE")
	invite.Hdrs = append(invite.Hdrs, [2]string{"contact", fmt.Sprintf("<sip:%s@%s>", user, local)})
	invite.Body = sipua.SDP(ip)
	if err := u.Send(invite, proxy); err != nil {
		return err
	}
	ok, _, err := u.Recv(10*time.Second, sipua.Is("INVITE", true))
	if err != nil {
		return fmt.Errorf("no final response to the INVITE: %w", err)
	}
	if !strings.HasPrefix(ok.Start, "SIP/2.0 200") {
		return fmt.Errorf("the INVITE got %s", ok.Start)
	}
	// In the dialog: to the callee's Contact, by the recorded route.
	target := strings.Trim(ok.Get("contact"), "<>")
	routes := slices.Clone(ok.All("record-route"))
	slices.Reverse(routes)
	inDialog := func(method, branch, cseq string) sipua.Msg {
		m := req(method+" "+target+" SIP/2.0", branch, cseq)
		m.Hdrs[3][1] = ok.Get("to")
		for _, r := range routes {
			m.Hdrs = append(m.Hdrs, [2]string{"route", r})
		}
		return m
	}
	if err := u.Send(inDialog("ACK", "ack1", "1 ACK"), proxy); err != nil {
		return err
	}
	time.Sleep(500 * time.Millisecond)
	if err := u.Send(inDialog("BYE", "bye1", "2 BYE"), proxy); err != nil {
		return err
	}
	if _, _, err := u.Recv(10*time.Second, sipua.Is("BYE", true)); err != nil {
		return fmt.Errorf("no response to the BYE: %w", err)
	}
	_, _, err = u.Recv(3*time.Second, func(m sipua.Msg) bool {
		_, _ = fmt.Fprintf(log, "after the BYE: %s\n", m.Summary())
		return false
	})
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil
	}
	return err
}

// callee answers an INVITE and takes its BYE, then sends its 2xx again.
func callee(conn *net.UDPConn, log io.Writer) error {
	u := sipua.UA{Conn: conn, Log: log}
	inv, from, err := u.Recv(30*time.Second, sipua.Is("INVITE", false))
	if err != nil {
		return fmt.Errorf("no INVITE: %w", err)
	}
	local := conn.LocalAddr().(*net.UDPAddr)
	ok := sipua.Reply(inv, "200 OK", "b1", fmt.Sprintf("<sip:%s>", local), sipua.SDP(local.IP.String()))
	if err := u.Send(ok, from); err != nil {
		return err
	}
	if _, _, err := u.Recv(10*time.Second, sipua.Is("ACK", false)); err != nil {
		return fmt.Errorf("no ACK: %w", err)
	}
	bye, from, err := u.Recv(10*time.Second, sipua.Is("BYE", false))
	if err != nil {
		return fmt.Errorf("no BYE: %w", err)
	}
	if err := u.Send(sipua.Reply(bye, "200 OK", "", "", ""), from); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	return u.Send(ok, from)
}
