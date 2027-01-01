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

"""Tell whether 1.2 s of speech is the word hello. Input is PCM16 at 8 kHz.

The language model of pocketsphinx knows other words too, so that they are not
taken for hello just because nothing else is allowed.
"""
import array
import sys

import webrtcvad
from pocketsphinx import Decoder

SIZE = 19200


def heard(decoder, pcm):
    """Return the words in the speech, or "" if nobody speaks."""
    if len(pcm) != SIZE:
        raise ValueError(f"{len(pcm)} bytes, want {SIZE}")
    vad = webrtcvad.Vad(2)
    if sum(vad.is_speech(pcm[i:i + 320], 8000) for i in range(0, SIZE, 320)) < 5:
        return ""
    samples = array.array("h", pcm)
    doubled = array.array("h")  # the model is for 16 kHz
    for a, b in zip(samples, samples[1:] + samples[-1:]):
        doubled.extend((a, (a + b) // 2))
    decoder.start_utt()
    decoder.process_raw(doubled.tobytes(), False, True)
    decoder.end_utt()
    return decoder.hyp().hypstr if decoder.hyp() else ""


def new_decoder():
    return Decoder(samprate=16000, loglevel="ERROR")


if __name__ == "__main__":
    print("hello" if heard(new_decoder(), sys.stdin.buffer.read(SIZE + 1)) == "hello" else "reject")
