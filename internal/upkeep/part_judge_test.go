package upkeep_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

func followAlertAt(source, namespace string, at time.Time, extra map[string]any) alerts.Alert {
	d := map[string]any{"namespace": namespace, "starts_at": at.UTC().Format(time.RFC3339)}
	for k, v := range extra {
		d[k] = v
	}
	return alerts.Alert{Kind: alerts.AlertSigNoz, Source: source, RaisedAt: at, Detail: d}
}

// death writes a session of the cache's card that the platform ended at at.
func (r *followRig) death(at time.Time) {
	r.exec(`INSERT INTO pod_deaths (key, kind, task_id, session_id, class, at, record) VALUES ('session/s-1', 'session', $1, 's-1', 'platform', $2, '{}')`, r.card("cache").ID, at)
}

// partLanded is a rig whose move of litellm merged with statuses on its
// merge commit.
func partLanded(t *testing.T, statuses []followStatus, edit ...func([]policy.Part)) (*followRig, string, taskflow.PartLanded) {
	t.Helper()
	r := newFollowRig(t, followBehind(), edit...)
	r.statuses(statuses, followFluxGreen)
	c, _ := r.open("litellm")
	return r, c.ID, r.land(c)
}

func (r *followRig) fault(id string, landed taskflow.PartLanded) taskflow.PartFault {
	r.t.Helper()
	return must[taskflow.PartFault](r.t)(step[taskflow.PartFault](r.t, r, taskflow.ActivityPartJudge, id, landed))
}

func (r *followRig) judge(id string, landed taskflow.PartLanded) string {
	r.t.Helper()
	return r.fault(id, landed).Why
}

// A move passes when the chain is green, the dependencies answer, its canary
// card merged and nothing followed the merge.
func TestAMovePassesOnceItsCanaryMerged(t *testing.T) {
	r, id, landed := partLanded(t, followFluxGreen)
	if why := r.judge(id, landed); why != "" {
		t.Fatalf("the judgment fails: %s", why)
	}
	merge := textutil.ShortSHA(landed.Commit)
	want := []string{
		"merged as " + merge + ".",
		"the chain is green on " + merge + " or a later commit of main that holds it.",
		"the canary card merged.",
		"no alert counts against the move and no session died after the merge: the move is settled.",
	}
	if got := r.steps(id); !slices.Equal(got, want) {
		t.Fatalf("steps %q, want %q", got, want)
	}
	cards, err := r.pg.ProjectTasks(context.Background(), canaryRepo)
	if err != nil || len(cards) != 1 {
		t.Fatalf("canary cards %v, %v, want one", cards, err)
	}
	if c := cards[0]; c.BudgetEUR != 1 || c.Track != policy.TrackDirect || !strings.Contains(c.Objective, "Write the line `litellm-"+merge+"` in `canary.txt`.") {
		t.Fatalf("canary card %+v", c)
	}
}

