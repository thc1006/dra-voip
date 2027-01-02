#!/usr/bin/env bash

# Copyright The DRA VoIP Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# Usage: hack/verify-evidence-mask_test.sh
#
# Runs hack/verify-evidence-mask.sh on evidence directories, most of one file
# each, with HOME, USER and a fake hostname fixed so that no detail of this
# host matters, and with a tool that it needs missing from PATH. Set VERBOSE=1
# to print passing checks too.

set -o errexit -o nounset -o pipefail

hack=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tmp=$(mktemp -d)
trap 'chmod -R u+rwx "$tmp"; rm -rf "$tmp"' EXIT
fails=0 passes=0

mkdir "$tmp/bin"
cat >"$tmp/bin/hostname" <<'FAKE'
#!/usr/bin/env bash
[[ $1 != "${FAKE_HOSTNAME_FAILS:-}" ]] || exit 1
case $1 in
  -s) echo "${FAKE_SHORT-evhost}" ;;
  -f) echo "${FAKE_FULL-evhost.lab.example}" ;;
esac
FAKE
chmod +x "$tmp/bin/hostname"

cat >"$tmp/bin/id" <<'FAKE'
#!/usr/bin/env bash
if [[ $1 == -u ]]; then echo 4242 && exit; fi
[[ $1 == -un ]] || exit 1
# A user ID with no name prints its number and fails.
if [[ -n ${FAKE_NO_NAME:-} ]]; then echo 4242 && exit 1; fi
echo evid
FAKE
chmod +x "$tmp/bin/id"

cat >"$tmp/bin/getent" <<'FAKE'
#!/usr/bin/env bash
[[ "$*" == "passwd 4242" && -z ${FAKE_NO_NAME:-} ]] || exit 2
echo evid:x:4242:4242::/srv/evhome:/bin/sh
FAKE
chmod +x "$tmp/bin/getent"

# check NAME DIR WANT NAMED [VAR=VALUE]...: runs the check on DIR, which must
# exit WANT and, unless NAMED is empty, name NAMED on stderr.
check() {
  local name=$1 d=$2 want=$3 named=$4 rc=0
  shift 4
  env PATH="$tmp/bin:$PATH" HOME=/home/evuser USER=evuser MASK_PATTERNS= "$@" \
    "$hack/verify-evidence-mask.sh" "$d" >/dev/null 2>"$tmp/err" || rc=$?
  err=$(<"$tmp/err")
  if [[ $rc == "$want" ]] && { [[ -z $named ]] || grep -qF "$named" <<<"$err"; }; then
    passes=$((passes + 1))
    if [[ ${VERBOSE:-} == 1 ]]; then echo "PASS $name"; fi
  else
    fails=$((fails + 1))
    echo "FAIL $name: exit $rc, want $want"
    printf '%s\n' "$err" | sed 's/^/    /'
  fi
}

# scan NAME WANT FILE CONTENT [VAR=VALUE]...: checks a directory holding only
# FILE with CONTENT, which printf %b expands. On a hit the check must name
# FILE but not print CONTENT.
scan() {
  local name=$1 want=$2 file=$3 content=$4 d
  shift 4
  d=$(mktemp -d "$tmp/ev.XXXXXX")
  mkdir -p "$(dirname "$d/$file")"
  printf '%b\n' "$content" >"$d/$file"
  check "$name" "$d" "$want" "$([[ $want == 0 ]] || echo "$d/$file")" "$@"
  if grep -qF -e "$content" <<<"$err"; then
    fails=$((fails + 1))
    echo "FAIL $name: printed the content"
  fi
}

