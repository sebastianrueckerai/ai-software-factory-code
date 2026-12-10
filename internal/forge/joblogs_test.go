package forge_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

const (
	jobPage      = "/sf/code/actions/runs/7/jobs/0"
	jobLogPage   = jobPage + "/attempt/1/logs"
	oneMiB       = 1 << 20
	logsSentinel = "2026-10-14T20:29:01Z last line\n"
)

// bigLog is n lines of 30 bytes each.
func bigLog(n int) string {
	return strings.Repeat("2026-10-14T20:28:00Z filler 1\n", n)
}

// jobLogForge is run number 7 of sf/code with its one job holding logs.
func jobLogForge(t *testing.T, attempt int64, logs map[string]string) (*forgetest.Forgejo, *factoryd.Forgejo) {
	t.Helper()
	f, c := actionsForge(t)
	f.AddRun(actionsFull, forgetest.Run{Index: 7, Status: "success"}, forgetest.Job{ID: 31, Name: "build", Status: "success", Attempt: attempt, Logs: logs})
	return f, c
}

func TestAJobLogIsItsLastMiBThroughTheBotsWebLogin(t *testing.T) {
	log := bigLog(40000) + logsSentinel
	f, c := jobLogForge(t, 1, map[string]string{"1": log})

	got, err := c.JobLog(context.Background(), jobPage)
	if err != nil {
		t.Fatal(err)
	}
	if want := log[len(log)-oneMiB:]; string(got) != want {
		t.Errorf("log = %d bytes ending %q, want the final %d bytes of the log", len(got), got[max(len(got)-40, 0):], oneMiB)
	}

	var logins, logReads []forgetest.Request
	for _, r := range f.Requests() {
		switch {
		case r.Method == http.MethodPost && r.Path == "/user/login":
			logins = append(logins, r)
		case r.Path == jobLogPage:
			logReads = append(logReads, r)
		}
	}
	if len(logins) != 1 {
		t.Fatalf("logins = %d, want 1", len(logins))
	}
	if form, _ := url.ParseQuery(string(logins[0].Body)); form.Get("user_name") != f.BotUser || form.Get("password") != f.BotPassword {
		t.Errorf("login form = %q, want the bot's name and password", logins[0].Body)
	}
	if len(logReads) != 1 || logReads[0].Header.Get("Range") != "bytes=-1048576" {
		t.Errorf("log reads = %+v, want one with Range bytes=-1048576", logReads)
	}
}

func TestAShortJobLogComesWhole(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "one\ntwo\n"})
	got, err := c.JobLog(context.Background(), jobPage)
	if err != nil || string(got) != "one\ntwo\n" {
		t.Errorf("log = %q, %v", got, err)
	}
}

func TestAJobLogIsThatOfTheJobsLatestAttempt(t *testing.T) {
	_, c := jobLogForge(t, 2, map[string]string{"1": "first try\n", "2": "second try\n"})
	got, err := c.JobLog(context.Background(), jobPage)
	if err != nil || string(got) != "second try\n" {
		t.Errorf("log = %q, %v; want the second attempt's", got, err)
	}
}

func TestAJobLogFollowsARedirectToThePublicHostBackToTheInClusterOne(t *testing.T) {
	f, c := jobLogForge(t, 1, map[string]string{"1": "via public host\n"})
	f.Handle("GET "+jobPage, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://git.example"+jobPage+"/attempt/1", http.StatusSeeOther)
	})
	got, err := c.JobLog(context.Background(), jobPage)
	if err != nil || string(got) != "via public host\n" {
		t.Errorf("log = %q, %v", got, err)
	}
}

func TestAJobLogGivesUpOnARedirectLoop(t *testing.T) {
	f, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	f.Handle("GET "+jobPage, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, jobPage, http.StatusSeeOther)
	})
	_, err := c.JobLog(context.Background(), jobPage)
	if err == nil || !strings.Contains(err.Error(), "stopped after 10 redirects") {
		t.Errorf("err = %v", err)
	}
}

func TestAJobLogOfARefusedLoginFails(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	bad := *c
	bad.BotPassword = "wrong"
	_, err := bad.JobLog(context.Background(), jobPage)
	if err == nil || !strings.Contains(err.Error(), "login refused") {
		t.Errorf("err = %v", err)
	}
}

func TestAJobLogOfARepositoryTheBotCannotSeeFails(t *testing.T) {
	f, c := newForge(t)
	f.AddRepo("sf/hidden", nil)
	f.AddRun("sf/hidden", forgetest.Run{Index: 7, Status: "success"}, forgetest.Job{Name: "build", Attempt: 1, Logs: map[string]string{"1": "secret\n"}})
	got, err := c.JobLog(context.Background(), "/sf/hidden/actions/runs/7/jobs/0")
	if err == nil || !strings.Contains(err.Error(), "status 404") || strings.Contains(string(got), "secret") {
		t.Errorf("log = %q, err = %v; want a 404 and no log", got, err)
	}
}