// Each check of the judgment fails it with its own text.
func TestAJudgmentThatFindsAFaultNamesWhatFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		setup  func(r *followRig, landed taskflow.PartLanded)
		status []followStatus
		want   func(merge string) string
	}{
		"a red status": {status: followFluxRed, want: func(m string) string {
			return "the chain is red on the merge commit " + m + ": required context flux/flux-system: failure (HelmRelease platform/litellm: upgrade retries exhausted)"
		}},
		"a status that stays pending": {status: []followStatus{{"flux/flux-system", "success", ""}, {"flux/platform", "pending", ""}}, want: func(m string) string {
			return "the chain is not green on the merge commit " + m + " within 30m0s: required context flux/platform: pending"
		}},
		"a dependency probe": {setup: func(r *followRig, _ taskflow.PartLanded) { r.setProbe("openbao: sealed") },
			want: func(string) string { return "a dependency does not answer: openbao: sealed" }},
		"a canary that never merges": {setup: func(r *followRig, _ taskflow.PartLanded) { r.wf.canary = nil },
			want: func(string) string { return "the canary card #1 did not merge within 1h0m0s" }},
		"a canary that ends without a merge": {setup: func(r *followRig, _ taskflow.PartLanded) {
			r.wf.canary = func(id string) { r.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, id) }
		}, want: func(string) string { return "the canary card #1 ended failed without a merge" }},
		"an alert after the merge": {setup: func(r *followRig, landed taskflow.PartLanded) {
			r.alerts.set(followAlertAt("5xx rate above 5 %", "platform", landed.At.Add(time.Second), map[string]any{"summary": "5xx at 7 %"}))
		}, want: func(string) string {
			return "the alert “5xx rate above 5 %” of namespace platform fired after the merge and still fires: 5xx at 7 %"
		}},
		"a session dead a minute after the merge": {setup: func(r *followRig, landed taskflow.PartLanded) { r.death(landed.At.Add(time.Minute)) },
			want: func(string) string { return "the platform ended the session s-1 of card t-" }},
		"a session dead a minute before the merge": {setup: func(r *followRig, landed taskflow.PartLanded) { r.death(landed.At.Add(-time.Minute)) },
			want: func(string) string { return "" }},
	} {
		t.Run(name, func(t *testing.T) {
			status := tc.status
			if status == nil {
				status = followFluxGreen
			}
			r, id, landed := partLanded(t, status)
			if tc.setup != nil {
				tc.setup(r, landed)
			}
			want := tc.want(textutil.ShortSHA(landed.Commit))
			got := r.fault(id, landed)
			if !strings.HasPrefix(got.Why, want) || want == "" && got.Why != "" {
				t.Fatalf("why = %q, want %q", got.Why, want)
			}
			// a dead session may have another cause; every other fault is the move's
			if dead := strings.HasPrefix(want, "the platform ended"); got.Again != dead {
				t.Fatalf("again = %v, want %v", got.Again, dead)
			}
		})
	}
}

// A dependency that did not answer just before the merge is no fault of the
// move; one that answered then and does not after is.
func TestTheJudgmentHoldsOnlyWhatAnsweredBeforeTheMerge(t *testing.T) {
	const store = "object storage: context deadline exceeded"
	for name, before := range map[string][]string{"down before and after": {store}, "down after only": nil} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind())
			r.setProbe(before...)
			r.fj.After("POST /api/v1/repos/"+followRepo+"/pulls/{n}/merge", func(req *http.Request, status int) {
				if n, err := strconv.ParseInt(req.PathValue("n"), 10, 64); err == nil && status < 300 {
					r.afterMerge(n)
					r.setProbe(store)
				}
			})
			c, _ := r.open("litellm")
			why := r.judge(c.ID, r.land(c))
			if want := "a dependency does not answer: " + store; before == nil && why != want || before != nil && why != "" {
				t.Fatalf("why = %q", why)
			}
		})
	}
}

// The intake holds each alert of the move until the card ends, so the judgment
// reads which of them still fires, whatever the intake made of it.
func TestTheJudgmentCountsTheAlertsThatStillFire(t *testing.T) {
	const counts = "the alert “5xx rate above 5 %” of namespace platform fired after the merge and still fires: 5xx at 30 %"
	for name, tc := range map[string]struct {
		detail map[string]any
		want   string
	}{
		"held and firing":    {map[string]any{"roll_window": "the move of card #1", "part_move": 1}, counts},
		"held and cleared":   {map[string]any{"roll_window": "the move of card #1", "part_move": 1, "resolved_at": "2100-01-01T00:00:00Z"}, ""},
		"filed and firing":   {map[string]any{"issue": 41}, counts},
		"filed, but cleared": {map[string]any{"issue": 41, "resolved_at": "2100-01-01T00:00:00Z"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, id, landed := partLanded(t, followFluxGreen)
			tc.detail["summary"] = "5xx at 30 %"
			r.alerts.set(followAlertAt("5xx rate above 5 %", "platform", landed.At.Add(time.Second), tc.detail))
			if why := r.judge(id, landed); why != tc.want {
				t.Fatalf("why = %q, want %q", why, tc.want)
			}
		})
	}
}

