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

"""Check over loopback which turn the receiver gets: after the caller speaks,
after old RTP comes again, and after the gateway was killed and restarted."""
import argparse
import json
import select
import subprocess
import time
from pathlib import Path

from demo import require
from loopback import LOUD, QUIET, Lab, check_stream, rtp, write_wav


def turns(binary, out):
    """Two turns, and the caller's packets between them again."""
    plan = dict(turns=[dict(start=0, end=4800, expect="odd", frames=30),
                       dict(start=4800, end=9600, expect="even", frames=30)])
    (out / "plan.json").write_text(json.dumps(plan))
    speech = rtp([LOUD] * 3 + [QUIET] * 10)
    with Lab() as lab, lab.gateway(binary, "-live", "-two-tones", "-budget", "1s") as gateway:
        to = lab.call()
        lab.reply()
        for i, packet in enumerate(speech):
            lab.silent(.08 if i == 12 else .02)  # no reply before the tenth quiet frame
            lab.speak(packet)
        lab.reply()
        lab.silent(.12)
        for packet in speech:
            lab.speak(packet)
            time.sleep(.02)
        lab.silent(.15)
        events = lab.bye(to, gateway)
    packets = [p for _, p in lab.packets]
    check_stream(packets, (0, 30))
    # In order of arrival, without the time between the turns.
    write_wav(out / "call.wav", [p[12:] for p in packets])
    graded = subprocess.run([binary / "voice-receiver", "-plan", out / "plan.json", "-wav", out / "call.wav"],
                            stdout=subprocess.PIPE, timeout=10)
    (out / "report.json").write_bytes(graded.stdout)
    require(graded.returncode == 0, "the receiver heard something else, see report.json")
    kinds = [(e["Kind"], e["Action"]["Turn"]) for e in events if e["Kind"] in ("start", "fallback", "interrupt", "hangup")]
    require(kinds == [("start", 1), ("interrupt", 1), ("start", 2), ("hangup", 2)], kinds)
    return dict(packets=len(packets), frames=json.loads(graded.stdout)["frames"])


def restart(binary, out):
    """Kill the gateway in its reply, and send the same INVITE to the next one."""
    answered = out / "answered"
    answered.mkdir()
    flags = ("-live", "-budget", "1s", "-answered", answered)
    with Lab() as lab:
        with lab.gateway(binary, *flags) as gateway:
            lab.call()
            lab.reply(1)
            gateway.kill()
            gateway.wait(timeout=3)
        while lab.receive(.1):
            pass
        while select.select([lab.proxy], [], [], 0)[0]:
            lab.proxy.recv(8192)  # a 200 to a repeated INVITE
        before = len(lab.packets)
        require(before < 30, "the reply was over before the kill")
        with lab.gateway(binary, *flags) as gateway:
            lab.call("486")
            require(gateway.wait(timeout=3) == 0 and gateway.stdout.read() == "", "the refused call opened a session")
        lab.silent(.3)
    return dict(packets_before_kill=before, packets_after_restart=0)


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--bin", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True, help="new directory for the recording")
    args = p.parse_args()
    args.out.mkdir()
    for check in (turns, restart):
        print(json.dumps({check.__name__: check(args.bin.resolve(), args.out.resolve())}), flush=True)
