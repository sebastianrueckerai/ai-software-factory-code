package chain_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// syncRig is a card whose pull request's head is on forkOwner's fork of
// sf/repo, behind main by one commit, and answers the activity's error and
// the update calls the fake received ("POST path auth"). The queries of change run
// before the activity.
func syncRig(t *testing.T, source, forkOwner string, change ...string) (r *gateRig, update []string, err error) {
	t.Helper()
	r = newGateRig(t, false)
	r.cfg.ProjectsUser = gateProjectsUser
	r.build()
	r.fj.AddUser("someone", "someone-pw")
	r.fj.Grant(repoFull, "someone", "read")
	login := map[string]string{r.fj.BotUser: r.fj.BotPassword, gateProjectsUser: "projects-pw", "someone": "someone-pw"}
	req, rerr := http.NewRequest(http.MethodPost, r.fj.URL+"/api/v1/repos/"+repoFull+"/forks", strings.NewReader("{}"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	req.SetBasicAuth(forkOwner, login[forkOwner])
	req.Header.Set("Content-Type", "application/json")
	res, rerr := http.DefaultClient.Do(req)
	if rerr != nil || res.StatusCode != http.StatusAccepted {
		t.Fatalf("fork of %s: %v, %v", forkOwner, rerr, res)
	}
	res.Body.Close()
	fork := forkOwner + "/repo"
	r.fj.Commit(fork, "factory/template-update", "the update", map[string]string{"y.txt": "y\n"})
	pr := r.fj.AddPull(repoFull, fork, "factory/template-update", "main", forkOwner, "Template update")
	r.fj.Commit(repoFull, "main", "main moves on", map[string]string{"z.txt": "z\n"})
	id := "t-syncwithmain"
	if cerr := r.pg.CreateTask(context.Background(), kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "running", Repository: repoFull, Objective: "update", BudgetEUR: 5, Source: source, PRNumber: pr.Number}); cerr != nil {
		t.Fatal(cerr)
	}
	for _, query := range change {
		if _, cerr := r.pg.DB().ExecContext(context.Background(), query); cerr != nil {
			t.Fatal(cerr)
		}
	}
	_, err = r.activity(context.Background(), stepnames.ActivitySyncWithMain, id, pr.Number, pr.Pull.HeadSHA)
	return r, r.fj.Calls(http.MethodPost), err
}

func updateCall(calls []string) string {
	for _, c := range calls {
		if strings.Contains(c, "/pulls/1/update") {
			return c
		}
	}
	return ""
}

// A template update's head is on factory-projects' fork, so Forgejo takes
// the update from factory-projects' token alone: "token projects-tok".
func TestSyncWithMainUpdatesATemplateUpdateAsFactoryProjects(t *testing.T) {
	r, calls, err := syncRig(t, kernel.SourceTemplateUpdate, gateProjectsUser)
	if want := "POST /api/v1/repos/sf/repo/pulls/1/update token " + gateProjectsToken; err != nil || updateCall(calls) != want {
		t.Fatalf("update call %q, err %v; want %q", updateCall(calls), err, want)
	}
	if main, head := r.fj.Branch(repoFull, "main"), r.fj.Branch(gateProjectsUser+"/repo", "factory/template-update"); head == "" || head == main {
		t.Fatalf("the branch is at %s, want main's %s merged in", head, main)
	}
}

// An ordinary card's head is on the bot's fork: the bot's login updates it.
func TestSyncWithMainUpdatesAnOrdinaryCardAsTheBot(t *testing.T) {
	r, calls, err := syncRig(t, "", "factory-agent")
	if want := "POST /api/v1/repos/sf/repo/pulls/1/update basic " + r.fj.BotUser; err != nil || updateCall(calls) != want {
		t.Fatalf("update call %q, err %v; want %q", updateCall(calls), err, want)
	}
}

// A head on a fork factoryd does not write is no update call: the card
// ends with an error that names the fork.
func TestSyncWithMainRefusesAHeadOnAForeignFork(t *testing.T) {
	_, calls, err := syncRig(t, kernel.SourceTemplateUpdate, "someone")
	if updateCall(calls) != "" || err == nil || !strings.Contains(err.Error(), "someone/repo") || !activityio.IsTerminal(err) {
		t.Fatalf("update call %q, err %v; want no call and a terminal error naming someone/repo", updateCall(calls), err)
	}
}

// Main does not come into the branch of a card on hold, nor into any but the
// repair's while main is red.
func TestSyncWithMainLeavesTheBranchOfACardThatWaitsOnMain(t *testing.T) {
	const hold = `UPDATE tasks SET hold_at = now(), hold_by = 'factoryd', hold_reason = 'r' WHERE id = 't-syncwithmain'`
	const red = `INSERT INTO queue_pauses (project, run_id, sha, since, fix_task) VALUES ('sf/repo', 1, 's', now(), 't-fix')`
	for name, tc := range map[string]struct {
		source, change string
		synced         bool
	}{
		"on hold":                {"api", hold, false},
		"main is red":            {"api", red, false},
		"the repair of red main": {kernel.SourceMainFix, red, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, calls, err := syncRig(t, tc.source, "factory-agent", tc.change)
			if err != nil || (updateCall(calls) != "") != tc.synced {
				t.Fatalf("update call %q, err %v; want one: %v", updateCall(calls), err, tc.synced)
			}
		})
	}
}
