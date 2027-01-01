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

"""Speak to a voice-gateway over loopback with synthetic voices, and try which
words its recognizer takes for hello. Needs ffmpeg with flite, and the packages
of spoken/requirements.txt in the Python that runs this."""
import argparse
import json
import shlex
import subprocess
import sys
import time
from pathlib import Path

from demo import require
from loopback import FRAME_NS, Lab, check_stream, rtp, ulaw, write_wav
from spoken import listen

VOICES = "slt", "kal", "rms", "awb"
OTHER = "goodbye", "cancel", "stop", "ready", "yes", "no", "okay", "table", "window", "seven", "music", "water"
ALIKE = "yellow", "fellow", "mellow", "jello", "below", "hollow", "halo", "pillow", "hallway", "follow", "low", "elbow"


def synth(ffmpeg, word, voice):
    """Return 1.2 s of PCMU: 100 ms of silence, the word and silence again."""
    audio = subprocess.run([ffmpeg, "-v", "error", "-nostdin", "-f", "lavfi", "-i", f"flite=text={word}:voice={voice}",
                            "-ar", "8000", "-ac", "1", "-f", "mulaw", "-"], stdout=subprocess.PIPE, timeout=30, check=True).stdout
    require(800 < len(audio) <= 8800, f"{word} by {voice} has {len(audio)} samples")
    # The gateway has one code for zero.
    return (b"\xff" * 800 + audio.replace(b"\x7f", b"\xff")).ljust(9600, b"\xff")


def words(speech):
    """Return what the recognizer makes of every word."""
    decoder = listen.new_decoder()
    got = {key: listen.heard(decoder, ulaw(audio)) for key, audio in speech.items()}
    for (word, voice), text in got.items():
        require(word in ALIKE or (text == "hello") == (word == "hello"), f"{word} by {voice} was heard as {text!r}")
    return got


def call(binary, out, speech, frames, reply):
    """Say the first frames of speech and return the events and the audio after them."""
    flags = "-live", "-budget", "3s", "-recognizer", out / "recognizer", "-wav", out / "reply.wav"
    with Lab() as lab, lab.gateway(binary, *flags) as gateway:
        to = lab.call()
        time.sleep(.1)  # the ACK takes another socket than the audio
        start = time.time_ns()
        for i, packet in enumerate(rtp([speech[n:n + 160] for n in range(0, 160 * frames, 160)])):
            time.sleep(max(0, start + i * FRAME_NS - time.time_ns()) / 1e9)
            lab.speak(packet)
        said = time.time_ns()
        if reply:
            require(lab.receive(4), "no reply")
            lab.reply(59)
        lab.silent(.15 if reply else 3.3)
        events = lab.bye(to, gateway)
    packets = [p for _, p in lab.packets]
    check_stream(packets, (0,))
    return [e["Kind"] for e in events], b"".join(p[12:] for p in packets), (lab.packets[0][0] - said) / 1e6 if reply else None


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--bin", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True, help="new directory for the audio and what was heard")
    p.add_argument("--ffmpeg", default="ffmpeg")
    args = p.parse_args()
    args.out.mkdir()
    out = args.out.resolve()
    speech = {(word, voice): synth(args.ffmpeg, word, voice) for word in ("hello", *OTHER, *ALIKE) for voice in VOICES}
    speech["", "silence"] = b"\xff" * 9600
    got = words(speech)
    (out / "words.json").write_text(json.dumps([dict(word=w, voice=v, heard=text) for (w, v), text in got.items()], indent=1))
    wrong = sorted({w for (w, _), text in got.items() if text == "hello"} - {"hello"})
    print(json.dumps(dict(words=len(got), hello=len(VOICES), other_words_taken_for_hello=wrong,
                          times=sum(text == "hello" for (w, _), text in got.items() if w != "hello"))), flush=True)

    program = out / "recognizer"
    program.write_text(f"#!/bin/sh\nexec {shlex.join([sys.executable, '-I', '-B', listen.__file__])}\n")
    program.chmod(0o700)
    reply = speech["hello", "kal"]
    write_wav(out / "reply.wav", [reply])
    for name, word, frames, last in (("accepted", "hello", 60, "start"), ("rejected", "stop", 60, "speech-rejected"),
                                     ("silence", "", 60, "speech-rejected"), ("short", "hello", 59, "open")):
        kinds, audio, ms = call(args.bin.resolve(), out, speech[word, "slt" if word else "silence"], frames, last == "start")
        require(kinds[-2:] == [last, "hangup"] and audio == (reply if last == "start" else b""), f"{name}: {kinds}, {len(audio)} bytes")
        if audio:
            write_wav(out / "received.wav", [audio])
        print(json.dumps({"call": name, "events": kinds, "last_frame_to_reply_ms": ms}), flush=True)
