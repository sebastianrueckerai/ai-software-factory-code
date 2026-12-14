package intake_test

import (
	"context"
	"net/http"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// An issue factory-chat filed takes its card's author from the console's
// card_filed row. Until that row exists the issue is no card; the next
// delivery after it files the card.
func TestAChatFilingTakesItsAuthorFromTheConsolesRow(t *testing.T) {
	r := newRig(t, "issues")
	ctx := context.Background()
	n := r.fj.AddIssue(codeRepo, factoryd.ChatUser, "Bump the dep", "Bump it.", "agent").Number
	p := issuePayload("opened", n, factoryd.ChatUser, "Bump the dep", "Bump it.", "agent")
	if rr := r.post("issues", p); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body)
	}
	if c := issuesTaskCount(r); c != 0 {
		t.Fatalf("%d cards before the console's row, want none", c)
	}
	if _, err := r.pg.Record(ctx, kernel.Event{Repository: codeRepo, IssueNumber: n, Kind: factoryd.EventCardFiled,
		Actor: writer, Via: factoryd.ViaChat}); err != nil {
		t.Fatal(err)
	}
	if rr := r.post("issues", p); rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body)
	}
	got, ok, err := r.pg.TaskByIssue(ctx, codeRepo, n)
	if err != nil || !ok || got.Author != writer || !got.AuthorWriter || !got.ChatFiled || issuesTaskCount(r) != 1 {
		t.Fatalf("card %+v (%v, %v), %d cards; want one card authored by %s, a writer, filed by the chat", got, ok, err, issuesTaskCount(r), writer)
	}
}

// factory-chat, the project agent's identity, counts as a writer. Its
// answer to a card waiting on a human signals the card and keeps its
// question_answered row, and counts no intervention, because it is no
// human's answer; a human's answer counts one.
func TestTheChatBotAnswersAsAWriterAndCountsNoIntervention(t *testing.T) {
	r := newRig(t, "issues")
	ctx := context.Background()
	reader := sdkmetric.NewManualReader()
	m, err := telemetry.New(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("factoryd"))
	if err != nil {
		t.Fatal(err)
	}
	r.in.Metrics = m
	for _, c := range []struct {
		id    string
		issue int64
	}{{"t-w", 22}, {"t-h", 23}} {
		if err := r.pg.CreateTask(ctx, kernel.Task{ID: c.id, Repository: codeRepo, Status: "waiting-human", Kind: "agent", Track: "direct",
			IssueNumber: c.issue, Source: factoryd.SourceWebhook}); err != nil {
			t.Fatal(err)
		}
	}
	comment := func(issue, id int64, user, body string) {
		t.Helper()
		if rr := r.post("issue_comment", map[string]any{"action": "created", "issue": map[string]any{"number": issue},
			"comment":    map[string]any{"id": id, "user": map[string]string{"login": user}, "body": body},
			"repository": map[string]any{"full_name": codeRepo}}); rr.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rr.Code, rr.Body)
		}
	}
	comment(22, 65, factoryd.ChatUser, "Use the replica; the budget is raised.")
	ev, err := r.pg.IntakeEvents(ctx, "t-w")
	if err != nil || len(ev) != 1 || !ev[0].Trusted {
		t.Fatalf("intake events %+v (%v), want factory-chat's comment trusted", ev, err)
	}
	if s := r.wf.Signals(); len(s) != 1 || s[0].Task != "t-w" || s[0].Name != "human_comment" || s[0].Sig.Author != factoryd.ChatUser ||
		s[0].Sig.Comment != 65 || s[0].Sig.Body != "Use the replica; the budget is raised." {
		t.Fatalf("signals %+v, want factory-chat's comment 65 signalled to t-w", s)
	}
	rows, err := r.pg.TaskEventsOfKind(ctx, "t-w", factoryd.EventQuestionAnswered, 10)
	if err != nil || len(rows) != 1 || rows[0].Actor != factoryd.ChatUser || rows[0].Via != factoryd.ViaWebhook || rows[0].Detail["comment"] != float64(65) {
		t.Fatalf("question_answered rows %+v (%v), want factory-chat's of comment 65", rows, err)
	}
	if n := issuesInterventions(t, reader); n != 0 {
		t.Fatalf("interventions = %d after factory-chat's answer, want none", n)
	}
	comment(23, 66, writer, "Go ahead.")
	if n := issuesInterventions(t, reader); n != 1 {
		t.Fatalf("interventions = %d after %s's answer, want one", n, writer)
	}
}

// issuesInterventions is the total of factory.human.intervention.
func issuesInterventions(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, sm := range rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			if mt.Name != "factory.human.intervention" {
				continue
			}
			sum, ok := mt.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("factory.human.intervention is %T", mt.Data)
			}
			for _, dp := range sum.DataPoints {
				n += dp.Value
			}
		}
	}
	return n
}
