package chain_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

// storeAccounts are the store accounts in Forgejo, sorted:
// "<namespace>: <org>/<team> <scope>", with each team and each token's scopes.
func (r *ciRig) storeAccounts() []string {
	var out []string
	for _, login := range r.fj.Logins("run-") {
		line := r.fj.User(login).FullName + ":"
		for _, org := range []string{"demo", "sf"} {
			for _, team := range r.fj.Teams(org) {
				if slices.Contains(team.Members, login) {
					line += " " + org + "/" + team.Name
				}
			}
		}
		for _, tok := range r.fj.Tokens(login) {
			line += " " + strings.Join(tok.Scopes, ",")
		}
		out = append(out, line)
	}
	slices.Sort(out)
	return out
}

// accountOf is the store account that the namespace of job id names.
func (r *ciRig) accountOf(id int64) string {
	r.t.Helper()
	labels := r.namespace(id)["metadata"].(map[string]any)["labels"].(map[string]any)
	name, _ := labels["factory.ai/store-account"].(string)
	return name
}

// left makes the store account name of a run whose namespace is gone.
func (r *ciRig) left(name string) *forgetest.User {
	u := r.fj.AddUser(name, "pw")
	u.FullName = ns(7)
	return u
}

// ends gives job j its end and its pod's.
func (r *ciRig) ends(id int64, j *forgetest.Job) {
	r.setPod(id, `{"phase":"Succeeded"}`)
	r.setJob(j, "success", 700+id)
}

// accountRow is the alert row of the store accounts, as the intake keeps it over
// restarts: a hold fires it, and only a clean pass ends it.
type accountRow struct {
	mu       sync.Mutex
	value    string // "" while it does not fire
	noChange bool
}

// onAccounts gives every spawner of r the one row.
func (r *ciRig) onAccounts() *accountRow {
	a := &accountRow{}
	r.raiseAccounts = func(_ context.Context, holds []chain.RunnerHold, clean bool, _ time.Time) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if clean {
			a.value = ""
		}
		for _, h := range holds {
			a.value, a.noChange = strings.Join(h.Lines, "|"), h.NoChange
		}
		return nil
	}
	return a
}

func (a *accountRow) now() (value string, noChange bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.value, a.noChange
}

// What a crash left goes at the next start: an account in its team, and one
// that the crash kept out of any. A user of another name stays. The log names
// the account, its number and its namespace.
func TestTheStoreAccountOfAGoneRunGoesAtTheStart(t *testing.T) {
	r := newCIRig(t)
	u := r.left("run-946684000-0123abcd")
	r.left("run-946684000-4567abcd")
	r.fj.AddUser("run-of-a-human", "pw")
	r.fj.AddTeam("sf", forgetest.Team{Name: "factory-package-push", Members: []string{u.Login}, UnitsMap: map[string]string{"repo.packages": "write"}})
	r.run(func() {
		if got := r.fj.Logins("run-"); !slices.Equal(got, []string{"run-of-a-human"}) {
			t.Errorf("accounts %v, want the human's alone", got)
		}
		if line := fmt.Sprintf("store accounts: %s, number %d, made for %q: deleted", u.Login, u.ID, ns(7)); r.logs.count(line) != 1 {
			t.Errorf("the log lacks %q:\n%s", line, r.logs)
		}
	})
}

// The namespace names the account before the account exists. A second factoryd
// that starts a run between two reads of the sweep keeps its account.
func TestTheSweepKeepsTheAccountOfARunThatStarts(t *testing.T) {
	r := newCIRig(t)
	const other = "run-946684800-0123abcd"
	r.fj.Before("GET /api/v1/admin/users", func(n int) {
		if n == 1 {
			r.api.Put("/api/v1/namespaces/factory-agents-upstream-9", `{"metadata":{"labels":{"factory.ai/store-account":"`+other+`"}}}`)
			r.left(other)
		}
	})
	r.fj.Before("POST /api/v1/admin/users", func(int) {
		if r.accountOf(1) == "" {
			t.Error("the account comes before the namespace that names it")
		}
	})
	r.mainImages(ciCode, 1, mainRun, "images")
	r.run(func() {
		if got, want := r.fj.Logins("run-"), []string{other, r.accountOf(1)}; len(got) != 2 || !slices.Contains(got, want[0]) || !slices.Contains(got, want[1]) {
			t.Errorf("accounts %v, want %v", got, want)
		}
	})
}

