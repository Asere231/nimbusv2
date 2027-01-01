# Shortcomings

**15 things are wrong with Nimbus, or chosen to stay wrong.** 0 pieces of
deferred work, **15 Known limits**, and 0 findings reported and not fixed.

This page is the index. It does not restate
[ROADMAP.md](ROADMAP.md) or [LIMITATIONS.md](LIMITATIONS.md) — a third
copy of either would drift, which is the failure this repository keeps
finding in itself — so each entry here is one line and a pointer, plus
the one thing neither file carries: **for every known limit, the
condition that would reopen it.** Grepped on 2026-12-16, not one of the
45 states one.

## How to read this, and what it is not

Three files say what is wrong, and they are not interchangeable:

| file | question it answers |
|---|---|
| [LIMITATIONS.md](LIMITATIONS.md) | What Nimbus **cannot** do — closing it would break a project rule, or the host forbids it |
| [ROADMAP.md](ROADMAP.md) § Known limits | What Nimbus **chose not to** do, each with its reason |
| this page | All of it at once, with a count, and when each decision would be revisited |

About five of the 15 known limits also appear in LIMITATIONS.md, because
a structural limitation and a decision not to build can be the same fact
read two ways. Where they overlap, LIMITATIONS.md has the measurement and
this page has the reopening condition.

**A decision is not a gap.** Most of what follows was decided rather than
missed, and the reason is recorded beside it. Reading a refusal as an
unfinished feature is the mistake this page exists to prevent — and so is
the reverse, which this repository has made more often: a limitation
written in the present tense that quietly stopped being true. Read a
"cannot" here sceptically, including ours. The documentation pass of
2026-12-22 found dozens more of that shape.

**How the 15 was counted.** 15 is the count of top-level bullets under
ROADMAP's Known limits, checked against that file by
`TestTheShortcomingsPageCountsWhatTheRoadmapHolds`. 0 is the deferred work:
every area is closed. When an area opens again it gets a row in a table, where a
*listed group* counts as one item because the group is what somebody would pick
up as a job, and `TestTheDeferredWorkTableAddsUp` sums it. The findings, of which there are none, are in
part 3. The three numbers measure different
kinds of thing and adding them gives a size, not a score.

---

## 1. Deferred work

ROADMAP's Intake section, which is one entry with 21 sub-bullets by area.
**0 areas still defer work; all twenty-one are closed.** Intake is built only when a
study design needs one of its items — it is not a backlog to grind
through, and an empty-looking milestone is not a reason to start on it.

