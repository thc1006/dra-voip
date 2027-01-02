# Decisions when workers are short

`voice-trial` releases bursts of sessions, at once or at a fixed rate, and lets
them ask a limited number of workers. Each session has one turn and must log
one shadow start or one fallback. There is no audio, SIP or cluster.

## Run

```bash
mkdir -p _output/bin runs
CGO_ENABLED=0 go build -o _output/bin/ ./experimental/voice/cmd/...
_output/bin/voice-worker -http 127.0.0.1:18642 &
worker=$!
for path in in-process http; do
  url=
  if [ "$path" = http ]; then url=http://127.0.0.1:18642; fi
  _output/bin/voice-trial -worker "$url" -out "runs/$path-control" \
    -capacity 32 -pressure 0 -delay-min 0 -delay-max 0 -budget 250ms
  for gate in reject wait; do
    _output/bin/voice-trial -worker "$url" -out "runs/$path-$gate" -gate "$gate"
  done
done
kill "$worker"
```

Each run needs a new `-out` directory. Without `-worker` the worker is in the
process of the trial. The control runs have no delay and a slot for every
session. They also have another budget, so their difference from the other runs
is not the effect of the gate. Compare `reject` with `wait`.

## Settings

* With `-interval D` the sessions of a burst are released D apart, however long
  the earlier ones take.
* `-budget` runs from the release of a session, so one that begins late has
  less of it left.
* `-capacity` less `-pressure` calls can run at once. `-pressure` only takes
  slots away. It puts no load on the machine.
* A call that finds no free slot fails (`-gate reject`) or waits for one until
  the deadline (`-gate wait`). With `-queue N` at most N calls wait, and any
  more fail. With `-max-wait D` a call also fails while the one that has waited
  longest has done so for D or more.
* With `-reserve D` a call gets no slot once only D or less of its budget is
  left, and fails then. The trial does not look at the delay that the call is
  going to have, so this also refuses calls that would have been in time.
* A call holds its slot for a delay between `-delay-min` and `-delay-max`
  before it asks the worker. The seed fixes the delays, which are in
  `plan.json`. Which session gets a slot first is up to the scheduler.

## Results

`samples.jsonl` has a row per session. Its times are in nanoseconds, and the
first four count from just before the turn begins:

* `submit_ns`: the call that begins the turn has returned.
* `deadline_from_begin_ns`: the deadline. With `release_to_begin_ns` it adds up
  to a little more than `-budget`, as the call sets it a moment later.
* `checked_ns`: the session checked the deadline last, right before it logged
  the start or fallback. For a `success` this is always before the deadline,
  or the row is an `error`.
* `decision_ns`: the trial saw the decision. It can be past the deadline, also
  for a `success`, if the scheduler ran something else after the check.
* `admission_ns`, `service_ns`, `call_ns`: the wait for a slot, the time in the
  slot, and the request in it. A row that was not `admitted` has the time it
  waited in vain and no time in the slot. One that was not `invoked` has no
  request.
* `release_to_begin_ns`: from the release of the session, as planned, to the
  start of the turn.
* `late_ns`: from the same release to when the session set its deadline. This is
  how late the trial itself was. With `-interval` up to about 1 ms is normal,
  as Go's timers wait in whole milliseconds on Linux.

`worker_status` is what the worker side saw. It can be `ok` for a fallback when
the answer came too late. A call that failed because of `-reserve` has
`time-short`, and one that found no slot or place to wait has `capacity-full`.

`summary.json` has nearest-rank p50, p95 and p99 of `late_ns`, and of
`submit_ns` and `decision_ns` for successes and fallbacks apart. Without it the
run was not complete. The command fails if a session or a worker had an error.
A full pool or a passed deadline is no error.

The times are of this process and machine. They say nothing of audio, of a
model or of a sandbox. Sessions of one burst depend on each other, so count
bursts and not sessions when you compare runs.

## Compare settings

`study.py` runs the trial under several settings. The runs of a block have the
same delays, apart from those without any. They have the worker in the process
of the trial and over HTTP, and every order of the settings comes equally often.
The blocks run in a random order, which `--seed` fixes.

| Study | Settings |
|---|---|
| `queue` | no queue, a queue of 2 or 4, and `-max-wait 5ms`, with 8 slots and delays of 5 to 35 ms |
| `slots` | 8 or 32 slots, with these delays or none, and no queue |
| `reserve` | no queue, or a queue of 8 with `-reserve` 0, 10 ms or 20 ms, with the slots and delays of `queue` |

Run `voice-worker` on another host, so that it takes no CPU time from the
trial. It has no authentication: use a private network that only the lab can
reach.

```bash
python3 -B experimental/voice/cmd/voice-trial/study.py queue runs/queue \
  --bin _output/bin --trial-cpus 4,10 --worker http://10.42.0.21:18642
python3 -B experimental/voice/cmd/voice-trial/study_report.py runs/queue
```

A block in which more than 1% of the sessions of a run were over 2 ms late is
run again, up to three times in all. A block that was late each time does not
count, and the orders are then no longer balanced. SIGTERM ends the study after
the run in hand. `study.json` names the blocks that count, also if a run failed.

The report counts from the samples. It has the sessions that got a reply in
time, those that were rejected, those that `-reserve` refused (`time_short`) and
those that were late. It compares each setting with every one before it in the
table. The intervals take the block as the unit, as the sessions of one run
depend on each other. Blocks that are not balanced give no comparison, unless
you ask with `--unbalanced`.

The slots and the delays are in the trial, also over HTTP, where the worker
only echoes the turn. So the studies compare settings of the endpoint and do
not measure a worker.

The Python tests are not part of CI:

```bash
(cd experimental/voice/cmd/voice-trial && python3 -B -m unittest test_study test_study_report)
```
