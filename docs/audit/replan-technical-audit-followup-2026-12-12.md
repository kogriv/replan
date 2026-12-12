# RePlan Technical Audit Follow-Up

Date: 2026-12-12. Baselines: released `v0.6.1` at `5b49c01` and committed
dogfood state at `ac82bbb`. The two trees have the same product code. This
records the remediation decisions and their verification, not a second
audit. OpenProject and the RePlan dogfood plan own execution status.

## Closeout

On 2026-12-12 the maintainer accepted the independent review and all eight
fixes covering F01 through F11. The last product change was `f5748d23`.
Acceptance concerns the reviewed source, not a deployed system. The
[maintenance release plan](../dev/v0.6.2-release-plan.md) separates
candidate checks, publication, consumer migration and plugin deployment.

| Findings | Implementation | Estimated agent minutes | Recorded agent time (min:sec) |
| --- | --- | ---: | ---: |
| F01, F06 | `9587be5d` | 90 | 6:51 |
| F02 | `cad389ef` | 60 | 10:25 |
| F03, F04 | `a8d17347` | 90 | 16:48 |
| F07 | `bbca76f0` | 90 | 12:19 |
| F05, F08 | `eb49c29f` | 90 | 10:53 |
| F09 | `ee7da506` | 60 | 13:01 |
| F10 | `77ba0234`, `8db3bfe3` | 60 | 5:47 |
| F11 | `f5748d23` | 15 | 3:07 |

The eight verified task baselines total 555 minutes. Measured execution
totals 79 min 10 s (14.3% of estimate), summed before rounding the rows.
The separate independent review took 15 min 29 s against a 30-minute
plan. These are executor times, not end-to-end elapsed time, operator
review, independent local checks or quota burn. They do not by themselves
justify a global estimate multiplier. Reproduce the comparison with
`replan report estimates --project examples/replan-self --baseline <id>`
for each task baseline and check the measured actuals for the audit.

## Operating Decision

The audit supports controlled operation with one writer at a time, reviewed
OpenProject writes and a CLI workload check before committing work by capacity.
The original audit did not observe a live incident; follow-up found a
corrected historical duplicate (see F02 below). P1 describes a blocker for the affected
operating mode, not a reason to suspend every use of v0.6.1. Do not rely on
automatic retries of partially executed acceptance or on the Gantt alone.
Prefer isolated fixtures for fixes and tests. No production deployment or
release is implied by this plan.

## Work Order

| Findings | RePlan task | Exit criterion |
| --- | --- | --- |
| F01, F06 | `task.self.make-project-lock-follow-parsed-command` | One parse drives lock and recovery policy. Planning reads refuse interrupted state and scenario diff uses one consistent snapshot. Preserve diagnostic reads. |
| F02 | `task.self.make-acceptance-resume-idempotent` | Interrupted acceptance can be resumed once without duplicate actuals, and changed inputs fail rather than being silently reused. |
| F03, F04 | `task.self.protect-openproject-writeback-expectations` | Reviewed version, project and old state still match at write time; drift, moved cards and bad readback are refused. |
| F07 | `task.self.guard-sync-against-incomplete-replan-commit` | Sync cannot act on an incomplete or stale local view. A reading lock is not held across a remote call. |
| F05, F08 | `task.self.make-overlay-workload-unit-safe-and-complete` | Gantt, overlay and workload agree on typed quantities, dated demand, known zero capacity and overload. |
| F09 | `task.self.align-demand-preview-with-validation` | Preview rejects the same invalid state as apply, produces valid JSON diagnostics and writes nothing. |
| F10 | `task.self.make-agent-kit-builds-repeatable` | Kits use committed inputs and repeatable packaging; compare both Linux targets and the Windows kit. Evaluate expanded provenance after stable hashes. |
| F11 | `task.self.reject-unsupported-scenario-diff-base` | Unsupported comparisons fail explicitly; the implicit and explicit current base agree. |

The table records the agreed order, not a release schedule. The audit's
unverified crash-durability, decision drift and overlay delivery concerns
remain separate questions, not implementation approvals.

## First Change Boundary

The command's own parsed settings, not a separate raw argument inventory,
must decide read lock, write lock and recovery. Preserve the public flag
aliases, explicit apply/dry-run rules, format and error conventions and
diagnostic access to damaged projects. Refusing incorrect or ambiguous flag
choices must happen before any recovery. A preview must not replay a pending
commit. Read locks cover the entire calculation for backtest and scenario
diff, with existing first-lock behavior. Scenario diff uses one shared input
snapshot; no broad app or storage rewrite is in scope. Cover lock contention,
pending journals, flag order and real read output in tests.