// The alert intake alone decides on an event, such as the failed run of a
// CronJob: the next run decides, up to 12 minutes after the alert, and two sweeps
// of a minute. The judgment waits for that word 14 minutes after the alert was
// raised at the latest. It is the same for each kind of part.
func TestTheJudgmentWaitsForTheIntakesWordOnAnEvent(t *testing.T) {
	const ran = "BackoffLimitExceeded on openbao-config-29974250"
	kinds := map[string]func([]policy.Part){
		"plain": func([]policy.Part) {},
		"data":  provenData,
		"nodes": func(parts []policy.Part) { parts[0].NodeJob = true },
	}
	for name, tc := range map[string]struct {
		then   map[string]any // what the intake adds to the row once the next run ran
		noise  bool
		early  bool // the card has a series from before the merge
		raised time.Duration
		want   string // %d is the alert's card
	}{
		"the next run fails too":             {then: map[string]any{"issue": 1}, raised: 7 * time.Minute, want: "the alert “Job failed” of namespace platform fired after the merge, and the factory filed card #%d for it: " + ran},
		"the next run completes":             {noise: true, raised: 7 * time.Minute},
		"the intake closed its card again":   {then: map[string]any{"issue": 1, "closed": "cleared"}, raised: 7 * time.Minute},
		"it was raised before the merge":     {then: map[string]any{"issue": 1}, raised: -time.Second},
		"it failed before the merge already": {then: map[string]any{"issue": 1}, early: true, raised: 7 * time.Minute},
		"nobody decides":                     {raised: time.Second, want: "the alert “Job failed” of namespace platform, raised at "},
	} {
		for kind, edit := range kinds {
			t.Run(name+", "+kind, func(t *testing.T) {
				r, id, landed := partLanded(t, followFluxGreen, edit)
				card := r.fj.AddIssue(followRepo, r.fj.BotUser, "Job failed", "")
				raised := landed.At.Add(tc.raised)
				row := func(extra map[string]any) alerts.Alert {
					d := map[string]any{"event": true, "summary": ran}
					for k, v := range extra {
						if d[k] = v; k == "issue" {
							d[k] = float64(card.Number)
						}
					}
					a := followAlertAt("Job failed", "platform", raised, d)
					a.TaskID = "t-alert"
					return a
				}
				held, then := row(map[string]any{"job_hold": alerts.Stamp(raised.Add(12 * time.Minute))}), row(tc.then)
				if tc.noise {
					then.Verdict = alerts.VerdictNoise
				}
				r.alerts.rows, r.alerts.then = []alerts.Alert{held}, []alerts.Alert{then}
				if tc.then == nil && !tc.noise {
					r.alerts.then = nil
				}
				if tc.early {
					a := followAlertAt("Job failed", "platform", landed.At.Add(-time.Minute), map[string]any{"event": true, "issue": float64(card.Number)})
					a.TaskID = "t-alert"
					r.alerts.rows, r.alerts.then = append(r.alerts.rows, a), append(r.alerts.then, a)
				}
				why := r.judge(id, landed)
				want := tc.want
				if strings.Contains(want, "%d") {
					want = fmt.Sprintf(want, card.Number)
				}
				if !strings.HasPrefix(why, want) || want == "" && why != "" {
					t.Fatalf("why = %q, want %q", why, want)
				}
				if tc.then == nil && !tc.noise {
					// raised + 14 minutes, and one read of 15 seconds
					_, at, _ := strings.Cut(why, "is still held at ")
					at, rest, _ := strings.Cut(at, ": ")
					end, err := time.Parse(time.RFC3339, at)
					if over := end.Sub(raised.Truncate(time.Second)); err != nil || over < 14*time.Minute || over > 14*time.Minute+16*time.Second || rest != "the alert intake neither filed it nor judged it noise" {
						t.Fatalf("why = %q (%v): it ended %s after the alert, want 14 minutes", why, err, over)
					}
				}
				said := fmt.Sprintf("The factory takes back the move of the part litellm (card #%d), because this alert fired after its merge. Wait until that card ends. "+
					"The factory then closes this card if it sees that the cause is gone. If this card stays open, look for the cause.", r.card("litellm").IssueNumber)
				if n := len(card.Comments); (n == 1) != strings.Contains(tc.want, "%d") || n == 1 && card.Comments[0].Body != said {
					t.Fatalf("the alert's card says %+v, want %q only when the move goes back for it", card.Comments, said)
				}
			})
		}
	}
}

