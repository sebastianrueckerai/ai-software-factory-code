// Command loadtest drives the load test on the factory. It files 24 cards
// as issues of the loadtest project, then samples every 10 s the pods that
// are not scheduled, the FailedScheduling events, the queued cards and the
// money spent, until the queue drains or 45 minutes pass. It runs the
// checks, prints the verdict and closes the cards left open. The argument
// plan prints the cards and runs the preconditions without filing.
// FORGEJO_TOKEN is the token of a writer of the project's repository; it is
// never printed.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	repository  = "loadtest/loadtest"
	forgeAPI    = "https://git.aisoftwarefactory.world/api/v1"
	sampleEvery = 10 * time.Second
	limit       = 45 * time.Minute
	pendingOver = 60 * time.Second
	spendStop   = 0.05
	tolerance   = 30 * time.Second
	sleep       = 30 * time.Second // what the fake provider runs in a session with a shell
)

var client = &http.Client{Timeout: 30 * time.Second}

// card is one issue the run files. label is plan or agent, delay is what
// each of the card's model calls waits, refuse is the call the scripted
// server answers with a 429, 0 for none.
type card struct {
	title, label, body, line string
	delay                    time.Duration
	refuse                   int
}

const planBody = `Build the load test's file in two stages, one after the other.

The repository gains a text file named load.txt at its root. Every session of the load test appends one timestamp line to it, in the output format of the date command. No code changes.

Stage one:
1. A foundation card adds the load file with its first timestamp line.
2. A feature card appends a second timestamp line to the load file and depends on the first.
3. An integration card judges the load file on the merged result with the plan's one criterion: load.txt holds one timestamp line per merged session, in the output format of the date command, and nothing else.

Stage two:
4. A feature card appends a third timestamp line.
5. An integration card judges the load file again with the same criterion.`

const directBody = `Append one timestamp line, the output of the date command, to load.txt at the root of the repository. Keep the lines that are there. It changes no code.`

// delays is what each model call waits, for the twelve plan cards and then
// the twelve direct cards; refused numbers the plan cards whose third call
// is refused, one per delay.
var delays = []time.Duration{
	20 * time.Second, 20 * time.Second, 20 * time.Second, 20 * time.Second,
	30 * time.Second, 30 * time.Second, 30 * time.Second, 30 * time.Second,
	40 * time.Second, 40 * time.Second, 40 * time.Second, 40 * time.Second,
	15 * time.Second, 15 * time.Second, 15 * time.Second,
	20 * time.Second, 20 * time.Second, 20 * time.Second,
	25 * time.Second, 25 * time.Second, 25 * time.Second,
	30 * time.Second, 30 * time.Second, 30 * time.Second,
}

var refused = []int{3, 7, 11}

// cards is the run's 24 cards, each on the track its label names, so no
// track step runs.
func cards() []card {
	out := make([]card, 0, len(delays))
	for i, delay := range delays {
		c := card{label: "plan", title: fmt.Sprintf("Load test plan %02d", i+1), body: planBody}
		if i >= len(delays)/2 {
			c = card{label: "agent", title: fmt.Sprintf("Load test card %02d", i+1), body: directBody}
		} else if slices.Contains(refused, i+1) {
			c.refuse = 3
		}
		c.delay, c.line = delay, fmt.Sprintf("loadtest: call=%ds 429=%d", int(delay/time.Second), c.refuse)
		c.body += "\n\n" + c.line
		out = append(out, c)
	}
	return out
}

// kindOf names a task's kind of card: the plan card an issue filed, a child
// the planner filed, the plan's prover, or the direct card an issue filed.
func kindOf(source, track string) string {
	switch {
	case source == "plan":
		return "child"
	case source == "prover":
		return "prover"
	case track == "plan":
		return "plan"
	}
	return "direct"
}

// script is the sessions a card runs under the fake provider and the time
// they take: each call waits the card's delay and a session with a shell
// sleeps first. A plan card runs the map session (two calls, no shell),
// the spec session (its fields, two stages, the hand-in and the end: five
// calls), the criteria session (three) and the cards session (three rows,
// three briefs, the hand-in and the end: eight) of its first stage, then
// the turn of its second: a criteria session that adds none (two calls)
// and a cards session of two cards (six). A child's
// sessions carry no script line, so its delay is zero. The prover's session
// also waits on its run at main, which no script times: only a lower bound
// holds for it.
func script(kind string, delay time.Duration) (sessions int, want time.Duration) {
	switch kind {
	case "plan":
		return 6, 26 * delay
	case "direct":
		return 1, 2*delay + sleep
	case "child":
		return 1, sleep
	}
	return 1, 3*delay + sleep
}

