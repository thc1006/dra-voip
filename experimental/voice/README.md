# A voice worker for synthetic calls

This experiment has a lab endpoint answer one call and play a short reply when
a separate worker suggests it. Only the endpoint sends audio. A worker gets a
turn over HTTP and returns text. It gets no address of the relay, no control
socket, no journal, no claim and no Kubernetes credential. Nothing here is part
of the DRA driver, and nothing runs unless you start it.

By default the endpoint is in shadow mode: it logs what it would play and sends
no audio.

## Try it on one machine

This needs Linux, the Go version in go.mod and Python 3.10 or later.

```sh
B=$(mktemp -d)
CGO_ENABLED=0 go build -o "$B/" ./experimental/voice/cmd/...
python3 -B experimental/voice/demo.py --bin "$B"
```

The demo starts `voice-worker` and `voice-gateway` on loopback and plays the
proxy, the caller and the relay itself. It expects no RTP from the shadow call,
and 30 packets and a clean hang-up from the live one. It prints one JSON object
per call. CI does not run it, nor its test, `experimental/voice/test_demo.py`.

### Check which turn the receiver gets

```sh
python3 -B experimental/voice/check_turns.py --bin "$B" --out turns
```

In the first call the caller speaks after the whole reply, and later sends the
same packets again. The receiver has to get 30 packets of each turn and nothing
for the repeated ones, and `voice-receiver` grades the recording. In the second
call the gateway is killed in its reply. Started again with the same `-answered`
directory, it has to refuse the INVITE and send no audio.

### Evict a worker in the middle of a turn

```sh
python3 -B experimental/voice/check_eviction.py --bin "$B"
```

With `-eviction`, `voice-worker` takes a SIGTERM as the eviction of its Pod,
stays up and refuses turns until a POST to `/eviction`. The check sends the
headers of a turn, then the SIGTERM, and the body only after `/eviction` reports
the signal. The worker has to answer 503, and the same if it was resumed before
the body came. A new turn after the resume has to get its 200. There is no Actor
and no snapshot in this check.

### Replace the worker between two turns

```sh
python3 -B experimental/voice/check_replacement.py --bin "$B" --out replacement
```

Each of the two calls has two turns. After the first one the worker is killed
with SIGKILL, and a second worker starts at the same address. The gateway runs
on, and the second turn has to play in the same session with a new grant. In the
call named `evicted` the first worker got a SIGTERM before the INVITE, so the
first turn has to be the fallback. The output directory keeps the instance IDs
of the workers, the gateway's events, the packets with the time at which the
kernel got them, and the recording with its plan and report.

The gateway logs every worker of `-worker` under the same name, so its events do
not say which process answered a turn. With `--observe` the gateway reaches the
worker through an observer in the script. For each turn that reads the instance
ID and passes the turn on over one TCP connection, and `http.json` keeps both
with the answer. The first worker has to have the first turn, or to have refused
it with `eviction pending`, and the second worker the other one. Run it both
ways, as only the gateway's own connection meets the worker that is gone. The
IDs are what the workers say of themselves.

`--saved` makes no call and checks the files in the output directory again. It
needs `--observe` if the calls were made with it, and fails with it if they were
not. It cannot tell a call from files that somebody wrote to fit. Nothing here replaces an Actor, and no
call says how long a replacement takes.

### Measure an interruption and the pacing

```sh
python3 -B experimental/voice/measure.py interrupt --bin "$B" --out interrupt.jsonl
python3 -B experimental/voice/measure.py pacing --bin "$B" --out pacing.jsonl
```

The times are those at which the kernel got the packets of the gateway. In
`interrupt` the caller begins to speak a random time of 0 to 20 ms after a
packet, drawn from `--seed`, so the last old packet comes 20 to 40 ms after the
first loud frame even if the gateway stops at once. Use the times from the last
loud frame, which the gateway needs to hear. Of the time to the first new
packet, 200 ms are the ten quiet frames it waits for.

The gateway logs the interrupt after the reply can send nothing more, so
`interrupt_to_last_old` has to be negative in every call. In the calls named
`held` the caller stops reading its socket before it speaks, and reads on after
its last quiet frame. So it reads the last old packet about 200 ms after the
interrupt (`interrupt_to_last_old_read`) although it was sent before. Do not
take the time at which a program read a packet for the time at which it was
sent.

The output names the host, its kernel and its load. Caller, worker and gateway
share that host, and there is no network, so the numbers say nothing about a
call over one.

### Speak to it

`spoken/listen.py` recognizes the word hello with pocketsphinx, on the CPU and
without a network. This needs an ffmpeg that has flite, for the caller's voice,
and Python 3.10 to 3.13 on x86-64 Linux with glibc:

```sh
python3 -m venv venv
venv/bin/pip install --require-hashes --no-deps --only-binary :all: \
  -r experimental/voice/spoken/requirements.txt
venv/bin/python -B experimental/voice/check_spoken.py --bin "$B" --out spoken
```

The check has four synthetic voices say hello and 24 other words. It then calls
the gateway with hello, another word, silence and a command that is one frame
short, and only the first may get a reply, which is kept in `received.wav`.