// The nodes' move waits for the job node-update to report the version, done
// or failed, and files no canary of its own.
func TestANodesMoveWaitsForItsJob(t *testing.T) {
	r, id, landed := partLanded(t, followFluxGreen, func(parts []policy.Part) { parts[0].NodeJob = true })
	r.wf.canary = nil
	landed.At = landed.At.Add(-time.Hour)
	nodes := func(state map[string]string) taskflow.PartLanded {
		t.Helper()
		r.maps.put("node-update/state", state)
		return must[taskflow.PartLanded](t)(step[taskflow.PartLanded](t, r, taskflow.ActivityPartNodes, id, landed))
	}
	if got := nodes(map[string]string{"failed_litellm": "1.108.17"}); got.Why != "the job node-update refused litellm 1.108.17 or could not finish it. Its log in the namespace node-update says why" {
		t.Fatalf("a failed node: %+v", got)
	}
	if got := nodes(map[string]string{"done_litellm": "1.102.4", "failed_litellm": "1.100.0"}); got.Why != "the nodes did not all reach litellm 1.108.17 within 6 hours. The log of the job node-update names the node that waits" || got.Again {
		t.Fatalf("another version's report: %+v", got)
	}
	got := nodes(map[string]string{"done_litellm": "1.108.17"})
	if got.Why != "" || !got.Settles.After(landed.At) {
		t.Fatalf("a done job: %+v, want alerts to count from now on", got)
	}
	// both keys hold the version after a node that failed once: every node
	// runs it now
	if both := nodes(map[string]string{"done_litellm": "1.108.17", "failed_litellm": "1.108.17", "id": "x"}); both.Why != "" {
		t.Fatalf("a job that got there on its second try: %+v", both)
	}
	// a session that the job's own restarts ended counts for nothing
	r.exec(`INSERT INTO pod_deaths (key, kind, task_id, session_id, class, at, record) VALUES ('session/s-1', 'session', $1, 's-1', 'platform', $2, '{}')`, id, got.Settles.Add(-time.Minute))
	if why := r.judge(id, got); why != "" {
		t.Fatalf("why = %q", why)
	}
	if cards, err := r.pg.ProjectTasks(context.Background(), canaryRepo); err != nil || len(cards) != 0 {
		t.Fatalf("canary cards %v, %v, want none beside the job's own", cards, err)
	}
}

