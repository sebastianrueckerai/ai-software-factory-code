package alerts

import "time"

// RolloutSettle is how long after a rollout settled its alerts still count
// as the rollout's own (ten minutes): a rule reads a window of
// samples (the 5xx rule five minutes, evaluated each minute), so a burst
// that ends as the rollout settles fires for up to six minutes more, and
// what a rollout restarts without Flux waiting on it (CNPG's switchover of
// a Cluster the platform Kustomization applied) settles after Flux does.
const RolloutSettle = 10 * time.Minute

// RolloutCap is the longest a rollout's window lasts after Flux applied
// it, settled or not. A normal apply settles well inside it and keeps its
// whole settle: the platform pushes of 2026-10-15 settled seven and eight
// minutes after Flux applied them, the slowest HelmRelease six and a half;
// Helm gives up an action at its five-minute timeout and Kubernetes a
// Deployment at its ten-minute progress deadline. A rollout not settled
// by then holds no alert any more and raises its own (RolloutPass).
const RolloutCap = 30 * time.Minute

// HeldJudged is the longest a firing a rollout's window held waits for the
// alert intake's judgment after it was raised: the window holds it
// RolloutCap after its rollout's apply at the most, and the intake's
// minute sweep files it or judges it noise within two sweeps of the end.
const HeldJudged = RolloutCap + 2*time.Minute

// JobHoldCap is the longest a failed Job's firing waits for its CronJob's
// next run: a firing lives 15 minutes after the failure (the rule's
// window), so a schedule whose period and margin outrun the cap opens its
// card at once.
const JobHoldCap = 12 * time.Minute

// JobHeldJudged is HeldJudged for a firing that waits for its CronJob's next
// run: JobHoldCap, and two of the intake's sweeps.
const JobHeldJudged = JobHoldCap + 2*time.Minute
