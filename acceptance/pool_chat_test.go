package acceptance

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The escalation pool's chat acceptance (the pool-chat-http card of plan
// #1399): the set_pool proposal through the real console surface (the
// offer the stream carries with the change it captured, the human's
// unchanged or corrected confirmation, and the access the confirmation
// itself re-judges) beside the top-up and the lowered pool the readout
// reads whole, and the partial failures a merged change can still leave:
// a merge Forgejo refused, a pool the loader has not activated and an
// audit row the spine refused, each answered with its typed HTTP status
// before any stream, its pull request named and the old pool alone in
// force.

// poolOffer has the member ask and the agent call set_pool with args,
// and answers the proposal whole: its token, the description it carries
// and the preview of the change it captured — nothing but the proposal
// on the stream, nothing written.
func poolOffer(t *testing.T, r *AcceptanceRig, path string, ck *http.Cookie, csrf, args string) (string, string, factoryd.PoolPreview) {
	t.Helper()
	r.Reply([]string{fetchCall(1, "set_pool", args)})
	code, body := postChat(t, r, path, ck, url.Values{"message": {"please change the pool"}, "csrf": {csrf}})
	if code != http.StatusOK {
		t.Fatalf("POST the chat = %d:\n%s", code, body)
	}
	events := afterFetch(t, eventsOf(t, body), "set_pool")
	var kinds []string
	for _, e := range events {
		k, _, _ := strings.Cut(e, " ")
		kinds = append(kinds, k)
	}
	equal(t, "the offer's events "+args, kinds, []string{"proposal", "done"})
	for _, e := range events {
		if !strings.HasPrefix(e, "proposal ") {
			continue
		}
		var p struct {
			ID          string                `json:"id"`
			Tool        string                `json:"tool"`
			Description string                `json:"description"`
			Pool        *factoryd.PoolPreview `json:"pool"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(e, "proposal ")), &p); err != nil {
			t.Fatalf("the proposal event %q: %v", e, err)
		}
		if p.Tool != "set_pool" || p.Pool == nil {
			t.Fatalf("the proposal event %q is no set_pool offer with a preview", e)
		}
		return p.ID, p.Description, *p.Pool
	}
	t.Fatalf("the stream holds no set_pool proposal:\n%v", events)
	return "", "", factoryd.PoolPreview{}
}

// poolChangedRows answers the pool_changed rows the spine holds.
func poolChangedRows(r *AcceptanceRig) []kernel.Event {
	var out []kernel.Event
	for _, e := range r.Events() {
		if e.Kind == kernel.EventPoolChanged {
			out = append(out, e)
		}
	}
	return out
}

// The human press a pool change always needs, and the access the press re-judges. A writer
// without the approvers' authority offers nothing, and another human's press refuses without
// spending the owner's token. A correction may override only the amount, and the owner's press lands.
func TestPoolConfirmationAccess(t *testing.T) {
	// the writer seated before any login: the console reads the writers
	// list once per login, so bob is a member of the repository from the
	// first read — a member without the approvers' authority
	r, _, path := NewAcceptanceRig(t, false, nil)
	r.PutInfraFile(accInfraFile, accPoolHead)
	r.AddProjectWriter("bob")
	ck, csrf := r.Login(t)
	r.SetLoadedPool(10)
	args := `{"action":"set","eur":10,"reason":"Allow two small verified follow-ups"}`

	// a writer of the repository without the approvers' authority offers
	// nothing: the streamed refusal with the typed status its row keeps
	bk, bcsrf := r.LoginAs(t, "bob")
	// set_pool is not offered to bob, so its fetch is answered with the
	// list of the rare tools and the call itself meets the approvers' refusal
	events := agentCall(t, r, path, bk, bcsrf, "set_pool", args, "Understood.")
	if wantFetch := `tool {"arguments":{"name":"set_pool"},"duration_ms":0,"name":"tool_schema","result":"There is no rare tool set_pool. The rare tools are: `; len(events) == 0 || !strings.HasPrefix(events[0], wantFetch) {
		t.Fatalf("the non-approver's fetch of set_pool = %v, want it to open with %s", events, wantFetch)
	}
	equal(t, "the non-approver's offer", events[1:], []string{
		`tool {"arguments":` + args + `,"duration_ms":0,"name":"set_pool","result":"Refused: Only the approvers of project ` + accProjectName + ` may change the escalation pool."}`,
		`text {"text":"Understood."}`, `done {}`})
	equal(t, "the non-approver's offer status", lastToolRow(t, r, "bob", "set_pool").Status, http.StatusForbidden)
	equal(t, "the writes the non-approver's offer made", poolWrites(r), 0)
	ck, csrf = r.LoginAs(t, "sebastian")

	// full autonomy still proposes: the member's press alone runs a pool
	// change
	r.SetLoadedAutonomy(policy.AutonomyAutonomous)
	r.SetLoadedMergeRule(policy.MergeAuto)
	full, _, _ := poolOffer(t, r, path, ck, csrf, args)
	equal(t, "the writes the full-autonomy offer made", poolWrites(r), 0)

	// a custom confirm list that leaves the pool off it still proposes
	r.SetLoadedAutonomy(policy.AutonomyManual)
	r.SetLoadedMergeRule(policy.MergeHuman)
	r.SetLoadedChat(&policy.ChatConfig{Confirm: []string{"give_room"}})
	held, _, _ := poolOffer(t, r, path, ck, csrf, args)
	equal(t, "the writes the custom-confirm offer made", poolWrites(r), 0)

	// full autonomy under that same custom list still only proposes: the
	// one combination that could most plausibly skip the human's press
	r.SetLoadedAutonomy(policy.AutonomyAutonomous)
	r.SetLoadedMergeRule(policy.MergeAuto)
	_, _, _ = poolOffer(t, r, path, ck, csrf, args)
	equal(t, "the writes the full-auto custom-confirm offer made", poolWrites(r), 0)

	// the wrong member's press refuses and spends nothing: the owner's
	// token survives it
	ak, acsrf := r.LoginAs(t, "anna")
	code, body := pressPoolRaw(t, r, path, ak, acsrf, held, "")
	if code != http.StatusForbidden || strings.TrimSpace(body) != "It is another human's." {
		t.Fatalf("anna's press of sebastian's proposal = %d:\n%s", code, body)
	}
	equal(t, "the writes the wrong member's press made", poolWrites(r), 0)
	ck, csrf = r.LoginAs(t, "sebastian")

	// the correction is the amount alone: an override of the actor, the
	// operation, the reason, the repository or the source baseline
	// answers 400 and leaves the proposal its owner's
	for _, correction := range []string{
		`{"correction":{"eur":12,"actor":"eve"}}`,
		`{"correction":{"eur":12,"action":"top_up"}}`,
		`{"correction":{"eur":12,"reason":"override"}}`,
		`{"correction":{"eur":12,"repository":"sf/other"}}`,
		`{"correction":{"eur":12,"source":"` + accBlob(accPoolHead) + `"}}`,
	} {
		code, body := pressPoolRaw(t, r, path, ck, csrf, held, correction)
		if code != http.StatusBadRequest || strings.TrimSpace(body) != `The correction is one JSON object {"correction":{"eur":12}} and nothing else.` {
			t.Fatalf("the overriding correction %s = %d:\n%s", correction, code, body)
		}
		equal(t, "the writes the correction "+correction+" made", poolWrites(r), 0)
	}

	// the authority is re-read at the press: a revoked approver answers
	// the real 403 before any stream, writes nothing and spends the
	// token the attempt was valid enough to take
	r.SetLoadedApprovers([]string{"anna"})
	code, body = pressPoolRaw(t, r, path, ck, csrf, full, "")
	if code != http.StatusForbidden || strings.TrimSpace(body) != "Only the approvers of project "+accProjectName+" may change the escalation pool." {
		t.Fatalf("the revoked approver's press = %d:\n%s", code, body)
	}
	equal(t, "the writes the revoked approver's press made", poolWrites(r), 0)
	code, body = pressPoolRaw(t, r, path, ck, csrf, full, "")
	if code != http.StatusNotFound {
		t.Fatalf("the revoked approver's replay = %d:\n%s", code, body)
	}
	r.SetLoadedApprovers(nil)

	// the expired proposal answers 404 whatever it held
	gone, _, _ := poolOffer(t, r, path, ck, csrf, args)
	r.ExpireProposal(gone)
	code, body = pressPoolRaw(t, r, path, ck, csrf, gone, "")
	if code != http.StatusNotFound {
		t.Fatalf("the expired proposal's press = %d:\n%s", code, body)
	}
	equal(t, "the writes the expired proposal made", poolWrites(r), 0)

	// the owner's press lands the corrected change: the actor from the
	// session alone, the captured operation, reason and source intact
	r.OnReload(func() { r.SetLoadedPool(12) })
	code, body = pressPoolRaw(t, r, path, ck, csrf, held, `{"correction":{"eur":12}}`)
	if code != http.StatusOK {
		t.Fatalf("the owner's corrected Do it = %d:\n%s", code, body)
	}
	landedPress(t, "the owner's corrected Do it", body, `{"action":"set","eur":12,"reason":"Allow two small verified follow-ups"}`,
		"The pool of "+accProjectName+" is 12.00 EUR now, was 10.00 EUR: sf/infra#101 carries the change and the policy in force holds it.")
	commits := r.InfraCommits()
	equal(t, "the commits", len(commits), 1)
	if !strings.Contains(commits[0].Message, "Requested-by: sebastian\n") {
		t.Errorf("the commit's message = %q", commits[0].Message)
	}
	equal(t, "the commit's change", []string{commits[0].Files[0].Operation, commits[0].Files[0].Content, commits[0].Files[0].SHA},
		[]string{"update", accB64(accPoolLanded), accBlob(accPoolHead)})
	rows := poolChangedRows(r)
	equal(t, "the rows", len(rows), 1)
	equal(t, "the row", []any{rows[0].Actor, rows[0].Detail}, []any{"sebastian", map[string]any{"action": "set", "from_eur": 10.0,
		"confirmed_eur": 12.0, "to_eur": 12.0, "reason": "Allow two small verified follow-ups", "pr": "sf/infra#101"}})
	equal(t, "the writes the owner's press made", poolWrites(r), 3)

	// the consumed proposal replays 404
	code, body = pressPoolRaw(t, r, path, ck, csrf, held, "")
	if code != http.StatusNotFound {
		t.Fatalf("the consumed proposal's replay = %d:\n%s", code, body)
	}
	equal(t, "the writes after the replay", poolWrites(r), 3)
}
