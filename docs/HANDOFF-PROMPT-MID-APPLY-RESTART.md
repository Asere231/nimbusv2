# Surviving a restart in the middle of an apply

**Both steps are built.** Step 2 is `nimbus start --persist --hold-ports` since 2026-12-27
(`internal/hold`, `cmd/nimbus/hold.go`), the other way round from what is said below: the process that
is started holds the ports and Nimbus is its child, so nothing outlives a Nimbus that was stopped. The
rest of this file is the record of how it was decided.

Known limit "A mid-apply restart fails the apply". Looked at on 2026-12-26 on
Windows and stopped at the design, because holding the port open is neither
bounded nor enough.

**Half of it is built since (2026-12-26):** operations are saved with `--persist`
(`internal/journal/log.go`, `operations.go` in both clouds, `lro.go`) and a restart ends them.
Google's apply survives. What is left is the process that holds the port, for azurerm. Measured
again with the saved operations: port closed, azurerm 4.81.0 fails as before; port held open by a
stand-in, it finishes in 32 s with a clean plan.

## What was measured

Two servers with `--persist`, one of them behind a small front door: a second
process that owned the ports, copied bytes, and kept a connection waiting while
Nimbus was away. Both were killed while an AKS cluster, a container app and a
Cloud Run service were being created, and started again four seconds later.
azurerm 4.81.0, google 6.50.0.

| | port closed for 4 s | port held open |
|---|---|---|
| azurerm | failed at once, `unimplemented polling status "Unknown"` | survived the gap, then polled its operation 62 times in 62 s, 404 each time, and never ended |
| google | survived the gap, then polled its operation every 10 s, 404 | the same |

The aws provider was measured earlier: it retries, and the apply completes.
The restarted Nimbus does finish the resources (since 2026-12-12). What it has
forgotten is the operations the clients are waiting for.

One result is not explained: the AKS container of the server behind the front
door exited after the restart, "no default routes found". It was seen once.

## Step 1: save unfinished operations (bounded, worth doing on its own)

With `--persist`, keep each operation that is not done, with its id and its
resource. Reattach already carries that work out again; when it ends, it ends the
operation too. Three registries: Azure's `operations.go`, GCP's Compute
operations and its `lros`. This alone should let a Google apply survive a
restart. It is what to build first, and the experiment above is its test.

An operation whose work nothing carries out again must be reported as failed and
not as running, or a client waits for ever: the 404 in another form.

## Step 2: hold the port (not bounded)

Only azurerm needs it. A port belongs to a process, so a second one has to
outlive Nimbus and own the ports. What that costs:

- **Every request seems to come from the front door.** A SAS's `sip` and
  `aws:SourceIp` are decided by the address, so it has to be carried across,
  on every listener, and trusted only from the front door.
- **A program that keeps running when Nimbus has stopped**, holding port 4701.
  The next start has to find it, and an old one with a new Nimbus must work.
  "Port is busy" stops meaning what it says.
- **A request in flight is still cut.** A PUT that was half done is a failed
  apply as before, so it makes the fault rarer and not gone.
- Go cannot hand an open listener to another process on Windows with the
  standard library, so the way servers do it on Linux is closed here.

Recommendation: build step 1 if a restart during an apply ever matters to
somebody. Leave step 2.
