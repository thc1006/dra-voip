# Grading what a receiver got

`voice-receiver` reads a recording of a call with `voice-gateway -two-tones` and
a plan of what should be heard when. It tells the odd turns (660 Hz), the even
turns (880 Hz) and the fallback (440 Hz) apart in frames of 20 ms.

```sh
B=$(mktemp -d)
CGO_ENABLED=0 go build -o "$B/" ./experimental/voice/cmd/voice-receiver
"$B/voice-receiver" -plan plan.json -wav call.wav >report.json
```

The exit code is 0 for PASS, 1 for FAIL and 2 for INCONCLUSIVE or an error.

## The plan

Write it before the call. All positions are samples from the start of the
recording, 8 to a millisecond:

```json
{"turns": [
  {"start": 0, "end": 3200, "expect": "odd", "frames": 10, "cut": 1600},
  {"start": 3200, "end": 8000, "expect": "even", "frames": 30}
]}
```

* The windows follow one another, hold whole frames and cover the recording.
* `expect` is `odd`, `even`, `fallback` or `silence`. A tone may be expected
  once, since a late frame of turn 1 sounds like one of turn 3.
* `frames` is the length of the tone, which has to be one unbroken run anywhere
  in the window. Silence has 0.
* `cut` is when the caller interrupted. The tone must not come back from there
  to the end of the recording, so record for a while after it.

The recording is 8 kHz mono PCM16 as a WAV file, and its frames start where
those of the packets do. Leave no gap out of it, and do not fill one with zeros:
zeros count as silence that was heard.

## The report

A turn fails if it has another tone, too many or too few frames, more than one
run or a frame of its own tone after the cut. `earlier_turn_frames` counts the
frames in the window that have the tone of an earlier turn. A sound that is no
clean test tone is unknown and keeps a turn from a PASS. The tone is too short
only if it is so with the unknown frames counted. `after_cut` gives the samples
of the tone after the cut, where the last of them ended, and how many samples
cannot be told, for example in the frame that the cut divides.

This works for the gateway's own tones at their own level, after PCMU or
without it. It refuses another sample rate and was not tried with speech, noise
or a jitter buffer. A PASS does not say that a person heard the reply.