scan clean 0 run.json '{"role": "ci-runner", "ua": "10.77.10.11", "kernel": "6.12.107+deb13-amd64"}'
scan "clean sdp" 0 ua-a/pjsua.log 'c=IN IP4 10.77.10.11\no=- 1 1 IN IP4 172.16.0.5\nVia: SIP/2.0/UDP 192.168.1.2:5060'
scan home 1 ua-a/pjsua.log 'opened /home/evuser/rec.wav'
scan "home elsewhere" 1 g0run.log 'cwd /home/other/dra-voip'
scan "short hostname" 1 g0run.log 'running on evhost'
scan "full hostname" 1 g0run.log 'From: <sip:a@evhost.lab.example>'
scan "mask pattern" 1 g0run.log 'route via tailnet-gw' MASK_PATTERNS=$'other\ntailnet-gw'
scan "short hostname upper case" 1 g0run.log 'running on EVHOST'
scan "full hostname mixed case" 1 g0run.log 'From: <sip:a@EvHost.Lab.Example>'
scan "hostname upper case in binary" 1 ua-a/rec.wav 'RIFF\0\0\0\0WAVE\0EVHOST\0'
scan "mask pattern upper case" 1 g0run.log 'route via TAILNET-GW' MASK_PATTERNS=tailnet-gw
scan "home upper case" 1 g0run.log 'cwd /HOME/other'
scan "localhost" 0 images.txt 'localhost/dravoip/pjsua:g0' FAKE_SHORT=localhost FAKE_FULL=localhost
scan "localhost.localdomain" 0 hosts 'localhost.localdomain' FAKE_FULL=localhost.localdomain
scan cgnat 1 kamailio.log 'peer=100.100.1.1'
scan "cgnat alone" 1 peers.txt '100.100.1.1'
scan public 1 capture.log 'src 8.8.8.8:5060'
scan "public in sdp" 1 ua-b/pjsua.log 'c=IN IP4 9.9.9.9'
scan "public in sdp with crlf" 1 ua-b/pjsua.log 'c=IN IP4 9.9.9.9\r'
scan "test net" 0 kamailio.log 'c=IN IP4 192.0.2.1'
scan "zero address" 0 kamailio.log 'bind=0.0.0.0:5060'
scan "loopback" 0 kamailio.log 'listen=127.0.0.1:5060'
# The edges of each range that passes.
scan "private edges" 0 peers.txt 'p=10.0.0.0,10.255.255.255,172.16.0.0,172.31.255.255,192.168.0.0,192.168.255.255,127.255.255.255'
scan "test net edges" 0 peers.txt 'p=192.0.2.0,192.0.2.255'
for a in 9.255.255.255 11.0.0.0 172.15.255.255 172.32.0.0 192.167.255.255 192.169.0.0 192.0.1.255 192.0.3.0 126.255.255.255 128.0.0.0; do
  scan "just outside at $a" 1 peers.txt "p=$a"
done
scan "home outside /home" 1 g0run.log 'cwd /var/lib/lab/dra-voip' HOME=/var/lib/lab
scan "other test nets" 0 peers.txt 'p=198.51.100.0,198.51.100.255,203.0.113.0,203.0.113.255'
scan "link local and this network" 0 peers.txt 'p=169.254.0.0,169.254.255.255,0.1.2.3'
scan "multicast and masks" 0 peers.txt 'p=224.0.0.251,239.255.255.250,255.255.255.0,255.255.255.255'
for a in 198.51.99.255 198.51.101.0 203.0.112.255 203.0.114.0 169.253.255.255 169.255.0.0 1.0.0.0 223.255.255.255; do
  scan "next to a range at $a" 1 peers.txt "p=$a"