func TestAJobLogOfAnAttemptWithoutOneFails(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{})
	if _, err := c.JobLog(context.Background(), jobPage); err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Errorf("err = %v", err)
	}
}

func TestAJobLogAnsweredWithTheWholeBodyWhenRangeIsIgnoredFailsAsTooLong(t *testing.T) {
	f, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	f.Handle("GET "+jobLogPage, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(bigLog(40000) + logsSentinel))
	})
	_, err := c.JobLog(context.Background(), jobPage)
	if !errors.Is(err, factoryd.ErrAnswerTooLong) {
		t.Errorf("err = %v, want ErrAnswerTooLong", err)
	}
}

func TestAJobLogAnsweredWithAPlain200IsTakenWhenItFits(t *testing.T) {
	f, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	f.Handle("GET "+jobLogPage, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("short\n"))
	})
	got, err := c.JobLog(context.Background(), jobPage)
	if err != nil || string(got) != "short\n" {
		t.Errorf("log = %q, %v", got, err)
	}
}

func TestAJobLogCutOffMidBodyFails(t *testing.T) {
	f, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	f.Handle("GET "+jobLogPage, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("ten bytes!"))
	})
	if _, err := c.JobLog(context.Background(), jobPage); err == nil || !strings.Contains(err.Error(), "forgejo job log "+jobPage) {
		t.Errorf("err = %v", err)
	}
}

func TestAJobLogFailsWhereTheServerDropsAStep(t *testing.T) {
	for name, drop := range map[string]string{
		"the job page": "GET " + jobPage,
		"the log":      "GET " + jobLogPage,
	} {
		t.Run(name, func(t *testing.T) {
			f, c := jobLogForge(t, 1, map[string]string{"1": "x"})
			f.Handle(drop, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
			if _, err := c.JobLog(context.Background(), jobPage); err == nil || !strings.Contains(err.Error(), "forgejo job log "+jobPage) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

func TestAJobLogFailsWhereTheForgeIsUnreachableOrMisaddressed(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	ctx := context.Background()

	down := *c
	down.BaseURL = "http://127.0.0.1:1"
	if _, err := down.JobLog(ctx, jobPage); err == nil || !strings.Contains(err.Error(), "login") {
		t.Errorf("unreachable: %v, want a login error", err)
	}
	bad := *c
	bad.BaseURL = "http://[::1"
	if _, err := bad.JobLog(ctx, jobPage); err == nil {
		t.Error("a malformed base URL read a log")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.JobLog(cancelled, jobPage); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestAJobLogFailsWhenALaterRequestCannotBeBuilt(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	if _, err := c.JobLog(context.Background(), "/sf/code/actions/runs/7/jobs/0\n"); err == nil {
		t.Error("a target with a newline read a log")
	}
}

func TestAnActionJobLogIsTheTailOfItsAttemptOrStep(t *testing.T) {
	f, c := jobLogForge(t, 2, map[string]string{"1": "old attempt\n", "2": "0123456789abcdef", "2/3": "step three\n"})
	ctx := context.Background()

	got, err := c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 2, -1, 6)
	if err != nil || string(got) != "abcdef" {
		t.Errorf("tail of 6 = %q, %v; want abcdef", got, err)
	}
	reqs := f.Requests()
	if last := reqs[len(reqs)-1]; last.Header.Get("Range") != "bytes=-6" || last.Query.Get("step") != "" || last.Query.Get("attempt") != "2" || last.Auth != "token "+actionsToken {
		t.Errorf("request = %s, Range %q; want attempt 2, no step, Range bytes=-6", last, last.Header.Get("Range"))
	}

	got, err = c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 2, -1, 1000)
	if err != nil || string(got) != "0123456789abcdef" {
		t.Errorf("tail past the log's length = %q, %v; want the whole log", got, err)
	}
	got, err = c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 2, 3, 1000)
	if err != nil || string(got) != "step three\n" {
		t.Errorf("step 3 = %q, %v", got, err)
	}
	reqs = f.Requests()
	if q := reqs[len(reqs)-1].Query; q.Get("step") != "3" {
		t.Errorf("step sent = %q, want 3", q.Get("step"))
	}
	got, err = c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 1, -1, 1000)
	if err != nil || string(got) != "old attempt\n" {
		t.Errorf("attempt 1 = %q, %v", got, err)
	}
	step0, err := c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 2, 0, 1000)
	if err == nil {
		t.Errorf("step 0 has no log, got %q", step0)
	}
}

func TestAnActionJobLogWithoutALogOrAJobFails(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	ctx := context.Background()
	if _, err := c.ActionJobLog(ctx, actionsToken, "sf", "code", 31, 9, -1, 10); err == nil {
		t.Error("an attempt with no log read one")
	}
	if _, err := c.ActionJobLog(ctx, actionsToken, "sf", "code", 999, 1, -1, 10); err == nil {
		t.Error("an unknown job read a log")
	}
	if _, err := c.ActionJobLog(ctx, "wrong", "sf", "code", 31, 1, -1, 10); err == nil {
		t.Error("an unknown token read a log")
	}
}

// scanned runs ScanActionJobLog on job 31, attempt 1, the whole log.
func scanned(c *factoryd.Forgejo, limit int64) ([]string, error) {
	var lines []string
	err := c.ScanActionJobLog(context.Background(), actionsToken, "sf", "code", 31, 1, -1, limit, func(l string) { lines = append(lines, l) })
	return lines, err
}

func TestAScannedJobLogPassesItsLinesWithTheirNewlines(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "one\ntwo\nlast without newline"})
	lines, err := scanned(c, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if want := "one\n|two\n|last without newline"; strings.Join(lines, "|") != want {
		t.Errorf("lines = %q, want %q", lines, want)
	}
}

func TestAnEmptyJobLogPassesNoLine(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": ""})
	lines, err := scanned(c, 10)
	if err != nil || len(lines) != 0 {
		t.Errorf("lines = %q, %v; want none", lines, err)
	}
}

func TestAScannedJobLogOfExactlyTheLimitPasses(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "abc\ndef\n"})
	lines, err := scanned(c, 8)
	if err != nil || len(lines) != 2 {
		t.Errorf("lines = %q, %v; want both lines", lines, err)
	}
}