func main() {
	log.SetFlags(log.Ltime | log.LUTC)
	log.SetOutput(os.Stdout)
	plan := len(os.Args) == 2 && os.Args[1] == "plan"
	if len(os.Args) > 2 || len(os.Args) == 2 && !plan {
		fmt.Println("usage: scripts/load-test.sh [plan]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := drive(ctx, plan, forge{token: os.Getenv("FORGEJO_TOKEN")}); err != nil {
		os.Exit(1)
	}
	fmt.Println("load-test: PASS")
}

func drive(ctx context.Context, plan bool, f forge) error {
	cs := cards()
	for _, c := range cs {
		fmt.Printf("%s\t%s\t%s\n", c.title, c.label, c.line)
	}
	labels, err := preconditions(f)
	if err != nil {
		fmt.Printf("load-test: STOP %v\n", err)
		return errStopped
	}
	if plan {
		fmt.Println("plan mode: nothing is filed")
		return nil
	}
	if err := f.unionMerge(); err != nil {
		return err
	}
	// the run's bound is the whole second it started in: the rows the
	// gates read carry whole seconds, and every query takes it inclusively
	r := &runState{t0: time.Now().UTC().Truncate(time.Second), seen: map[string]bool{}, delays: map[int64]time.Duration{}}
	if err := r.open(r.t0); err != nil {
		return err
	}
	defer r.out.Close()
	for _, c := range cs {
		n, err := f.file(c, labels[c.label])
		if err != nil {
			return fmt.Errorf("file %s: %w", c.title, err)
		}
		r.delays[n] = c.delay
	}
	if err := r.drive(ctx, f); err != nil {
		fmt.Printf("load-test: FAIL (%v)\n", err)
		return err
	}
	return nil
}

// errStopped is a run that ended before its checks; drive printed its line.
var errStopped = errors.New("stopped")

// forge is the project's forge, called with the writer's token.
type forge struct{ token string }

// call is one call of the forge's API, body nil for a GET; its answer is
// decoded into out.
func (f forge) call(method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, forgeAPI+path, rd) // #nosec G107 -- the forge's address is a constant
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "token "+f.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("%s %s: the forge answered %s", method, path, res.Status)
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

// logins is the users a list endpoint names.
func (f forge) logins(path string) ([]string, error) {
	var us []struct {
		Login string `json:"login"`
	}
	if err := f.call(http.MethodGet, path, nil, &us); err != nil {
		return nil, err
	}
	var logins []string
	for _, u := range us {
		logins = append(logins, u.Login)
	}
	return logins, nil
}

func (f forge) file(c card, label int64) (int64, error) {
	var issue struct {
		Number int64 `json:"number"`
	}
	err := f.call(http.MethodPost, "/repos/"+repository+"/issues", map[string]any{"title": c.title, "body": c.body, "labels": []int64{label}}, &issue)
	return issue.Number, err
}

// unionMerge puts the rule into the project's main that lets two cards
// add load.txt from one base: a union merge keeps every line, a plain
// merge conflicts on the second. One commit, when the file is not there.
func (f forge) unionMerge() error {
	path := "/repos/" + repository + "/contents/.gitattributes"
	var there struct {
		SHA string `json:"sha"`
	}
	err := f.call(http.MethodGet, path+"?ref=main", nil, &there)
	if err == nil {
		return nil
	} else if !strings.Contains(err.Error(), "the forge answered 404") {
		return fmt.Errorf("the merge rule of %s is not read: %v", repository, err)
	}
	err = f.call(http.MethodPost, path, map[string]any{
		"branch": "main", "message": "load.txt merges as a union, so two cards may add it from one base",
		"content": base64.StdEncoding.EncodeToString([]byte("load.txt merge=union\n")),
	}, nil)
	if err != nil {
		return fmt.Errorf("the merge rule is not committed to %s: %v", repository, err)
	}
	fmt.Println("load-test: the merge rule is committed")
	return nil
}

// closeIssue ends the card its issue filed: intake closes a card whose
// issue a writer closes.
func (f forge) closeIssue(issue int64) error {
	return f.call(http.MethodPatch, fmt.Sprintf("/repos/%s/issues/%d", repository, issue), map[string]string{"state": "closed"}, nil)
}

// sh runs a command and returns its output, the command's own words in the
// error when it fails.
func sh(args ...string) (string, error) {
	out, err := exec.Command(args[0], args[1:]...).Output() // #nosec G204 -- the commands are this program's own
	if err != nil {
		var exited *exec.ExitError
		if errors.As(err, &exited) {
			return "", fmt.Errorf("%s: %s", args[0], bytes.TrimSpace(exited.Stderr))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// primary is the pod of the database's primary, set by preconditions.
var primary string

// sql runs one query on the gateway database, a value or a row a line.
func sql(query string) (string, error) {
	return sh("kubectl", "-n", "platform", "exec", primary, "-c", "postgres", "--", "psql", "-U", "postgres", "-d", "gateway", "-Atc", query)
}

func sqlf(query string, args ...any) (string, error) { return sql(fmt.Sprintf(query, args...)) }

func count(query string, args ...any) (int, error) {
	out, err := sqlf(query, args...)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// preconditions ends the run with its reason when one does not hold; it
// returns the ids of the repository's labels.
func preconditions(f forge) (map[string]int64, error) {
	if nodes, err := sh("kubectl", "get", "nodes", "-o", "name"); err != nil || nodes == "" {
		return nil, fmt.Errorf("kubectl does not reach the cluster: %v", err)
	}
	if err := apiAnswers(); err != nil {
		return nil, fmt.Errorf("factoryd's API does not answer: %v", err)
	}
	var err error
	if primary, err = sh("kubectl", "-n", "platform", "get", "cluster", "sf-cluster", "-o", "jsonpath={.status.currentPrimary}"); err != nil || primary == "" {
		return nil, fmt.Errorf("the database's primary pod is not read: %v", err)
	}
	if n, err := count(`select count(*) from projects where name = 'loadtest'`); err != nil || n != 1 {
		return nil, fmt.Errorf("the loadtest project is not registered (%d rows, %v): its project file is not in the loaded configuration, or factoryd's poll has not run yet", n, err)
	}
	if f.token == "" {
		return nil, fmt.Errorf("FORGEJO_TOKEN is not set: a writer of %s files the cards", repository)
	}
	var user struct {
		Login string `json:"login"`
	}
	if err := f.call(http.MethodGet, "/user", nil, &user); err != nil {
		return nil, fmt.Errorf("the forge does not know the token's user: %v", err)
	}
	if err := writes(f, user.Login); err != nil {
		return nil, fmt.Errorf("%s is no writer of %s, which files a card (a collaborator who is also an assignee): %v", user.Login, repository, err)
	}
	// the project's own chat task is open for as long as the project lives,
	// so only a card counts as left over
	if open, err := sqlf(`select string_agg(id || ' ' || status, ', ') from tasks where repository = '%s' and kind = 'agent' and status not in ('done', 'closed', 'failed')`, repository); err != nil {
		return nil, fmt.Errorf("the open cards of %s are not read: %v", repository, err)
	} else if open != "" {
		return nil, fmt.Errorf("cards of %s are open from an earlier run: %s: close them first", repository, open)
	}
	if pods, err := sh("kubectl", "get", "pods", "-A", "-l", "app.kubernetes.io/name in (opencode-worker, ci-runner)", "-o", "jsonpath={range .items[*]}{.metadata.namespace}/{.metadata.name} {end}"); err != nil {
		return nil, fmt.Errorf("the session pods are not read: %v", err)
	} else if pods != "" {
		return nil, fmt.Errorf("the board is not quiet, session and runner pods run: %s", pods)
	}
	return f.labelIDs()
}

// writes tells whether user is among the repository's assignees and its
// collaborators, the two lists factoryd reads for a writer.
func writes(f forge, user string) error {
	assignees, err := f.logins("/repos/" + repository + "/assignees")
	if err != nil {
		return err
	}
	collaborators, err := f.logins("/repos/" + repository + "/collaborators")
	if err != nil {
		return err
	}
	if slices.Contains(assignees, user) && slices.Contains(collaborators, user) {
		return nil
	}
	return errors.New("not in both lists")
}

func (f forge) labelIDs() (map[string]int64, error) {
	var ls []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if err := f.call(http.MethodGet, "/repos/"+repository+"/labels", nil, &ls); err != nil {
		return nil, fmt.Errorf("the labels of %s are not read: %v", repository, err)
	}
	ids := map[string]int64{}
	for _, l := range ls {
		ids[l.Name] = l.ID
	}
	if ids["plan"] == 0 || ids["agent"] == 0 {
		return nil, fmt.Errorf("%s lacks the plan or the agent label, which registration ensures", repository)
	}
	return ids, nil
}

// apiAnswers forwards factoryd's service for one readyz call, on a port of
// its own.
func apiAnswers() error {
	pf := exec.Command("kubectl", "-n", "factory", "port-forward", "--address", "127.0.0.1", "svc/factoryd", "0:8080") // #nosec G204 -- the commands are this program's own
	said, err := pf.StdoutPipe()
	if err != nil {
		return err
	}
	if err := pf.Start(); err != nil {
		return err
	}
	defer func() {
		_ = pf.Process.Kill()
		_ = pf.Wait()
	}()
	ports := make(chan string, 1)
	go func() {
		for sc := bufio.NewScanner(said); sc.Scan(); {
			if _, after, ok := strings.Cut(sc.Text(), "Forwarding from 127.0.0.1:"); ok {
				if port, _, _ := strings.Cut(after, " "); port != "" {
					ports <- port
				}
			}
		}
	}()
	var port string
	select {
	case port = <-ports:
	case <-time.After(20 * time.Second):
		return errors.New("the forward did not start in 20 s")
	}
	res, err := client.Get("http://127.0.0.1:" + port + "/readyz") // #nosec G107 -- the address is this run's own forward
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("readyz answered %s", res.Status)
	}
	return nil
}

// runState is what the run gathers between its first sample and its checks.
type runState struct {
	t0       time.Time
	out      *os.File
	seen     map[string]bool
	delays   map[int64]time.Duration // by issue number
	maxPend  time.Duration
	over     int      // samples of a pod unscheduled over pendingOver
	noReason int      // samples of a queued card that shows no reason
	events   []string // the FailedScheduling events since t0
	spent    float64
}

// open makes the output directory and its samples file.
func (r *runState) open(t0 time.Time) error {
	dir := filepath.Join("load-test-out", t0.Format("20060102T150405Z"))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, "samples.log")) // #nosec G304 -- the path is made here
	if err != nil {
		return err
	}
	r.out = f
	fmt.Printf("the samples go to %s\n", f.Name())
	return nil
}

func (r *runState) note(format string, args ...any) {
	fmt.Fprintf(r.out, "%s "+format+"\n", append([]any{time.Now().UTC().Format(time.RFC3339)}, args...)...)
}

// pod is a pod of the run that is not scheduled yet.
type pod struct {
	Name string
	Age  time.Duration
}

type podList struct {
	Items []struct {
		Metadata struct {
			Name              string    `json:"name"`
			Namespace         string    `json:"namespace"`
			CreationTimestamp time.Time `json:"creationTimestamp"`
		} `json:"metadata"`
		Status struct {
			Conditions []struct {
				Type   string `json:"type"`
				Status string `json:"status"`
			} `json:"conditions"`
		} `json:"status"`
	} `json:"items"`
}

// podsOfRun tells whether a pod belongs to a run: a session pod, a CI
// runner or the runner pod of a proofs or criteria run.
func podsOfRun(name string) bool {
	return strings.HasPrefix(name, "worker-s-") || strings.HasPrefix(name, "ci-runner") || strings.HasPrefix(name, "repro-")
}

// pendingPods is list's pods of the run whose scheduler condition is not
// met, with their age at now.
func pendingPods(list podList, now time.Time) []pod {
	var out []pod
	for _, it := range list.Items {
		if !podsOfRun(it.Metadata.Name) {
			continue
		}
		scheduled := false
		for _, c := range it.Status.Conditions {
			scheduled = scheduled || c.Type == "PodScheduled" && c.Status == "True"
		}
		if !scheduled {
			out = append(out, pod{it.Metadata.Namespace + "/" + it.Metadata.Name, now.Sub(it.Metadata.CreationTimestamp)})
		}
	}
	return out
}

type eventList struct {
	Items []struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
		InvolvedObject struct {
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"involvedObject"`
		Message       string    `json:"message"`
		LastTimestamp time.Time `json:"lastTimestamp"`
		EventTime     time.Time `json:"eventTime"`
	} `json:"items"`
}

// sample writes one sample: the pods not scheduled, the new scheduling
// events, the queued cards and the money spent. A part that fails is
// noted and the others still run.
func (r *runState) sample() {
	for _, part := range []func() error{r.samplePods, r.sampleEvents, r.sampleCards} {
		if err := part(); err != nil {
			r.note("not sampled: %v", err)
		}
	}
}

func (r *runState) samplePods() error {
	raw, err := sh("kubectl", "get", "pods", "-A", "-o", "json")
	if err != nil {
		return err
	}
	var list podList
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return err
	}
	for _, p := range pendingPods(list, time.Now()) {
		r.note("pending %s age=%s", p.Name, p.Age.Round(time.Second))
		r.maxPend = max(r.maxPend, p.Age)
		if p.Age > pendingOver {
			r.over++
		}
	}
	return nil
}

func (r *runState) sampleEvents() error {
	raw, err := sh("kubectl", "get", "events", "-A", "--field-selector", "reason=FailedScheduling", "-o", "json")
	if err != nil {
		return err
	}
	var list eventList
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return err
	}
	for _, e := range list.Items {
		at := e.LastTimestamp
		if at.IsZero() {
			at = e.EventTime
		}
		if r.seen[e.Metadata.UID] || at.Before(r.t0) {
			continue
		}
		r.seen[e.Metadata.UID] = true
		r.note("failed_scheduling %s/%s: %s", e.InvolvedObject.Namespace, e.InvolvedObject.Name, e.Message)
		r.events = append(r.events, e.InvolvedObject.Namespace+"/"+e.InvolvedObject.Name)
	}
	return nil
}

func (r *runState) sampleCards() error {
	// a card the bound admitted holds its slot and starts: its status lags
	// the stamp by a moment, and the stamp cleared its reason in the same
	// write, so it is not a card that waits without one
	queued, err := sqlf(`select id, queue_reason = '' and admitted_at is null and created_at < now() - interval '30 seconds' and (resumed_at is null or resumed_at < now() - interval '30 seconds'), coalesce(queue_reason, '') from tasks where repository = '%s' and status = 'queued' order by created_at, id`, repository)
	if err != nil {
		return err
	}
	for _, line := range strings.Split(queued, "\n") {
		if id, rest, _ := strings.Cut(line, "|"); id != "" {
			late, reason, _ := strings.Cut(rest, "|")
			r.note("queued %s reason=%s", id, reason)
			if late == "t" {
				r.noReason++
			}
		}
	}
	spent, err := sqlf(`select coalesce(sum(spent_eur), 0) from tasks where repository = '%s' and created_at >= '%s'`, repository, r.t0.Format(time.RFC3339))
	if err != nil {
		return err
	}
	if r.spent, err = strconv.ParseFloat(spent, 64); err != nil {
		return fmt.Errorf("the spent sum %q: %w", spent, err)
	}
	r.note("spent %.4f EUR", r.spent)
	return nil
}

// drive samples until the queue drains or the limit passes, then runs the
// checks. The cards left open are closed on every way out.
func (r *runState) drive(ctx context.Context, f forge) error {
	defer func() {
		if err := f.closeOpen(); err != nil {
			log.Printf("close the open cards: %v", err)
		}
	}()
	for {
		r.sample()
		if r.spent > spendStop {
			return fmt.Errorf("h: %.2f EUR spent, so the model calls reach a real model", r.spent)
		}
		if drained, err := r.drained(); err != nil {
			log.Printf("read the queue: %v", err)
		} else if drained {
			break
		}
		if ctx.Err() != nil {
			return errors.New("interrupted")
		}
		if time.Since(r.t0) > limit {
			log.Printf("the time limit of %s passed", limit)
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(sampleEvery):
		}
	}
	var failing []string
	failing = verdict(failing, "a", "no pod unscheduled over a minute", r.over == 0,
		"%d samples over %s, the oldest pod %s old; %d FailedScheduling events since the start", r.over, pendingOver, r.maxPend.Round(time.Second), len(r.events))
	failing = verdict(failing, "c", "every waiting card shows a reason", r.noReason == 0, "%d samples of a queued card with no reason", r.noReason)
	t0 := r.t0.Format(time.RFC3339)
	for _, c := range []struct {
		letter, name string
		run          func() (bool, string)
	}{
		{"b", "no pod that never started", none(`select id from cases where repository = '%s' and kind = 'pod_never_started' and opened_at >= '%s'`, repository, t0)},
		{"d", "agent time matches the script", r.agentTime},
		{"e", "no pod killed by the platform", none(`select kind, record->>'rule', count(*) from pod_deaths where at >= '%s' and class = 'platform' group by 1, 2`, t0)},
		{"f", "no flag that blames an agent for a wait", none(`select facts->>'flag', count(*) from cases where repository = '%s' and kind = 'monitor_flag' and opened_at >= '%s' and facts->>'flag' in ('queued_over_bound', 'wait_over_bound', 'session_no_push') group by 1`, repository, t0)},
		{"g", "the queue drains in order and every card is done", r.order},
		{"h", "no real spend", r.spendCheck},
		{"i", "no case reaches a human", none(`select id, kind from cases where repository = '%s' and opened_at >= '%s' and status = 'at_human'`, repository, t0)},
	} {
		ok, saw := c.run()
		failing = verdict(failing, c.letter, c.name, ok, "%s", saw)
	}
	if len(failing) > 0 {
		return errors.New(strings.Join(failing, ", "))
	}
	return nil
}

// drained tells whether every filed card became a task and no card of the
// run is open any more.
func (r *runState) drained() (bool, error) {
	const run = ` from tasks where repository = '%s' and kind = 'agent' and created_at >= '%s'`
	t0 := r.t0.Format(time.RFC3339)
	filed, err := count(`select count(*)`+run+` and source = 'webhook'`, repository, t0)
	if err != nil || filed < len(r.delays) {
		return false, err
	}
	open, err := count(`select count(*)`+run+` and status not in ('done', 'closed', 'failed')`, repository, t0)
	return open == 0, err
}

// verdict prints a check's line with what it saw and keeps the letter of a
// failed one.
func verdict(failing []string, letter, name string, ok bool, format string, args ...any) []string {
	word := "PASS"
	if !ok {
		word = "FAIL"
		failing = append(failing, letter)
	}
	fmt.Printf("%s %s. %s: %s\n", word, letter, name, fmt.Sprintf(format, args...))
	return failing
}

// rows runs a query and splits each line of its answer at |.
func rows(query string, args ...any) ([][]string, error) {
	out, err := sqlf(query, args...)
	if err != nil {
		return nil, err
	}
	var rs [][]string
	for _, line := range strings.Split(out, "\n") {
		if line != "" {
			rs = append(rs, strings.Split(line, "|"))
		}
	}
	return rs, nil
}

// none is a check that passes while its query returns no row.
func none(query string, args ...any) func() (bool, string) {
	return func() (bool, string) {
		rs, err := rows(query, args...)
		if err != nil {
			return false, "not read: " + err.Error()
		}
		var lines []string
		for _, row := range rs {
			lines = append(lines, strings.Join(row, " "))
		}
		return len(rs) == 0, fmt.Sprintf("%d rows: %s", len(rs), strings.Join(lines, "; "))
	}
}

// agentTime compares each card's agent time, and the time its coding
// sessions ran by their own session_end events, with the script's time for
// its kind. Planner and prover sessions record no session_end event.
func (r *runState) agentTime() (bool, string) {
	rs, err := rows(`select t.id, t.source, t.track, coalesce(nullif(t.issue_number, 0), p.issue_number, 0),
	round(coalesce(t.agent_time_ns, 0) / 1e9::numeric, 1),
	(select count(*) from sessions s where s.task_id = t.id),
	(select coalesce(round(sum(extract(epoch from ((e.detail->>'ended')::timestamptz - (e.detail->>'started')::timestamptz))), 1), 0) from events e where e.task_id = t.id and e.kind = 'session_end' and e.detail ? 'started'),
	(select count(*) from events e where e.task_id = t.id and e.kind = 'session_end' and e.detail ? 'started')
	from tasks t left join tasks p on p.id = t.parent_task
	where t.repository = '%s' and t.kind = 'agent' and t.source in ('webhook', 'plan', 'prover') and t.created_at >= '%s'
	group by t.id, p.issue_number`, repository, r.t0.Format(time.RFC3339))
	if err != nil {
		return false, "not read: " + err.Error()
	}
	var bad []string
	for _, row := range rs {
		issue, _ := strconv.ParseInt(row[3], 10, 64)
		kind := kindOf(row[1], row[2])
		sessions, want := script(kind, r.delays[issue])
		agent, _ := strconv.ParseFloat(row[4], 64)
		wall, _ := strconv.ParseFloat(row[6], 64)
		slack := float64(tolerance*time.Duration(sessions)) / float64(time.Second)
		off := row[5] != strconv.Itoa(sessions) || math.Abs(agent-want.Seconds()) > slack
		if kind == "prover" {
			off = row[5] != strconv.Itoa(sessions) || agent < want.Seconds()
		} else if row[7] != "0" && math.Abs(wall-want.Seconds()) > slack {
			off = true
		}
		if off {
			bad = append(bad, fmt.Sprintf("%s %s: %s sessions, agent %ss, the sessions' own %ss in %s events; the script wants %d sessions and %s", row[0], kind, row[5], row[4], row[6], row[7], sessions, want))
		}
	}
	if len(bad) > 0 {
		return false, fmt.Sprintf("%d of %d cards off: %s", len(bad), len(rs), strings.Join(bad, "; "))
	}
	return true, fmt.Sprintf("%d cards within %s a session", len(rs), tolerance)
}

// order checks that every filed card became a task and ended done, and
// that among the cards that never waited a younger one was never admitted
// before an older one. A card back from a wait is admitted first by design.
func (r *runState) order() (bool, string) {
	const run = ` from tasks where repository = '%s' and kind = 'agent' and created_at >= '%s'`
	t0 := r.t0.Format(time.RFC3339)
	filed, err := count(`select count(*)`+run+` and source = 'webhook'`, repository, t0)
	if err != nil {
		return false, "not read: " + err.Error()
	}
	undone, err := rows(`select id, source, status`+run+` and status <> 'done'`, repository, t0)
	if err != nil {
		return false, "not read: " + err.Error()
	}
	late, err := count(`with run as (select id, admitted_at, created_at`+run+` and admitted_at is not null),
	waited as (select distinct task_id from events where kind = 'task_status' and detail->>'status' like 'waiting%%')
	select count(*) from run a join run b on b.admitted_at < a.admitted_at and (b.created_at, b.id) > (a.created_at, a.id)
	where a.id not in (select task_id from waited) and b.id not in (select task_id from waited)`, repository, t0)
	if err != nil {
		return false, "not read: " + err.Error()
	}
	var open []string
	for _, row := range undone {
		open = append(open, row[0]+" "+row[1]+" "+row[2])
	}
	ok := filed == len(r.delays) && len(undone) == 0 && late == 0
	return ok, fmt.Sprintf("%d of %d filed cards became tasks, %d cards not done (%s), %d admissions out of order", filed, len(r.delays), len(undone), strings.Join(open, ", "), late)
}

func (r *runState) spendCheck() (bool, string) {
	out, err := sqlf(`select coalesce(sum(spent_eur), 0) from tasks where repository = '%s' and created_at >= '%s'`, repository, r.t0.Format(time.RFC3339))
	if err != nil {
		return false, "not read: " + err.Error()
	}
	spent, err := strconv.ParseFloat(out, 64)
	if err != nil {
		return false, "not read: " + out
	}
	return spent < spendStop, fmt.Sprintf("%.4f EUR spent of the 0.05 allowed", spent)
}

// closeOpen closes the issues of the project's cards still open, so the
// next run starts clean: intake ends a card whose issue a writer closes.
func (f forge) closeOpen() error {
	rs, err := rows(`select id, issue_number from tasks where repository = '%s' and status not in ('done', 'closed', 'failed') and issue_number > 0`, repository)
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range rs {
		issue, _ := strconv.ParseInt(row[1], 10, 64)
		if err := f.closeIssue(issue); err != nil {
			errs = append(errs, fmt.Errorf("%s, issue %d: %w", row[0], issue, err))
			continue
		}
		log.Printf("closed %s, its issue %d", row[0], issue)
	}
	return errors.Join(errs...)
}
