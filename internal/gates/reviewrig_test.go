package gates_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g1Pull opens a new pull request of the card on a branch off main that adds files, and
// makes it the rig's.
func g1Pull(r *rig, files map[string]string) {
	r.t.Helper()
	r.fj.SetBranch(repoFull, "g1-branch", r.base)
	r.head = r.fj.Commit(repoFull, "g1-branch", "the change", files)
	r.pr = r.fj.AddPull(repoFull, repoFull, "g1-branch", "main", r.fj.BotUser, "the change").Number
	r.card(nil)
}

// g1Serve makes the Forgejo answer the rig's pull request with this diff and these file
// entries (JSON objects of the file list), whatever its branch holds.
func g1Serve(r *rig, diff string, files ...string) {
	pr := r.pr
	r.fj.Handle(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d.diff", repoFull, pr), func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, diff)
	})
	r.fj.Handle(fmt.Sprintf("GET /api/v1/repos/%s/pulls/%d/files", repoFull, pr), func(w http.ResponseWriter, q *http.Request) {
		page, _ := strconv.Atoi(q.URL.Query().Get("page"))
		if page > 1 {
			_, _ = io.WriteString(w, "[]")
			return
		}
		_, _ = io.WriteString(w, "["+strings.Join(files, ",")+"]")
	})
}

// g1Mod is the unified diff of a file with added lines added and removed lines removed.
func g1Mod(path string, added, removed int) string {
	return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -1,%[3]d +1,%[2]d @@\n", path, added, removed) +
		strings.Repeat("-old\n", removed) + strings.Repeat("+new\n", added)
}

// g1Lines is a file of n lines.
func g1Lines(n int) string { return strings.Repeat("line\n", n) }

// g1Policy runs the policy gate on the rig's pull request.
func g1Policy(r *rig) (factoryd.PolicyGate, error) {
	r.t.Helper()
	return run[factoryd.PolicyGate](r.t, r, factoryd.ActivityGatePolicy, r.task, r.pr, r.head, int64(0))
}

// g1Classes adds the classes the tests of group 1 classify by to the rig's tree, sets large_lines
// and gives the project the merge rule human.
func g1Classes(large int) func(*policy.Tree) { return g1Tree(large, policy.MergeHuman) }

// g1Tree is g1Classes at the merge rule rule.
func g1Tree(large int, rule string) func(*policy.Tree) {
	return func(tr *policy.Tree) {
		p := tr.Projects["repo"]
		p.MergeRule = rule
		tr.Projects["repo"] = p
		d := &tr.Document.Risk
		d.Classes = slices.Insert(d.Classes, 1, policy.RiskClass{Name: "migration", Outcome: policy.OutcomeRequiresApproval, Migration: true})
		d.Rules = append(d.Rules, policy.RiskRule{Class: "migration", Paths: []string{"internal/factoryd/migrations/*.sql"}})
		d.LargeLines = large
	}
}

// g1Gone, as the content of a path in g1Edit's head, deletes the file.
const g1Gone = "\x00gone"

// g1Edit puts base on main, opens the rig's pull request from a branch off it that holds head
// (a path set to g1Gone is deleted), and serves diff as the pull request's diff.
func g1Edit(r *rig, base, head map[string]string, diff string) {
	r.t.Helper()
	if len(base) > 0 {
		r.fj.Commit(repoFull, "main", "the base", base)
	}
	r.base = r.fj.Branch(repoFull, "main")
	r.fj.SetBranch(repoFull, "g1-branch", r.base)
	write, gone := map[string]string{}, []string{}
	for p, c := range head {
		if c == g1Gone {
			gone = append(gone, p)
		} else {
			write[p] = c
		}
	}
	r.head = r.fj.Commit(repoFull, "g1-branch", "the change", write)
	for _, p := range gone {
		_, blob, err := r.f.FileContent(r.t.Context(), "sf", "repo", "g1-branch", p)
		if err != nil {
			r.t.Fatal(err)
		}
		sha, err := r.f.CommitFiles(r.t.Context(), "sf", "repo", "g1-branch", "", forge.Attribution{}, "delete "+p, []forge.FileChange{{Path: p, Blob: blob, Delete: true}})
		if err != nil {
			r.t.Fatal(err)
		}
		r.head = sha
	}
	r.pr = r.fj.AddPull(repoFull, repoFull, "g1-branch", "main", r.fj.BotUser, "the change").Number
	r.card(nil)
	g1Serve(r, diff)
}

// g1Front puts a proxy before the rig's model gateway and rebuilds the runner over it: a call
// waits delay (or until the caller gives up), and a 402 answer carries the gateway's
// refused_budget decision header.
func g1Front(r *rig, delay time.Duration) {
	r.t.Helper()
	target, err := url.Parse(r.gateway.URL)
	if err != nil {
		r.t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.StatusCode == http.StatusPaymentRequired {
			resp.Header.Set(gateway.HeaderDecision, "refused_budget")
		}
		return nil
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body) // read in full, the server notices the caller leaving
		q.Body = io.NopCloser(bytes.NewReader(body))
		select {
		case <-time.After(delay):
			proxy.ServeHTTP(w, q)
		case <-q.Context().Done():
		}
	}))
	r.t.Cleanup(srv.Close)
	r.gateway.URL = srv.URL
	r.build()
}

// g1FourParts is four new files of 40 KiB: four parts of the default 48 KiB.
var g1FourParts = g1DiffFile("a.go", 40<<10) + g1DiffFile("b.go", 40<<10) + g1DiffFile("c.go", 40<<10) + g1DiffFile("d.go", 40<<10)