func TestAScannedJobLogPastTheLimitPassesTheLinesBeforeItAndIsCut(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "abc\ndef\nghi\n"})
	lines, err := scanned(c, 9)
	if !errors.Is(err, factoryd.ErrLogCut) {
		t.Fatalf("err = %v, want ErrLogCut", err)
	}
	if want := "abc\n|def\n"; strings.Join(lines, "|") != want {
		t.Errorf("lines = %q, want %q: the line the limit falls in is not passed", lines, want)
	}
}

func TestAScannedLongLineKeepsItsFirst8KiB(t *testing.T) {
	long := strings.Repeat("x", 20000)
	_, c := jobLogForge(t, 1, map[string]string{"1": "short\n" + long + "\nafter\n"})
	lines, err := scanned(c, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 3 || lines[0] != "short\n" || lines[1] != strings.Repeat("x", 8192) || lines[2] != "after\n" {
		t.Errorf("line lengths = %v; want short, 8192 x's, after", lineLengths(lines))
	}
}

func lineLengths(lines []string) []int {
	var n []int
	for _, l := range lines {
		n = append(n, len(l))
	}
	return n
}

func TestAScannedLongLineEndingTheLogKeepsItsFirst8KiB(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": strings.Repeat("y", 10000)})
	lines, err := scanned(c, 1<<20)
	if err != nil || len(lines) != 1 || lines[0] != strings.Repeat("y", 8192) {
		t.Errorf("line lengths = %v, %v; want one of 8192", lineLengths(lines), err)
	}
}

func TestAScannedStepIsThatStepsLog(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "whole\n", "1/2": "step two\n"})
	var lines []string
	if err := c.ScanActionJobLog(context.Background(), actionsToken, "sf", "code", 31, 1, 2, 100, func(l string) { lines = append(lines, l) }); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || lines[0] != "step two\n" {
		t.Errorf("lines = %q", lines)
	}
}

func TestAScannedJobLogCutOffMidLineDropsThatLine(t *testing.T) {
	f, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	f.Handle("GET /api/v1/repos/sf/code/actions/jobs/31/logs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("whole\npartial"))
	})
	lines, err := scanned(c, 1000)
	if err == nil || !strings.Contains(err.Error(), "forgejo GET /api/v1/repos/sf/code/actions/jobs/31/logs?attempt=1") {
		t.Errorf("err = %v", err)
	}
	if len(lines) != 1 || lines[0] != "whole\n" {
		t.Errorf("lines = %q, want only the whole line", lines)
	}
}

func TestAScannedJobLogFailsOnAnErrorStatusAndAMissingServer(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{})
	ctx := context.Background()
	err := c.ScanActionJobLog(ctx, actionsToken, "sf", "code", 31, 1, -1, 10, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "status 404") {
		t.Errorf("missing log: %v, want status 404", err)
	}
	down := *c
	down.BaseURL = "http://127.0.0.1:1"
	if err := down.ScanActionJobLog(ctx, actionsToken, "sf", "code", 31, 1, -1, 10, func(string) {}); err == nil {
		t.Error("an unreachable server was scanned")
	}
	bad := *c
	bad.BaseURL = "http://[::1"
	if err := bad.ScanActionJobLog(ctx, actionsToken, "sf", "code", 31, 1, -1, 10, func(string) {}); err == nil {
		t.Error("a malformed base URL was scanned")
	}
}

func TestAScannedJobLogUsesTheClientsOwnHTTPClientWhenSet(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "a\n"})
	used := false
	c.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used = true
		return http.DefaultTransport.RoundTrip(r)
	}), Timeout: 5 * time.Second}
	lines, err := scanned(c, 10)
	if err != nil || len(lines) != 1 || !used {
		t.Errorf("lines = %q, %v, client used = %v", lines, err, used)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
