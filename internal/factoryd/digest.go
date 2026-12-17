package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// Digester is one Small call over text under ask on a task's account,
// purpose digest: OperatorModel.Digest, the chat's digest.
type Digester interface {
	Digest(ctx context.Context, taskID, thread, ask, text string) (string, error)
	Window(ctx context.Context, taskID, alias string) (int, error)
}

// refusedSentence is a session tool's words for its call the gateway
// refused: refusalWords, and for a provider limit what the session does
// and the card's answer that ends the freeze sooner.
func refusedSentence(what string, refused *policy.Refusal) string {
	s := refusalWords(what, refused)
	if !refused.Until.IsZero() {
		s += ": go on without it, as the card resumes by itself at the reset. " +
			fmt.Sprintf("An approver ends the freeze sooner with the answer %q on the class's freeze card, or with a retry of a frozen card in the chat.",
				cases.Choices(cases.ActRetry + "/" + cases.VariantThaw)[0].Label)
	}
	return s
}

// refusalWords say a call the gateway refused: what was refused, the
// decision and its reason, and for a provider limit the reset its class
// is frozen until, as the freeze card's face prints it.
func refusalWords(what string, refused *policy.Refusal) string {
	s := fmt.Sprintf("%s was refused (%s): %s", what, refused.Decision, refused.Reason)
	if !refused.Until.IsZero() {
		s = strings.TrimSuffix(s, ".") + ". The class is frozen until " + alerts.Stamp(refused.Until)
	}
	return s
}

// FileDigestAsk is a session's digest's ask when the session gives none.
const FileDigestAsk = "Summarise this file."

// digestMargin is the share of the Small window a digest call leaves free
// for the message's framing.
const digestMargin = 50

// readSlack is the room a worker's one-sentence refusal needs beyond a
// file's own size.
const readSlack = 4 << 10

// minDigestPart is the smallest part a digest halves to after the model
// refuses one as past its window.
const minDigestPart = 1 << 10

// StepDigest is the timeline step of a session's digest: detail {"path",
// "calls"}, the small calls it took.
const StepDigest = "digest"

// DigestHandler is POST /internal/digest, the gateway's hand-over of a
// session's digest: {task_id, path, ask} answers {"text", "calls"}, the
// path and what the Small model answered over the file's text, read from
// the task's running session's workspace (POST /file), and the number of
// Small calls it took. A file the window holds is one call; a longer one is
// read in parts, each call asking the same question over the digest so far
// and the next lines, each part sized for the densest text with room for
// the digest so far and the answer. A part the model still refuses as past
// its window is halved and tried again. The parts a call's time budget
// (policy.DigestBudget) allows are counted from the file's size before a
// byte is read, then as the parts are cut before the first call and again
// after a halving, and a file that needs more is refused. The file's bytes
// go to the model, never back to the session. Every refusal is one
// sentence, and one inside a provider freeze adds what ends the freeze.
func (r *digest) DigestHandler(d Digester) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) { r.serveDigest(w, req, d, policy.DigestBudget) }
}

