# Acceptance status

This table holds the verdict of every acceptance case. Each case is judged in one stage
and one environment, its formal environment. Results from other stages or environments
are kept as evidence and do not set a verdict. For example, the G0 media baseline records
evidence for M01, M02 and M20 and judges no case.

Core cases must pass for the first release. A stage is complete when all of its core cases
pass, every other case of the stage has a verdict, each case that did not pass has an
issue, and the demonstration that the stage's design sets has been shown.

Four cases have two rows. M09, M15 and D09 are split into an MVP part and a phase 2 part.
D11-G1 is the part of D11 that rebuilds the CDI spec and configuration after a reboot,
judged in G1; the D11 row is the whole case, judged in G2. Cases NG01 to NG15 overlap some
other cases, for example NG12 and M14, and each row gets its own verdict.

| Verdict | Meaning |
|---|---|
| PASS | All three runs meet the required observation. |
| FAIL | All three runs fail the required observation. The issue gives the cause: this project, an upstream project, or not yet known. For an upstream cause, it links the upstream report. |
| BLOCKED (environment) | The environment cannot run the case, so it was not run. |
| FLAKY | Valid runs of the same commit and setup disagree. |
| INVALID | A run was voided or its fault injection had no effect, and so was its one rerun; or a failure was traced to the environment. |
| PENDING | Not run yet. |

While a failure is investigated, it is recorded as FAIL with the cause not yet known. A
failure traced to the environment is recorded as INVALID, and its issue names the
environment as the cause.

A failure that rests on timing, or on media that did not arrive, can come from
maintenance of the lab host. When every failure of a run is of that kind and overlaps a
maintenance window, the run is BLOCKED, its failures are still recorded, and the run is
repeated once. Until then the case is PENDING. A case with a run that maintenance blocks
twice is BLOCKED and gets an issue. If the lab's bridge netfilter changed or a kernel
taint was added during such a run, the run is INVALID, not BLOCKED.

A case is judged from its three runs. If one of them is INVALID, the case is INVALID.
Otherwise, if one is BLOCKED, the case is BLOCKED. Otherwise the case is PASS when all
three pass, FAIL when all three fail, and FLAKY when they disagree.

In the environment column, `kind` is a kind cluster and `lab` is the cluster of libvirt
virtual machines. G4 runs in the lab and on external hosts; of its cases, N01 to N03 are
the ones that need an external host. The evidence column links
the evidence bundle of the run that set the verdict.

A failure that is a security problem is handled privately as [SECURITY.md](../SECURITY.md)
describes.

| Case | Stage | Core | Formal environment | Verdict | Evidence | Issue |
|---|---|---|---|---|---|---|
| [K01](cases/g1.md#k01) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#k01) | |
| [K02](cases/g1.md#k02) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#k02) | |
| [K03](cases/g1.md#k03) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#k03) | |
| [K04](cases/g1.md#k04) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#k04) | |
| [D01](cases/g1.md#d01) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#d01) | |
| [D02](cases/g1.md#d02) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#d02) | |
| [D04](cases/g1.md#d04) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#d04) | |
| [D05](cases/g1.md#d05) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#d05) | |
| [D06](cases/g1.md#d06) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#d06) | |
| [D07](cases/g1.md#d07) | G1 | Yes | kind | PASS | [G1 baseline](baselines/g1.md#d07) | |
| [D09-MVP](cases/g1.md#d09-mvp) | G1 | No | kind | PASS | [G1 baseline](baselines/g1.md#d09-mvp) | |
| [D10](cases/g1.md#d10) | G1 | No | kind | PASS | [G1 baseline](baselines/g1.md#d10) | |
| [D11-G1](cases/g1.md#d11-g1) | G1 | Yes | lab | PASS | [G1 baseline](baselines/g1.md#d11-g1) | |
| M01 | G2 | Yes | lab | PENDING | | |
| M02 | G2 | Yes | lab | PENDING | | |
| M20 | G2 | Yes | lab | PENDING | | |
| M03 | G2 | No | lab | PENDING | | |
| M04 | G2 | Yes | lab | PENDING | | |
| M05 | G2 | Yes | lab | PENDING | | |
| M06 | G2 | No | lab | PENDING | | |
| M08 | G2 | No | lab | PENDING | | |
| M09-MVP | G2 | No | lab | PENDING | | |
| M10 | G2 | Yes | lab | PENDING | | |
| M11 | G2 | Yes | lab | PENDING | | |
| M12 | G2 | Yes | lab | PENDING | | |
| M13 | G2 | Yes | lab | PENDING | | |
| M14 | G2 | Yes | lab | PENDING | | |
| M15-MVP | G2 | No | lab | PENDING | | |
| M16 | G2 | Yes | lab | PENDING | | |
| M17 | G2 | Yes | lab | PENDING | | |
| M18 | G2 | Yes | lab | PENDING | | |
| K05 | G2 | Yes | lab | PENDING | | |
| K06 | G2 | Yes | lab | PENDING | | |
| F06 | G2 | Yes | lab | PENDING | | |
| D11 | G2 | Yes | lab | PENDING | | |
| NG01 | G2 | Yes | lab | PENDING | | |
| NG02 | G2 | Yes | lab | PENDING | | |
| NG03 | G2 | Yes | lab | PENDING | | |
| NG04 | G2 | Yes | lab | PENDING | | |
| NG05 | G2 | Yes | lab | PENDING | | |
| NG06 | G2 | Yes | lab | PENDING | | |
| NG07 | G2 | Yes | lab | PENDING | | |
| NG08 | G2 | Yes | lab | PENDING | | |
| NG09 | G2 | Yes | lab | PENDING | | |
| NG10 | G2 | Yes | lab | PENDING | | |
| NG11 | G2 | Yes | lab | PENDING | | |
| NG12 | G2 | Yes | lab | PENDING | | |
| NG13 | G2 | Yes | lab | PENDING | | |
| D03 | G3 | Yes | lab | PENDING | | |
| D08 | G3 | Yes | lab | PENDING | | |
| D12 | G3 | Yes | lab | PENDING | | |
| D13 | G3 | Yes | lab | PENDING | | |
| D14 | G3 | Yes | lab | PENDING | | |
| F01 | G3 | No | lab | PENDING | | |
| F02 | G3 | Yes | lab | PENDING | | |
| F03 | G3 | Yes | lab | PENDING | | |
| F04 | G3 | No | lab | PENDING | | |
| M07 | G3 | No | lab | PENDING | | |
| B01 | G3 | No | lab | PENDING | | |
| B02 | G3 | No | lab | PENDING | | |
| B03 | G3 | No | lab | PENDING | | |
| X02 | G3 | No | lab | PENDING | | |
| X03 | G3 | Yes | lab | PENDING | | |
| M09-P2 | G4 | No | lab and external hosts | PENDING | | |
| M15-P2 | G4 | No | lab and external hosts | PENDING | | |
| M19 | G4 | No | lab and external hosts | PENDING | | |
| D09-P2 | G4 | No | lab and external hosts | PENDING | | |
| F05 | G4 | No | lab and external hosts | PENDING | | |
| N01 | G4 | No | lab and external hosts | PENDING | | |
| N02 | G4 | No | lab and external hosts | PENDING | | |
| N03 | G4 | No | lab and external hosts | PENDING | | |
| NG14 | G4 | No | lab and external hosts | PENDING | | |
| NG15 | G4 | No | lab and external hosts | PENDING | | |
| X01 | G4 | No | lab and external hosts | PENDING | | |