// Forgejo refuses to delete the account of attempt 1, after it took the account
// out of its team. Attempt 2 of the same job starts, under the same namespace
// name. The first account goes while the second attempt runs on.
func TestTheAccountOfAnEarlierAttemptGoesWhileTheNextOneRuns(t *testing.T) {
	r := newCIRig(t)
	j := r.mainImages(ciCode, 1, mainRun, "images")
	r.run(func() {
		first := r.accountOf(1)
		r.fjOut.add("DELETE", "/api/v1/admin/users/"+first, 500, `{"message":"down"}`, 3)
		r.fj.Edit(func() { j.Handle = "h-1b" })
		r.poll()
		team := r.fj.Team(r.fj.Teams("sf")[0].ID)
		r.fj.Edit(func() { team.Members = nil })
		r.poll()
		second := r.accountOf(1)
		if second == first || !slices.Equal(r.fj.Logins("run-"), slices.Sorted(slices.Values([]string{first, second}))) {
			t.Fatalf("accounts %v, want %s left beside %s", r.fj.Logins("run-"), first, second)
		}
		r.takes(1, j)
		r.wait(3 * time.Minute)
		if got := r.fj.Logins("run-"); !slices.Equal(got, []string{second}) || r.pod(1) == nil {
			t.Errorf("accounts %v, want %s alone with its pod", got, second)
		}
	})
}

// Two runs are live at once on two build machines. Each has its own account,
// and the end of one leaves the other's.
func TestTwoLiveRunsHoldTwoStoreAccounts(t *testing.T) {
	r := demoRig(t)
	r.setRepos(codeCIRepo(0, nil), demoRepo)
	a := r.mainImages(ciCode, 1, mainRun, "images")
	b := r.waits(demo, 2, mainRun, "image", "pr-untrusted-build")
	r.run(func() {
		both := []string{ns(1) + ": sf/factory-package-push write:package", ns(2) + ": demo/ci write:package"}
		if got := r.storeAccounts(); !slices.Equal(got, both) {
			t.Fatalf("store accounts %q, want %q", got, both)
		}
		for _, id := range []int64{1, 2} {
			// after the delete Forgejo's API knows the number no more
			if line := fmt.Sprintf("store accounts: %s, number %d, made for %s\n", r.accountOf(id), r.fj.User(r.accountOf(id)).ID, ns(id)); r.logs.count(line) != 1 {
				t.Errorf("the log lacks %q:\n%s", line, r.logs)
			}
		}
		r.takes(2, b)
		r.takes(1, a)
		r.ends(1, a)
		r.poll()
		r.poll()
		if got := r.storeAccounts(); !slices.Equal(got, both[1:]) {
			t.Errorf("after the first run: store accounts %q, want %q", got, both[1:])
		}
	})
}

// The build machine cannot be made, again and again. Each try has an account
// of its own, and the poll after the end of a try takes the try's account.
func TestARunWithoutAMachineLeavesNoStoreAccount(t *testing.T) {
	r := newCIRig(t)
	for range 20 {
		r.cloud.Fail("POST /servers", 500, "server_error", "no machine")
	}
	r.mainImages(ciCode, 1, mainRun, "images")
	r.run(func() {
		tries, ended := map[string]bool{}, []string{}
		for range 20 {
			now := r.fj.Logins("run-")
			if i := slices.IndexFunc(ended, func(a string) bool { return slices.Contains(now, a) }); i >= 0 {
				t.Fatalf("accounts %v: %s outlived its try by a poll", now, ended[i])
			}
			ended = ended[:0]
			for _, a := range now {
				tries[a] = true
				if r.namespace(1) == nil || r.accountOf(1) != a {
					ended = append(ended, a)
				}
			}
			r.poll()
		}
		if len(tries) < 2 {
			t.Errorf("accounts of %d tries, want more than one", len(tries))
		}
	})
}