Verification on `9587be5`: focused race tests, the full Go race suite,
Windows amd64 CLI test binary cross-compilation, and MVP smoke passed with
Go 1.27.5. Windows runtime and live integration were not part of this check.
The later write-back and retry fixes are described below. Keep the operating
limits above for installations that still use the audited release.

## Acceptance Retry Boundary

F02 covers interrupted acceptance of one task, not simultaneous writers.
Reuse the original decision and its time on retry. Verify the task, actor,
demand, amount, evidence and measured CI runs before skipping a recorded
effect. Conflicting inputs must stop the operation before additional writes.
Exercise interruption after CI, after review, during demand closure and
after the status transition. Check both the number and the total amount of
recorded charges, including when the caller supplied no timestamp.

The [December audit log](../../examples/replan-self/audit/audit.2026-12.jsonl)
records a real retry after a full disk on December 1. The original 15 CI
minutes at 20:30:30 were recorded again at 20:33:45. A correction at 20:40
zeroed the duplicate without removing the original. Do not replay acceptance
to repair such records. Review corrections and the effective amount instead.

On the pre-fix helper, losing the response after the review write and
restarting without an explicit time doubled both 12 CI minutes and 45
review minutes. With `cad389e` the same test retained one record of each
kind, including when the old helper wrote the original pair. A further
retry did not change the plan. A legacy decision that cannot prove an
outstanding amount needs [manual review](../agent-kit/README.md#resume-an-interrupted-acceptance).
This change neither serializes concurrent acceptances nor updates installed kits.

## OpenProject Write Boundary

F03 and F04 cover the target of an update and changes during the operation.
In offline reproductions, the old helper could use a newer version to
overwrite a concurrent edit. It could also accept a task locally after the
bound work package had moved to another project, even with no remote update
needed. These are simulated failures, not reports of live data loss.

With `a8d1734`, point updates use the version of the checked work package.
Acceptance verifies the task binding, owner and live expectations before
local writes. Date and status batches stop on conflicts and identify earlier
confirmed writes. A response that does not confirm the requested fields is
not credited as success. Inspect the affected card before retrying. A later
scheduling change found by the final date read is distinct from a missing
or contradictory receipt. See the [operator guidance](../agent-kit/README.md#date-and-status-direction).

Independent offline checks passed for nine point cases, eight batch cases
and five acceptance cases. These included a change on the second of three
cards, stale responses, missing or conflicting ownership, and an aligned
task with a stale binding. Separate preview and apply invocations still
rebuild their plans. They do not share an approval token. Use one writer
and review a fresh preview after drift. Local and remote writes are not
atomic. F07 covers the separate problem of reading a consistent local plan.

## Local Sync Boundary

F07 covers OpenProject import, date and status pushes, and dates-only
acceptance. On a disposable copy before the fix, import offered candidates
while a write was pending. A second CLI process set July 9–13 between the
date review and its local write; the old helper overwrote those dates with
July 8–12. A separate loopback test changed the second task during a batch.
The old helpers sent both updates. These tests did not touch a live project.

With `bbca76f`, the import refuses an unsettled journal without replaying it.
For HTTP imports the first lock covers the initial read, not the request.
The final locked read must agree with the first before snapshot publication.
The [CLI contract](../spec/cli.md#replan-project) describes the local inputs
read under one lock and the task digest required by the soft-date helper.
The [operator loop](../spec/openproject-operator-loop.md#step-7-keep-openproject-write-back-narrow-and-reviewed)
distinguishes refusal before any write from a partially applied batch.

Independent checks retained July 9–13, kept the pending journal intact and
stopped both pushes after the first confirmed update. A forward status
transition also stopped between steps. No-op and ordinary multi-task paths
remain supported. A change to an unrelated task can conservatively stop
the operation. The digest does not cover private bindings or remote state.
The local check cannot prevent changes while the remote request is in
flight. Keep one operator at a time and verify drift after applying.

## Workload Display Boundary

F05 and F08 concern what a person can infer from Gantt and OpenProject.
With the earlier code, one agent with 2 agent hours and 500,000 tokens
could appear to need 500,002 agent hours. A dated demand could disappear
when the task had no dates or all the working days were unavailable.

With `eb49c29`, rows keep the exact unit and weekly overloads match on
resource, unit and ISO week. The [Gantt profile](../spec/static-observability-dashboard.md)
shows planned load for the visible days. The [overlay](../spec/openproject-overlay-strategy.md)
uses remaining or reserved work over full weeks for outstanding overload.
For example, 42 hours planned, 40 remaining and 24 hours of weekly capacity
mean 16 hours of remaining overload. A dated demand can extend the axis
without changing task dates. Positive load at known zero is excess, not
zero percent. An unknown weekly limit cannot establish an overload.

Eleven offline cases compared CLI workload, Gantt, overlay and the plugin.
On the same 355-task snapshot, planned loads matched workload for all 180
full resource-unit weeks. Previously two concurrent slot peaks disagreed
because the chart counted days outside the configured working week.
Neither tasks nor actuals changed in this comparison. Plugin checks used
the Ruby loader, presenters and task template offline. Reading an older
overlay cannot recover units or dates it lost. Regenerate the artifact and
update the plugin before relying on these corrections in OpenProject.

## Demand Preview Boundary

F09 concerned false success in preview and missing JSON on refusal. On a
copy of the small team example, a preview could mark a demand consumed
while leaving eight hours to do. Applying the same command failed staged
validation. Passing `NaN` as the planned amount failed JSON encoding instead
of reporting the invalid amount. Neither reproduction wrote an invalid plan.

With `ee7da50`, [demand edits](../spec/cli.md#replan-demand-add-demand-set-and-demand-move)
check the resulting state before reporting success. Consuming work requires
zero remaining, not merely a status change. Use `actual close-demand` to
clear the remainder deliberately. Cancellation can keep an unfinished
amount. A proposal or scenario cannot restore a positive remainder on a
consumed demand. Scenario checks use final values, including task dates
inherited by a demand, even if only the task dates changed.

On disposable copies, 71 paired preview and apply cases covered individual
and batch edits, lifecycle changes, proposals, scenarios and controls.
Another 15 checks covered displaying and rejecting malformed suggestions
and inspecting scenario changes. Nonfinite numeric demand inputs return
validation diagnostics in JSON without echoing unencodable numbers.
Malformed flag syntax is separate: `--amount abc` still exits with usage
code 8 before domain validation. Preview does not reserve the project or
guarantee that a later apply will see the same inputs.

## Agent Kit Reproducibility

F10 concerned the difference between reproducing a binary and reproducing
the whole kit. Two clean checkouts of the same revision produced different
Linux tarballs with identical file contents. The Windows ZIP matched.
In a disposable checkout, editing the guide and Go source changed the guide
and executable in all three kits. A local note, a stray YAML file and a
write lock in the sample also entered all three archives.

With `8db3bfe`, the builder reads one committed tree and ships an explicit
list of sample files. The archive order, permissions, timestamps and owner
metadata no longer come from the working directory. We built each target
from three checkouts: UTC with umask 022 and 2017 file times, Honolulu with
umask 077 and 2022 file times, and the edited checkout described above.
All three copies of each kit matched byte for byte, including their SHA-256
sidecars. Each contained the expected 28 sample files and the same binary as
the corresponding CLI archive. On the same commit, the old and new CLI
packagers produced identical archives for all six targets and identical
`SHA256SUMS`.

The [release comparison](../dev/release-process.md#compare-agent-kits) assumes
trusted build scripts, matching tools, version and notice purpose. It is
not proof that CI built a published kit. The workflow verifies current kit
candidates but compares and attests the CLI only. Extending that guarantee
requires exact kit checksums and attestation subjects for future releases.
No historical tags or assets changed.

## Scenario Comparison Boundary

F11 concerned a misleading label. The old command calculated the difference
from the current plan even when asked for a saved baseline. With the
small-team example, the JSON for an existing baseline, an unknown name and
`current` was identical except for the reported comparison base.

With `f5748d23`, [scenario diff](../spec/scenario-model.md#scenario-comparison)
accepts only the current plan. Leave out `--against` or use
`--against current`. Explicitly passing an empty or unsupported value
returns exit 8 and `unsupported_scenario_diff_base` without a diff. The
service also rejects unsupported names before loading a workspace. Its
zero-value request still selects the current plan.

On disposable copies, all 54 previously successful invalid requests failed
as expected across JSON, Markdown and text. All 12 supported cases passed.
On the self-dogfood snapshot, the output for the current plan matched the
previous CLI byte for byte in all three formats. A stored baseline in that
snapshot was also refused. No baseline comparison was implemented.