// serveDigest answers one digest request under the time budget its reads
// and parts share, which starts before the first read so that a call past
// it always answers the budget's refusal.
func (r *digest) serveDigest(w http.ResponseWriter, req *http.Request, d Digester, budget time.Duration) {
	var in struct {
		TaskID string `json:"task_id"`
		Path   string `json:"path"`
		Ask    string `json:"ask"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10)).Decode(&in); err != nil {
		http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
		return
	}
	if in.TaskID == "" || in.Path == "" {
		http.Error(w, "task_id and path are required", http.StatusBadRequest)
		return
	}
	outer := req.Context()
	ctx, stop := context.WithTimeout(outer, budget)
	defer stop()
	parts := 0
	overBudget := func(err error) bool {
		if ctx.Err() == nil || outer.Err() != nil {
			return false
		}
		log.Printf("digest of task %s at %s: past its budget: %v", in.TaskID, in.Path, err)
		sentence := fmt.Sprintf("digest: %s ran past its %d s before it was read: ask about a part of it, found with grep", in.Path, int(budget.Seconds()))
		if parts > 0 {
			sentence = fmt.Sprintf("digest: %s ran past its %d s: ask about a part of it, found with grep", in.Path, int(budget.Seconds()))
		}
		http.Error(w, sentence, http.StatusRequestTimeout)
		return true
	}
	t, ok, err := r.store.Task(ctx, in.TaskID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no task "+in.TaskID, http.StatusNotFound)
		return
	}
	if kernel.Final(t.Status) {
		http.Error(w, "task "+in.TaskID+" is "+t.Status, http.StatusConflict)
		return
	}
	ask := cmp.Or(in.Ask, FileDigestAsk)
	window, err := d.Window(ctx, t.ID, policy.Small)
	partTokens := window - window/digestMargin - (len(ask)+textutil.DenseTokenBytes-1)/textutil.DenseTokenBytes - 2*compactTokens
	switch {
	case overBudget(err):
		return
	case err != nil:
		log.Printf("digest of task %s at %s: small window: %v", t.ID, in.Path, err)
		http.Error(w, fmt.Sprintf("digest: the small model's window could not be read for %s: ask again shortly", in.Path), http.StatusBadGateway)
		return
	case window <= 0:
		http.Error(w, fmt.Sprintf("digest: the gateway reports no window for the small model, so %s cannot be sized: read it with grep", in.Path), http.StatusBadGateway)
		return
	case partTokens < 1:
		http.Error(w, fmt.Sprintf("digest: the small model's window of %d tokens leaves no room for your ask and its answer: shorten the ask, or read %s with grep", window, in.Path), http.StatusConflict)
		return
	}
	partBytes := partTokens * textutil.DenseTokenBytes
	refuse := func(err error) bool {
		var no *lookRefusal
		if err != nil && overBudget(err) {
			return true
		}
		if errors.As(err, &no) {
			http.Error(w, no.sentence, no.status)
			return true
		}
		if err != nil {
			log.Printf("digest of task %s at %s: %v", t.ID, in.Path, err)
			http.Error(w, fmt.Sprintf("the session's sandbox did not answer the read of %s: try again shortly", in.Path), http.StatusBadGateway)
			return true
		}
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, fileReadTimeout)
	sized, err := r.workspaceFile(rctx, t, "/size", in.Path, readSlack, "")
	cancel()
	if refuse(err) {
		return
	}
	size, err := strconv.Atoi(string(sized))
	if err != nil {
		log.Printf("digest of task %s at %s: size %q: %v", t.ID, in.Path, sized, err)
		http.Error(w, fmt.Sprintf("the session's sandbox did not answer the size of %s: try again shortly", in.Path), http.StatusBadGateway)
		return
	}
	fits := int(policy.DigestBudget / policy.DigestPartTime)
	tooMany := func(n int) bool {
		if n > fits {
			http.Error(w, fmt.Sprintf("digest: %s needs at least %d parts, at most %d fit one call: ask about a part of it, found with grep", in.Path, n, fits), http.StatusRequestEntityTooLarge)
		}
		return n > fits
	}
	if tooMany((size + partBytes - 1) / partBytes) {
		return
	}
	rctx, cancel = context.WithTimeout(ctx, fileReadTimeout)
	data, err := r.workspaceFile(rctx, t, "/file", in.Path, size+readSlack, fmt.Sprintf("digest: %s grew while it was read: ask again", in.Path))
	cancel()
	if refuse(err) {
		return
	}
	rest := string(data)
	switch {
	case rest == "":
		http.Error(w, fmt.Sprintf("%s is empty: there is nothing to digest", in.Path), http.StatusBadRequest)
		return
	case !utf8.ValidString(rest) || strings.IndexByte(rest, 0) >= 0:
		http.Error(w, fmt.Sprintf("digest: %s is not UTF-8 text: name a text file", in.Path), http.StatusUnsupportedMediaType)
		return
	}
	if parts = partsOf(rest, partBytes); tooMany(parts) {
		return
	}
	text, calls, cut := "", 0, partBytes
	for rest != "" {
		head, tail := cutPart(rest, cut)
		if calls > 0 {
			head = "The digest so far:\n" + text + "\n\nThe next lines:\n" + head
		}
		answer, err := d.Digest(ctx, t.ID, "", ask, head)
		var refused *policy.Refusal
		switch {
		case errors.As(err, &refused) && refused.Decision == gateway.RefusedContext && cut/2 >= minDigestPart:
			cut /= 2
			if tooMany(calls + partsOf(rest, cut)) {
				return
			}
			continue
		case errors.As(err, &refused) && refused.Decision == gateway.RefusedContext:
			http.Error(w, fmt.Sprintf("digest: the small model refuses even a part of %d bytes of %s as past its window: read it with grep", cut, in.Path), http.StatusConflict)
			return
		case errors.As(err, &refused):
			http.Error(w, refusedSentence("the digest of "+in.Path, refused), http.StatusConflict)
			return
		case overBudget(err):
			return
		case errors.Is(err, ErrAnsweredNothing):
			http.Error(w, fmt.Sprintf("the small model answered nothing on %s: ask again, or read the part you need", in.Path), http.StatusBadGateway)
			return
		case err != nil:
			log.Printf("digest of task %s at %s: %v", t.ID, in.Path, err)
			http.Error(w, fmt.Sprintf("the small model did not answer on %s: ask again shortly", in.Path), http.StatusBadGateway)
			return
		}
		text, rest, calls = answer, tail, calls+1
	}
	r.record(ctx, t.ID, StepDigest, map[string]any{"path": in.Path, "calls": calls})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"text": in.Path + ": " + text, "calls": calls}) // #nosec G104 -- best-effort response write
}

// partsOf is the number of parts cutPart cuts text into at max bytes each.
func partsOf(text string, max int) int {
	n := 0
	for ; text != ""; n++ {
		_, text = cutPart(text, max)
	}
	return n
}

// cutPart is the head of text of at most max bytes and the rest: cut after
// a newline when one lies in the head's second half, else at the byte
// bound, on a rune's start when the head holds one.
func cutPart(text string, max int) (string, string) {
	if len(text) <= max {
		return text, ""
	}
	cut := max
	if i := strings.LastIndexByte(text[:cut], '\n'); i >= max/2 {
		cut = i + 1
	} else {
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		if cut == 0 {
			cut = max
		}
	}
	return text[:cut], text[cut:]
}

// routes are the gateway's hand-overs of an agent's delegate, a session's
// digest on the card's account, and the read of a session's card brief.
func (r *digest) routes(op *OperatorModel) []Route {
	return []Route{
		{"POST /internal/delegations", BearerGateway, DelegationHandler(DelegationDeps{
			Store: r.store, Forgejo: r.forgejo, Workflows: r.cfg.Workflows, Timeline: r.timeline,
			Budget: func() policy.Budget { return r.cfg.Policy().Document.Budget },
			Policy: func() policy.Tree { return r.cfg.Policy().Tree }, Tries: &r.briefs})},
		{"POST /internal/digest", BearerGateway, r.DigestHandler(op)},
		{"POST /internal/brief", BearerGateway, CardBriefHandler(r.store)},
	}
}