done
# Between blanks a version reads as an address, unless a version word or a
# suffix marks it.
scan "version after a name" 1 versions.txt 'libfoo 1.2.3.4'
scan "version after a name with crlf" 1 versions.txt 'libfoo 1.2.3.4\r'
scan "kernel version" 0 versions.txt 'version 6.12.107.1'
scan "version words" 0 versions.txt 'Version: 1.2.3.4 (upgrade from 1.2.3.3, upgraded from 1.2.3.2)'
scan "section" 0 g0.cfg '# RFC 3261 section 13.2.2.4 says so'
scan "version suffix" 0 versions.txt 'pkg 1.2.3.4+dfsg-1 1.2.3.4~rc1'
scan "name and version" 0 versions.txt 'libfoo-1.2.3.4.tar.gz libfoo_1.2.3.4 v1.2.3.4'
scan "five parts" 0 versions.txt 'id=1.2.3.4.5'
scan "octet over 255" 0 versions.txt 'id=1.2.3.256'
scan "sbom" 0 images/rtpengine/sbom.txt 'libbar\t2.36.1.2\namd64-only=8.8.8.8'
scan "not sbom" 1 images/rtpengine/notes.txt 'amd64-only=8.8.8.8'
scan "sbom keeps strings" 1 images/rtpengine/sbom.txt 'evhost\t1.0\tamd64'
scan "user as a word" 0 run.json '"role": "ci-runner"' USER=runner HOME=/home/runner
scan "user at host" 1 g0run.log 'login runner@host' USER=runner HOME=/home/runner
scan "user variable" 1 env.txt 'USER=runner' USER=runner HOME=/home/runner
scan "empty user and hostname" 0 run.json '{"role": "ci-runner"}' USER= FAKE_SHORT= FAKE_FULL=
scan "user ID's name when USER is empty" 1 g0run.log 'started by evid' USER=
scan "user ID with no name" 0 g0run.log 'call took 4242 ms' USER= FAKE_NO_NAME=1
scan "user ID's home when HOME is empty" 1 g0run.log 'cwd /srv/evhome/dra-voip' HOME=
scan "user ID with no home" 0 g0run.log 'call took 4242 ms' HOME= FAKE_NO_NAME=1
scan "user in json" 1 run.json '{"operator": "evuser"}'
scan "user in id" 1 id.txt 'uid=1000(evuser) gid=1000(evuser)'
scan "user in sshd log" 1 auth.log 'Accepted publickey for evuser from 10.0.0.5 port 22'
scan "user upper case" 1 g0run.log 'started by EvUser.'
scan "user in binary" 1 ua-a/rec.wav 'RIFF\0\0\0\0WAVE\0evuser\0'
scan "user inside a word" 0 g0run.log 'evuser_1 evuser2 xevuser'
scan "user after a dash" 1 g0run.log 'role ci-evuser'
scan "user with a dot" 1 g0run.log 'by ev.user' USER=ev.user HOME=/home/ev.user
scan "dot in user is not a wildcard" 0 g0run.log 'by evXuser' USER=ev.user HOME=/home/ev.user
scan "generic user runner" 0 g0run.log 'GitHub Actions runner 2.330.0' USER=runner HOME=/home/runner
scan "generic user root" 0 id.txt 'uid=0(root) gid=0(root)' USER=root HOME=/root
# The repository owner's account is public.
scan "user as github owner" 0 g0run.log 'see https://github.com/EvUser/dra-voip/issues/36 and github.com/evuser/dra-voip/test/media/g0a.(*Run).Start'
scan "user as repository owner" 0 g0run.log 'gh issue list --repo EvUser/dra-voip'
scan "user as owner of another repository" 0 g0run.log 'see https://github.com/evuser/other-repo'
scan "user beside a github url" 1 g0run.log 'https://github.com/evuser/dra-voip/issues/36 by evuser'
# A lab host named like the repository owner: runner is no user to mask,
# so only the hostname check sees these.
owner=(USER=runner HOME=/home/runner FAKE_SHORT=evowner FAKE_FULL=evowner)
scan "hostname as github owner" 0 lab/domain-events.txt "event 'metadata-change' for domain 'dravoip-lab-ua-1': type element, uri https://github.com/EvOwner/dra-voip/lab/monitor" "${owner[@]}"
scan "hostname as repository owner" 0 g0run.log 'gh issue list --repo evowner/dra-voip' "${owner[@]}"
scan "hostname beside a github url" 1 lab/domain-events.txt 'uri https://github.com/evowner/dra-voip/lab/monitor on evowner' "${owner[@]}"
scan "hostname in a path" 1 g0run.log 'opened /var/lib/evowner/x' "${owner[@]}"
scan "hostname in a longer word" 1 g0run.log 'node evowner2 ready' "${owner[@]}"
scan "hostname in a longer github name" 1 g0run.log 'see https://github.com/evowner2/dra-voip' "${owner[@]}"
scan "binary" 1 ua-a/rec.wav 'RIFF\0\0\0\0WAVE/home/evuser\0\0'
scan "binary address" 1 ua-a/ua.pcap '\0\0\xd4\xc3c=IN IP4 8.8.4.4\r\n\0'
scan "binary clean" 0 ua-a/ua.pcap '\0\0\xd4\xc3c=IN IP4 10.77.10.11\r\n\0'
scan "json string" 1 run.json '{"advertisedIP": "1.1.1.1"}'
scan "json string cgnat" 1 run.json '{"host": "100.100.1.1"}'
scan "single quotes" 1 g0run.log "peer '100.100.1.1'"
scan "sip uri" 1 g0run.log 'Contact: <sip:a@8.8.8.8>'
scan "private json string" 0 run.json '{"ua": "10.77.10.11"}'
scan "sip route" 1 g0run.log 'Route: <sip:8.8.8.8;lr>'
scan "angle brackets" 1 g0run.log 'Route: <8.8.8.8>'
scan "request uri" 1 g0run.log 'INVITE sip:8.8.8.8:5060 SIP/2.0'
scan "sips uri" 1 g0run.log 'Contact: <sips:8.8.8.8:5061>'
scan "mapped ipv6" 1 g0run.log '::ffff:8.8.8.8'
scan "mapped ipv6 via" 1 g0run.log 'Via: SIP/2.0/UDP [::ffff:8.8.8.8]:5060'
scan "address list" 1 g0run.log 'peers=10.77.10.11,8.8.8.8'
scan "semicolon list" 1 g0run.log 'peers=10.77.10.11;8.8.8.8'
scan "epoch version" 0 versions.txt 'libfoo\t1:2.3.4-5'
# Host tools write addresses between words.
scan "chrony selected" 1 chrony.log 'chronyd[611]: Selected source 9.9.9.9 (2.debian.pool.ntp.org)'
scan "chrony selected at line end" 1 chrony.log 'Selected source 9.9.9.9'
scan "chrony selected private" 0 chrony.log 'Selected source 10.78.0.1 (lab-host)'
scan "chrony replaced" 1 chrony.log 'Source 10.78.0.1 replaced with 9.9.9.9 (pool.example)'
scan "chrony falseticker" 1 chrony.log 'Detected falseticker 9.9.9.9'
scan "chrony in journal json" 1 journal.json '{"MESSAGE":"Selected source 9.9.9.9 (2.debian.pool.ntp.org)"}'
scan "martian source" 1 kern.log 'IPv4: martian source 9.9.9.9 from 10.0.0.1, on dev br0'
scan "sshd from" 1 auth.log 'Accepted publickey for lab from 9.9.9.9 port 22'
scan "sshd closed by" 1 auth.log 'Connection closed by 9.9.9.9 port 22 [preauth]'
scan "ip route via" 1 ip.txt 'default via 9.9.9.9 dev eth0 proto dhcp metric 100'
scan "ip addr brd" 1 ip.txt 'inet 10.0.0.5/24 brd 9.9.9.255 scope global eth0'
scan "nft saddr" 1 ruleset.nft 'ip saddr 9.9.9.9 accept'
scan "dig answer" 1 dig.txt 'example.org.\t300\tIN\tA\t9.9.9.9'
scan "traceroute hop" 1 trace.txt ' 1  9.9.9.9  0.512 ms'
scan "peer between words" 1 g0run.log 'peer 9.9.9.9 port 5060'
scan "tcpdump port" 1 capture.txt '10:00:00.000 IP 9.9.9.9.53 > 10.0.0.1.4000: UDP, length 40'
scan "sentence end" 1 g0run.log 'connected to 9.9.9.9.'
scan "tcpdump private" 0 capture.txt '10:00:00.000 IP 10.77.10.11.5060 > 10.77.10.12.5060: SIP'
# A dash between two addresses makes a range.
scan "nft range" 1 ruleset.nft 'ip saddr 149.112.112.112-149.112.112.120 accept'
scan "nft range end" 1 ruleset.nft 'ip saddr 10.0.0.1-9.9.9.9 accept'
scan "nft range start" 1 ruleset.nft 'flow 9.9.9.9-10.77.10.11'
scan "nft set" 1 ruleset.nft 'ip saddr { 1.0.0.1-1.0.0.9, 10.0.0.0/8 } accept'
scan "iptables range" 1 rules.txt '-A INPUT -m iprange --src-range 1.0.0.1-1.0.0.9 -j ACCEPT'
scan "private range" 0 ruleset.nft 'ip saddr 10.0.0.1-10.0.0.9 accept'
scan "version and release" 0 versions.txt 'pkg 1.2.3.4-1 2026-12-07-1.2.3.4'
scan "ipv6 chrony" 1 chrony.log 'Selected source 2606:4700:f1::123 (2.debian.pool.ntp.org)'
scan "ipv6 json" 1 run.json '{"advertisedIP": "2606:4700:f1::123"}'
scan "ipv6 via" 1 g0run.log 'Via: SIP/2.0/UDP [2a00:1450:4001::64]:5060'
scan "ipv6 upper case" 1 g0run.log 'peer=2A00:1450:4001::64'
scan "ipv6 eight groups" 1 g0run.log 'peer 2606:4700:0:0:0:0:0:1'
scan "ipv6 before a colon" 1 g0run.log 'peer 2606:4700:0:0:0:0:0:1: refused'
scan "ipv6 after a key" 1 g0run.log 'addr:2606:4700::1'
scan "ipv6 in a go struct" 1 g0run.log 'peer {IP:2606:4700::1 Port:123}'
scan "ipv6 after keys that end in hex" 1 g0run.log 'ipv6:2620:fe::fe'
scan "ipv6 after via" 1 g0run.log 'via:2620:fe::fe'
scan "ipv6 after ip6" 1 g0run.log 'ip6:2001:4860:4860::8888'
scan "ipv6 range" 1 ruleset.nft 'ip6 saddr 2001:db8::1-2620:fe::ff accept'
scan "ipv6 range start" 1 ruleset.nft 'flow 2620:fe::fe-fd00::1'
scan "ipv6 tcpdump port" 1 capture.txt '10:00:00.000 IP6 2606:4700:f1::123.123 > fd00::1.123: NTPv4'
scan "ipv6 sentence end" 1 g0run.log 'connected to 2606:4700::1.'
scan "ipv6 in binary" 1 ua-a/ua.pcap '\0\0\xd4\xc3c=IN IP6 2606:4700::1\r\n\0'
scan "ipv6 not global" 0 ip.txt 'inet6 ::1/128 fe80::1/64 fe80::2606:4700:1 fd00:77::1 ff02::1 :: 2001:db8::5 2001:0db8::5 3fff::1 3fff:fff::1'
scan "ipv6 next to documentation" 1 ip.txt 'inet6 3fff:1000::1'
scan "ipv6 mapped private" 0 g0run.log '::ffff:10.77.10.11'
scan "not ipv6" 0 g0run.log '10:00:03 52:54:00:4e:00:01 sha256:2606:4700::1 ports 3478:3479 x2606:4700::1 ad:2606:4700::1 x509:2606:4700::1'
# file(1) calls these text, but grep alone would call them binary.
scan "latin-1 text" 1 pjsua.log 'opened /home/evuser/rec.wav caf\xe9'
d=$(mktemp -d "$tmp/ev.XXXXXX")
{
  head -c 1100000 /dev/zero | tr '\0' a
  printf '\nopened /home/evuser/x\n\0\n'
} >"$d/big.log"
check "NUL after the first MiB" "$d" 1 "$d/big.log"