// Forgejo refuses to delete the account of an ended run. The alert comes once
// the sweep has failed for 10 minutes, and names the account and the error. It
// ends after the sweep that deletes the account, though a job waits for room all
// the time and no runner pod runs.
func TestAStoreAccountThatForgejoKeepsIsRaised(t *testing.T) {
	for name, answer := range map[string]struct {
		status int
		body   string
	}{
		"422": {422, `{"message":"user still has membership of organizations [uid: 9]"}`},
		"500": {500, `{"message":"DeleteUser: the disk is full"}`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			row := r.onAccounts()
			r.node("n1", "1Gi", "8", "16Gi", "[]")
			r.job(1, "check", "pr-untrusted")
			r.left("run-946684000-0123abcd")
			r.fjOut.add("DELETE", "/api/v1/admin/users/run-946684000-0123abcd", answer.status, answer.body, 11)
			r.run(func() {
				r.wait(9 * time.Minute)
				if v, _ := row.now(); v != "" {
					t.Fatalf("after 9 minutes: %q, want no alert", v)
				}
				r.poll() // the 11th refusal, 10 minutes after the first
				if v, noChange := row.now(); noChange || !strings.HasPrefix(v, "run-946684000-0123abcd: ") || !strings.Contains(v, name) {
					t.Fatalf("after 10 minutes: %q, want the alert with the account and the error %s", v, name)
				}
				r.poll()
				if v, _ := row.now(); v != "" || len(r.fj.Logins("run-")) != 0 || len(r.pods()) != 0 {
					t.Errorf("once Forgejo deletes: alert %q, accounts %v, pods %v; want none", v, r.fj.Logins("run-"), r.pods())
				}
			})
		})
	}
}

// A factoryd that starts while the alert fires and Forgejo still refuses has
// seen no 10 minutes of failure yet. It does not end the alert, whose account is
// still there.
func TestARestartDoesNotEndTheAlertOfALeftStoreAccount(t *testing.T) {
	r := newCIRig(t)
	row := r.onAccounts()
	r.left("run-946684000-0123abcd")
	// 11 polls to the alert, and the first 9 of the next factoryd
	r.fjOut.add("DELETE", "/api/v1/admin/users/run-946684000-0123abcd", 500, `{"message":"down"}`, 20)
	r.run(func() {
		r.wait(10 * time.Minute)
		if v, _ := row.now(); v == "" {
			t.Fatal("no alert after 10 minutes")
		}
		r.restart()
		for i := range 9 {
			if v, _ := row.now(); v == "" || len(r.fj.Logins("run-")) != 1 {
				t.Fatalf("poll %d after the restart: alert %q, accounts %v; want both to stay", i+1, v, r.fj.Logins("run-"))
			}
			r.poll()
		}
		if v, _ := row.now(); v != "" || len(r.fj.Logins("run-")) != 0 {
			t.Errorf("once Forgejo deletes: alert %q, accounts %v; want none", v, r.fj.Logins("run-"))
		}
	})
}

// What else a poll cannot read hides no alert on a store account: one
// repository's jobs, or every project.
func TestTheStoreAccountAlertComesInAPollThatReadsNotEverything(t *testing.T) {
	for name, blind := range map[string]func(r *ciRig){
		"a repository": func(r *ciRig) {
			r.fjOut.add("GET", "/api/v1/repos/sf/code/actions/runners/jobs", 500, `{"message":"down"}`, -1)
		},
		"the projects": func(r *ciRig) { r.reposErr = errors.New("the database is down") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCIRig(t)
			row := r.onAccounts()
			blind(r)
			r.left("run-946684000-0123abcd")
			r.fjOut.add("DELETE", "/api/v1/admin/users/run-*", 500, `{"message":"down"}`, 11)
			r.run(func() {
				r.wait(10 * time.Minute)
				if v, _ := row.now(); v == "" {
					t.Error("no alert after 10 minutes")
				}
				r.poll()
				if v, _ := row.now(); v != "" {
					t.Errorf("once the account is gone: %q, want no alert", v)
				}
			})
		})
	}
}