**The line between this section and the next** is Bryan's, drawn on
2026-12-18. Deferred work is what a design might need and could be built
offline when chosen. A Known limit is a decision not to, with a reason
that still holds. Every limit was read against it that day and sixteen
moved here. Six of those had a recorded reason that was
false or had expired, measured the same day and said in ROADMAP. Nothing
was built that day, so the total did not change. Twelve of the sixteen were
built, and most of a thirteenth, on 2026-12-19; what they left was four limits, the last three below among them, and the four Policy
evaluation items. On 2026-12-20 Container Apps was closed, two of the four
Policy evaluation items and one of Blob storage's three were built, and Event
Grid namespaces became a refusal by name: the total went from 71 to 68. On
2026-12-22 the change feed and point-in-time restore were built, which closed
Blob storage: 67. On 2026-12-23 namespaces and the four refused destinations
were built, which closed Event Grid, and a finding was fixed: 64. Later that
day the `nimbus run` wrapper was built, which closed Nimbus itself: 63.
Conditions on Azure role assignments were built with it; they were half of an
item, whose other half is GCP's. The same evening the AWS tier was built, which
closed S3, Lambda, CloudWatch Logs and EKS and left Policy evaluation with
GCP's half alone: 55. On 2026-12-24 the GCP tier was built, which closed the
last six areas: 38. The same day four Known limits stopped being true: V2
signed URLs had come with that tier, an explicit null clears a field, 41 AWS
managed policies are bundled, and POSIX ACLs decide. A fifth, about blob copies,
is half as long: 34. The system namespaces can be shown since the map was
built, that day too: 33. On 2026-12-26 four more were
closed (the Kubernetes view at scale, `examples/multicloud` in CI, a stopped
Docker, a Lambda's deadline) and a finding was added: 30. It was
fixed the same day: 29. The blob index got its stale window that
evening: 28. PostgreSQL servers run since that night: 27. On
2026-12-27 the small ones were gone through: six limits stopped being true, or were
never Nimbus's, and the finding about Windows was closed: 20. The large ones were begun
that day, and an apply now survives a restart: 19. EKS nodes became
instances and their access entries decide: 17. Deployment stacks
make deny assignments since 2026-12-28, and the four condition attributes are
answered: 16. The users of a domain mount an Azure file share
since 2026-12-29: 15. On 2026-12-31 empty Docker volumes that a delete left were
found, 16, and fixed the same day: 15. So were two of the page: a view
that stayed empty with the legend open, and what Classic lost to a view. **Nothing
is deferred now.** What each area still leaves out is in its Shipped entry in ROADMAP.

Closed, listed so a reader does not go looking: **Azure web sites**,
**DynamoDB indexes**, **Storage tables**, **SAS**, **ADLS Gen2**, **Key
Vault**, **Container Apps**, **Blob storage**, **Event Grid**, **Nimbus
itself**, **S3**, **Lambda**, **CloudWatch Logs**, **EKS**, **Cloud Run**,
**Pub/Sub**, **Cloud Storage**, **GCP OAuth**, **GKE**, **Policy evaluation** and
**File service** have nothing outstanding.

**Sizing is outside this repository.** `~/workspace/nimbus-triage/intake-measurement-report.md`
(61,988 bytes, dated 8 December 2026) counted 60 sub-items at 21.5–34
sessions if every one were built, of which ROADMAP records 14 closed —
seven by deciding, on 2026-12-08, and seven by building, on 2026-12-09.
Those figures are cited as ROADMAP states them and were **not re-counted
here**. They cover neither Event Grid nor the sixteen that moved here on 2026-12-18.

---

## 2. Known limits

All 15, in ROADMAP's own order so the two can be compared line for line.
Each carries a one-word **blocker** and the condition that would reopen
it. The blocker vocabulary is fixed: *evidence* (no offline source
exists), *ground rule* (stdlib-only, offline, or never calling a real
cloud), *no client* (nothing available here can reach it), *architecture*
(a container is not a machine; a cluster is k3s), *by design* (a property
Nimbus deliberately does not model), *client bug*, *curation* (a
transcription that can go stale), and *scope* (deliberately untested
rather than unbuilt).

Every reopening condition below is **derived from that entry's own stated
reason** — if the reason is "no page gives the number", the condition is
a page giving the number. None is invented, and none is a promise.

1. **Which roles exist is a curation** — any role not in a catalogue
   refuses and names itself; the catalogues are transcriptions, and no
   test notices a provider revising one. Read again on 2026-12-28 with
   `tools/iamcheck`, which found nothing revised. *curation* | reopens:
   whenever that tool reports a difference.
2. **An instance is a container unless it asks to be a virtual machine**, and
   then it is one of eleven systems on x86-64 (Ubuntu, Debian, Rocky, AlmaLinux, Amazon
   Linux, openSUSE), or Ubuntu 24.04 on a Mac with Apple silicon, emulated: no Windows, no
   other system. *download* | reopens: if a design needs another system.
3. **Rules and addresses decide between instances, and for Lambda** — on all
   three clouds, over peerings, over VPNs between two networks here, and at
   public addresses. A name is found in the hosts file and not by `dig`, of a cluster only
   the way out counts, and a pod that calls a firewall is not known from this computer.
   *architecture* | reopens: when a design needs a private DNS zone or a transit gateway.
4. **A presigned URL's signature is not verified** — its expiry and its
   identity are. Nimbus holds no secret for a base credential, so there
   is nothing to recompute against. *by design* | reopens: never for a
   base key; an assumed-role key could be verified and deliberately is
   not, because verifying one form and not the other makes a failure
   mean two things.
5. **A run recorded before snapshots existed replays without its
    baseline** — nothing can recover what was never recorded. *by
    design* | reopens: never, for those runs.
6. **Key Vault refuses the HSM key types** — `RSA-HSM`, `EC-HSM`,
    `OCT`, `OCT-HSM`: a key claiming to be HSM-backed and not being so
    would misrepresent where its private half lives. *by design* |
    reopens: never, without an HSM.
7. **An EKS access policy AWS does not print in full is refused** — ten
    are only described, ClusterInsights among them, and two have a row
    about objects the page does not name. The thirteen others are
    evaluated. *evidence* | reopens: when AWS publishes a table, which
    `tools/iamcheck` reports.
8. **A forged credential is still accepted; only the deadline is
    checked** — Nimbus signs with a literal string and derives every AWS
    key from a role's ARN, so a client can mint its own. *by design* |
    reopens: never; an emulator refusing a credential for inauthenticity
    would be checking something it issued.
9. **Key Vault's vault-managed storage accounts are not served** —
    Microsoft deprecated the feature and the az command group is gone.
    *no client* | reopens: never.
10. **`POST /rng` is not served** — it is a Managed HSM's operation, and
    az's one command for it takes `--hsm-name`; the permissions table has no
    row for it. *by design* | reopens: if Nimbus emulated a Managed HSM,
    which it refuses by name.
11. **A certificate policy's `EmailContacts` sends no mail** — it is
    email to the vault's certificate contacts, not an Event Grid event,
    and Nimbus calls no mail server. *ground rule* | reopens: never.
12. **A certificate cannot be issued through a non-Self issuer** —
    issuing needs a network call to a public CA, which Nimbus will not
    make. The issuer record is kept and storing one deliberately does
    not make it able to issue. *ground rule* | reopens: never.
13. **An Event Grid webhook off this machine is refused** — Event Grid
    would POST to it, which is the network. A webhook must be https on a
    `*.nimbus.localhost` name Nimbus serves. *ground rule* | reopens:
    never.
14. **Event Grid partner topics are not served** — their events come
    from a third-party SaaS provider, which is the network. A
    subscription on one is refused by name. *ground rule* | reopens:
    never.
15. **An Azure blob copy's source must be inside this Nimbus** — a source at
    any other host is the network. *ground rule* | reopens: never.

---

## 3. Reported and not fixed

Nothing is open as of 2026-12-27.

One left that day: two checks that Windows could not run. The race check runs in
WSL's Ubuntu (`test/windows/race.sh`), and az 2.92.0 makes queue, table and
directory SAS tokens for the storage hostname that accounts have now.

One left on 2026-12-26: no PostgreSQL server ran, from the NovaBank IaC work.
One does now; see ROADMAP's Shipped entry.

One came and left on 2026-12-26: a delete while Docker was stopped forgot the
container that was still there. It is remembered and removed when Docker is
back; see CHANGELOG.

One left on 2026-12-23: a Kubernetes cluster whose container died at start was
waited on for five minutes and its nodes were blamed. Every wait looks at its
container now; see ROADMAP's Shipped entry for that day.

One left on 2026-12-22: a "still unfixed" in CLAUDE.md that had been false for
five days. It was corrected when this page was written, so it was never open
here; it is among the wrong claims in LIMITATIONS.md now. The k3s finding took
its place, so the count did not change.

Two left on 2026-12-19: `newETag`, which adds one when the clock has not
moved, and queues and tables made on Azure's data plane, which are in ARM
now.

Closed on 2026-12-18: the restart and readiness tests that failed under
load. Two causes were in Nimbus -- every memory-only process shared one
temporary directory, and an async deployment could start a site stopped
after it read it -- and the rest was the test harness; see ROADMAP's
Shipped entry for 2026-12-18.

Three left on 2026-12-17: a blob lease is classifiable for a SAS, the five
container operations only an account SAS may perform are refused to a service
SAS, and Lease Blob's letters are decided per lease action, which settles the
divergence the third named. See ROADMAP's Shipped entry for 2026-12-17.

---

## What is not here

**Shipped work and what each entry leaves out** is in
[ROADMAP.md](ROADMAP.md) under Shipped — 231 entries, each stating its
own gaps. Those per-entry gaps are not counted in that total: an entry that
works and says what it does not cover is not a shortcoming.

**How CI behaves** — the runner starvation, the Docker Hub auth outage —
is in ROADMAP under "Reading CI". Those are facts about CI, not limits
of Nimbus.

**Claims that turned out to be wrong** are kept, not deleted, in
LIMITATIONS.md's last section. Five were found false in a single audit,
all the same shape: a limitation written in the present tense and then
shipped, or an absent Go *package* read as an absent *capability*.
The reclassification of 2026-12-18 found
six more among the Known limits themselves.
