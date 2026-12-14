package forge_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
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
func jobLogForge(t *testing.T, attempt int64, logs map[string]string) (*forgetest.Forgejo, *forge.Forgejo) {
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

func TestAJobLogAnsweredWithTheWholeBodyWhenRangeIsIgnoredFailsAsTooLong(t *testing.T) {
	f, c := jobLogForge(t, 1, map[string]string{"1": "x"})
	f.Handle("GET "+jobLogPage, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(bigLog(40000) + logsSentinel))
	})
	_, err := c.JobLog(context.Background(), jobPage)
	if !errors.Is(err, forge.ErrAnswerTooLong) {
		t.Errorf("err = %v, want ErrAnswerTooLong", err)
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

// scanned runs ScanActionJobLog on job 31, attempt 1, the whole log.
func scanned(c *forge.Forgejo, limit int64) ([]string, error) {
	var lines []string
	err := c.ScanActionJobLog(context.Background(), actionsToken, "sf", "code", 31, 1, -1, limit, func(l string) { lines = append(lines, l) })
	return lines, err
}

func TestAScannedJobLogPastTheLimitPassesTheLinesBeforeItAndIsCut(t *testing.T) {
	_, c := jobLogForge(t, 1, map[string]string{"1": "abc\ndef\nghi\n"})
	lines, err := scanned(c, 9)
	if !errors.Is(err, forge.ErrLogCut) {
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
