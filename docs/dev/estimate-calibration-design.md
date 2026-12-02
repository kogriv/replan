# Estimate calibration design

Date: 2026-10-28

Status: implemented on 2026-10-29
(`task.self.implement-estimate-calibration`); factors per size band added on
2026-11-02 (`task.self.calibrate-estimates-by-size`).

Implementation note: project format version remains 1. `calibrations/` is an
optional additive record directory, like `baselines/` and `scenarios/`; old
version-1 projects load unchanged and no existing canonical field needs a
migration. Scenarios gain an optional `calibration_ref`, which is likewise
backward compatible.

## Purpose

`replan report estimates` answers how far the estimates of a sealed baseline
missed. This design turns that answer into the next plan: a recorded,
reviewable calibration that people can apply to open work, without RePlan
ever rewriting an estimate on its own.

## What the data says today

Self-dogfood project, `baseline.2026-10-15.tooling-consolidation`: 38 tasks,
all accepted, estimated before any of them started.

- Agent work, executor and Codex together: 138 agent hours estimated, 35.27
  used, a total ratio of 0.26.
- Per task the ratio of actual to baseline agent hours has a median of 0.23,
  a mean of 0.28 and a range of 0.09 to 0.83.
- Larger estimates miss more: tasks estimated at 2 hours used a median 0.39
  of the estimate, at 3 hours 0.26, at 4 hours 0.18, at 6 hours 0.13.
- Tags are too thin to calibrate on their own: only `agent-tooling` (38
  tasks) and `openproject-helpers` (10) reach a usable sample.
- The maintainer, the CI and the local environment have no recorded actuals
  for these tasks, so nothing can be said about them.
- The first six tasks (15–16 October) were booked by judgement, not from
  timestamps.

`baseline.2026-10-28.oss-checkpoint` covers 149 tasks, but it was taken
after most of them finished: its amounts are the current plan, including
re-estimates made during the work, and many older actuals were booked when
the demand was closed. Its executor ratio of 0.67 measures bookkeeping, not
estimating. A calibration must therefore only learn from estimates that were
made before the work started.

## Decisions

### 1. Calibrate per resource group, not per task type

The scope of a calibration is one resource group and one unit:

- a resource, for example `resource.human.maintainer` in `hours`;
- or a split group, the original resource together with the resources split
  out of it, for example `resource.ai.agent.executor` with
  `resource.ai.codex.local` in `agent_hours`. The estimate was made for the
  original resource before the split, so only the group is comparable.

An optional tag narrows the scope when that tag alone has at least the
minimum sample. Task types are not used: in the self project almost every
task is `implementation`.

### 2. The statistic is the median per-task ratio, with the spread shown