// An account with a run's name that a check protects is named at once and
// stays. The alert ends once a human took the account away.
func TestAStoreAccountThatACheckProtectsIsRaisedAtOnce(t *testing.T) {
	r := newCIRig(t)
	row := r.onAccounts()
	u := r.left("run-946684000-0123abcd")
	u.Email = "someone@example.org"
	r.run(func() {
		want := `run-946684000-0123abcd: factoryd does not delete this account: its email is "someone@example.org", and factoryd gives "run-946684000-0123abcd@factory.local"`
		if v, noChange := row.now(); v != want || !noChange {
			t.Fatalf("after the first poll: %q, want %q", v, want)
		}
		r.wait(20 * time.Minute)
		if v, _ := row.now(); v != want || len(r.fj.Logins("run-")) != 1 {
			t.Errorf("after 20 minutes: %q, accounts %v; want the same alert and the account", v, r.fj.Logins("run-"))
		}
		if _, err := r.forgejo.AdminDeleteUser(context.Background(), forge.AdminAuth{User: r.fj.AdminUser, Password: r.fj.AdminPassword}, u.Login); err != nil {
			t.Fatal(err)
		}
		r.poll()
		if v, _ := row.now(); v != "" {
			t.Errorf("once the account is gone: %q, want no alert", v)
		}
	})
}

// With Forgejo away at a run's end the accounts cannot be listed: the alert
// says so after 10 minutes, and the account goes once Forgejo answers.
func TestAForgejoThatIsAwayAtARunsEndIsRaised(t *testing.T) {
	r := newCIRig(t)
	row := r.onAccounts()
	j := r.mainImages(ciCode, 1, mainRun, "images")
	r.run(func() {
		r.takes(1, j)
		r.ends(1, j)
		r.fjOut.add("GET", "/api/v1/admin/users", 503, `{"message":"away"}`, 11)
		r.wait(11 * time.Minute)
		if v, _ := row.now(); v != "" {
			t.Fatalf("10 minutes less one poll after the first failure: %q", v)
		}
		r.poll()
		if v, _ := row.now(); !strings.HasPrefix(v, "factoryd cannot read which store accounts are left: ") {
			t.Fatalf("10 minutes after the first failure: %q, want the alert with the failed read", v)
		}
		r.poll()
		if v, _ := row.now(); v != "" || len(r.fj.Logins("run-")) != 0 {
			t.Errorf("once Forgejo answers: alert %q, accounts %v; want none", v, r.fj.Logins("run-"))
		}
	})
}

// A namespace that is going names its account no more: the account goes while
// Kubernetes still holds the namespace.
func TestTheStoreAccountOfATerminatingNamespaceGoes(t *testing.T) {
	r := newCIRig(t)
	live, going := "run-946684000-0123abcd", "run-946684000-4567abcd"
	r.left(live)
	r.left(going)
	r.api.Put("/api/v1/namespaces/factory-agents-upstream-8", `{"metadata":{"labels":{"factory.ai/store-account":"`+live+`"}}}`)
	r.api.Put("/api/v1/namespaces/factory-agents-upstream-9", `{"metadata":{"labels":{"factory.ai/store-account":"`+going+`"},"deletionTimestamp":"1999-12-31T23:59:00Z"}}`)
	r.run(func() {
		if got := r.fj.Logins("run-"); !slices.Equal(got, []string{live}) {
			t.Errorf("accounts %v, want %s alone", got, live)
		}
	})
}