// The job stops by itself, as on a node that it cannot drain or one that a human
// cordoned. While it works on no node, the wait ends after 5 minutes of that
// stop, and the version is not to blame. A stop counts only once the job has read
// the new version, since until then it tells of an older one. One that goes when the
// job starts ends nothing, and one in the middle of a node is waited out.
func TestANodesMoveEndsWhenItsJobStops(t *testing.T) {
	r, id, landed := partLanded(t, followFluxGreen, func(parts []policy.Part) { parts[0].NodeJob = true })
	// the bubble's clock starts here
	landed.At = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	const late = "the nodes did not all reach litellm 1.108.17 within 6 hours. The log of the job node-update names the node that waits"
	for name, tc := range map[string]struct {
		state map[string]string
		then  map[string]string // from the fourth minute on
		took  time.Duration
		again bool
		why   string
	}{
		"it gave up": {state: map[string]string{"seen_litellm": "1.108.17", "phase": "idle", "stopped": "gaveup:sf-2"}, took: 5 * time.Minute, again: true,
			why: "the job node-update stopped by itself (gaveup:sf-2) and moves no node to litellm 1.108.17. Its log in the namespace node-update says why"},
		"an old stop that stands on": {state: map[string]string{"seen_litellm": "1.102.4", "phase": "idle", "stopped": "gaveup:sf-2"}, then: map[string]string{"seen_litellm": "1.108.17", "phase": "idle", "stopped": "gaveup:sf-2"}, took: 9 * time.Minute, again: true,
			why: "the job node-update stopped by itself (gaveup:sf-2) and moves no node to litellm 1.108.17. Its log in the namespace node-update says why"},
		"a job that never reads the pin": {state: map[string]string{"seen_litellm": "1.102.4", "phase": "idle", "stopped": "gaveup:sf-2"}, took: 6 * time.Hour, why: late},
		"an earlier stop":                {state: map[string]string{"seen_litellm": "1.108.17", "phase": "idle", "stopped": "gaveup:sf-2"}, then: map[string]string{"seen_litellm": "1.108.17", "phase": "waiting"}, took: 6 * time.Hour, why: late},
		"a stop at work":                 {state: map[string]string{"seen_litellm": "1.108.17", "phase": "booting", "stopped": "gone:sf-2"}, took: 6 * time.Hour, why: late},
	} {
		t.Run(name, func(t *testing.T) {
			var last time.Duration
			r.maps.read = func(all map[string]map[string]string) {
				last = time.Since(landed.At)
				all["node-update/state"] = tc.state
				if tc.then != nil && last >= 4*time.Minute {
					all["node-update/state"] = tc.then
				}
			}
			got := must[taskflow.PartLanded](t)(step[taskflow.PartLanded](t, r, taskflow.ActivityPartNodes, id, landed))
			if got.Why != tc.why || got.Again != tc.again || last < tc.took || last > tc.took+time.Minute {
				t.Fatalf("%+v after %s, want %q after %s, again %v", got, last, tc.why, tc.took, tc.again)
			}
		})
	}
}

// The infra repository's check runs on the merge while the part restarts, and
// fails. The judgment waits for its re-run: green, the move stands; red again,
// it fails with the run's name.
func TestTheJudgmentWaitsForTheReRunOfARedCheck(t *testing.T) {
	for name, tc := range map[string]struct{ again, want string }{
		"green at its re-run": {"success", ""},
		"red at its re-run":   {"failure", "the chain is red on the merge commit "},
	} {
		t.Run(name, func(t *testing.T) {
			r, id, landed := partLanded(t, followFluxGreen)
			ran := time.Now()
			run := r.fj.AddRun(followRepo, forgetest.Run{CommitSHA: landed.Commit, PrettyRef: "main", Event: "push", Status: "failure"},
				forgetest.Job{Name: "config-check", Status: "failure", Attempt: 1, Started: ran, Stopped: ran.Add(time.Minute), Logs: map[string]string{"1": "connection refused\n"}})
			reruns := 0
			r.fj.After("POST /api/v1/repos/"+followRepo+"/actions/jobs/{id}/rerun", func(*http.Request, int) {
				reruns++
				r.fj.Edit(func() { run.Status, run.Jobs[0].Status = tc.again, tc.again })
			})
			got := r.judge(id, landed)
			if !strings.HasPrefix(got, tc.want) || tc.want == "" && got != "" || reruns != 1 {
				t.Fatalf("the judgment = %q after %d re-runs, want %q after one", got, reruns, tc.want)
			}
		})
	}
}