# The check cannot read these, so they fail whatever they hold.
scan "gzip magic" 1 logs.gz '\x1f\x8b\x08\0\0\0\0\0\0\x03'
scan "xz magic" 1 logs.xz '\xfd7zXZ\0\0\x04\xe6\xd6\xb4\x46'
scan "zstd magic" 1 logs.zst '\x28\xb5\x2f\xfd\x24\x04\x21\0\0'
scan "bzip2 magic" 1 logs.bz2 'BZh91AY&SY\x80\0\0\0'
scan "utf-16 text" 1 notes.txt '\xff\xfec\0l\0e\0a\0n\0\n\0'
d=$(mktemp -d "$tmp/ev.XXXXXX")
printf 'opened /home/evuser/x\n' | gzip -c >"$d/logs.gz"
check "gzip" "$d" 1 "$d/logs.gz"
d=$(mktemp -d "$tmp/ev.XXXXXX")
# gzip's data after a zlib header.
{
  printf '\x78\x9c'
  printf 'opened /home/evuser/x\n' | gzip -n | tail -c +11
} >"$d/node.log"
check "zlib" "$d" 1 "$d/node.log"
# entry NAME DATA: prints an uncompressed zip entry, as printf %b input.
entry() {
  printf 'PK\\x03\\x04\\x14\\0\\0\\0\\0\\0\\0\\0\\0\\0\\0\\0\\0\\0\\x%02x\\0\\0\\0\\x%02x\\0\\0\\0\\x%02x\\0\\0\\0%s%s' \
    "${#2}" "${#2}" "${#1}" "$1" "$2"
}
scan "docx" 1 run.json \
  "$(entry '[Content_Types].xml' '')$(entry _rels/.rels '')$(entry docProps/app.xml '')$(entry word/document.xml '')"
