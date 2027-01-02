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

X04 is not core, but eight of its observations are safety checks, named in
[its section](cases/g2.md#x04). G2 is complete only when each of the eight has a judge and
has held in a valid run of every variant in which it is judged. A failure of one of them in
any valid run blocks G2 until it is fixed. A failure of any other observation needs only an
issue, as for a case that is not core.

| Verdict | Meaning |
|---|---|
| PASS | All three runs meet the required observation. |
| FAIL | All three runs fail the required observation. The issue gives the cause: this project, an upstream project, or not yet known. For an upstream cause, it links the upstream report. |
| BLOCKED (environment) | The environment cannot run the case, so it was not run. |
| FLAKY | Valid runs of the same commit and setup disagree. |
| INVALID | One of the three runs is INVALID: it was voided or its fault injection had no effect, and so was its one rerun; or its failure was traced to the environment. |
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

A run of `g0run` that the netem check or a failed step stopped before its call is BLOCKED too.
The G3 runner records such a run as INVALID. Either is run again once, and the rerun counts in
its place. A run gets one rerun for this or for being void, not both.

A case is judged from its three runs. If one of them is INVALID, the case is INVALID.
Otherwise, if one is BLOCKED, the case is BLOCKED. Otherwise the case is PASS when all
three pass, FAIL when all three fail, and FLAKY when they disagree. B01 and B02 are judged from
at least ten pairs of runs instead, B02 from ten with each KubeVoIP variant, as
[#2951](https://github.com/thc1006/dra-voip/issues/2951) and
[#2952](https://github.com/thc1006/dra-voip/issues/2952) ask. Each is PASS only when every run
passes.

In the environment column, `kind` is a kind cluster and `lab` is the cluster of libvirt
virtual machines. G4 runs in the lab, and only N03 also needs hosts outside it. N01's formal
runs, and N02's runs behind a NAT, use a NAT inside the lab.
The evidence column links the evidence bundle of the run that set the verdict.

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
| [M01](cases/g2.md#m01) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m01) | |
| [M02](cases/g2.md#m02) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m02) | |
| [M20](cases/g2.md#m20) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m20) | |
| [M21](cases/g2.md#m21) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m21) | |
| [M03](cases/g2.md#m03) | G2 | No | lab | PASS | [G2 baseline](baselines/g2.md#m03) | |
| [M04](cases/g2.md#m04) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m04) | |
| [M05](cases/g2.md#m05) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m05) | |
| [M06](cases/g2.md#m06) | G2 | No | lab | PASS | [G2 baseline](baselines/g2.md#m06) | |
| [M08](cases/g2.md#m08) | G2 | No | lab | PASS | [G2 baseline](baselines/g2.md#m08) | |
| [M09-MVP](cases/g2.md#m09-mvp) | G2 | No | lab | PASS | [G2 baseline](baselines/g2.md#m09-mvp) | |
| [M10](cases/g2.md#m10) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m10) | |
| [M11](cases/g2.md#m11) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m11) | |
| [M12](cases/g2.md#m12) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m12) | |
| [M13](cases/g2.md#m13) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m13) | |
| [M14](cases/g2.md#m14) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m14) | |
| [M15-MVP](cases/g2.md#m15-mvp) | G2 | No | lab | PASS | [G2 baseline](baselines/g2.md#m15-mvp) | |
| [M16](cases/g2.md#m16) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m16) | |
| [M17](cases/g2.md#m17) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m17) | |
| [M18](cases/g2.md#m18) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#m18) | |
| [K05](cases/g2.md#k05) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#k05) | |
| [K06](cases/g2.md#k06) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#k06) | |
| [F06](cases/g2.md#f06) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#f06) | |
| [D11](cases/g2.md#d11) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#d11) | |
| [NG01](cases/g2.md#ng01) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng01) | |
| [NG02](cases/g2.md#ng02) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng02) | |
| [NG03](cases/g2.md#ng03) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng03) | |
| [NG04](cases/g2.md#ng04) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng04) | |
| [NG05](cases/g2.md#ng05) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng05) | |
| [NG06](cases/g2.md#ng06) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng06) | |
| [NG07](cases/g2.md#ng07) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng07) | |
| [NG08](cases/g2.md#ng08) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng08) | |
| [NG09](cases/g2.md#ng09) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng09) | |
| [NG10](cases/g2.md#ng10) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng10) | |
| [NG11](cases/g2.md#ng11) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng11) | |
| [NG12](cases/g2.md#ng12) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng12) | |
| [NG13](cases/g2.md#ng13) | G2 | Yes | lab | PASS | [G2 baseline](baselines/g2.md#ng13) | |
| [X04](cases/g2.md#x04) | G2 | No (safety checks) | lab | PASS | [G2 baseline](baselines/g2.md#x04) | |
| [D03](cases/g3.md#d03) | G3 | Yes | lab | PASS | [G3 baseline](baselines/g3.md#d03) | |
| [D08](cases/g3.md#d08) | G3 | Yes | lab | PASS | [G3 baseline](baselines/g3.md#d08) | |
| [D12](cases/g3.md#d12) | G3 | Yes | lab | PASS | [G3 baseline](baselines/g3.md#d12) | |
| [D13](cases/g3.md#d13) | G3 | Yes | lab | PASS | [G3 baseline](baselines/g3.md#d13) | |
| [D14](cases/g3.md#d14) | G3 | Yes | lab | PASS | [G3 baseline](baselines/g3.md#d14) | |
| [F01](cases/g3.md#f01) | G3 | No | lab | PASS | [G3 baseline](baselines/g3.md#f01) | |
| [F02](cases/g3.md#f02) | G3 | Yes | lab | PASS | [G3 baseline](baselines/g3.md#f02) | |
| [F03](cases/g3.md#f03) | G3 | Yes | lab | PASS | [G3 baseline](baselines/g3.md#f03) | |
| [F04](cases/g3.md#f04) | G3 | No | lab | PASS | [G3 baseline](baselines/g3.md#f04) | |
| [M07](cases/g3.md#m07) | G3 | No | lab | PASS | [G3 baseline](baselines/g3.md#m07) | |
| [B01](cases/g3.md#b01) | G3 | No | lab | PASS | [G3 baseline](baselines/g3.md#b01) | |
| [B02](cases/g3.md#b02) | G3 | No | lab | PASS | [G3 baseline](baselines/g3.md#b02) | |
| [B03](cases/g3.md#b03) | G3 | No | lab | PASS | [G3 baseline](baselines/g3.md#b03) | |
| [X02](cases/g3.md#x02) | G3 | No | lab | PASS | [G3 baseline](baselines/g3.md#x02) | |
| [X03](cases/g3.md#x03) | G3 | Yes | lab | PASS | [G3 baseline](baselines/g3.md#x03) | |
| [M09-P2](cases/g4.md#m09-p2) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#m09-p2) | |
| [M15-P2](cases/g4.md#m15-p2) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#m15-p2) | |
| [M19](cases/g4.md#m19) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#m19) | |
| [D09-P2](cases/g4.md#d09-p2) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#d09-p2) | |
| [F05](cases/g4.md#f05) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#f05) | |
| [N01](cases/g4.md#n01) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#n01) | |
| [N02](cases/g4.md#n02) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#n02) | |
| [N03](cases/g4.md#n03) | G4 | No | lab and external hosts | BLOCKED | | [#2969](https://github.com/thc1006/dra-voip/issues/2969) |
| [NG14](cases/g4.md#ng14) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#ng14) | |
| [NG15](cases/g4.md#ng15) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#ng15) | |
| [X01](cases/g4.md#x01) | G4 | No | lab | PASS | [G4 baseline](baselines/g4.md#x01) | |
