package taskflow

import (
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// FinishOptions are the short activities' options: MaximumAttempts 0 is
// unlimited within the day the schedule-to-close allows; a terminal error
// (a Forgejo refusal among them) ends the retries sooner.
func FinishOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    2 * time.Minute,
		ScheduleToCloseTimeout: 24 * time.Hour,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:        5 * time.Second,
			MaximumInterval:        5 * time.Minute,
			MaximumAttempts:        0,
			NonRetryableErrorTypes: []string{activityio.TerminalErrType},
		},
	}
}

// landTimeout is the timeout of the checks' read and of the merge:
// the checks' wait, the merge's, a Forgejo that is away at a revert's approval,
// at the first read and again at the merge, and 5 minutes.
func landTimeout() time.Duration {
	return forge.LandChecksBound + forge.MergeWaitBound + 3*forge.AwayBound + 5*time.Minute
}

// awayWaits is the sum of awayRetry's waits, 30 s, 1, 2 and 4 minutes: an
// activity survives a part of the cluster that is away for 6 minutes.
const awayWaits = 7*time.Minute + 30*time.Second

// awayRetry are the five attempts of an activity whose attempt is dear, a pod
// or a model call; a terminal error ends them.
func awayRetry() *temporal.RetryPolicy {
	return &temporal.RetryPolicy{InitialInterval: 30 * time.Second, MaximumInterval: 4 * time.Minute, MaximumAttempts: 5,
		NonRetryableErrorTypes: []string{activityio.TerminalErrType}}
}

// waitOptions are the options of an activity that waits on the forge or
// the cluster for at most bound, beating every heartbeat (0 for none).
func waitOptions(bound, heartbeat time.Duration) workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout: bound,
		HeartbeatTimeout:    heartbeat,
		RetryPolicy:         awayRetry(),
	}
}

// awaitRoomOptions: the room wait is no session and no gate, so it has no
// window and no bound; it heartbeats, and a factoryd that dies mid-wait
// misses them and the wait starts again.
func awaitRoomOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout: 30 * 24 * time.Hour,
		HeartbeatTimeout:    2 * time.Minute,
		RetryPolicy:         &temporal.RetryPolicy{InitialInterval: 10 * time.Second, MaximumInterval: time.Minute},
	}
}

// sessionWaitBound is the time a session's activity holds past the card's
// agent time for what spends none of it (versionRunningClock): the waits
// for its pods to start and between its retries (the wait for a node is a
// step of its own from versionRoomStep). A longer wait shortens the session's own time, and one past the window ends the
// activity, a failed session that costs what its sessions ran.
const sessionWaitBound = time.Hour

// reproOptions: the reproduction activity heartbeats while its pod runs;
// a dead factoryd's attempt runs again on the next. The time holds two full
// attempts.
func reproOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		StartToCloseTimeout:    activityio.ReproActivityTimeout,
		ScheduleToCloseTimeout: 2*activityio.ReproActivityTimeout + awayWaits,
		HeartbeatTimeout:       2 * time.Minute,
		RetryPolicy:            awayRetry(),
	}
}

// requestPlanOptions: asking for a plan also proposes its hold-outs, one
// review model call; it heartbeats while it runs.
func requestPlanOptions() workflow.ActivityOptions {
	budget := policy.ReviewParts*policy.MaxSupervisorTimeout + 10*time.Minute
	return workflow.ActivityOptions{
		HeartbeatTimeout:       2 * time.Minute,
		StartToCloseTimeout:    budget,
		ScheduleToCloseTimeout: 2*budget + awayWaits,
		RetryPolicy:            awayRetry(),
	}
}

// fanOutOptions: one review or audit makes a call for each part of its
// diff; it heartbeats.
func fanOutOptions() workflow.ActivityOptions {
	o := reviewOptions()
	o.StartToCloseTimeout, o.ScheduleToCloseTimeout = activityio.ReviewActivityMax, 3*activityio.ReviewActivityMax
	return o
}

// reviewOptions: the gate supervisor's call and a screening answer's,
// bounded as a review of policy.ReviewParts calls of the longest
// supervisor_timeout was; they heartbeat, so a cancel reaches the call.
func reviewOptions() workflow.ActivityOptions {
	return workflow.ActivityOptions{
		HeartbeatTimeout:       2 * time.Minute,
		StartToCloseTimeout:    policy.ReviewParts*policy.MaxSupervisorTimeout + 2*time.Minute,
		ScheduleToCloseTimeout: 3*policy.ReviewParts*policy.MaxSupervisorTimeout + 10*time.Minute,
		RetryPolicy:            awayRetry(),
	}
}