scan "odt" 1 run.json "$(entry mimetype application/vnd.oasis.opendocument.text)"
scan "epub" 1 run.json "$(entry mimetype application/epub+zip)"
d=$(mktemp -d "$tmp/ev.XXXXXX")
printf 'opened /home/evuser/x\n' | gzip -c >"$tmp/logs.gz"
tar -C "$tmp" -cf "$d/logs.txt" logs.gz
check "gzip in a tar" "$d" 1 "$d/logs.txt"
# file(1) calls UTF-16 text with no byte order mark binary.
scan "utf-16le host" 1 notes.txt 'r\0u\0n\0 \0o\0n\0 \0e\0v\0h\0o\0s\0t\0\n\0'
scan "utf-16be user" 1 notes.txt '\0b\0y\0 \0e\0v\0u\0s\0e\0r\0\n'
scan "utf-16le address" 1 notes.txt 'p\0e\0e\0r\0 \x009\0.\x009\0.\x009\0.\x009\0\n\0'
scan "utf-16le clean" 0 notes.txt 'p\0e\0e\0r\0 \x001\x000\0.\x007\x007\0.\x001\x000\0.\x001\x001\0\n\0'

# packet SRC: prints one UDP packet from SRC, four bytes of hex, to
# 10.77.10.11, with no text in it to find, as printf %b input.
packet() {
  printf '%s' '\x02\x02\x02\x02\x02\x02\x04\x04\x04\x04\x04\x04\x08\0' \
    "\\x45\\0\\0\\x20\\0\\x01\\0\\0\\x40\\x11\\0\\0$1\\x0a\\x4d\\x0a\\x0b" '\0\x35\x0f\xa0\0\x0c\0\0abcd'
}
# capture NAME FORMAT SRC: writes a pcap or pcapng capture of that packet.
capture() {
  if [[ $2 == pcap ]]; then
    printf '%b' '\xd4\xc3\xb2\xa1\x02\0\x04\0\0\0\0\0\0\0\0\0\xff\xff\0\0\x01\0\0\0' \
      '\x01\0\0\0\0\0\0\0\x2e\0\0\0\x2e\0\0\0' "$(packet "$3")" >"$1"
  else
    printf '%b' '\x0a\x0d\x0d\x0a\x1c\0\0\0\x4d\x3c\x2b\x1a\x01\0\0\0\xff\xff\xff\xff\xff\xff\xff\xff\x1c\0\0\0' \
      '\x01\0\0\0\x14\0\0\0\x01\0\0\0\xff\xff\0\0\x14\0\0\0' \
      '\x06\0\0\0\x50\0\0\0\0\0\0\0\0\0\0\0\x01\0\0\0\x2e\0\0\0\x2e\0\0\0' "$(packet "$3")" '\0\0\x50\0\0\0' >"$1"
  fi
}
if command -v tcpdump >/dev/null; then
  for f in pcap pcapng; do
    d=$(mktemp -d "$tmp/ev.XXXXXX")
    capture "$d/bridge.$f" "$f" '\x09\x09\x09\x09'
    check "$f from a public address" "$d" 1 "$d/bridge.$f: 1 packets with an address"
    d=$(mktemp -d "$tmp/ev.XXXXXX")
    capture "$d/bridge.$f" "$f" '\x0a\x4d\x0a\x0c'
    check "$f between private addresses" "$d" 0 ""
  done
  d=$(mktemp -d "$tmp/ev.XXXXXX")
  printf '\xd4\xc3\xb2\xa1\x02\0\x04\0\0\0\0\0\0\0\0\0\xff\xff\0\0\x01\0\0\0\x01\0\0\0' >"$d/cut.pcap"
  check "truncated pcap" "$d" 1 "$d/cut.pcap"
  # Without tcpdump, a capture fails whatever it holds.
  mkdir "$tmp/no-tcpdump"
  for t in bash awk cut file find grep mktemp rm tr wc; do ln -s "$(command -v "$t")" "$tmp/no-tcpdump/$t"; done
  ln -s "$tmp/bin/hostname" "$tmp/no-tcpdump/hostname"
  d=$(mktemp -d "$tmp/ev.XXXXXX")
  capture "$d/bridge.pcap" pcap '\x0a\x4d\x0a\x0c'
  check "pcap without tcpdump" "$d" 1 "tcpdump is not found" PATH="$tmp/no-tcpdump"