// A required context fails the judgment at once, whatever CI has to re-run.
func TestTheJudgmentWaitsForNoReRunBesideARedContext(t *testing.T) {
	r, id, landed := partLanded(t, followFluxRed)
	ran := time.Now()
	r.fj.AddRun(followRepo, forgetest.Run{CommitSHA: landed.Commit, PrettyRef: "main", Event: "push", Status: "failure"},
		forgetest.Job{Name: "config-check", Status: "failure", Attempt: 1, Started: ran, Stopped: ran.Add(time.Minute)})
	if got := r.judge(id, landed); !strings.Contains(got, "required context flux/flux-system: failure") {
		t.Fatalf("the judgment = %q, want the red context", got)
	}
}

// A merge step that broke off after the merge writes the merge on the card at
// its next attempt, and once: the window in which a red check runs again opens
// with it.
func TestALandingTakenUpAgainRecordsItsMergeOnce(t *testing.T) {
	r := newFollowRig(t, followBehind())
	c, _ := r.open("litellm")
	landed := r.land(c)
	want := []string{"merged as " + textutil.ShortSHA(landed.Commit) + "."}
	r.exec(`DELETE FROM events WHERE task_id = $1 AND kind = $2`, c.ID, kernel.EventPartStep)
	for range 2 {
		r.land(c)
		if got := r.steps(c.ID); !slices.Equal(got, want) {
			t.Fatalf("steps %q, want %q", got, want)
		}
	}
}

// Forgejo refuses the re-run, so the red check says nothing about the move: the
// contexts, the canary and the alerts judge it alone.
func TestARefusedReRunDoesNotTakeAGoodMoveBack(t *testing.T) {
	r, id, landed := partLanded(t, followFluxGreen)
	r.fj.Grant(followRepo, "factory-chat", "read")
	ran := time.Now()
	r.fj.AddRun(followRepo, forgetest.Run{CommitSHA: landed.Commit, PrettyRef: "main", Event: "push", Status: "failure"},
		forgetest.Job{Name: "config-check", Status: "failure", Attempt: 1, Started: ran, Stopped: ran.Add(time.Minute)})
	if got := r.judge(id, landed); got != "" {
		t.Fatalf("the judgment = %q, want a good move", got)
	}
}

// failingEvents refuses the first writes of an event with err.
type failingEvents struct {
	to interface {
		Record(ctx context.Context, e kernel.Event) (int64, error)
	}
	err  error
	left int
}

func (f *failingEvents) Record(ctx context.Context, e kernel.Event) (int64, error) {
	if f.left > 0 {
		f.left--
		return 0, f.err
	}
	return f.to.Record(ctx, e)
}

// The merge's step holds the time of the merge. A database that is away is
// waited for; another failure ends the attempt, and the next one records it.
func TestALandingReportsAMergeItCouldNotRecord(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		ends bool
	}{
		"away":    {&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}, false},
		"refused": {errors.New("no room"), true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFollowRig(t, followBehind())
			c, _ := r.open("litellm")
			r.runner.Timeline.Events = &failingEvents{r.runner.Timeline.Events, tc.err, 1}
			_, err := step[taskflow.PartLanded](t, r, taskflow.ActivityPartLand, c.ID)
			if ended := err != nil; ended != tc.ends {
				t.Fatalf("PartLand = %v, want an error: %v", err, tc.ends)
			}
			if tc.ends {
				r.land(c)
			}
			events, err := r.pg.TaskEventsOfKind(context.Background(), c.ID, kernel.EventPartStep, 5)
			if err != nil {
				t.Fatal(err)
			}
			at := r.pull(r.card("litellm").PRNumber).MergedAt.UTC().Format(time.RFC3339Nano)
			if len(events) != 1 || events[0].Detail["merged_at"] != at {
				t.Fatalf("events %+v, want one merge at %s", events, at)
			}
		})
	}
}
