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

"""Time a voice-gateway over loopback by when the kernel got its RTP.

interrupt: the caller speaks a random time after packet 4, 10 or 16 of the reply,
           and in half of the calls it reads on only after its last quiet frame.
pacing:    the gateway plays a reply, and a fallback, without an interruption.
"""
import argparse
import calendar
import hashlib
import json
import os
import platform
import random
import time
from pathlib import Path

from demo import require
from loopback import FRAME_NS, LOUD, QUIET, RTP, Lab, check_stream, rtp


def host():
    cpu = [x.split(":", 1)[1].strip() for x in Path("/proc/cpuinfo").read_text().splitlines() if x.startswith("model name")]
    return dict(host=platform.node(), kernel=platform.release(), machine=platform.machine(), cpu=cpu[:1],
                cpus=len(os.sched_getaffinity(0)), load=os.getloadavg(), python=platform.python_version())


def summary(values):
    """Return the nearest-rank percentiles of values."""
    v = sorted(values)
    return dict(n=len(v), min=v[0], p50=v[(len(v) + 1) // 2 - 1], p95=v[-(-95 * len(v) // 100) - 1], max=v[-1])


def jitter(packets):
    """Return the highest interarrival jitter of RFC 3550 in ms."""
    j = peak = 0.0
    for (t0, a), (t1, b) in zip(packets, packets[1:]):
        step = (RTP.unpack_from(b)[3] - RTP.unpack_from(a)[3]) % 2**32
        j += (abs((t1 - t0) / 1e6 - step / 8) - j) / 16
        peak = max(peak, j)
    return peak


def unix_ns(at):
    """Return the time of an event of the gateway in ns since 1970."""
    seconds, _, fraction = at.removesuffix("Z").partition(".")
    return calendar.timegm(time.strptime(seconds, "%Y-%m-%dT%H:%M:%S")) * 10**9 + int(fraction.ljust(9, "0"))


def interrupt_times(packets, read, sent, interrupted, before):
    """Return the times of a call in ms, whose first reply had so many packets.

    sent has the times of three loud frames and ten quiet ones, and read those
    at which the caller took the packets from its socket. A negative time means
    that the second event in its name came first.
    """
    last, first = packets[before - 1][0], packets[before][0]
    return dict(first_loud_to_last_old=(last - sent[0]) / 1e6, last_loud_to_last_old=(last - sent[2]) / 1e6,
                last_loud_to_first_new=(first - sent[2]) / 1e6, last_quiet_to_first_new=(first - sent[12]) / 1e6,
                last_loud_to_interrupt=(interrupted - sent[2]) / 1e6,
                interrupt_to_last_old=(last - interrupted) / 1e6,
                interrupt_to_last_old_read=(read[before - 1] - interrupted) / 1e6)


def interrupt(binary, number, rng):
    """Have the caller speak for 60 ms and then be quiet for 200 ms."""
    trigger, offset = (4, 10, 16)[number % 3], rng.randrange(FRAME_NS)
    reader = ("prompt", "held", "held", "prompt")[number // 3 % 4]
    sent = []
    with Lab() as lab, lab.gateway(binary, "-live", "-two-tones", "-budget", "1s") as gateway:
        to = lab.call()
        lab.reply(trigger)
        start = lab.packets[-1][0] + offset
        for i, packet in enumerate(rtp([LOUD] * 3 + [QUIET] * 10)):
            while (wait := start + i * FRAME_NS - time.time_ns()) > 0:
                if reader == "held":
                    time.sleep(wait / 1e9)
                else:
                    lab.receive(wait / 1e9)
            sent.append(time.time_ns())
            lab.speak(packet)
        while len(starts := [i for i, (_, p) in enumerate(lab.packets) if p[1] & 128]) < 2:
            require(lab.receive(), "no second reply")
        before = starts[1]
        lab.reply(before + 30 - len(lab.packets))
        lab.silent(.12)
        events = lab.bye(to, gateway)
    packets = [p for _, p in lab.packets]
    check_stream(packets, (0, before))
    require(before < 30, "the reply was over before the caller spoke")
    require(not {p[12:] for p in packets[:before]} & {p[12:] for p in packets[before:]}, "both replies have the same audio")
    interrupted = unix_ns(next(e["At"] for e in events if e["Kind"] == "interrupt"))
    times = dict(interrupt_times(lab.packets, lab.read, sent, interrupted, before),
                 caller_late=max(t - start - i * FRAME_NS for i, t in enumerate(sent)) / 1e6)
    return dict(trigger=trigger, reader=reader, offset_ms=offset / 1e6, old_packets=before, sent=sent, interrupted=interrupted,
                received=[t for t, _ in lab.packets], read=lab.read, times={f"{reader}_{k}": v for k, v in times.items()})


def pacing(binary, number, _):
    """Take turns between a reply of 30 packets and a fallback of 12."""
    kind, frames, flags = ("start", 30, ()) if number % 2 == 0 else ("fallback", 12, ("-worker", "http://127.0.0.1:1"))
    with Lab() as lab, lab.gateway(binary, "-live", "-budget", "1s", *flags) as gateway:
        to = lab.call()
        lab.reply(frames)
        lab.silent(.12)
        events = lab.bye(to, gateway)
    require(kind in [e["Kind"] for e in events], f"no {kind}")
    check_stream([p for _, p in lab.packets], (0,))
    at = [t for t, _ in lab.packets]
    name = "reply" if kind == "start" else kind
    return dict(received=at, times={f"{name}_first_to_last": (at[-1] - at[0]) / 1e6,
                                    f"{name}_largest_gap": max(b - a for a, b in zip(at, at[1:])) / 1e6,
                                    f"{name}_jitter": jitter(lab.packets)})


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("what", choices=("interrupt", "pacing"))
    p.add_argument("--bin", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True, help="new file for the times of every packet")
    p.add_argument("--calls", type=int, default=48)
    p.add_argument("--seed", type=int, default=1)
    args = p.parse_args()
    gateway = hashlib.sha256((args.bin / "voice-gateway").read_bytes()).hexdigest()
    before, rng, times = host(), random.Random(args.seed), {}
    with args.out.open("x") as f:
        for n in range(args.calls):
            row = dict(interrupt=interrupt, pacing=pacing)[args.what](args.bin.resolve(), n, rng)
            print(json.dumps(row), file=f)
            for name, ms in row["times"].items():
                times.setdefault(name, []).append(ms)
    print(json.dumps(dict(what=args.what, seed=args.seed, gateway_sha256=gateway, host=before, load_after=os.getloadavg(),
                          ms={name: summary(v) for name, v in times.items()})))