elif [[ -n ${CI:-} ]]; then
  fails=$((fails + 1))
  echo "FAIL pcap headers: tcpdump not found, and CI must run these checks"
else
  echo "SKIP pcap headers: tcpdump not found"
fi

# name NAME WANT: checks a directory holding only a clean file at NAME. A
# name that is a hit must be counted, not printed.
name() {
  local d
  d=$(mktemp -d "$tmp/ev.XXXXXX")
  mkdir -p "$(dirname "$d/$1")"
  printf 'clean\n' >"$d/$1"
  check "name $1" "$d" "$2" "$([[ $2 == 0 ]] || echo "$d: ")"
  if grep -qF "${1##*/}" <<<"$err"; then
    fails=$((fails + 1))
    echo "FAIL name $1: printed the name"
  fi
}
name lab/journal-start-evhost.json 1
name EVHOST/a.log 1
name evuser.log 1
name peers/8.8.8.8/a.log 1
name peers/2606:4700::1/a.log 1
name 8.8.4.4 1
name lab/journal-start-lab-host.json 0
name peers/10.77.10.11/a.log 0

# Every G0a run directory holds a copy of g0.cfg.
check "kamailio config" "$hack/../config/kamailio" 0 ""

if [[ $(id -u) == 0 ]]; then
  echo "SKIP unreadable directory and file: chmod 000 does not stop root"