For each sample task: ratio = actual amount / baseline amount for the scope
group. The calibration factor is the median of those ratios. The record also
keeps the total ratio, the 25th and 75th percentiles, the count, and the ratio
per estimate-size band (up to 2, up to 4, above 4 in the scope's unit), so a
reader sees the size effect.

The median is used because one badly booked task cannot move it far. By
default existing and new records keep one overall factor. With `--by-size`,
each size band applies its own median when it has at least eight tasks and
falls back to the overall factor otherwise; the record states whether each
factor came from the band or the overall sample.

On 2026-11-02 the self project had 39 clean agent tasks: up to 2 agent hours
had 9 tasks and median 0.5; up to 4 had 18 and median 0.20; above 4 had 12 and
median 0.16. All three bands therefore meet the minimum sample.

### 3. Only clean samples count

A task enters the sample only when all of these hold:

- it is finished (accepted, done or closed). With the explicit
  `--include-review-ready` opt-in, `review_ready` also counts as finished for
  that calibration only. This supports projects where completed work and
  actuals wait weeks for owner acceptance, without weakening the default or
  any other clean-sample rule;
- the baseline was approved before the task's actual start, as derived by
  `replan task record-actual-window`'s rule; a task started before the
  baseline is excluded with reason `estimated_after_start`;
- it has counted actuals in the scope's unit; a task without them is
  excluded with `no_actuals` (not counted as zero);
- its baseline amount in the scope is above zero;
- it is not on the calibration's explicit exclusion list. The list names
  tasks with a reason, for example the six tasks of 15–16 October booked by
  judgement (`actuals_judged`).

Consumption actuals can identify their provenance as `measurement: measured`,
`stated` or `judged`. A judged actual excludes its task as `actuals_judged` from the calibration
scopes it is counted in; a judged CI amount does not exclude the task's agent
hours. Projects opt selected resources into stricter
sampling with `.replan/project.yaml`'s
`project.calibration.require_measurement`: every counted actual for such an
in-scope resource must be measured or stated, or the task is excluded as
`actuals_unmeasured`. Unlisted resources keep accepting legacy actuals without
the field; this lets timestamp-derived historical agent-hours continue to
calibrate. A sealed calibration stores the required-resource intersection
that applied to its scope, omitted when empty for old-seal compatibility.

The minimum sample is 8 tasks. Below it, `calibrate` refuses with
`calibration_sample_too_small`, naming the count and the excluded tasks.
The sealed scope records the opt-in as `include_review_ready`, and the result
records how many sampled tasks were review-ready at calibration time as
`review_ready_count`. Both are omitted at their zero values so existing seals
remain unchanged.

#### Calibration window

Estimating habits can change after a team sees its first calibration, so a
single all-history sample can mix estimates made under different habits.
`estimate calibrate --since YYYY-MM-DD` uses only tasks whose derived actual
start is on or after the inclusive date. Tasks that started earlier are kept
in `sample.excluded` as `started_before_window`, and the sealed record stores
the date as `scope.since`.

When `replan next` finds a verified measured calibration for the same unit and
tag over an equal or wider resource set, it uses that calibration's approval
date as the next window. It suggests recalibration only after eight clean,
not-yet-sampled tasks have started in the window, includes `--since` in the
command, and includes `--by-size` when the calibration being replaced used
size bands. A project without such a measured calibration keeps the original
all-history suggestion behavior.

### 4. A calibration is a sealed, approved record

`calibrations/calibration.<date>.<slug>.yaml`, sealed with sha256 like a
baseline, never edited after it is written:

```yaml
calibration:
  id: calibration.2026-10-28.agents
  name: Agent estimates after the tooling consolidation
  approved_by: {kind: actor, id: actor.human.maintainer}
  approved_at: "2026-10-28T19:00:00+07:00"
  source_baselines:
    - id: baseline.2026-10-15.tooling-consolidation
      seal_sha256: "..."
  scope:
    resources: [resource.ai.agent.executor, resource.ai.codex.local]
    unit: agent_hours
    tag: ""
  sample:
    tasks: [task.self.unify-helper-json-envelope, ...]
    excluded:
      - {task: task.self.example, reason: actuals_judged}
  result:
    factor: 0.23
    total_ratio: 0.26
    p25: 0.15
    p75: 0.33
    count: 32
    size_bands:
      - {up_to: 2, count: 8, median: 0.39}
  seal_sha256: "..."
```

The numbers above are illustrative. `approved_by` must be a human actor: an
agent may run the dry run and propose a calibration, but writing one is an
approval like a baseline.

#### Limited baselines

`replan baseline create --task <id>` is repeatable and seals only those
current-plan tasks and their demands. Its `scope: tasks` marker keeps it out of
the implicit whole-plan report baseline. This makes a new estimate cheap to
freeze when the task is planned and before it starts.

`replan estimate calibrate --all-baselines` combines every verified baseline
that carries estimates. Baselines without estimates are ignored. For a task
present in more than one baseline, the latest approval before its actual start
still wins. `--all-baselines` and `--baseline` cannot be used together.

### 5. Applying a calibration is a scenario

`replan estimate apply --calibration <id>` writes a scenario, not a plan
change. The scenario multiplies `planned_amount` and `remaining_amount` of
every open demand in the scope by the factor (rounded to a quarter of the
unit, never below a quarter), and lists the demands it skipped: closed ones,
those with actuals already above the scaled amount, and those whose amount a
person set after the calibration date.

The existing scenario workflow then does the rest: `scenario diff` shows the
load and date effect. A person records approval with `scenario accept`, and
`scenario apply` updates the current plan. The original estimates stay in the
baselines, and the scenario records the calibration id, so `report estimates`
can later tell calibrated estimates from raw ones.

A scenario is preferred over one proposal per demand because the effect of a
calibration is a whole-plan question: a person wants to see the new load and
dates once, and accept or reject them together.

### 6. New estimates see the factor, but are not changed

When a calibration exists for a scope, `replan task add` shows the calibrated
value next to a new demand in that scope ("4 agent_hours, calibrated 0.92").
The demand keeps the amount that was typed. `replan next` groups open-demand
values into one actionable `estimate apply` item per calibration, and hides
the item after a scenario records that calibration. Estimating stays a human
or agent decision; RePlan shows the evidence.

For a size-band calibration, open work is assigned to a band by the task's
total `planned_amount` in the scope: all demands whose resource belongs to the
scope and whose unit matches, including open and closed demands. This is the
same grouping used for the baseline sample and preserves split executor/Codex
estimates.

### 7. Reports and the next list

- `replan report estimates` gains a section per calibration that used the
  baseline: factor, spread and size bands.
- `replan next` suggests a new calibration when at least 8 finished tasks
  in a maximal scope have clean samples that no same-unit calibration with a
  resource superset has used yet.

### Starting factor

A project without eight clean tasks can start with a factor approved by a
person and cited from another sample:

```sh
replan estimate calibrate --prior 0.33 \
  --source "replan-self, 67 tasks, 2026-11-16" \
  --resource resource.ai.agent --unit agent_hours \
  --id calibration.start --name "Starting agent factor" \
  --approved-by actor.human.operator --dry-run
```

The sealed record has `result.method: prior`, `result.prior_source`, factor,
count zero, an empty sample and no source baselines. A prior factor must be
greater than zero and no more than 10. It cannot use baseline, size-band or
exclusion flags. `replan next` names the prior to replace when the same scope
has eight clean project tasks.

## Commands

```text
replan estimate calibrate --project <path> (--baseline <id> [--baseline <id> ...]|--all-baselines)
    --resource <id> [--resource <id> ...] --unit <unit> [--tag <tag>]
    [--since <YYYY-MM-DD>] [--include-review-ready] [--by-size] [--exclude <task-id>=<reason> ...] --id <id> --name <name>
    --approved-by <actor-id> (--dry-run|--apply) [--format json|markdown]
replan estimate list|show --project <path> [<id>] [--format json|markdown|text]
replan estimate apply --project <path> --calibration <id> --scenario-id <id>
    --actor <id> (--dry-run|--apply) [--format json|markdown]
replan estimate backtest --project <path> (--baseline <id> ...|--all-baselines)
    --resource <id> [--resource <id> ...] --unit <unit> [--tag <tag>]
    [--since <YYYY-MM-DD>] [--include-review-ready]
    [--exclude <task-id>=<reason> ...] [--cut <YYYY-MM-DD> ...]
    [--format json|markdown]
```

## Out-of-sample backtest

`estimate backtest` is read-only. For each cut date it calibrates on clean
tasks whose derived finish is before the cut, using only consumption whose
project date is before the cut, and scores tasks finished in the next window.
The default cuts are the Mondays of the ISO weeks that contain eligible
finishes. Repeated `--cut` dates replace that series; the last cut's window
has no end date. The factor is the median actual/baseline ratio. The raw
estimate is the baseline amount and the calibrated estimate is that amount
times the factor. The report gives mean and median absolute error, bias
(estimate minus actual) and total ratio (sum of actuals over sum of
estimates) for both, plus the same scores pooled over every scored task. A
cut with fewer than eight training tasks is skipped. Size bands are not
scored here.

Refusals: `baseline_not_found` (4), `baseline_has_no_estimates` and
`baseline_modified` (2) as in `report estimates`;
`calibration_baseline_flags_conflict` (2);
`invalid_since` (2); `calibration_prior_flags_conflict` (2) when `--since` or
`--include-review-ready` is combined with `--prior`;
`calibration_sample_too_small` (2); `calibration_modified` (2) when the seal
does not verify; `approver_not_human` (3, policy denied).

## Not in the first version

Skipping a demand whose amount was set by a person after the calibration date is not implemented because the current audit and demand history do not reliably identify that edit.

- factors per tag combination;
- calibrating durations or dates: the schedule follows from amounts and
  capacity;
- learning across projects;
- any automatic application.

## Operator decisions

Agreed by the operator on 2026-10-29:

1. The minimum sample stays at 8 tasks.
2. The six tasks of 15–16 October are excluded as `actuals_judged`.
3. A calibration is applied through one scenario, not one proposal per
   demand.
4. One rounding rule, a quarter of the unit, for every unit in the first
   version.
