# X03's handover sequences: the lab runs

These tools are for the lab runs of [the ten handover sequences](../../../../docs/cases/g3.md#the-ten-handover-sequences)
that [#9047](https://github.com/thc1006/dra-voip/issues/9047) asks for. [x03seqlab.sh](../x03seqlab.sh)
runs sequences 1 to 9 of a plan. The tools plan the runs and check their review. They run nothing,
and no verdict comes from them. They need Python 3.11 or later and no packages.

## The container tests

```sh
go test -tags g0a,dravoip_faults -count=1 -json -run '^TestSequence' ./test/media/kamailiocfg/ >run.jsonl
python3 -B test/e2e/g3/x03study/sequences.py run.jsonl
```

This pattern leaves out sequence 1, which is `TestControllerHandover/resumed`.
`-run '^TestControllerHandover$/^resumed$'` runs it, and it needs a kube-apiserver too.

`sequences.py` prints the number of runs and the seed of each sequence that passed, and how many
random kills of sequence 8 came after the executor had finished (`exited_before_kill` has the runs),
how many calls sequence 9 offered, and the least and the longest wait of an offer in sequence 10.
`missing` has the sequences that did not run. Sequence 10's test passes when it sees the delay of
kamailio/kamailio#5237, so its PASS does not say that the sequence holds.

## The plan

```sh
python3 -B test/e2e/g3/x03study/study.py plan --seed 42 >plan.json
```

It has 100 rounds, or more with `--rounds`, each with the ten sequences once in an order drawn
from the seed. `timing_seed` is for the driver's random waits. Choose the seed and the rounds before
the first run, and keep failed runs. The same seed and rounds give the same plan, so the other
commands make it again and do not read `plan.json`. Give them the same `--seed` and `--rounds`.

## The review

A run has a directory named for its slot, such as `s08-r001`, with three logs: `executor.log`,
`kamailio.log`, and `observer.log`, in which the driver notes what it did and saw. Each log is
one event a line. Beside them the driver writes `slot.json` with the slot, the kind and the timing
seed that it used, as the plan has them:

```json
{"slot": "s06-r001", "kind": "executor-restarted", "timing_seed": "1234"}
```

`kind` is empty for a sequence without kinds. `timing_seed` is a string, since it can be over 2^53,
and some JSON readers round such a number.

```sh
python3 -B test/e2e/g3/x03study/study.py template --seed 42 --rounds 100 RUNS >RUNS/reviews.jsonl
python3 -B test/e2e/g3/x03study/study.py audit --seed 42 --rounds 100 --lab LAB_BUILD \
  --commit COMMIT --kamailio-sha256 SHA256 RUNS >audit.json
```

`template` prints one review a line, and the reviewer fills it in:

- `lab`, `commit` and `reviewer`, and `result`, which is `passed` for a run that passes.
- `logs`: a label for each line. In `executor.log` and `kamailio.log` it is `current` for a
  command of the present leader, `refused` for an old one that was refused, `accepted` for an old
  one that was not, and `other`. In `observer.log` it is `fact` or `other`.
- `observed`: for each of the slot's `facts`, the number of the line of `observer.log` that shows
  it, counted from 1.
- `call_ns`, for sequence 9: when the call and the reload began and ended, in whole nanoseconds on one clock.
- `kamailio_sha256`, for sequence 10: the binary that ran. `audit` wants the one named with
  `--kamailio-sha256`, which has to have the fixes for kamailio/kamailio#5237 and
  kamailio/kamailio#5238. Without the option no run of sequence 10 passes.

Both commands stop with an error if `RUNS` has a directory that is not named for a run of the plan.

`audit` prints how many runs of each sequence pass, and why each other run does not. It exits with 1
when a run of the plan does not pass. It finds lines left `unread` or `accepted`, a log that
changed after the review, one that two runs share or the same log twice in a run, a `slot.json`
that is not the plan's, and facts without a line or out of order. It cannot find a wrong label, or
an event that no log has.