else
  d=$(mktemp -d "$tmp/ev.XXXXXX")
  mkdir "$d/sub"
  printf 'clean\n' >"$d/sub/a.log"
  chmod 000 "$d/sub"
  check "unreadable directory" "$d" 1 ""
  d=$(mktemp -d "$tmp/ev.XXXXXX")
  printf 'clean\n' >"$d/a.log"
  chmod 000 "$d/a.log"
  check "unreadable file" "$d" 1 "$d/a.log"
fi
d=$(mktemp -d "$tmp/ev.XXXXXX")
printf 'clean\n' >"$tmp/outside.log"
ln -s "$tmp/outside.log" "$d/link.log"
check "symlink" "$d" 1 "$d/link.log"

# A grep or awk that fails when its last argument matches FAIL_ARG, a file by
# default, as on a read error after the -r check.
mkdir "$tmp/fail"
cat >"$tmp/fail/scanner" <<'FAKE'
#!/usr/bin/env bash
if [[ ${0##*/} == "$FAIL_TOOL" && ${!#} == ${FAIL_ARG:-*/a.log} ]]; then
  echo "$FAIL_TOOL: read error" >&2
  exit 2
fi
PATH=${PATH#*:} exec "${0##*/}" "$@"
FAKE
chmod +x "$tmp/fail/scanner"
ln -s scanner "$tmp/fail/grep"
ln -s scanner "$tmp/fail/awk"
for tool in grep awk; do
  scan "$tool fails" 1 a.log 'clean' PATH="$tmp/fail:$tmp/bin:$PATH" FAIL_TOOL=$tool
done
scan "grep fails on a binary file" 1 a.log 'clean\0' PATH="$tmp/fail:$tmp/bin:$PATH" FAIL_TOOL=grep
# In a binary file awk reads standard input; its program names MASK_HOSTS.
scan "awk fails on a binary file" 1 a.log 'clean\0' PATH="$tmp/fail:$tmp/bin:$PATH" FAIL_TOOL=awk 'FAIL_ARG=*MASK_HOSTS*'
# bash 5.2 can return -1 from a wait for a process substitution that exited 0.
scan "wait loses a status" 0 a.log 'clean' 'BASH_FUNC_wait%%=() { return 255; }'

# PATH holds only what the check needs, without one TOOL [VAR=VALUE]....
d=$(mktemp -d "$tmp/ev.XXXXXX")
printf 'clean\n' >"$d/a.log"
for c in file hostname "id USER=" "id HOME=" "getent HOME="; do
  read -ra c <<<"$c"
  only=$(mktemp -d "$tmp/only.XXXXXX")
  for t in bash awk cut file find grep mktemp rm tr wc; do ln -s "$(command -v "$t")" "$only/$t"; done
  for t in hostname id getent; do ln -s "$tmp/bin/$t" "$only/$t"; done
  rm "$only/${c[0]}"
  check "no ${c[*]}" "$d" 2 "${c[0]} not found" PATH="$only" "${c[@]:1}"
done
check "hostname -s fails" "$d" 2 "hostname -s failed" FAKE_HOSTNAME_FAILS=-s
check "no full hostname" "$d" 0 "" FAKE_HOSTNAME_FAILS=-f

if ((fails)); then
  echo "verify-evidence-mask_test: $fails of $((fails + passes)) checks failed" >&2
  exit 1
fi
echo "verify-evidence-mask_test: $passes checks passed"
