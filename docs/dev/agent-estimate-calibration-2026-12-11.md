# Agent estimate calibration comparison, 2026-12-11

Recommendation: keep the current short-task factor of `0.365833`. The
candidate `0.40` reduced underestimation slightly but increased the mean
absolute error after applying RePlan's planning rounding. No factors or
calibration approval records were changed.

## Sample and method

- Compared the approved 2026-11-16 calibration with the read-only preview
  for agent hours since 2026-11-16. The scope combines the executor and Codex
  resources, not human hours, CI minutes, subscription balance or elapsed
  calendar time.
- Used RePlan's effective consumption records and its latest verified
  baseline approved before each task started. Both rules got the same task,
  baseline amount and actuals. The preview contained 43 eligible tasks:
  41 with estimates up to two agent-hours and two above two through four.
  No task was above four. The preview's short-task factor was `0.40`; its
  overall factor was `0.38`.
- The fixed-factor comparison below excludes four tasks started before the
  current calibration was approved, including the one with overlap in its
  training sample. That leaves 39 short tasks, 37 with every counted
  agent-hour entry marked measured. Mixed or non-measured tasks were excluded
  entirely from the measured-only comparison, never partially summed.
- The fixed candidate was fitted on this period, so the fixed comparison is
  descriptive, not an out-of-sample test. The rolling check scores the same
  fixed current factor against a candidate median trained only on short tasks
  finished before the target's start day, with consumption recorded and
  dated before that day and at least eight prior examples. Same-day training
  was excluded. The measured rolling check also restricted training to
  measured tasks.
- For the planning comparison, applied the factor to each positive frozen
  demand and rounded each demand as RePlan does: nearest quarter hour, with
  a quarter-hour floor. This replays the frozen demand split, not current
  allocations, start dates or resource utilization. The unrounded comparison
  tests the numeric factor separately.

## Paired results

Errors and bias are minutes per task. Positive bias means the plan is too
high. Under is the count of tasks with a prediction below the actual.
All arrows are current to candidate.

| Comparison | Tasks | Unrounded mean absolute error | Rounded mean absolute error | Rounded bias | Rounded under |
|---|---:|---:|---:|---:|---:|
| Fixed, short after approval | 39 | 10.78 to 10.77 | 8.43 to 11.03 | +2.68 to +6.14 | 11 to 10 |
| Fixed, short measured after approval | 37 | 11.25 to 11.16 | 8.38 to 10.72 | +2.32 to +5.56 | 11 to 10 |
| Rolling, short | 24 | 10.77 to 10.89 | 8.20 to 9.93 | +3.70 to +6.83 | 8 to 7 |
| Rolling, short measured | 24 | 10.77 to 11.29 | 8.20 to 10.55 | +3.70 to +7.45 | 8 to 7 |

In the fixed measured comparison, 29 of 37 rounded predictions did not
change. One got closer to actual and seven got farther away. For example, a
single two-hour demand rounds to 45 minutes under either factor. The
unrounded values, about 44 and 48 minutes, are not what the planner uses.

The two larger observations are not enough to promote a new factor for
larger work. Keep CI minutes and human review estimates out of this decision.
Revisit after another batch of measured observations, with more recent work
and more larger tasks. Evaluate a change on actual rounded forecasts and
underestimation, not just on the median ratio.
