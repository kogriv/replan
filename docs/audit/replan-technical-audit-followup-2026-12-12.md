# RePlan Technical Audit Follow-Up

Date: 2026-12-12. Baselines: released `v0.6.1` at `5b49c01` and committed
dogfood state at `ac82bbb`. The two trees have the same product code. This is
the remediation plan, not a second audit and not the task source of truth.
OpenProject and the RePlan dogfood plan own execution status.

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

Start with F01/F06. The other packages are unscheduled, with preliminary
effort placeholders only because the task tool requires a demand. Re-estimate
and review each package before starting it; do not infer task dates or promise
a release from the table. The eventual order between lower-priority items can
change based on operating impact. The audit's unverified crash-durability,
decision drift and overlay delivery concerns are not implementation approvals.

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
The maintainer accepted the first task. Keep the operating limits above until the
separate write-back and retry tasks are addressed.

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
