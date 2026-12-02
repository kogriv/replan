# Focused audit of RePlan on 2026-12-02

Status: dated audit of one commit. The two confirmed findings are planned
as tasks. No fix was made in the audit pass.

Reviewed commit: `1ee70d7` on `main`
(`dogfood: acknowledge scenario gate CI overrun`). The work tree was clean.
The pass was read-only: no canonical write, no live OpenProject, no secrets.

## How far this pass went

One pass, about seventeen minutes, over the places where a wrong write or a
wrong total does damage:

- the canonical write gate and `.replan/write.lock`;
- calibration and `estimate backtest`;
- `scripts/lib/agent_session_consumption.py`;
- the OpenProject helper apply gate and `accept-task`;
- `.github/workflows/ci.yml`, `release.yml`, and
  `cmd/replan/ci_workflow_test.go`;
- the command lists in `docs/spec/cli.md`, `docs/dev/getting-started.md`,
  and `docs/agent-kit/README.md` against `cmd/replan` and `scripts/`;
- internal agreement of the public self plan and
  `examples/imports/openproject/replan-self.work-packages.sample.json`;
- the code that claims GAP-033, GAP-034, and GAP-035 are closed.

The repository at that commit is about 72 thousand lines of Go and 27
thousand lines of Python. This pass did not read all of it. It did not run
`go test ./...` or the race detector, did not call live OpenProject, did not
open `private/` or `.env.local`, and did not run TaskJuggler. The audits of
2026-11-23 were not re-tried as a finding source. `validate` still reports
`accepted_task_planned_after_status_date` for tasks planned after the project
status date 2026-11-24. That warning is the standing status-date rule.

## Confirmed findings

### 1. Medium. A flag value of `--dry-run` skips the project write lock

`run` takes `.replan/write.lock` before dispatch when the early inventory
says the command will write (`cmd/replan/main.go`). That inventory sets
`write` from a raw scan of the arguments (`cmd/replan/project_lock.go`,
`projectWriteIntentForArgs`). `flagBool` treats every separate `--dry-run`
argument as the preview flag. It does not notice when that argument is the
value of the preceding string flag.

`evidence add --summary --dry-run --apply` is a real write: the summary is
the text `--dry-run`, and `--apply` asks to save it. The early scan sees
`--dry-run`, decides this is a preview, and does not take the lock. The real
flag parser then writes. While another process holds the lock, an ordinary
`--apply` stops with `project_locked` and writes nothing. The same command
with the summary value `--dry-run` writes. The commit journal is still
created. What is lost is the exclusion that stops two writers building that
journal at once.

Explicit `--dry-run` still wins over `REPLAN_APPLY`. Planning commands such
as `scenario accept` decide the lock after flag parsing, and a `--reason`
value of `--dry-run` does not skip their lock. This is the early scanner,
not the GAP-023 apply gate.

Planned as `task.self.write-lock-flag-value`.

### 2. Low. Five consumed demands still store a positive remainder

Closing a demand as `consumed` clears its remainder in the same write
(`internal/app/actual.go`). `cancelled` keeps the remainder on purpose.
`DemandLoads` still counts every status other than `cancelled`,
`superseded`, and `released` (`internal/domain/status.go`), so a consumed
demand with a positive `remaining_amount` stays in the load.

Five consumed demands in `examples/replan-self/canonical/resource_demands.yaml`
have a positive remainder and no `actual_amount`:

| Demand | Remainder |
| --- | --- |
| `resource_demand.wiki-api-live-deployment.maintainer` | 2.5 hours |
| `resource_demand.wiki-api-live-deployment.agent` | 0.5 agent_hours |
| `resource_demand.evaluate-code-graph-quality-tooling.maintainer` | 1 hour |
| `resource_demand.select-next-product-slice-from-replan-reports.maintainer` | 0.5 hours |
| `resource_demand.add-wiki-api-page-delete.maintainer` | 1.5 hours |

Their tasks are dated in September 2026, so the load sits on those dates.
The smoke counter `stale_remaining_count` also requires a positive actual
and a positive variance, so it does not see these rows. GAP-029 fixed
`close-demand`. It did not repair these stored rows, and nothing rejects a
consumed demand whose recorded remainder is not zero.

Many older consumed demands omit `remaining_amount`. An omitted remainder
reads as zero and is not this finding.

Planned as `task.self.consumed-demand-remaining`.

## Not confirmed

- A backtest correction recorded after a cut can change the summed actual of
  a task whose own date is before the cut. `EffectiveActuals` runs before
  the cut filter. The protocol describes a correction as replacing the
  original sum, not as a new consumption. Calling that a defect needs an
  explicit rule that the factor may see only sums known on the cut date.
- In a parent Claude transcript, an `agentId` field from that row onward
  switches the session to the subagent (`read_claude`, when `last_agent` is
  set). Tests cover subagent files and an old file with no `agentId`. They
  do not show whether a parent transcript writes its own `agentId`.

## What held

Explicit `--dry-run` wins over `REPLAN_APPLY`. Scenarios, estimates, and
reports take the lock from parsed flags. The journal is created before the
project files are replaced. `import openproject` and `import github` still
write a snapshot without `--apply` unless `--dry-run` is set, which is the
documented contract, and an ordinary argument list does take the lock.

`resolveEstimateBaselines` is shared by `calibrate` and `backtest`. An empty
window is `window_empty`, and fewer than eight training tasks is
`sample_too_small`. GAP-034 did not regress in that path. The session helper
still opens only sibling `subagents/agent-*.jsonl`, does not scan a home
directory, and keeps a transcript with no `agentId` on its own session.
GAP-035 did not regress. OpenProject helpers write under `REPLAN_APPLY=1`.
`accept-task` applies its CLI steps to a copy of the project during a dry
run. No live work-package id was found in the public files checked. CI
matches its contract test: Go 1.26.11, one `-race` run, a Windows
`go test -c`, `govulncheck@v1.10.0`, and a failure when a
`WhenTJ3Available` test is skipped. The release workflow runs `go test ./...`
on Go 1.24.1 with `GOTOOLCHAIN=local` before `build-release.sh`. The command
inventory in `getting-started.md` matches the binary. In `cli.md` the
"recommended later" paragraph still calls `task`, `resource`, `actor`, and
`evidence` future commands, while the same document describes them as
implemented. That paragraph is stale. It is not a missing command.

The public plan had 326 tasks (325 `accepted`, 1 `cancelled`), and the
sample work packages matched their titles. The 23 date mismatches are the
deliberate drift ids.