Twelve of the other words sound like hello. In one run it was heard in 14 of
their 48 tries, with below, follow and pillow among them. So this shows the path
from speech to reply, and not that a caller's other words are refused.

## Call it through the lab proxy

`test/e2e/voice/voice.sh` places such calls on a kind cluster. They have not been
tried in the lab yet. Use private IPv4 addresses without NAT, and peers that
only the lab can reach. The gateway takes SIP from the address in `-proxy` only,
and sends RTP only to an address in `-relay` within `-port-min` and `-port-max`.
That is a check of the address and no authentication, so never let it answer
public calls. If the proxy has relays on several nodes, name them all, with
commas between them. The addresses below are examples.

```sh
"$B/voice-worker" -http 127.0.0.1:18642
```

In another shell with the same `B`:

```sh
"$B/voice-gateway" -sip 10.42.0.21:5060 -proxy 10.42.0.10:5060 \
  -rtp 10.42.0.21:4000 -relay 10.42.0.11 -port-min 20000 -port-max 20255 \
  -extension 9910 -worker http://127.0.0.1:18642 >shadow.jsonl
```

Call `sip:9910@10.42.0.21:5060` through the proxy with one sendrecv RTP/AVP
stream that offers PCMU, and hang up with BYE. Add `-live` to send the audio.
The reply is a 660 Hz tone of 600 ms, or the file of `-wav`: 8 kHz mono PCM16,
1 to 500 whole frames of 20 ms. The fallback is a 440 Hz tone of 240 ms.
With `-two-tones` the even turns play 880 Hz, so that a recording shows whether
a packet belongs to a turn or to the one before.

The gateway handles one call and then exits. It knows INVITE, ACK, BYE and
CANCEL. It answers at once, so a CANCEL can end the call only with `-ring`,
which sends 180 Ringing and waits that long. A BYE or CANCEL that the proxy
repeats after the call gets its 200 again only within the time of `-linger`. An
INVITE for another extension or with an offer that the gateway cannot take gets
a 488, and the gateway waits for the next one. Once it has a call, another
INVITE gets no response, like anything else it does not take. The gateway has no
re-INVITE, RTCP, SRTP, ICE or session timer. If it ends before the caller hangs
up, by an error or by `-limit`, it sends no BYE.

`-answered DIR` names a directory in which the gateway keeps every call it
answers. The entry is on disk before the first 200 OK. A gateway started again
with the same directory refuses such a call with 486, so an INVITE that the
proxy repeats does not play the reply twice. If the gateway dies between the
entry and the 200 OK, nobody answers that call. Make the directory yourself and
do not empty it: the gateway never makes one, and removes no entry.

When the caller's audio has three loud frames in a row, the reply stops. After
ten quiet ones the next turn begins. Only the first RTP source (SSRC) of the
caller counts, and packets that come again do not. This works for test tones and
was not tried with speech.

With `-recognizer PROGRAM` the gateway does not reply to the ACK. It hands the
caller's first 60 frames in a row to the program, as little-endian PCM16 on its
input, and replies if the program prints `hello`. If it prints `reject`, fails
or takes longer than `-budget`, the event log says so and the call has no reply.
The program sees no environment variable but PATH. Such a call has one turn, and
the caller cannot interrupt it.

`spoken/listen.py` took 1.0 to 1.3 s for a command in six runs on one machine,
so the default `-budget` of 500 ms is too short for it.

### With an Agent Substrate Actor

In place of `-worker`, name an existing Actor that runs `voice-worker`:

```sh
  -actor "$ACTOR" -uid "$ACTOR_UID" -atespace "$SPACE" \
  -namespace voice-workers -pool "$POOL" -runtime gvisor -budget 10s
```

The gateway then runs `kubectl-ate` with the kubeconfig of its host, and resumes
the Actor if it is suspended. `kubectl-ate` runs five times before a reply, and
eight times if it has to resume the Actor, so the default `-budget` of 500 ms is
probably too short. The requirements are in the [Substrate
notes](substrate/README.md).

## What a start means

* Each answered call is a new session with a random ID. A turn has one reply,
  from the worker or the fallback, and a send that failed uses it up too.
* `voice-worker` admits a turn if no eviction was pending when its headers came
  and none has come when the whole body is read. Otherwise it refuses the turn
  with a 503, also if it was resumed in between, or with a 400 if the body is
  malformed or cut short. The gateway then plays the fallback. An eviction after
  that last look cannot take the reply back.
* A worker's reply counts only for the latest grant, from the worker the grant
  names, and before its deadline. The deadline is checked once more after the
  log of the intent is written and right before the first packet. The time of
  that check is the `At` of the `start` event.
* The deadline does not bound when the packet leaves. The process can lose the
  CPU between the check and the send.
* If the worker's reply misses the deadline, the fallback starts however late
  the gateway comes to it. With `-grace` one that would start that long after the
  deadline is left out, and the turn has no reply.
* Apart from the directory of `-answered`, the state is in memory. After a
  restart the call is lost, and the log is not read back.
* For an Actor, the gateway compares UID, activation and worker before and
  after the request. A change after the last read goes unnoticed.
* A successful send means that the kernel took the packet. Whether the caller
  heard it has to be measured at the receiver.
