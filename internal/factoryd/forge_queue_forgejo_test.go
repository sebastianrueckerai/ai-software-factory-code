package factoryd

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// The bot, a write collaborator of a private repository whose main is protected,
// updates a pull request from its own fork with style merge. An up-to-date branch
// moves nothing and a conflict answers 409. SyncWithMain does the same.
func TestUpdateBranchAsBotOnFork(t *testing.T) {
	base, a := startForgejo(t)
	ctx := context.Background()
	admin := (&Forgejo{BaseURL: base}).adminCall(a)
	must := func(_ []byte, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	bot := &Forgejo{BaseURL: base, BotUser: "factory-agent", BotPassword: "t102-bot-" + fmt.Sprint(time.Now().UnixNano())}
	must(admin(ctx, http.MethodPost, "/api/v1/admin/users", mustJSON(map[string]any{"username": bot.BotUser, "password": bot.BotPassword,
		"email": "agent@example.org", "must_change_password": false}), http.StatusCreated))
	must(admin(ctx, http.MethodPost, "/api/v1/orgs", mustJSON(map[string]any{"username": "linkshort"}), http.StatusCreated))
	must(admin(ctx, http.MethodPost, "/api/v1/orgs/linkshort/repos", mustJSON(map[string]any{"name": "linkshort", "private": true,
		"auto_init": true, "default_branch": "main"}), http.StatusCreated))
	up := Repo{Owner: "linkshort", Name: "linkshort"}
	must(admin(ctx, http.MethodPut, "/api/v1/repos/linkshort/linkshort/collaborators/"+bot.BotUser,
		mustJSON(map[string]string{"permission": "write"}), http.StatusNoContent))
	must(admin(ctx, http.MethodPost, "/api/v1/repos/linkshort/linkshort/branch_protections", mustJSON(map[string]any{
		"rule_name": "main", "enable_push": true, "enable_push_whitelist": true, "push_whitelist_usernames": []string{a.User},
		"required_approvals": 1, "dismiss_stale_approvals": true}), http.StatusCreated))
	create := func(call func(context.Context, string, string, []byte, int) ([]byte, error), repo Repo, branch, path, text string) {
		t.Helper()
		must(call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/contents", repo), mustJSON(map[string]any{"branch": branch,
			"message": "add " + path, "files": []map[string]string{{"operation": "create", "path": path,
				"content": base64.StdEncoding.EncodeToString([]byte(text))}}}), http.StatusCreated))
	}

	if err := bot.EnsureFork(ctx, up); err != nil {
		t.Fatal(err)
	}
	fork := bot.Fork(up)
	must(bot.call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/branches", fork), mustJSON(map[string]string{"new_branch_name": "task-1",
		"old_branch_name": "main"}), http.StatusCreated))
	create(bot.call, fork, "task-1", "feature.go", "package feature\n")
	pr, err := bot.CreatePullRequest(ctx, up.Owner, up.Name, fork.Owner+":task-1", "main", "Task 1", "")
	if err != nil {
		t.Fatal(err)
	}
	create(admin, up, "main", "other.go", "package other\n")
	mainHead, err := bot.BranchHeadSHA(ctx, up.Owner, up.Name, "main")
	if err != nil {
		t.Fatal(err)
	}

	if err := bot.UpdatePullRequest(ctx, up.Owner, up.Name, pr.Number); err != nil {
		t.Fatalf("update as the bot: %v", err)
	}
	after, err := bot.PullRequestState(ctx, up.Owner, up.Name, pr.Number)
	if err != nil {
		t.Fatal(err)
	}
	branchHead, err := bot.BranchHeadSHA(ctx, fork.Owner, fork.Name, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if after.HeadSHA == pr.HeadSHA || branchHead != after.HeadSHA {
		t.Fatalf("head %s -> %s, fork branch at %s: want a new head the branch holds", pr.HeadSHA, after.HeadSHA, branchHead)
	}
	parents, err := bot.CommitParents(ctx, fork.Owner, fork.Name, after.HeadSHA)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(parents, []string{pr.HeadSHA, mainHead}) {
		t.Fatalf("the update's parents = %v, want [the old head %s, main %s]", parents, pr.HeadSHA, mainHead)
	}
	t.Logf("update as the bot: head %s -> %s (parents %v), main %s, merge base %q", pr.HeadSHA, after.HeadSHA, parents, mainHead, after.MergeBase)

	// the merge base Forgejo reports lags the update (it recomputes it in
	// the background), so an up-to-date branch may read as behind: its
	// update must move nothing
	if err := bot.UpdatePullRequest(ctx, up.Owner, up.Name, pr.Number); err != nil {
		t.Fatalf("update of an up-to-date branch: %v", err)
	}
	if same, err := bot.PullRequestState(ctx, up.Owner, up.Name, pr.Number); err != nil || same.HeadSHA != after.HeadSHA {
		t.Fatalf("update of an up-to-date branch moved the head %s -> %s (%v)", after.HeadSHA, same.HeadSHA, err)
	}

	// the activity on the same pull request: main moves again
	store := newFakeStore()
	store.CreateTask(ctx, Task{ID: "q1", Status: "in-review", Repository: up.String(), PRNumber: pr.Number, Track: "direct"})
	r, err := NewRunner(testRunnerConfig(), store, newFakeKube(), bot, &Completion{Store: store, Forgejo: bot}, &fakeObjectStore{}, testSupervisorModel("http://127.0.0.1:1"))
	if err != nil {
		t.Fatal(err)
	}
	create(admin, up, "main", "third.go", "package third\n")
	main2, err := bot.BranchHeadSHA(ctx, up.Owner, up.Name, "main")
	if err != nil {
		t.Fatal(err)
	}
	synced, err := r.SyncWithMain(ctx, "q1", pr.Number, after.HeadSHA)
	if err != nil || synced.From != after.HeadSHA || synced.Main != main2 || synced.To == synced.From || synced.Conflict != "" {
		t.Fatalf("SyncWithMain = %+v, %v: want a move from %s with main %s", synced, err, after.HeadSHA, main2)
	}
	if parents, err := bot.CommitParents(ctx, fork.Owner, fork.Name, synced.To); err != nil || !slices.Equal(parents, []string{after.HeadSHA, main2}) {
		t.Fatalf("the synced head's parents = %v %v", parents, err)
	}
	if again, err := r.SyncWithMain(ctx, "q1", pr.Number, synced.To); err != nil || again.To != synced.To {
		t.Fatalf("SyncWithMain of the synced head = %+v, %v: want no move", again, err)
	}
	// a retry whose first attempt's answer was lost still answers the move
	if retry, err := r.SyncWithMain(ctx, "q1", pr.Number, after.HeadSHA); err != nil || retry.To != synced.To {
		t.Fatalf("SyncWithMain retried = %+v, %v: want the move to %s", retry, err, synced.To)
	}
	var moves []string
	for _, l := range timelineLines(t, r, "q1") {
		if l["step"] == "queue_synced" {
			moves = append(moves, fmt.Sprintf("%v %v %v", l["from"], l["to"], l["main"]))
		}
	}
	if move := after.HeadSHA + " " + synced.To + " " + main2; !slices.Equal(moves, []string{move, move}) {
		t.Fatalf("queue_synced steps = %q, want the move twice (the call and its retry)", moves)
	}

	create(admin, up, "main", "clash.txt", "main's line\n")
	create(bot.call, fork, "task-1", "clash.txt", "the branch's line\n")
	err = bot.UpdatePullRequest(ctx, up.Owner, up.Name, pr.Number)
	if !errors.Is(err, ErrUpdateConflict) {
		t.Fatalf("update against a conflicting main: %v, want ErrUpdateConflict", err)
	}
	t.Logf("conflicting main: %v", err)
	head, err := bot.BranchHeadSHA(ctx, fork.Owner, fork.Name, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if res, err := r.SyncWithMain(ctx, "q1", pr.Number, head); err != nil || res.Conflict == "" {
		t.Fatalf("SyncWithMain against a conflicting main = %+v, %v: want the conflict", res, err)
	}
}

// The change set of a pull request on Forgejo 17.0.1 stays the same after an
// update from main that touches none of its files. It differs after a push that
// moves one line within its hunk, and after a push that changes a binary file.
func TestChangeSetOnForgejo17(t *testing.T) {
	base, a := startForgejo(t)
	ctx := context.Background()
	admin := (&Forgejo{BaseURL: base}).adminCall(a)
	must := func(_ []byte, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	bot := &Forgejo{BaseURL: base, BotUser: "factory-agent", BotPassword: "bot-" + fmt.Sprint(time.Now().UnixNano())}
	must(admin(ctx, http.MethodPost, "/api/v1/admin/users", mustJSON(map[string]any{"username": bot.BotUser, "password": bot.BotPassword,
		"email": "agent@example.org", "must_change_password": false}), http.StatusCreated))
	must(admin(ctx, http.MethodPost, "/api/v1/orgs", mustJSON(map[string]any{"username": "linkshort"}), http.StatusCreated))
	must(admin(ctx, http.MethodPost, "/api/v1/orgs/linkshort/repos", mustJSON(map[string]any{"name": "linkshort", "private": true,
		"auto_init": true, "default_branch": "main"}), http.StatusCreated))
	up := Repo{Owner: "linkshort", Name: "linkshort"}
	must(admin(ctx, http.MethodPut, "/api/v1/repos/linkshort/linkshort/collaborators/"+bot.BotUser,
		mustJSON(map[string]string{"permission": "write"}), http.StatusNoContent))
	put := func(call func(context.Context, string, string, []byte, int) ([]byte, error), repo Repo, branch, op, path string, content []byte) {
		t.Helper()
		f := map[string]string{"operation": op, "path": path, "content": base64.StdEncoding.EncodeToString(content)}
		if op == "update" {
			_, sha, err := bot.FileContent(ctx, repo.Owner, repo.Name, branch, path)
			if err != nil {
				t.Fatal(err)
			}
			f["sha"] = sha
		}
		must(call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/contents", repo), mustJSON(map[string]any{"branch": branch,
			"message": op + " " + path, "files": []map[string]string{f}}), http.StatusCreated))
	}
	var lines []string
	for i := range 40 {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	text := func(at int) []byte {
		l := slices.Clone(lines)
		return []byte(strings.Join(slices.Insert(l, at, "if !authorized() { return }"), "\n") + "\n")
	}
	put(admin, up, "main", "create", "notes.txt", []byte(strings.Join(lines, "\n")+"\n"))
	if err := bot.EnsureFork(ctx, up); err != nil {
		t.Fatal(err)
	}
	fork := bot.Fork(up)
	task := Task{ID: "q1", Status: "in-review", Repository: up.String(), Track: "direct"}
	must(bot.call(ctx, http.MethodPost, fmt.Sprintf("/api/v1/repos/%s/branches", fork), mustJSON(map[string]string{"new_branch_name": taskBranch(task),
		"old_branch_name": "main"}), http.StatusCreated))
	put(bot.call, fork, taskBranch(task), "update", "notes.txt", text(10))
	put(bot.call, fork, taskBranch(task), "create", "blob.bin", []byte{0, 1, 2, 3, 0xff, 0xfe})
	pr, err := bot.CreatePullRequest(ctx, up.Owner, up.Name, fork.Owner+":"+taskBranch(task), "main", "Task 1", "")
	if err != nil {
		t.Fatal(err)
	}
	task.PRNumber = pr.Number
	store := newFakeStore()
	store.CreateTask(ctx, task)
	r, err := NewRunner(testRunnerConfig(), store, newFakeKube(), bot, &Completion{Store: store, Forgejo: bot}, &fakeObjectStore{}, testSupervisorModel("http://127.0.0.1:1"))
	if err != nil {
		t.Fatal(err)
	}
	head := func() string {
		t.Helper()
		h, err := bot.BranchHeadSHA(ctx, fork.Owner, fork.Name, taskBranch(task))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	set := func(h string) string {
		t.Helper()
		s, err := r.ChangeSet(ctx, task.ID, h)
		if err != nil || s == "" {
			t.Fatalf("change set at %s = %q, %v", h, s, err)
		}
		return s
	}
	gatedHead := head()
	gated := set(gatedHead)

	put(admin, up, "main", "create", "other.txt", []byte("other\n"))
	if err := bot.UpdatePullRequest(ctx, up.Owner, up.Name, pr.Number); err != nil {
		t.Fatal(err)
	}
	synced := head()
	if synced == gatedHead {
		t.Fatalf("the update from main left the head at %s", synced)
	}
	if got := set(synced); got != gated {
		t.Fatalf("change set after the update from main = %s, want the gated %s", got, gated)
	}

	put(bot.call, fork, taskBranch(task), "update", "notes.txt", text(11))
	if got := set(head()); got == gated {
		t.Fatalf("a push that moves the check past line 10 within its hunk has the gated change set %s", gated)
	}
	put(bot.call, fork, taskBranch(task), "update", "notes.txt", text(10))
	if got := set(head()); got != gated {
		t.Fatalf("the push that moves the check back = %s, want the gated %s", got, gated)
	}
	put(bot.call, fork, taskBranch(task), "update", "blob.bin", []byte{0, 1, 2, 3, 0xff, 0xfd})
	if got := set(head()); got == gated {
		t.Fatalf("a push of new bytes in blob.bin has the gated change set %s", gated)
	}
	t.Logf("gated change set %s: equal after the update from main (%s to %s), different after the moved line and after the binary bytes", gated[:19], gatedHead[:8], synced[:8])
}
