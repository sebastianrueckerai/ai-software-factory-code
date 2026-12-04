package factoryd

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// Intake is the Forgejo webhook endpoint: every issue becomes a card on
// the track its labels ask for (an agent card, which starts its workflow
// under the work bound, or a person's card), every PR/issue comment
// or review becomes an intake event, and the events a task workflow waits
// on (merge, changes requested, issue closed, an answer) are signalled to
// it. It implements http.Handler directly; main wires it at POST
// /webhooks/forgejo.
type Intake struct {
	unknownEvents sync.Map
	Store         Store
	Forgejo       *Forgejo
	Workflows     Workflows
	BotUser       string // factory-agent: its own issues/comments never spawn tasks or events
	Secret        string // HMAC-SHA256 webhook secret, shared with Forgejo's webhook config
	// ProjectsUser is factory-projects, which closes a template update's
	// pull request as factoryd's own close: no person's reject.
	ProjectsUser string
	// Policy is the configuration in force: a new task's budget.
	Policy func() policy.Tree
	// Projects are where the heal pass looks for open issues no webhook
	// turned into a task, on every active project's repository, and for
	// the cases to reconcile, on every project's.
	Projects interface {
		Projects(ctx context.Context) ([]Project, error)
	}
	// Scrub masks credentials in the text a refusal posts on an issue; nil
	// applies the generic rules.
	Scrub *redact.Scrubber
	// MainPushed is told of every push to a repository's main.
	MainPushed func(ctx context.Context, repository string) error
	// Nudge is told of every workflow-run event with the run's
	// repository: the chain poller's Nudge.
	Nudge func(repository string)
	// Metrics counts the answers among the comments; nil counts none.
	Metrics *telemetry.Metrics
	// Timeline records the events of the cards intake creates and moves;
	// nil records none.
	Timeline *Timeline
	// Filings are the console's card_filed rows: the human an issue
	// ChatUser posted was filed for, whether the project agent wrote the
	// card's text and whether its brief filed unchecked. nil: an issue
	// ChatUser posted is no card.
	Filings interface {
		FiledFor(ctx context.Context, repository string, issue int64) (Filing, bool, error)
		MarkChatFiled(ctx context.Context, repository string, issue int64, why string) error
	}
	// CloseMerged ends a merged card closed on closer's Close in the
	// console (CloseCard): the runner's CloseMerged, its workflow having
	// ended at the merge.
	CloseMerged func(ctx context.Context, taskID, closer string) error
	// MergeReceipt records a merged card's receipt (roadmap 66): the
	// runner's RecordMergeReceiptAndComment, building the document from
	// the task's records, storing it and posting it as the pull request's
	// one receipt comment on the run that first wrote it — the first
	// write stands, and a post that fails never fails the merge. nil
	// records none.
	MergeReceipt func(ctx context.Context, taskID string, pr int64) error

	refuseMu sync.Mutex
	trustMu  sync.Mutex
	trust    map[string]time.Time // repo + user → trusted until
}

// trustTTL is how long a positive verdict is reused; a denial is checked
// again every time, so a newly granted user is heard at once.
const trustTTL = time.Minute

// trusted reports whether user may steer a task through comments and
// reviews: code write on the repository of a project (Forgejo.Writers),
// factory-gate never (its token exists to approve the merge
// gate's merges). A comment by anyone else is recorded, never signalled,
// unless it is the issue author's answer to an information request.
func (in *Intake) trusted(ctx context.Context, repository, user string) (bool, error) {
	if user == GateUser {
		return false, nil
	}
	key := repository + "\x00" + user
	in.trustMu.Lock()
	until, ok := in.trust[key]
	in.trustMu.Unlock()
	if ok && time.Now().Before(until) {
		return true, nil
	}
	p, ok, err := in.Store.ProjectByRepository(ctx, repository)
	if err != nil {
		return false, err
	}
	if !ok {
		log.Printf("intake: %s is no project's repository: %s not trusted to steer a task", repository, user)
		return false, nil
	}
	writers, err := in.Forgejo.Writers(ctx, p)
	if err != nil {
		return false, fmt.Errorf("writers of %s: %w", repository, err)
	}
	if !slices.Contains(writers, user) {
		log.Printf("intake: %s cannot write %s: not trusted to steer a task", user, repository)
		return false, nil
	}
	in.trustMu.Lock()
	if in.trust == nil {
		in.trust = map[string]time.Time{}
	}
	in.trust[key] = time.Now().Add(trustTTL)
	in.trustMu.Unlock()
	return true, nil
}

// Writes is trusted for the console: whether user writes repository's
// code, for a project of any agents.
func (in *Intake) Writes(ctx context.Context, repository, user string) (bool, error) {
	return in.trusted(ctx, repository, user)
}

func (in *Intake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	eventType := r.Header.Get("X-Forgejo-Event-Type")
	if !validWebhookSignature(in.Secret, body, r.Header.Get("X-Forgejo-Signature")) {
		log.Printf("webhook intake: rejected %s: bad signature", strconv.Quote(eventType))
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	ctx := r.Context()
	// A delivery is marked processed only after it was: a crash in between
	// makes a redelivery process it again, which every step tolerates (task
	// creation is keyed by issue, intake events by delivery id, workflow
	// starts by workflow id, and the workflow coalesces signals).
	delivery := r.Header.Get("X-Forgejo-Delivery")
	if delivery != "" {
		seen, err := in.Store.DeliverySeen(ctx, delivery)
		if err != nil {
			log.Printf("webhook intake: delivery lookup: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if seen {
			w.WriteHeader(http.StatusOK)
			return
		}
	}
	var procErr error
	switch eventType {
	case "issues", "issue_assign", "issue_label", "issue_milestone":
		procErr = in.handleIssue(ctx, body, eventType)
	case "issue_comment", "pull_request_comment":
		procErr = in.handleIssueComment(ctx, body, eventType, delivery)
	case "pull_request_review_approved", "pull_request_review_rejected", "pull_request_review_comment":
		procErr = in.handleReview(ctx, body, eventType, delivery)
	case "pull_request":
		procErr = in.handlePullRequest(ctx, body)
	case "push":
		procErr = in.handlePush(ctx, body)
	case "workflow_run_blocked", "workflow_run_cancelled", "workflow_run_failure", "workflow_run_running",
		"workflow_run_skipped", "workflow_run_success", "workflow_run_waiting":
		procErr = in.handleWorkflowRun(body)
	default:
		// accepted so Forgejo's delivery list reads all 2xx; hooks deliver
		// only subscribed events, so an unknown type is a naming mismatch
		if _, seen := in.unknownEvents.LoadOrStore(eventType, true); !seen {
			log.Printf("webhook intake: unhandled event type %s", strconv.Quote(eventType))
		}
	}
	if procErr != nil {
		log.Printf("webhook intake: %s: %v", strconv.Quote(eventType), procErr)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if delivery != "" {
		if err := in.Store.RecordDelivery(ctx, delivery); err != nil {
			log.Printf("webhook intake: record delivery: %v", err)
		}
	}
	w.WriteHeader(http.StatusOK)
}

// validWebhookSignature verifies X-Forgejo-Signature: hex(HMAC-SHA256(body,
// secret)), no "sha256=" prefix. Checked before any parsing of body.
func validWebhookSignature(secret string, body []byte, signature string) bool {
	if secret == "" || signature == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(signature), []byte(want)) == 1
}

type webhookUser struct {
	UserName string `json:"login"`
}

type webhookLabel struct {
	Name string `json:"name"`
}

type webhookRepository struct {
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
}

type webhookIssue struct {
	Index     int64          `json:"number"`
	Title     string         `json:"title"`
	Body      string         `json:"body"`
	Poster    webhookUser    `json:"user"`
	Labels    []webhookLabel `json:"labels"`
	CreatedAt time.Time      `json:"created_at"`
}

type issuesPayload struct {
	Action     string            `json:"action"`
	Issue      webhookIssue      `json:"issue"`
	Repository webhookRepository `json:"repository"`
	Sender     webhookUser       `json:"sender"`
}

type webhookComment struct {
	ID     int64       `json:"id"`
	Poster webhookUser `json:"user"`
	Body   string      `json:"body"`
}

type issueCommentPayload struct {
	Action     string            `json:"action"`
	Issue      webhookIssue      `json:"issue"`
	Comment    webhookComment    `json:"comment"`
	Repository webhookRepository `json:"repository"`
	IsPull     bool              `json:"is_pull"`
}

type prBranchInfo struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

type webhookPullRequest struct {
	Index  int64        `json:"number"`
	Head   prBranchInfo `json:"head"`
	Merged bool         `json:"merged"`
	// MergeSHA is the commit the merge made on the base, when Merged: a
	// human's merge records it here, as the queue's own merge does.
	MergeSHA string `json:"merge_commit_sha"`
}

type reviewPayload struct {
	Content string `json:"content"`
}

type pullRequestPayload struct {
	Action      string             `json:"action"`
	PullRequest webhookPullRequest `json:"pull_request"`
	Repository  webhookRepository  `json:"repository"`
	Sender      webhookUser        `json:"sender"`
	Review      *reviewPayload     `json:"review"`
}

func labelNames(labels []webhookLabel) []string {
	names := make([]string, len(labels))
	for i, l := range labels {
		names[i] = l.Name
	}
	return names
}

// priorityLabelWeight maps a label to its priority-int contribution. A
// task's priority is the highest weight among the labels actually present
// (the brief: "priority from priority/p0..p3 and severity/critical|high|
// medium|low labels, higher of the two mappings"); absent either kind of
// label, the default is 0.
var priorityLabelWeight = map[string]int{
	"priority/p0": 3, "priority/p1": 2, "priority/p2": 1, "priority/p3": 0,
	"severity/critical": 3, "severity/high": 2, "severity/medium": 1, "severity/low": 0,
}

// LabelNoise on a human-lane alert issue closes it as not a problem;
// LabelReal on an agent-lane one closed without a merge (a duplicate of a
// real alert) judges its alert real.
const (
	LabelNoise = "noise"
	LabelReal  = "real"
)

// BootLabels are the labels factoryd creates on every project's repository
// at each reconcile (boot included), before anything files
// an issue or mirrors state onto one (Forgejo drops an unknown label name
// silently, an issue template's too): the track labels, the task states, the
// label of a routine's card, and the priority and severity labels intake
// reads (colours are #RRGGBB).
var BootLabels = map[string]string{
	"agent":                "#ededed",
	"human":                "#c2e0c6",
	"bug":                  "#cf222e",
	"improvement":          "#0e8a16",
	"routine":              "#006b75",
	LabelNoise:             "#bfbfbf",
	LabelReal:              "#d93f0b",
	StateRefused:           "#e99695",
	"state/queued":         "#ededed",
	"state/waiting-deps":   "#bfd4f2",
	"state/running":        "#1f6feb",
	"state/waiting-human":  "#d4a72c",
	"state/waiting-agent":  "#c5def5",
	"state/waiting-poster": "#fbca04",
	"state/waiting-image":  "#f9d0c4",
	"state/in-review":      "#8250df",
	"state/done":           "#2da44e",
	"state/failed":         "#cf222e",
	"state/closed":         "#6e7781",
	"priority/p0":          "#b60205",
	"priority/p1":          "#d93f0b",
	"priority/p2":          "#fbca04",
	"priority/p3":          "#c5def5",
	"severity/critical":    "#b60205",
	"severity/high":        "#d93f0b",
	"severity/medium":      "#fbca04",
	"severity/low":         "#c5def5",
}

func priorityFromLabels(names []string) int {
	best := 0
	for _, n := range names {
		if w, ok := priorityLabelWeight[n]; ok && w > best {
			best = w
		}
	}
	return best
}

// IssueObjective is the objective of a card whose issue has title and
// body: the title, then the body after a blank line.
func IssueObjective(title, body string) string {
	if body == "" {
		return title
	}
	return title + "\n\n" + body
}

// ReproCommand is the issue body's first fenced code block labelled repro
// (a line "```repro", the command lines, a line "```"): the task's
// reproduction, which GateReproduction runs against the pull request head.
// "" when there is none, or it is empty or never closed.
func ReproCommand(body string) string {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) != "```repro" {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "```" {
				return strings.TrimSpace(strings.Join(lines[i+1:j], "\n"))
			}
		}
		return ""
	}
	return ""
}

// sandboxCheckoutRule is the sandbox rule every reproduction refusal
// names: the sandbox has one checkout, the command runs in place.
const sandboxCheckoutRule = "the sandbox has one checkout, the command runs in place"

// ValidateReproCommand is the static check on a reproduction command at
// filing: it returns the refusal reason, or "" when the command may run.
// GateReproduction runs the command in place in the checked-out worktree:
// one that chains cd across a mount point, or creates a git worktree under
// /tmp, exits 128 ("not a git repository") in the agent sandbox, so a
// session would only discover what this check names here. Each cd is
// counted, each cd - undoes one, and a command that does not end where it
// started (pending 0) is refused: a cd the command undoes itself
// (cd x && cmd && cd -) passes.
// The reason is the sentence between "command <reason>;"; intakeIssue
// wraps it into the filing refusal.
func ValidateReproCommand(cmd string) string {
	if cmd == "" {
		return ""
	}
	pending := 0
	for _, seg := range splitReproSegments(cmd) {
		var words []string
		for _, f := range strings.Fields(seg) {
			// a leading VAR=value assignment is env, not the command
			if _, val, ok := strings.Cut(f, "="); ok && val != "" && !strings.ContainsAny(f[:strings.Index(f, "=")], "=/") {
				continue
			}
			words = append(words, f)
		}
		if len(words) == 0 {
			continue
		}
		if strings.EqualFold(words[0], "cd") {
			if len(words) > 1 && words[1] == "-" {
				// cd - undoes one cd even when none is open: a
				// leading or doubled one moves the shell, too
				pending--
				continue
			}
			pending++
			continue
		}
		if strings.EqualFold(words[0], "git") {
			for _, w := range words[1:] {
				if strings.EqualFold(w, "worktree") {
					return "creates a git worktree: " + sandboxCheckoutRule
				}
			}
		}
	}
	if pending != 0 {
		return "runs cd out of the checked-out worktree: " + sandboxCheckoutRule
	}
	return ""
}

// reproChainOperators are the shell operators a reproduction command may
// chain segments with: &&, ;, || and newlines.
var reproChainOperators = []string{"&&", "||", ";"}

// ReproQuestion is the person's card of issue title whose reproduction
// command breaks the sandbox rule for reason: no agent card is filed on
// it, and its poster files it again with a command that keeps the rule.
// Its why names the issue, unless a face could then not show it.
func ReproQuestion(title, poster, reason string) HumanQuestion {
	why := fmt.Sprintf("The reproduction command %s wrote for \u201c%s\u201d breaks the sandbox rule, so no agent works on the issue", poster, oneLine(title))
	if whyOf(why) == "" {
		why = "The reproduction command " + poster + " wrote breaks the sandbox rule, so no agent works on the issue"
	}
	return HumanQuestion{
		Ask:      "Write the reproduction command so the sandbox can run it, then file the issue again",
		Why:      why,
		Happened: "The command " + reason + ".",
		Choices:  humanWorkChoices(false),
	}
}

// workflowPath tells whether p, a path in the repository, sits under a
// workflow directory; an absolute path is none.
func workflowPath(p string) bool {
	clean := path.Clean(p)
	top, _, _ := strings.Cut(clean, "/")
	_, ok := WorkflowDir(top)
	return ok
}

// workflowOnly tells whether every path in paths sits under a workflow
// directory; no paths is false. The worker refuses a push that changes
// one, so no session lands such a card.
func workflowOnly(paths []string) bool {
	return len(paths) > 0 && !slices.ContainsFunc(paths, func(p string) bool { return !workflowPath(p) })
}

// WorkflowQuestion is the person's card of a card whose files all sit
// under a workflow directory: the factory's push rule refuses them, so a
// human does the work its title names and its brief lists.
func WorkflowQuestion(title string) HumanQuestion {
	return HumanQuestion{
		Ask:     oneLine(title),
		Why:     "The factory's push rule keeps agents out of workflow files, so a human does this card",
		Choices: humanWorkChoices(false),
	}
}

// PlanHumanAsk is the ask of plan's work card for a human, titled title: a
// workflow files card the plan waits for, which the human may hand back
// to its planner.
func PlanHumanAsk(plan Task, title string) HumanAsk {
	q := WorkflowQuestion(title)
	q.Why = fmt.Sprintf("The factory's push rule keeps agents out of workflow files, so a human does this card, and plan #%d waits for it", plan.IssueNumber)
	q.Waits = "The plan waits for it."
	q.Check = "The factory does not check this. The card closes, and the plan goes on."
	q.Choices = choices(ActClose+"/"+variantDone, ActHandBack, KeyPark)
	return HumanAsk{Q: q, By: "factoryd", Asker: SourcePlan, Via: ViaFactoryd, Facts: map[string]any{"plan": plan.ID}}
}

// splitReproSegments cuts a reproduction command at its chain operators
// and newlines, leaving the segments between them.
func splitReproSegments(cmd string) []string {
	var segments []string
	for _, line := range strings.Split(cmd, "\n") {
		rest := line
		for {
			cut, op := -1, ""
			for _, o := range reproChainOperators {
				if i := strings.Index(rest, o); i >= 0 && (cut < 0 || i < cut) {
					cut, op = i, o
				}
			}
			if cut < 0 {
				segments = append(segments, rest)
				break
			}
			segments = append(segments, rest[:cut])
			rest = rest[cut+len(op):]
		}
	}
	return segments
}

// line "Size: <size>" naming a card size and its last line "Budget: <n>" or
// "Budget: <n> EUR" with n above 0, keys in any case; "" and 0 for none.
// The last wins: the console appends the form's size line to the member's
// text.
func askedBudget(body string) (size string, eur float64) {
	for l := range strings.Lines(body) {
		key, v, _ := strings.Cut(strings.ToLower(l), ":")
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(key) {
		case "size":
			if slices.Contains(policy.CardSizes, v) {
				size = v
			}
		case "budget":
			if n, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimSuffix(v, "eur")), 64); err == nil && n > 0 {
				eur = n
			}
		}
	}
	return size, eur
}

// askedImage is the image the issue body's last line "Image: <name>"
// names, key and name in any case, where pins, the project's in force,
// hold it; "" for default, an unpinned name or no line: the card runs on
// its project's default image. The intake reads it from a writer's issue
// only.
func askedImage(body string, pins map[string]policy.ImagePin) string {
	image := ""
	for l := range strings.Lines(body) {
		if key, v, _ := strings.Cut(l, ":"); strings.EqualFold(strings.TrimSpace(key), "image") {
			image = strings.ToLower(strings.TrimSpace(v))
		}
	}
	if _, ok := pins[image]; !ok {
		return ""
	}
	return cardImage(image)
}

// The model rungs a card starts on (roadmap 222, item 5): the ladder's
// start, or its stronger alias.
const (
	RungCheap    = "cheap"
	RungFrontier = "frontier"
)

// askedRung is the issue body's last line "Rung: <rung>, <reason>", key
// in any case; "" without one.
func askedRung(body string) (rung, reason string) {
	for l := range strings.Lines(body) {
		key, v, _ := strings.Cut(l, ":")
		if strings.ToLower(strings.TrimSpace(key)) != "rung" {
			continue
		}
		r, why, _ := strings.Cut(strings.TrimSpace(v), ",")
		if r = strings.ToLower(strings.TrimSpace(r)); r == RungCheap || r == RungFrontier {
			rung, reason = r, strings.TrimSpace(why)
		}
	}
	return rung, reason
}

// rungOf is the rung a card filed with body and size starts on: the
// body's Rung line, else frontier for a large card or one that names
// factoryd's own package, else cheap. A plan card's session runs on the
// stronger rung regardless (plan.go).
func rungOf(body, size string) string {
	if rung, _ := askedRung(body); rung != "" {
		return rung
	}
	if size == "large" || strings.Contains(body, "internal/factoryd") || slices.ContainsFunc(askedDirectories(body), func(d string) bool {
		return strings.HasPrefix(d, "internal/factoryd")
	}) {
		return RungFrontier
	}
	return RungCheap
}

// askedDirectories are the directories a writer's issue body names for its
// card's map: its last line "Directories: <dir>, <dir>", key in any case;
// none without one.
func askedDirectories(body string) []string {
	var dirs []string
	for l := range strings.Lines(body) {
		key, v, _ := strings.Cut(l, ":")
		if !strings.EqualFold(strings.TrimSpace(key), "directories") {
			continue
		}
		dirs = nil
		for d := range strings.SplitSeq(v, ",") {
			if d = strings.TrimSpace(d); d != "" {
				dirs = append(dirs, d)
			}
		}
	}
	return dirs
}

// askedShips is the issue body's line "Ships: <ruling> clauses <n>, <n>"
// (a lone "clause <n>" reads the same), key in any case, the last one
// winning: the design ruling a build card cites ("C20", a C-entry of
// the design decisions in the project's document repository) and the
// clauses of the ruling's screen after the card ships, 1-based in the
// entry's order. A ruling named with no clause numbers cites the entry
// but states none: the review gate's design scope check refuses it
// until a card names the clauses it ships. "" when the line names no
// ruling.
func askedShips(body string) (ruling string, clauses []int) {
	for l := range strings.Lines(body) {
		key, v, _ := strings.Cut(l, ":")
		if !strings.EqualFold(strings.TrimSpace(key), "ships") {
			continue
		}
		name, rest, _ := strings.Cut(strings.TrimSpace(v), " ")
		if !isRulingID(name) {
			continue
		}
		ruling = strings.ToUpper(name)
		clauses = nil
		rest = strings.TrimSpace(rest)
		for _, keyword := range []string{"clauses", "clause"} {
			if strings.HasPrefix(strings.ToLower(rest), keyword) {
				rest = strings.TrimSpace(rest[len(keyword):])
				break
			}
		}
		for _, f := range strings.Fields(strings.ReplaceAll(rest, ",", " ")) {
			if n, err := strconv.Atoi(f); err == nil && n > 0 {
				clauses = append(clauses, n)
			}
		}
		slices.Sort(clauses)
		clauses = slices.Compact(clauses)
	}
	return ruling, clauses
}

// askedCarry is the issue body's line "Carries: #<pr>" (the # optional),
// key in any case, the last one winning: the pull request whose head the
// card's clone supplies as branch pull/<n> — the sandbox holds no git
// credential, so a card that carries an existing pull request's commits
// names it here; 0 without one.
func askedCarry(body string) int64 {
	var pr int64
	for l := range strings.Lines(body) {
		key, v, _ := strings.Cut(l, ":")
		if !strings.EqualFold(strings.TrimSpace(key), "carries") {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "#")), 10, 64); err == nil && n > 0 {
			pr = n
		}
	}
	return pr
}

// askedRoadmapItem is the issue body's line "Roadmap: #<n>" (the #
// optional, key in any case, the last one winning): the docs/roadmap.md
// item the pulled card builds, which no second card of the repository
// cites; 0 without one.
func askedRoadmapItem(body string) int {
	var item int
	for l := range strings.Lines(body) {
		key, v, _ := strings.Cut(l, ":")
		if !strings.EqualFold(strings.TrimSpace(key), "roadmap") {
			continue
		}
		if n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), "#"))); err == nil && n > 0 {
			item = n
		}
	}
	return item
}

// isRulingID: a design decision's C-entry id, "C20" in any case.
func isRulingID(s string) bool {
	if len(s) < 2 || (s[0] != 'C' && s[0] != 'c') {
		return false
	}
	for _, r := range s[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// briefBody is a card's full text as its brief carries it: without the
// lines the intake reads into the card's fields (Size, Budget, Rung,
// Ships, Carries, Roadmap). Every other line stands as its author wrote
// it.
func briefBody(body string) string {
	var kept strings.Builder
	for l := range strings.Lines(body) {
		size, eur := askedBudget(l)
		rung, _ := askedRung(l)
		ruling, _ := askedShips(l)
		if size == "" && eur == 0 && rung == "" && ruling == "" && askedCarry(l) == 0 && askedRoadmapItem(l) == 0 {
			kept.WriteString(l)
		}
	}
	return strings.Trim(kept.String(), "\n")
}

// pushPayload is a push webhook's body: the ref, the repository and the
// push's commits, each with the paths it added, removed and changed.
type pushPayload struct {
	Ref        string `json:"ref"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Commits []pushCommit `json:"commits"`
}

// pushCommit is one commit of a push payload.
type pushCommit struct {
	ID       string     `json:"id"`
	Message  string     `json:"message"`
	Author   pushAuthor `json:"author"`
	Added    []string   `json:"added"`
	Removed  []string   `json:"removed"`
	Modified []string   `json:"modified"`
}

// pushAuthor is a push commit's author: the Forgejo account and the name
// git recorded.
type pushAuthor struct {
	Name     string `json:"name"`
	UserName string `json:"username"`
}

// who is the author's name: the account's login, else git's own.
func (a pushAuthor) who() string { return cmp.Or(a.UserName, a.Name) }

// handlePush hands a push to a repository's main to MainPushed, and one
// to a document repository's master to the doc_written rows of its
// outside changes.
// handleWorkflowRun nudges the chain poller to tick the run's repository.
// The poll stays the source of facts: the payload's status is not read.
func (in *Intake) handleWorkflowRun(body []byte) error {
	var p struct {
		Run struct {
			Repository webhookRepository `json:"repository"`
		} `json:"run"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("decode workflow run: %w", err)
	}
	if in.Nudge != nil && p.Run.Repository.FullName != "" {
		in.Nudge(p.Run.Repository.FullName)
	}
	return nil
}

func (in *Intake) handlePush(ctx context.Context, body []byte) error {
	var p pushPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("decode push: %w", err)
	}
	switch {
	case p.Ref == "refs/heads/main" && in.MainPushed != nil:
		return in.MainPushed(ctx, p.Repository.FullName)
	case p.Ref == "refs/heads/master":
		return in.docsWritten(ctx, p)
	}
	return nil
}

// DocRootOK is the document tools' path allow-list, the door and the
// webhook share it: docs/roadmap.md, a file under docs/plans/ or
// docs/board/, a new docs/<name>.md; no escapes.
func DocRootOK(path string) bool {
	if !strings.HasPrefix(path, "docs/") || !strings.HasSuffix(path, ".md") {
		return false
	}
	if strings.Contains(path, "..") || strings.Contains(path, "//") {
		return false
	}
	rest := strings.TrimPrefix(path, "docs/")
	return rest == "roadmap.md" || strings.HasPrefix(rest, "plans/") || strings.HasPrefix(rest, "board/") ||
		rest != "" && !strings.Contains(rest, "/")
}

// docsWritten raises the outside document changes of a push to master of
// a document repository (the 2026-10-15 plan, item 6): one doc_written
// row per changed path under the document roots, via webhook, for every
// project naming the repository as its chat's document repository, the
// commit that changed the path its actor. A commit carrying the door's
// attribution trailers is the factory's own and raised its event at the
// door, so none of its paths count.
func (in *Intake) docsWritten(ctx context.Context, p pushPayload) error {
	if in.Policy == nil || in.Timeline == nil {
		return nil
	}
	changed, order := map[string]pushCommit{}, []string(nil)
	for _, c := range p.Commits {
		if strings.Contains(c.Message, "Factory-Role:") {
			continue
		}
		for _, path := range slices.Concat(c.Added, c.Removed, c.Modified) {
			if _, seen := changed[path]; !seen {
				order = append(order, path)
			}
			changed[path] = c
		}
	}
	if len(changed) == 0 {
		return nil
	}
	tree := in.Policy()
	var projects []policy.ProjectConfig
	for _, pc := range tree.Projects {
		if tree.Document.ChatOf(pc).DocRepo == p.Repository.FullName {
			projects = append(projects, pc)
		}
	}
	for _, pc := range projects {
		for _, path := range order {
			if !DocRootOK(path) {
				continue
			}
			c := changed[path]
			in.Timeline.RecordProjectRow(ctx, Event{Repository: pc.Repository, Kind: EventDocWritten,
				Actor: c.Author.who(), Via: ViaWebhook,
				Detail: map[string]any{"path": path, "commit": c.ID}})
		}
	}
	return nil
}

// handleIssue hands an issue event to intakeIssue; a close goes to the
// task the issue is linked to.
func (in *Intake) handleIssue(ctx context.Context, body []byte, eventType string) error {
	var p issuesPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("decode %s: %w", eventType, err)
	}
	if p.Action == "closed" {
		return in.handleIssueClosed(ctx, p)
	}
	// a label event's sender vouches for an outside account's labels
	sender := ""
	if eventType == "issue_label" {
		sender = p.Sender.UserName
	}
	return in.intakeIssue(ctx, "webhook intake", p.Repository.FullName, p.Repository.DefaultBranch, p.Issue, sender)
}

// ResyncIssues takes in the open issues of every active project that no
// task is linked to yet: Forgejo never retries a failed delivery, so an issue
// filed or labelled while factoryd was down is otherwise never seen. Each
// goes through the webhook's own intake: a linked task takes the labels,
// and an unlinked issue is judged by its poster and labels (the heal pass
// knows no sender).
func (in *Intake) ResyncIssues(ctx context.Context) error {
	if in.Projects == nil {
		return nil
	}
	ps, err := in.Projects.Projects(ctx)
	if err != nil {
		return fmt.Errorf("projects: %w", err)
	}
	var errs []error
	for _, p := range ps {
		if !p.Active() {
			continue
		}
		repo := p.Repo()
		issues, err := in.Forgejo.OpenIssues(ctx, repo.Owner, repo.Name)
		if err != nil {
			errs = append(errs, fmt.Errorf("issues of %s: %w", repo, err))
			continue
		}
		for _, issue := range issues {
			if slices.Contains(labelNames(issue.Labels), StateRefused) {
				if stale, err := in.refusedStale(ctx, repo.String(), issue); err != nil || !stale {
					if err != nil {
						errs = append(errs, fmt.Errorf("issue #%d of %s: %w", issue.Index, repo, err))
					}
					continue
				}
			}
			if err := in.intakeIssue(ctx, "heal pass", repo.String(), "", issue, ""); err != nil {
				errs = append(errs, fmt.Errorf("issue #%d of %s: %w", issue.Index, repo, err))
			}
		}
	}
	return errors.Join(errs...)
}

// HealFactoryCloses finishes the closes factoryd recorded and did not
// confirm (closeIssueAsFactory failed between the record and the close):
// each unconfirmed record of an issue older than two minutes, the wait for
// Forgejo's webhook of the close, and each of a card with no issue at the
// next pass, 50 a pass. A record
// whose task is gone or has no splittable repository, or whose issue is
// closed already, is confirmed without a write. A refusal from Forgejo
// (forgejoTerminal) settles the record; any other error joins and the
// record waits for the next pass. A freeze card's close is not listed:
// its watcher finishes it in its own pass (FreezeCard.closeOwed).
func (in *Intake) HealFactoryCloses(ctx context.Context) error {
	rows, err := in.Store.UnconfirmedFactoryCloses(ctx, closeHealAge, 50)
	if err != nil {
		return err
	}
	var errs []error
	for _, row := range rows {
		heal := func() error { return healFactoryClose(ctx, in.Store, in.Forgejo, row, forgejoTerminal) }
		if row.CommentID == 0 {
			heal = func() error { return in.healIssuelessClose(ctx, row) }
		}
		if err := heal(); err != nil {
			errs = append(errs, fmt.Errorf("close of #%d of task %s: %w", row.CommentID, row.TaskID, err))
		}
	}
	return errors.Join(errs...)
}

// healIssuelessClose finishes the close row records of a card that had no
// issue (comment_id 0): a human card ends on it, and one whose face filed
// its issue since has that issue closed. A record whose task is gone is
// confirmed. No freeze card's row comes here: the heal's read lists none.
func (in *Intake) healIssuelessClose(ctx context.Context, row IntakeEvent) error {
	t, ok, err := in.Store.Task(ctx, row.TaskID)
	if err != nil {
		return err
	}
	switch {
	case !ok:
	case t.Kind == "human" && t.IssueNumber != 0:
		err = closeIssueAsFactory(ctx, in.Store, in.Forgejo, t, row.Body)
	case t.Kind == "human":
		err = in.finishHumanTask(ctx, t, "done", "", in.BotUser, nil)
	}
	if err != nil {
		return err
	}
	return in.Store.ConfirmFactoryClose(ctx, row.TaskID, 0)
}

// closeHealAge is how long a recorded close stays unconfirmed before a
// pass finishes it: the call that recorded it is over by then.
const closeHealAge = 2 * time.Minute

// healFactoryClose finishes the close row records: it closes the issue
// where Forgejo reads it open, with the recorded comment
// (closeIssueAsFactory), and confirms the record. A Forgejo answer that
// settles is logged and the record confirmed, as no call changes it; any
// other error is returned and the record stays for the next pass.
func healFactoryClose(ctx context.Context, store interface {
	taskReader
	InsertIntakeEvent(context.Context, IntakeEvent) (int64, error)
	IntakeEvents(context.Context, string) ([]IntakeEvent, error)
	ConfirmFactoryClose(context.Context, string, int64) error
}, forgejo *Forgejo, row IntakeEvent, settles func(error) bool) error {
	t, ok, err := store.Task(ctx, row.TaskID)
	if err != nil {
		return err
	}
	if !ok {
		return store.ConfirmFactoryClose(ctx, row.TaskID, row.CommentID)
	}
	t.IssueNumber = row.CommentID
	repo, err := SplitRepo(t.Repository)
	if err != nil {
		log.Printf("heal pass: task %s: issue #%d closes nowhere, the close is settled: %s", t.ID, row.CommentID, maskedErr(err))
		return store.ConfirmFactoryClose(ctx, t.ID, row.CommentID)
	}
	closed, err := forgejo.IssueClosed(ctx, repo.Owner, repo.Name, row.CommentID)
	if err == nil && !closed {
		err = closeIssueAsFactory(ctx, store, forgejo, t, row.Body)
	}
	if err != nil && settles(err) {
		log.Printf("heal pass: task %s: Forgejo refuses to close issue #%d, the close is settled: %s", t.ID, row.CommentID, maskedErr(err))
		return store.ConfirmFactoryClose(ctx, t.ID, row.CommentID)
	}
	if err != nil {
		return err
	}
	if closed {
		return store.ConfirmFactoryClose(ctx, t.ID, row.CommentID)
	}
	return nil
}

// outsiderLabels are the labels intake reads off an outside account's new
// issue: Forgejo 15 applies whatever labels its new-issue form posts, from
// anyone, so the writers' track and priority labels (agent, plan, human,
// priority/*, severity/*) count only from a writer; bug and improvement
// are the templates' own.
func outsiderLabels(names []string) []string {
	var out []string
	for _, n := range names {
		if _, weighted := priorityLabelWeight[n]; n != LabelAgent && n != LabelPlan && n != LabelHuman && !weighted {
			out = append(out, n)
		}
	}
	return out
}

// intakeIssue turns an issue of repo into a card on the track its labels
// ask for (IssueTrack; every issue of a project on agents none is a
// person's card), queued and started under the work bound, idempotent per
// (repository, issue number): a redelivery, a later label event or a heal
// pass finds the task already linked. An issue whose labels file no card
// stays an interest until a label event or a heal pass reads a track on
// it. An issue the bot filed with no task linked is ignored.
// defaultBranch is the repository's when the caller knows it (a webhook
// payload), else read. via names the path in the log.
func (in *Intake) intakeIssue(ctx context.Context, via, repo, defaultBranch string, issue webhookIssue, sender string) error {
	p, ok, err := in.Store.ProjectByRepository(ctx, repo)
	if err != nil {
		return fmt.Errorf("project of %s: %w", repo, err)
	}
	if !ok || !p.Active() {
		if issue.Poster.UserName != in.BotUser {
			log.Printf("%s: issue #%d on %s: no active project has this repository: ignored", via, issue.Index, repo)
		}
		return nil
	}
	names := labelNames(issue.Labels)
	if t, ok, err := in.Store.TaskByIssue(ctx, repo, issue.Index); err != nil {
		return fmt.Errorf("task by issue: %w", err)
	} else if ok {
		return in.labelled(ctx, t)
	}
	if issue.Poster.UserName == in.BotUser {
		return nil // the bot's own issues never spawn a second task
	}

	poster := issue.Poster.UserName
	why, summary, text := ParseIssueText(issue.Body)
	// the console's row names the human a chat filing is for, who authors
	// the card, and whether the project agent wrote its text, whoever
	// posted it: its filing door checked such a brief as the agent's work
	var filing Filing
	var filed bool
	if in.Filings != nil {
		if filing, filed, err = in.Filings.FiledFor(ctx, repo, issue.Index); err != nil {
			return fmt.Errorf("the filing of #%d: %w", issue.Index, err)
		}
	}
	if poster == ChatUser {
		if !filed {
			log.Printf("%s: issue #%d on %s: %s posted it and the console recorded no filing of it (yet): no card", via, issue.Index, repo, ChatUser)
			return nil
		}
		poster = filing.By
	}
	chat := filed && filing.Chat
	writer, err := in.trusted(ctx, repo, poster)
	if err != nil {
		return err
	}
	// a writer's label event vouches for the labels the issue carries; the
	// bot's own (its strip of an outside account's labels) vouches for none
	kept := outsiderLabels(names)
	parts, err := SplitRepo(repo)
	if err != nil {
		return err
	}
	if sender == "" && !writer && len(kept) != len(names) {
		// a heal pass has no label event: the issue's timeline names who
		// added the writer labels it carries
		asking := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(kept, n) })
		if sender, err = in.Forgejo.LabelAdder(ctx, parts.Owner, parts.Name, issue.Index, asking, in.BotUser); err != nil {
			return fmt.Errorf("who labelled #%d: %w", issue.Index, err)
		}
	}
	vouched := false
	if sender != "" && sender != poster && sender != in.BotUser && !writer {
		if vouched, err = in.trusted(ctx, repo, sender); err != nil {
			return err
		}
	}
	if !writer && !vouched && len(kept) != len(names) && p.Agents == policy.AgentsCoder {
		// off the issue too, so no later writer's event reads them
		names = kept
		if err := in.Forgejo.ReplaceIssueLabels(ctx, parts.Owner, parts.Name, issue.Index, kept); err != nil {
			log.Printf("%s: issue #%d on %s: drop an outside account's writer labels: %v", via, issue.Index, repo, err)
		}
	}
	size, eur := askedBudget(text)
	rung := rungOf(text, size)
	shipsRuling, shipsClauses := askedShips(text)
	task := Task{
		ID:             NewTaskID(),
		Priority:       priorityFromLabels(names),
		RiskClass:      "standard",
		BudgetEUR:      policy.CardBudget(in.Policy().Document.Budget, p.Budget, size, rung == RungFrontier, eur),
		Size:           size,
		Rung:           rung,
		ShipsRuling:    shipsRuling,
		ShipsClauses:   shipsClauses,
		CarryPR:        askedCarry(text),
		Objective:      IssueObjective(issue.Title, text),
		Why:            why,
		Summary:        summary,
		BriefUnchecked: chat && filing.Unchecked,
		ChatFiled:      chat,
		Repository:     repo,
		Kind:           "agent",
		IssueNumber:    issue.Index,
		Source:         SourceWebhook,
		CreatedAt:      issue.CreatedAt,
		Author:         poster,
		AuthorWriter:   writer,
		ReproCommand:   ReproCommand(text),
	}
	if writer {
		task.Image = askedImage(text, p.Images)
		task.RoadmapItem = askedRoadmapItem(text)
	}
	track := IssueTrack(names, p.Tracks)
	if p.Agents == policy.AgentsNone {
		track = LabelHuman
	}
	if track == "" {
		return nil // an interest, no commitment: a writer's track label files it
	}
	ask := IssueQuestion(issue.Title, text, poster, p.Agents != policy.AgentsNone)
	if reason := ValidateReproCommand(task.ReproCommand); track != LabelHuman && reason != "" {
		// the sandbox rule is known at filing: no session discovers it
		// under GateReproduction, the poster fixes the issue
		ask, track = ReproQuestion(issue.Title, poster, reason), LabelHuman
	}
	if track != LabelHuman && workflowOnly(askedDirectories(text)) {
		ask, track = WorkflowQuestion(issue.Title), LabelHuman
	}
	if track == LabelHuman {
		// no runner ever claims a person's card: closing its issue finishes
		// it, and CreateHumanCard gives it its status
		task.Kind, task.ReproCommand = "human", ""
	} else {
		class, ok := trackClass(p, track)
		if !ok {
			return errNoTrack(p)
		}
		sha, err := in.baseSHA(ctx, repo, defaultBranch)
		if err != nil {
			return err
		}
		task.Track, task.Process, task.Status, task.RequiredCapabilities, task.SHA = track, p.Process, "queued", []string{class}, sha
	}
	if !chat {
		// a human's issue keeps its words: the door marks what fails
		b := HumanIssueBrief(issue.Title, text)
		b.Why, b.Summary = cmp.Or(why, b.Why), summary
		docs, err := docsOf(in.Policy(), repo)
		if err != nil {
			return err
		}
		if task.BriefUnchecked, err = pass(b, BriefHumanIssue, &botRefs{ctx: ctx, f: in.Forgejo, repo: parts, docs: docs}, BriefTries); err != nil {
			return err
		}
		task.Why = b.Why
	}
	var created error
	if task.Kind == "human" {
		var filed Task
		filed, _, created = in.Store.CreateHumanCard(ctx, task, HumanAsk{Q: ask, By: "factoryd", Asker: SourceWebhook, Via: ViaFactoryd})
		task.Status = filed.Status
	} else {
		created = in.Store.CreateTask(ctx, task)
	}
	if err := created; err != nil {
		var refusal *Refusal
		if errors.As(err, &refusal) && refusal.Kind == RefusalRoadmap {
			return in.refused(ctx, via, parts, issue, refusal)
		}
		if errors.As(err, &refusal) {
			// a delivery that raced this one made the issue's card
			if t, ok, err := in.Store.TaskByIssue(ctx, repo, issue.Index); err == nil && ok {
				return in.labelled(ctx, t)
			}
		}
		return fmt.Errorf("create task: %w", err)
	}
	if !chat && in.Filings != nil {
		if err := in.Filings.MarkChatFiled(ctx, repo, issue.Index, why); err != nil {
			log.Printf("%s: issue #%d on %s: mark the chat filing: %v", via, issue.Index, repo, err)
		}
	}
	log.Printf("%s: issue #%d on %s by %s: %s task %s", via, issue.Index, repo, poster, track, task.ID)
	in.Timeline.recordEvent(ctx, task.ID, EventCardCreated, map[string]any{"by": poster, "issue": issue.Index, "track": track, "budget_eur": task.BudgetEUR})
	mirrorTaskState(ctx, in.Forgejo, task, task.Status)
	if task.Status == "queued" {
		return in.Workflows.Start(ctx, task.ID)
	}
	return nil
}

// labelled acts on a label event, or a heal pass's read, of the issue of
// card t: a queued card's workflow start that failed is retried. A card's
// track is set at its filing, so no label moves it.
func (in *Intake) labelled(ctx context.Context, t Task) error {
	if t.Kind != "agent" || t.Status != "queued" {
		return nil
	}
	if moved, err := in.humanLaneWithoutAgents(ctx, t); err != nil || moved {
		return err
	}
	return in.Workflows.Start(ctx, t.ID)
}

// humanLaneWithoutAgents moves queued agent task t to the human lane when
// its project no longer lets agents work (agents none): nothing restarts
// it, and its issue's title is the ask. moved reports whether it did.
func (in *Intake) humanLaneWithoutAgents(ctx context.Context, t Task) (moved bool, err error) {
	p, ok, err := in.Store.ProjectByRepository(ctx, t.Repository)
	if err != nil || !ok || p.Agents != policy.AgentsNone {
		return false, err
	}
	poster := cmp.Or(t.Author, in.BotUser)
	title, body, _ := strings.Cut(t.Objective, "\n\n")
	q := MovedQuestion(title, body, poster)
	t.Kind = "human"
	if t, moved, err = in.Store.CreateHumanCard(ctx, t, HumanAsk{Q: q, By: "factoryd", Asker: t.Source, Via: ViaFactoryd}); err != nil || !moved {
		return moved, err
	}
	log.Printf("intake: task %s: project %s is on agents none: queued task moved to the human lane", t.ID, p.Name)
	mirrorTaskState(ctx, in.Forgejo, t, t.Status)
	return true, nil
}

func (in *Intake) baseSHA(ctx context.Context, repo, defaultBranch string) (string, error) {
	parts, err := SplitRepo(repo)
	if err != nil {
		return "", err
	}
	sha, err := in.Forgejo.DefaultBranchHeadSHA(ctx, parts.Owner, parts.Name, defaultBranch)
	if err != nil {
		return "", fmt.Errorf("base sha: %w", err)
	}
	return sha, nil
}

// The sources of a card filed from outside: SourceWebhook an issue
// labelled in Forgejo, by a human or the chat, SourceAPI the intake API's
// POST /tasks.
const (
	SourceWebhook = "webhook"
	SourceAPI     = "api"
)

// The sources of a pull request factoryd opened outside any card's
// workflow (roadmap 187): each becomes a card of its own through
// FileFactoryPRTask, so the chat, the board and the merge rule cover it.
const (
	// SourceGitHubSync is a Sync from GitHub pull request (Registrar.GitHubSync).
	SourceGitHubSync = "github-sync"
	// SourceSchemaCopy is a schema copy pull request (SchemaCopies).
	SourceSchemaCopy = "schema-copy"
	// SourceTemplateUpdate is a template update pull request (TemplateUpdates).
	SourceTemplateUpdate = "template-update"
	// SourceFollow is the pull request of a move of the follow routine, in a
	// lane a human merges.
	SourceFollow = "follow"
	// SourceFollowFailed is the human card of a move of the follow routine
	// that failed: the part, what failed and whether the return held.
	SourceFollowFailed = "follow-failed"
)

// factoryPRSourceList are the sources of the card of a pull request
// factoryd opened itself: no session works on it, so like a roll it runs
// the direct track's class outside the work bound (unboundSources).
var factoryPRSourceList = []string{SourceGitHubSync, SourceSchemaCopy, SourceTemplateUpdate, SourceRevert, SourceFollow, SourceBump}

// factoryPRSources reports whether source is one of factoryPRSourceList.
func factoryPRSources(source string) bool { return slices.Contains(factoryPRSourceList, source) }

// mechanicalSource: factoryd wrote the whole change (a roll, a revert, a
// template update, a schema copy), so the merge gate ignores class and
// review. A GitHub sync brings code committed on GitHub and is no such
// source.
func mechanicalSource(source string) bool {
	return source == SourceRoll || source == SourceRevert || source == SourceSchemaCopy || source == SourceTemplateUpdate
}

// FileTask files task t of brief b the way the API, the alert intake, the
// roller and the configuration loader do (task 42): the issue on repo
// first, as the bot, labelled labels and its state, then the task row
// linked to it.
// An agent task's goes through FileAgentTask; a human card is filed with
// its ask by FileHumanCard alone. No row exists without its issue, and no
// issue stands open without its row: a row the store refuses closes the
// issue filed for it, best effort.
func FileTask(ctx context.Context, store interface {
	CreateTask(ctx context.Context, t Task) error
}, forgejo *Forgejo, repo Repo, b BriefText, labels []string, t Task) (Task, IssueRef, error) {
	if t.Kind == "human" {
		return Task{}, IssueRef{}, fmt.Errorf("task %s is a human card: FileHumanCard files it with its ask", t.ID)
	}
	return fileOnIssue(ctx, forgejo, repo, b, labels, t, 0, func(t Task) (Task, error) { return t, store.CreateTask(ctx, t) })
}

// FileHumanCard is FileTask for human card t: it has no workflow, and its
// row lands with ask's row, in one transaction. A card that waits for its
// case's face (HumanCardStatus) is filed with no issue, ask carrying the
// labels its face files the issue with. One that asks at once gets its
// issue now: the bot's open issue of b's title that no task row holds is
// taken on instead of a new one, for a filing whose row the store refused
// left it open on purpose, so the retry, which has a new task id, finds it.
// A card of t's id that stands already refuses the filing by name, and the
// issue filed or taken on for it is closed with a comment naming that card.
// The card takes the ask's moments its objective names.
func FileHumanCard(ctx context.Context, store humanCardStore, forgejo *Forgejo, repo Repo, b BriefText, labels []string, t Task, ask HumanAsk) (Task, IssueRef, error) {
	t.Kind, t.Status = "human", HumanCardStatus(t.Source)
	for _, m := range ask.Q.Moments {
		t.Moments.Say(m.At, m.Layout)
	}
	if t.Status == "waiting-agent" {
		if err := admitFiling(ctx, forgejo, repo, &t, b); err != nil {
			return Task{}, IssueRef{}, err
		}
		t.Repository, ask.Labels = repo.String(), labels
		got, created, err := store.CreateHumanCard(ctx, t, ask)
		if err == nil && !created {
			err = fmt.Errorf("card %s stands already (%s), so this second filing of it is refused: its case asks", cardName(got), got.Status)
		}
		return got, IssueRef{}, err
	}
	reuse, err := strandedIssue(ctx, store, forgejo, repo, b.Title)
	if err != nil {
		return Task{}, IssueRef{}, err
	}
	return fileOnIssue(ctx, forgejo, repo, b, labels, t, reuse, func(t Task) (Task, error) {
		got, created, err := store.CreateHumanCard(ctx, t, ask)
		if err != nil || created {
			return got, err
		}
		return Task{}, cardStands(ctx, forgejo, repo, got, t.IssueNumber)
	})
}

// strandedIssue is the number of the bot's open issue of title on repo
// that no task row holds, 0 for none. An issue a task holds is that
// card's, such as an earlier routine run's still open.
func strandedIssue(ctx context.Context, store humanCardStore, forgejo *Forgejo, repo Repo, title string) (int64, error) {
	open, more, err := forgejo.SearchOpenIssues(ctx, repo.Owner, repo.Name, title)
	if err != nil {
		return 0, fmt.Errorf("search %s's open issues for a stranded one titled %q: %w; the card is not filed, so file it again", repo, title, err)
	}
	var number int64
	for _, is := range open {
		if is.Title != title || is.Poster.UserName != forgejo.BotUser {
			continue
		}
		if _, held, err := store.TaskByIssue(ctx, repo.String(), is.Index); err != nil {
			return 0, err
		} else if !held {
			number = is.Index
		}
	}
	if number == 0 && more {
		log.Printf("the search of %s for %q read %d issues in its first %d pages without the exact title; a new issue is filed", repo, title, len(open), searchPages)
	}
	return number, nil
}

// cardStands refuses a second filing of human card got, which stands, on
// issue: when issue is not the card's own, it says so there in words and
// closes it, the card keeping its issue; an issue the card holds is left
// as it is.
func cardStands(ctx context.Context, forgejo *Forgejo, repo Repo, got Task, issue int64) error {
	if got.IssueNumber == issue {
		return fmt.Errorf("card %s stands already (#%d, %s), so this second filing of it is refused: the card's ask is on #%d",
			got.ID, got.IssueNumber, got.Status, got.IssueNumber)
	}
	why := fmt.Sprintf("card %s stands already (#%d, %s), so this second filing of it is refused and its issue #%d closed: the card's ask is on #%d",
		got.ID, got.IssueNumber, got.Status, issue, got.IssueNumber)
	said := fmt.Sprintf("This card stands already as #%d, so this second filing of it is refused and this issue is closed. The card's ask is on #%d.", got.IssueNumber, got.IssueNumber)
	if _, err := forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, issue, said); err != nil {
		log.Printf("task %s: comment on the duplicate issue #%d of %s: %v", got.ID, issue, repo, err)
	}
	if err := forgejo.CloseIssue(ctx, repo.Owner, repo.Name, issue); err != nil {
		log.Printf("task %s: issue #%d of %s stands without its card: close it: %v", got.ID, issue, repo, err)
	}
	return errors.New(why)
}

// fileOnIssue files t's issue on repo as the bot, labelled labels and t's
// state, then stores t's row linked to it through store; reuse, when set,
// is an open issue taken on instead. Brief b, the issue's title and body
// with the card's why line and summary, passes the filing door first, on
// the writer's try ctx carries, and the issue mirrors it (IssueText); a
// card filed without an objective takes the brief's title and text. A
// row store refuses closes the issue
// filed for it, best effort, unless t is a human card: its issue stays open
// for the retry to take on, and a human closes what no retry takes.
func fileOnIssue(ctx context.Context, forgejo *Forgejo, repo Repo, b BriefText, labels []string, t Task, reuse int64, store func(Task) (Task, error)) (Task, IssueRef, error) {
	if err := admitFiling(ctx, forgejo, repo, &t, b); err != nil {
		return Task{}, IssueRef{}, err
	}
	ref := IssueRef{Number: reuse}
	if reuse == 0 {
		var err error
		if ref, err = forgejo.CreateIssue(ctx, repo.Owner, repo.Name, b.Title, IssueText(b)); err != nil {
			return Task{}, IssueRef{}, fmt.Errorf("create issue: %w", err)
		}
	}
	if err := forgejo.ReplaceIssueLabels(ctx, repo.Owner, repo.Name, ref.Number, append(slices.Clone(labels), "state/"+t.Status)); err != nil {
		log.Printf("task %s: label issue %d: %v", t.ID, ref.Number, err)
	}
	t.Repository, t.IssueNumber = repo.String(), ref.Number
	got, err := store(t)
	if err != nil {
		if t.Kind != "human" {
			if cerr := forgejo.CloseIssue(ctx, repo.Owner, repo.Name, ref.Number); cerr != nil {
				log.Printf("task %s: issue #%d of %s stands without its card: close it: %v", t.ID, ref.Number, repo, cerr)
			}
		}
		return Task{}, IssueRef{}, err
	}
	return got, ref, nil
}

// admitFiling passes brief b of card t on repo through the filing door, on
// the writer's try ctx carries; a card filed without an objective takes
// the brief's title and text. The card keeps the moments its objective
// names.
func admitFiling(ctx context.Context, forgejo *Forgejo, repo Repo, t *Task, b BriefText) error {
	try, writer := writerTry(ctx)
	var refs RefResolver
	if writer {
		docs, _ := ctx.Value(briefDocsKey{}).(Repo)
		refs = &botRefs{ctx: ctx, f: forgejo, repo: repo, docs: docs}
	}
	if err := admit(t, b, refs, try); err != nil {
		return err
	}
	t.Objective = cmp.Or(t.Objective, IssueObjective(b.Title, b.Body))
	t.Moments = t.Moments.In(t.Objective)
	return nil
}

// FileAgentTask files agent task t on project p's repository through
// FileTask, queued on the direct track by fileEntry, and starts it under
// the work bound (a failed start is logged and healed by the next
// HealPass). tl records the card's events.
func FileAgentTask(ctx context.Context, store interface {
	CreateTask(ctx context.Context, t Task) error
}, forgejo *Forgejo, workflows Workflows, tl *Timeline, p Project, b BriefText, labels []string, t Task) (Task, IssueRef, error) {
	t, err := fileEntry(p, t)
	if err != nil {
		return Task{}, IssueRef{}, err
	}
	t, ref, err := FileTask(ctx, store, forgejo, p.Repo(), b, labels, t)
	if err != nil {
		return Task{}, IssueRef{}, err
	}
	if !t.Unbound() {
		tl.recordEvent(ctx, t.ID, EventCardCreated, map[string]any{"by": cmp.Or(t.Author, forgejo.BotUser), "issue": ref.Number, "track": t.Track, "budget_eur": t.BudgetEUR})
	}
	if err := workflows.Start(ctx, t.ID); err != nil {
		log.Printf("task %s: start workflow: %v", t.ID, err)
	}
	return t, ref, nil
}

// FileFactoryPRTask files a card for pull request prNumber, which factoryd
// opened outside any card's workflow (a GitHub sync, a schema copy, a
// template update, a revert) through FileAgentTask, its row inserted with
// the pull request linked: no card of these sources exists without it.
// Its run finds the pull request recorded and verifies it instead of
// opening one. t.Source names the kind (factoryPRSources); fileEntry gives
// such a card the direct track's class and no process, and the work bound
// leaves it out like a roll, so the workflow starts at once and moves
// running before its verify reaches in-review.
// It runs no session, and its budget is its model gates': budget's task
// default, at most p's card maximum and the task maximum (CardBudget).
// On a project without agents no workflow runs: the card is a human card
// through fileHumanTask, linked to the pull request, whose question asks a
// human to merge it or close it, on the card or in Forgejo, and names
// refusal, why factoryd did not merge it itself ("" where it never does).
func FileFactoryPRTask(ctx context.Context, store interface {
	CreateTask(ctx context.Context, t Task) error
	CreateHumanCard(ctx context.Context, t Task, ask HumanAsk) (Task, bool, error)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (Task, bool, error)
}, forgejo *Forgejo, workflows Workflows, tl *Timeline, budget policy.Budget, p Project, b BriefText, labels []string, t Task, prNumber int64, refusal string) (Task, IssueRef, error) {
	if prNumber == 0 {
		return Task{}, IssueRef{}, fmt.Errorf("a %s card needs its pull request", t.Source)
	}
	t.PRNumber = prNumber
	if p.Agents == policy.AgentsNone {
		t.Kind, t.RiskClass, t.Author = "human", "standard", cmp.Or(t.Author, forgejo.BotUser)
		url := fmt.Sprintf("%s/%s/pulls/%d", forgejo.PublicURL, p.Repository, prNumber)
		t, number, err := fileHumanTask(ctx, store, forgejo, tl, p.Repo(), FactoryPRQuestion(b, prNumber, url, refusal), labels, t, "")
		return t, IssueRef{Number: number}, err
	}
	t.BudgetEUR = policy.CardBudget(budget, p.Budget, "", false, 0)
	return FileAgentTask(ctx, store, forgejo, workflows, tl, p, b, labels, t)
}

func (in *Intake) handleIssueClosed(ctx context.Context, p issuesPayload) error {
	t, ok, err := in.Store.TaskByIssue(ctx, p.Repository.FullName, p.Issue.Index)
	if err != nil {
		return fmt.Errorf("task by issue: %w", err)
	}
	if !ok {
		return nil
	}
	if Final(t.Status) {
		// the monitor's case that asks the issue closed ends with this row
		in.Timeline.RecordRow(ctx, t.ID, EventIssueClosed, p.Sender.UserName, ViaWebhook, map[string]any{"issue": p.Issue.Index})
	}
	_, err = in.issueClosed(ctx, t, p.Sender.UserName)
	return err
}

// issueClosed acts on task t's issue closed by closer, from the webhook or
// the heal pass alike: the task's workflow is signalled (it asks Forgejo
// whether a merge closed it), a human-lane task ends as its answer recorded
// (humanEndOf), done for a close no answer made, a failed
// card ends closed, and so does a done plan (DonePlan) once its
// production hold is gone (endDonePlan). A merged card is left as it is:
// its own merge closes its issue (Closes #N), a close no webhook tells from a
// human's, and its workflow ended at the merge; the chain ends it, or
// the console's Close (CloseCard). Only a close that counts acts
// (closeCounts).
func (in *Intake) issueClosed(ctx context.Context, t Task, closer string) (counted bool, err error) {
	if counts, err := closeCounts(ctx, in.Store, in.BotUser, in.trusted, t, closer); err != nil || !counts {
		return false, err
	}
	return true, in.endByClose(ctx, t, closer)
}

// endByClose acts on the close of t's issue by closer, which counts.
func (in *Intake) endByClose(ctx context.Context, t Task, closer string) error {
	switch {
	case t.Kind == "human" && t.PRNumber != 0 && closer == in.BotUser:
		return nil // endPRCard closed the issue and ends the card itself
	case t.Kind == "human":
		final, err := humanEndOf(ctx, in.Store, t)
		if err != nil {
			return err
		}
		return in.finishHumanTask(ctx, t, final, "", closer, nil)
	case t.Status == "failed":
		return in.closeFailed(ctx, t.ID, "", closer)
	case t.Status == "merged":
		return nil
	}
	if DonePlan(t) {
		// factoryd's own close of a finished plan leaves it done
		if later, err := leavesRounds(ctx, in.Store, t.ID); closer == in.BotUser && (err != nil || !later) {
			return err
		}
		return planHolder{store: in.Store, forgejo: in.Forgejo, timeline: in.Timeline, scrub: in.Scrub, untrusted: func(t Task, s string) string {
			var tree policy.Tree
			if in.Policy != nil {
				tree = in.Policy()
			}
			return sanitize.Outbound(s, OutboundHosts(tree, in.Forgejo.PublicURL, t.Repository))
		}}.endDonePlan(ctx, t, closer)
	}
	_, err := in.decide(ctx, t.ID, "issue_closed", closer, t.IssueNumber)
	return err
}

// untrustedCloseRecorded reports whether events hold the record of the close
// at at as one by a user who cannot write.
func untrustedCloseRecorded(events []IntakeEvent, at time.Time) bool {
	return slices.ContainsFunc(events, func(e IntakeEvent) bool { return e.Kind == IntakeUntrustedClose && e.CommentID == at.UnixMicro() })
}

// healClosed is the heal pass's act on the close of t's issue by closer at
// at. A close by a user who cannot write is recorded once, keyed by its
// time, as an untrusted event that signals nothing, and the card's timeline
// says so once; the issue gets no reply. A recorded close is skipped, so
// each pass makes no Writers call for it, and a close after a reopen is
// another record.
func (in *Intake) healClosed(ctx context.Context, t Task, closer string, at time.Time, known []IntakeEvent) error {
	if untrustedCloseRecorded(known, at) {
		return nil
	}
	counted, err := in.issueClosed(ctx, t, closer)
	if err != nil || counted || closer == in.BotUser {
		return err
	}
	_, fresh, err := in.record(ctx, IntakeEvent{TaskID: t.ID, Kind: IntakeUntrustedClose, Author: closer, CommentID: at.UnixMicro()})
	if err != nil || !fresh {
		return err
	}
	in.Timeline.RecordRow(ctx, t.ID, EventIssueClosedWithoutWriteAccess, closer, ViaFactoryd, map[string]any{"issue": t.IssueNumber})
	return nil
}

// CloseCard is the console's Close of card id, which has no issue, for
// by: a failed card ends closed in the store, for the close answer the
// console recorded first (RecordCloseAnswer), a merged one
// through CloseMerged; any other through its workflow, signalled as by
// its issue's close.
func (in *Intake) CloseCard(ctx context.Context, id, by string) error {
	t, _, err := in.Store.Task(ctx, id)
	switch {
	case err != nil:
		return err
	case t.Status == "failed":
		return in.closeFailed(ctx, id, "", "")
	case t.Status == "merged":
		return in.CloseMerged(ctx, id, by)
	case t.Kind == "human" && t.IssueNumber == 0:
		// no issue's close can end it, and it runs no workflow
		return in.finishHumanTask(ctx, t, "done", "", by, nil)
	}
	return in.Workflows.Signal(ctx, id, SignalIssueClosed, TaskSignal{Author: by})
}

// closeCounts tells whether closer's close of card t's issue counts, for
// the webhook and the round check alike. An issue's author can close it
// without any repository access, so only a user whom writes trusts to
// steer counts, and the bot account only where factoryd recorded the
// close as its own (IntakeFactoryClosed): a leaked bot login ends no
// task.
func closeCounts(ctx context.Context, store interface {
	IntakeEvents(context.Context, string) ([]IntakeEvent, error)
}, bot string, writes func(ctx context.Context, repository, user string) (bool, error), t Task, closer string) (bool, error) {
	if closer != bot {
		return writes(ctx, t.Repository, closer)
	}
	events, err := store.IntakeEvents(ctx, t.ID)
	switch {
	case err != nil:
		return false, err
	case botCloseRecorded(events, t):
		return true, nil
	}
	log.Printf("issue #%d on %s closed by %s, which factoryd did not record as its own: task %s left as it is", t.IssueNumber, t.Repository, closer, t.ID)
	return false, nil
}

// RecordCloseAnswer records by's close answer on card id, with note, ahead
// of the console's close of the card (IntakeCloseAnswer), and answers the
// row's id.
func (in *Intake) RecordCloseAnswer(ctx context.Context, id, by, note string) (int64, error) {
	return recordCloseAnswer(ctx, in.Store, id, by, note)
}

// DropCloseAnswer deletes close answer row id, whose close failed.
func (in *Intake) DropCloseAnswer(ctx context.Context, id int64) error {
	return in.Store.DeleteIntakeEvent(ctx, id)
}

// closeFailed ends failed card id closed in the store for reason, or with
// none for why its records say closer's close of its issue ended it
// (endClosed).
func (in *Intake) closeFailed(ctx context.Context, id, reason, closer string) error {
	return endClosed(ctx, in.Store, id, []string{"failed"}, reason, closer, in.BotUser)
}

// decide records a decision — issue number closed, pull request number
// merged or closed — once and signals it once: between the webhook and
// the heal passes that read the same state off Forgejo, and not again on
// every pass while the workflow winds the task down.
func (in *Intake) decide(ctx context.Context, taskID, kind, author string, number int64) (fresh bool, err error) {
	e, fresh, err := in.record(ctx, IntakeEvent{TaskID: taskID, Kind: kind, Author: author, CommentID: number, Trusted: true})
	if err != nil {
		return false, err
	}
	return fresh, in.signalEvent(ctx, taskID, e, number)
}

// finishHumanTask ends human-lane task t, which has no workflow, as final
// for why ("" for none): its closed issue ends it as its answer recorded
// (humanEndOf), and its pull request's merge or close ends it as well
// (endPRCard). settle, when set, is the events row that
// settles the card's ask, written once, by the end that moved the card. A
// card another end moved first is left as it is. A card that ends closed
// stores why (endClosed). A SigNoz alert's gets its verdict from the
// close: noise when the issue carries LabelNoise, else real.
func (in *Intake) finishHumanTask(ctx context.Context, t Task, final, why, closer string, settle *Event) error {
	if !slices.Contains(humanCardWaits, t.Status) {
		return nil
	}
	if t.Source == SourceAlert {
		verdict := VerdictReal
		if t.IssueNumber != 0 {
			repo, err := SplitRepo(t.Repository)
			if err != nil {
				return err
			}
			labels, err := in.Forgejo.IssueLabels(ctx, repo.Owner, repo.Name, t.IssueNumber)
			if err != nil {
				return fmt.Errorf("labels of the alert's issue: %w", err)
			}
			if slices.Contains(labels, LabelNoise) {
				verdict = VerdictNoise
			}
		}
		if err := in.Store.JudgeTaskAlerts(ctx, t.ID, AlertSigNoz, verdict, closer); err != nil {
			return err
		}
	}
	var err error
	if final == "closed" {
		err = endClosed(ctx, in.Store, t.ID, humanCardWaits, why, closer, in.BotUser)
	} else {
		err = in.Store.TransitionTask(ctx, t.ID, humanCardWaits, final)
	}
	if errors.Is(err, ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if settle != nil {
		in.Timeline.RecordRow(ctx, t.ID, settle.Kind, settle.Actor, settle.Via, settle.Detail)
	}
	countHumanEnd(ctx, in.Metrics, in.Store, t, final)
	mirrorTaskState(ctx, in.Forgejo, t, final)
	taskEnded(ctx, in.Timeline, in.Store, in.Forgejo, in.Workflows, t, final, why)
	return nil
}

// prDecided ends human card t with its pull request pr, which
// by merged or closed without a merge, as it reached factoryd via via: by's
// answer settles the card's ask, and the card ends done on a merge, closed
// otherwise. A merge records the card's receipt first (roadmap 66) and
// posts it as the pull request's one receipt comment on the run that
// first wrote it, the first write standing, so a redelivered webhook or
// the heal pass running the same end again writes nothing over it and
// posts nothing either.
func (in *Intake) prDecided(ctx context.Context, t Task, pr int64, merged bool, by, via string) error {
	if merged && in.MergeReceipt != nil {
		if err := in.MergeReceipt(ctx, t.ID, pr); err != nil {
			log.Printf("task %s: record the merge receipt: %v", t.ID, err)
		}
	}
	final, why := "closed", fmt.Sprintf("pull request #%d closed without a merge by %s", pr, by)
	if merged {
		final, why = "done", fmt.Sprintf("pull request #%d merged by %s", pr, by)
	}
	return in.endPRCard(ctx, t, final, why, &Event{Kind: EventQuestionAnswered, Actor: by, Via: via, Detail: map[string]any{"answer": why}})
}

// WithdrawPRCard ends human card t, whose pull request pr factoryd closed
// itself for why: no person decided, so its ask is withdrawn, and the card
// ends closed. The withdrawal names the card's live ask (WithdrawnRow). A
// held card's withdrawal is marked held: its ask reached nobody.
func (in *Intake) WithdrawPRCard(ctx context.Context, t Task, pr int64, why string) error {
	reason := fmt.Sprintf("the factory closed pull request #%d: %s", pr, why)
	c, err := in.Store.NewestAskCase(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("the ask of card %s: %w", t.ID, err)
	}
	detail := map[string]any{"reason": reason}
	if c.ID != 0 {
		detail = WithdrawnRow(c, reason, nil)
	}
	if t.Status == "waiting-agent" {
		detail["held"] = true
	}
	return in.endPRCard(ctx, t, "closed", reason, &Event{Kind: EventQuestionWithdrawn, Actor: FactoryDecider, Via: ViaFactoryd, Detail: detail})
}

// endPRCard ends human card t, its pull request merged or closed, as final
// for why, settle settling its ask. factoryd closes the card's issue first
// (closeIssueAsFactory: the recorded close's comment posted where it is
// missing): a close that fails leaves the card waiting, and a redelivery
// or the heal pass ends it again.
func (in *Intake) endPRCard(ctx context.Context, t Task, final, why string, settle *Event) error {
	if !slices.Contains(humanCardWaits, t.Status) {
		return nil
	}
	if err := closeIssueAsFactory(ctx, in.Store, in.Forgejo, t, capitalize(why)+". This card ends with it."); err != nil {
		return err
	}
	return in.finishHumanTask(ctx, t, final, why, settle.Actor, settle)
}

// resyncPRCard ends human card t if its pull request on repo is closed:
// a merge credited to its merger, a close to its closer as their answer,
// read from the pull request's timeline (a pull request is an issue), the
// bot's close withdrawn as factoryd's own. done: the pull request was
// closed and the card's end ran. A read that fails is the caller's to log:
// the card's issue is read next.
func (in *Intake) resyncPRCard(ctx context.Context, t Task, repo Repo) (done bool, err error) {
	pr, err := in.Forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
	if err != nil || pr.State != "closed" {
		return false, err
	}
	if pr.Merged {
		return true, in.prDecided(ctx, t, t.PRNumber, true, cmp.Or(pr.MergedBy, healAuthor), ViaFactoryd)
	}
	closer, _, err := in.Forgejo.IssueClosedBy(ctx, repo.Owner, repo.Name, t.PRNumber)
	switch {
	case err != nil:
		return false, err
	case closer == in.BotUser:
		return true, in.WithdrawPRCard(ctx, t, t.PRNumber, "the heal pass found it closed by the factory")
	}
	return true, in.prDecided(ctx, t, t.PRNumber, false, closer, ViaFactoryd)
}

// handlePullRequest signals a closed factory pull request to its task's
// workflow: merged, or closed without a merge (the reviewer rejected it).
// A synchronize withdraws the task's open merge approval at once (the
// board holds no call whose Return and Close act on a head that no longer
// exists); the case record keeps its text as history, and the gates on
// the new head post the next call. A human card linked to the pull
// request has no workflow: the pull request ends it (endPRCard).
func (in *Intake) handlePullRequest(ctx context.Context, body []byte) error {
	var p pullRequestPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("decode pull_request: %w", err)
	}
	// the bot's own close (Finish, a .forgejo refusal) lands on a workflow
	// that already knows; Reconcile reads the state for a resumed one
	if p.Action == "synchronize" {
		in.withdrawMovedHead(ctx, &p)
		return nil
	}
	if p.Action != "closed" || p.Sender.UserName == in.BotUser {
		return nil
	}
	taskID, ok, err := in.taskOfHead(ctx, p.Repository.FullName, p.PullRequest.Head.Repo.FullName, p.PullRequest.Head.Ref, p.PullRequest.Index)
	if err != nil || !ok {
		return err
	}
	t, ok, err := in.agentTask(ctx, taskID)
	switch {
	case err != nil:
		return err
	case t.Kind == "human" && p.PullRequest.Index == t.PRNumber:
		return in.prDecided(ctx, t, t.PRNumber, p.PullRequest.Merged, p.Sender.UserName, ViaWebhook)
	case !ok:
		return nil
	}
	kind := "pull_request_closed"
	if p.PullRequest.Merged {
		kind = "pull_request_merged"
		// the card's merge commit is its own pull request's: a bump card's
		// trial merges another of its branch's pull requests
		if p.PullRequest.MergeSHA != "" && (t.PRNumber == 0 || p.PullRequest.Index == t.PRNumber) {
			if err := in.Store.SetTaskMergeCommit(ctx, taskID, p.PullRequest.MergeSHA); err != nil {
				log.Printf("task %s: record the merge commit: %v", taskID, err)
			}
		}
	}
	fresh, err := in.decide(ctx, taskID, kind, p.Sender.UserName, p.PullRequest.Index)
	switch {
	case fresh && p.PullRequest.Merged:
		in.humanMerged(ctx, taskID, p.Sender.UserName, p.PullRequest.Index, p.PullRequest.Head.SHA)
	case fresh && p.Sender.UserName != in.ProjectsUser:
		in.intervened(ctx, t, p.Sender.UserName, InterventionReject)
	}
	return err
}

// movedHeadWithdrawn is the note a synchronize leaves on the merge
// approval it withdraws, and the card's status line until the gates on
// the new head post the next call.
func movedHeadWithdrawn(head string) string {
	short := head
	if len(short) > 8 {
		short = short[:8]
	}
	return fmt.Sprintf("withdrawn: superseded by head %s; the checks run on %s, and a green head gets a new request", short, short)
}

// withdrawMovedHead withdraws task taskID's open merge approval when the
// pull request's head moved (the synchronize webhook): the approval row
// leaves the board at once, denied by factoryd as superseded by the new
// head, its case record keeping its text as history; nothing pending is
// a no-op. The event names the head the checks run on.
func (in *Intake) withdrawMovedHead(ctx context.Context, p *pullRequestPayload) {
	taskID, ok, err := in.taskOfHead(ctx, p.Repository.FullName, p.PullRequest.Head.Repo.FullName, p.PullRequest.Head.Ref, p.PullRequest.Index)
	if err != nil || !ok {
		if err != nil {
			log.Printf("webhook intake: synchronize: %v", err)
		}
		return
	}
	if _, ok, err = in.agentTask(ctx, taskID); err != nil || !ok {
		if err != nil {
			log.Printf("webhook intake: synchronize: %v", err)
		}
		return
	}
	note := movedHeadWithdrawn(p.PullRequest.Head.SHA)
	if err := in.Store.ResolveApprovals(ctx, taskID, ApprovalMerge, "denied", FactoryDecider, note); err != nil {
		log.Printf("task %s: withdraw the merge approval on a moved head: %v", taskID, err)
	}
	in.Timeline.recordEvent(ctx, taskID, stepMergeMovedHead, map[string]any{"pr": p.PullRequest.Index, "head": p.PullRequest.Head.SHA, "note": note})
}

// humanMerged records the event pull_request_merged of task taskID's pull
// request pr merged in Forgejo by by at head; factory-merge's merges are
// Merge's.
func (in *Intake) humanMerged(ctx context.Context, taskID, by string, pr int64, head string) {
	if by != MergeUser {
		in.Timeline.recordEvent(ctx, taskID, EventPullRequestMerged, map[string]any{"pr": pr, "by": by, "head": head})
	}
}

// agentTask is task id when it exists and runs a workflow to signal: a
// human-lane task has none.
func (in *Intake) agentTask(ctx context.Context, id string) (Task, bool, error) {
	t, ok, err := in.Store.Task(ctx, id)
	return t, ok && t.Kind == "agent", err
}

// taskOfHead is the task whose pull request has head ref in headRepo: a
// factory/<id> branch on the bot's fork of repo, and an agent card is
// resolved by that head alone (the same branch name on repo
// itself or on anyone else's fork is not the task's). A pull request
// factoryd opened outside any card's workflow has another head (a
// template update, a GitHub sync) or a factory/schema-* one that is no
// task id, so when the head names no task, pr resolves the factory pull
// request card that records that number, if it is still open.
func (in *Intake) taskOfHead(ctx context.Context, repo, headRepo, ref string, pr int64) (string, bool, error) {
	if base, err := SplitRepo(repo); err == nil && headRepo == in.Forgejo.Fork(base).String() {
		if id, ok := strings.CutPrefix(ref, "factory/"); ok {
			if _, have, err := in.Store.Task(ctx, id); err != nil {
				return "", false, fmt.Errorf("task of head %s: %w", ref, err)
			} else if have {
				return id, true, nil
			}
		}
	}
	cards, err := in.Store.TasksByPR(ctx, repo, pr)
	if err != nil {
		return "", false, fmt.Errorf("the cards of pull request %d: %w", pr, err)
	}
	for _, t := range cards {
		if factoryPRSources(t.Source) && !Final(t.Status) {
			return t.ID, true, nil
		}
	}
	return "", false, nil
}

// handleIssueComment records a new comment as an intake event against the
// task it belongs to: directly by issue number for an issue comment, or by
// resolving the pull request for a pull request comment (the factory/<task
// id> head of an agent card's, or the factory pull request card its number
// names). A comment on anything else the factory did not file (no matching
// task) is silently dropped, and so are edits and deletions: the workflow
// saw the comment when it was created.
func (in *Intake) handleIssueComment(ctx context.Context, body []byte, eventType, delivery string) error {
	var p issueCommentPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("decode %s: %w", eventType, err)
	}
	if p.Action != "created" || p.Comment.Poster.UserName == in.BotUser {
		return nil
	}
	repo := p.Repository.FullName

	var taskID string
	if p.IsPull {
		repoParts, err := SplitRepo(repo)
		if err != nil {
			return err
		}
		pr, err := in.Forgejo.PullRequestState(ctx, repoParts.Owner, repoParts.Name, p.Issue.Index)
		if err != nil {
			return fmt.Errorf("pull request head: %w", err)
		}
		id, ok, err := in.taskOfHead(ctx, repo, pr.HeadRepo, pr.Head, p.Issue.Index)
		if err != nil || !ok {
			return err
		}
		taskID = id
	} else {
		t, ok, err := in.Store.TaskByIssue(ctx, repo, p.Issue.Index)
		if err != nil {
			return fmt.Errorf("task by issue: %w", err)
		}
		if !ok {
			return nil
		}
		taskID = t.ID
	}
	t, ok, err := in.agentTask(ctx, taskID)
	if err != nil || !ok {
		return err
	}
	return in.recordComment(ctx, t, p.IsPull, p.Issue.Index, IssueComment{ID: p.Comment.ID, Author: p.Comment.Poster.UserName, Body: p.Comment.Body}, delivery)
}

// recordComment records comment c on task t's issue (onPR false) or pull
// request number and signals it to the workflow when its author is
// trusted: an issue comment may answer an escalation, a pull request
// comment asks for changes.
func (in *Intake) recordComment(ctx context.Context, t Task, onPR bool, number int64, c IssueComment, delivery string) error {
	kind := "issue_comment"
	if onPR {
		kind = "pull_request_comment"
	}
	trusted, err := in.trusted(ctx, t.Repository, c.Author)
	if err != nil {
		return err
	}
	if !onPR && !trusted && t.Author != "" && c.Author == t.Author {
		kind = IntakePosterComment // information for a request, whatever the author's access; never authority
	}
	answer := false
	if !onPR {
		if answer, err = in.planAnswer(ctx, t, c); err != nil {
			return err
		}
	}
	e, fresh, err := in.record(ctx, IntakeEvent{
		TaskID: t.ID, Kind: kind, Author: c.Author, Body: c.Body, DeliveryID: delivery, CommentID: c.ID, Trusted: trusted, Signalled: answer,
	})
	if err != nil {
		return err
	}
	switch {
	case fresh && answer:
		in.intervened(ctx, t, c.Author, InterventionEscalationAnswer)
	case fresh && !onPR:
		in.countAnswer(ctx, t, c.Author, trusted, c.ID)
	}
	return in.signalEvent(ctx, t.ID, e, number)
}

// planAnswer is whether c is the console's comment of its author's answer
// to a question of any revision of plan task t, newest first
// (PlanAnswerComment): a healed comment may come after the next revision.
// An answer the agent decided is stored as ChatUser's and posted by
// ChatUser's token, so its echo is ChatUser's comment alone: a comment of
// anyone else, of the same words or not, goes through the trust check as
// every comment does. The console stored the answer before it commented and
// signalled the workflow itself: the comment is recorded as signalled, no
// change request.
func (in *Intake) planAnswer(ctx context.Context, t Task, c IssueComment) (bool, error) {
	var idx int
	if _, err := fmt.Sscanf(c.Body, "Answer %d:", &idx); err != nil || t.Track != policy.TrackPlan || idx < 1 {
		return false, nil
	}
	rev, ok, err := in.Store.PlanRevision(ctx, t.ID, 0)
	if err != nil || !ok {
		return false, err
	}
	for n := rev.Revision; n >= 1; n-- {
		qs, err := in.Store.PlanQuestions(ctx, t.ID, n)
		if err != nil {
			return false, err
		}
		if idx <= len(qs) && qs[idx-1].Answered() && qs[idx-1].AnsweredBy == c.Author &&
			c.Body == PlanAnswerComment(idx, qs[idx-1]) {
			return true, nil
		}
	}
	return false, nil
}

// countAnswer counts a new issue comment that answers a task waiting on a
// human: the poster's on a task waiting for the poster, a writer's on a
// task waiting for an answer or for the poster. Each of those records
// question_answered via webhook, so one question leaves one event whatever
// the input. The console's Answer button posts its answer as
// an issue comment itself and files its own row naming that comment; the
// partial unique index on (task_id, detail->>'comment') keeps one row per
// answer whatever the timing.
func (in *Intake) countAnswer(ctx context.Context, t Task, author string, trusted bool, commentID int64) {
	switch {
	case t.Status == "waiting-poster" && author == t.Author:
		in.intervened(ctx, t, author, InterventionPosterAnswer)
	case trusted && (t.Status == "waiting-human" || t.Status == "waiting-poster"):
		in.intervened(ctx, t, author, InterventionEscalationAnswer)
	default:
		return
	}
	in.recordAnswer(ctx, t, author, commentID)
}

// recordAnswer writes the question_answered row of the comment (0 = none of
// its own) that answered t's question, by its author, through the webhook.
func (in *Intake) recordAnswer(ctx context.Context, t Task, author string, commentID int64) {
	detail := map[string]any{}
	if commentID != 0 {
		detail["comment"] = commentID
	}
	in.Timeline.RecordRow(ctx, t.ID, EventQuestionAnswered, author, ViaWebhook, detail)
}

// intervened counts a human intervention of kind in task t by author. The
// project agent's account (ChatUser) is no human: its acts count none.
func (in *Intake) intervened(ctx context.Context, t Task, author, kind string) {
	if author == ChatUser {
		return
	}
	process, track := processTrack(ctx, in.Store, t)
	in.Metrics.Intervened(ctx, kind, process, track)
}

// record stores e once and returns the stored row, and whether it is new: the one just inserted,
// or the one an earlier delivery of the same webhook or a heal-pass
// re-read of the same comment left, so that a signal that failed then is
// sent now.
func (in *Intake) record(ctx context.Context, e IntakeEvent) (IntakeEvent, bool, error) {
	id, err := in.Store.InsertIntakeEvent(ctx, e)
	if err != nil {
		return IntakeEvent{}, false, err
	}
	if id != 0 {
		e.ID = id
		return e, true, nil
	}
	events, err := in.Store.IntakeEvents(ctx, e.TaskID)
	if err != nil {
		return IntakeEvent{}, false, err
	}
	i := slices.IndexFunc(events, func(have IntakeEvent) bool {
		return (e.DeliveryID != "" && have.DeliveryID == e.DeliveryID) ||
			(e.CommentID != 0 && have.Kind == e.Kind && have.CommentID == e.CommentID)
	})
	if i < 0 {
		return IntakeEvent{}, false, fmt.Errorf("intake event for task %s (%s, delivery %q, comment %d) recorded before but not found", e.TaskID, e.Kind, e.DeliveryID, e.CommentID)
	}
	return events[i], false, nil
}

// signalEvent delivers a trusted event not yet signalled to the task's
// workflow, once: a pull request comment or rejecting review on pull
// request pr asks for changes, an issue comment may answer an escalation,
// a decision ends the task, an approval is only recorded. The event is
// claimed before the signal, so the webhook path and a heal pass holding
// the same one send it once between them; a failed signal releases the
// claim.
func (in *Intake) signalEvent(ctx context.Context, taskID string, e IntakeEvent, pr int64) error {
	if !e.Trusted && e.Kind != IntakePosterComment || e.Signalled {
		return nil
	}
	name, sig, _ := signalOf(e, pr)
	if name == "" {
		return nil
	}
	if claimed, err := in.Store.SetSignalled(ctx, e.ID, true); err != nil || !claimed {
		return err
	}
	if err := in.Workflows.Signal(ctx, taskID, name, sig); err != nil {
		if _, release := in.Store.SetSignalled(ctx, e.ID, false); release != nil {
			log.Printf("intake: event %d of task %s: signal failed (%v) and its claim stays: %v; the heal pass re-sends a decision after 15 min, a comment never", e.ID, taskID, err, release)
		}
		return err
	}
	return nil
}

// signalOf is the signal event e sends, "" for one that sends none, and
// whether it is a decision that ends the task. A pull request decision
// carries its own pull request (its CommentID), a change request pr.
func signalOf(e IntakeEvent, pr int64) (name string, sig TaskSignal, decision bool) {
	sig = TaskSignal{Author: e.Author, Body: e.Body, At: e.CreatedAt}
	switch e.Kind {
	case "issue_comment":
		name, sig.Comment = SignalHumanComment, e.CommentID
	case IntakePosterComment:
		name, sig.Comment = SignalPosterComment, e.CommentID
	case "pull_request_comment", "pull_request_review_rejected":
		name, sig.PR = SignalChangesRequested, pr
	case "issue_closed":
		name, decision = SignalIssueClosed, true
	case "pull_request_merged":
		name, sig.PR, decision = SignalPRMerged, e.CommentID, true
	case "pull_request_closed":
		name, sig.PR, decision = SignalPRClosed, e.CommentID, true
	}
	return name, sig, decision
}

// decisionResignalAfter is how old a signalled decision must be before
// the heal pass sends it again to a task still in review or waiting on a
// human: longer than a workflow takes to wind a decided task down.
const decisionResignalAfter = 15 * time.Minute

// resignalDecision sends decision e again: claimed but never delivered
// (factoryd died between the claim and the signal), it would otherwise
// strand the task. The workflow ignores a decision it already acted on.
func (in *Intake) resignalDecision(ctx context.Context, t Task, e IntakeEvent) error {
	name, sig, decision := signalOf(e, t.PRNumber)
	// a decision on another pull request of the task branch was ignored
	// by the workflow and stays ignored
	if !decision || !e.Trusted || !e.Signalled || time.Since(e.CreatedAt) < decisionResignalAfter ||
		!slices.Contains([]string{"waiting-deps", "in-review", "waiting-human", "waiting-poster", "waiting-image"}, t.Status) || (name != SignalIssueClosed && sig.PR != t.PRNumber) {
		return nil
	}
	log.Printf("intake: task %s still %s after decision %d (%s): signalling it again", t.ID, t.Status, e.ID, e.Kind)
	return in.Workflows.Signal(ctx, t.ID, name, sig)
}

// handleReview records a pull request review as an intake event, resolved to
// its task directly from the payload's own head branch (no extra API call:
// unlike a comment, a review payload already carries the pull request).
// reviewKey stands in for the id a review's webhook payload lacks: the
// reviewer, the head and the text, so a redelivery under a new delivery id
// is recorded once (the event kind carries the verdict).
func reviewKey(author, head, body string) int64 {
	h := fnv.New64a()
	for _, part := range []string{author, head, body} {
		h.Write([]byte(part)) // #nosec G104 -- hash.Hash never fails
		h.Write([]byte{0})    // #nosec G104 -- as above
	}
	return int64(h.Sum64()>>1) | 1
}

func (in *Intake) handleReview(ctx context.Context, body []byte, eventType, delivery string) error {
	var p pullRequestPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("decode %s: %w", eventType, err)
	}
	// the merge gate's approval is factoryd's own, never a member's
	if p.Sender.UserName == in.BotUser || p.Sender.UserName == GateUser {
		return nil
	}
	taskID, ok, err := in.taskOfHead(ctx, p.Repository.FullName, p.PullRequest.Head.Repo.FullName, p.PullRequest.Head.Ref, p.PullRequest.Index)
	if err != nil || !ok {
		return err
	}
	t, ok, err := in.agentTask(ctx, taskID)
	if err != nil || !ok {
		return err
	}
	reviewBody := ""
	if p.Review != nil {
		reviewBody = p.Review.Content
	}
	trusted, err := in.trusted(ctx, p.Repository.FullName, p.Sender.UserName)
	if err != nil {
		return err
	}
	e, fresh, err := in.record(ctx, IntakeEvent{
		TaskID: taskID, Kind: eventType, Author: p.Sender.UserName, Body: reviewBody, DeliveryID: delivery, Trusted: trusted,
		CommentID: reviewKey(p.Sender.UserName, p.PullRequest.Head.SHA, reviewBody),
	})
	if err != nil {
		return err
	}
	if fresh && trusted {
		switch eventType {
		case "pull_request_review_approved":
			in.intervened(ctx, t, p.Sender.UserName, InterventionApprove)
		case "pull_request_review_rejected":
			in.intervened(ctx, t, p.Sender.UserName, InterventionRequestChanges)
		}
	}
	return in.signalEvent(ctx, taskID, e, p.PullRequest.Index)
}

// healAuthor names the heal pass as the author of a state change it read
// from Forgejo rather than received as a webhook.
const healAuthor = "factoryd heal pass"

// Resync re-reads what Forgejo holds for task t and signals the workflow
// what it may have missed: a webhook is delivered once, so a merge, close
// or comment made while factoryd was down or erroring is otherwise lost.
// Terminal states (pull request merged or closed, issue closed) are
// recorded and signalled once, like comments; a decision that has not
// moved the task out of review or the human wait within
// decisionResignalAfter is signalled again on every pass (the claim may
// have outlived a factoryd that died before the signal). A closed issue
// is credited to its last closer per the timeline and gated like a
// webhook's sender. A human card linked to a pull request ends with the
// pull request's merge or close (endPRCard), credited to the merger, else
// to the heal pass. A trusted event recorded but not signalled (factoryd
// died between the two) is signalled now. Reviews carry no id
// in their webhook payload and are not re-read.
func (in *Intake) Resync(ctx context.Context, t Task) error {
	repo, err := SplitRepo(t.Repository)
	if err != nil {
		return err
	}
	if t.Kind == "human" {
		if t.PRNumber != 0 {
			if done, err := in.resyncPRCard(ctx, t, repo); err != nil {
				log.Printf("heal pass: task %s: pull request #%d: %s", t.ID, t.PRNumber, maskedErr(err))
			} else if done {
				return nil
			}
		}
		if t.IssueNumber == 0 {
			return nil
		}
		closer, at, err := in.Forgejo.IssueClosedBy(ctx, repo.Owner, repo.Name, t.IssueNumber)
		if err != nil || closer == "" {
			return err
		}
		known, err := in.Store.IntakeEvents(ctx, t.ID)
		if err != nil {
			return err
		}
		return in.healClosed(ctx, t, closer, at, known)
	}
	events, err := in.Store.IntakeEvents(ctx, t.ID)
	if err != nil {
		return err
	}
	if t.PRNumber != 0 {
		pr, err := in.Forgejo.PullRequestState(ctx, repo.Owner, repo.Name, t.PRNumber)
		if err != nil {
			return fmt.Errorf("pull request state: %w", err)
		}
		switch {
		case pr.Merged:
			var fresh bool
			if fresh, err = in.decide(ctx, t.ID, "pull_request_merged", healAuthor, t.PRNumber); fresh {
				in.humanMerged(ctx, t.ID, pr.MergedBy, t.PRNumber, pr.HeadSHA)
			}
		case pr.State == "closed":
			err = in.healPRClosed(ctx, t, repo)
		}
		if err != nil {
			return err
		}
		if err := in.resyncComments(ctx, t, true, t.PRNumber, events); err != nil {
			return err
		}
	}
	// an issue whose closer cannot be read still has its comments re-read
	var closeErr error
	if t.IssueNumber != 0 {
		closer, at, err := in.Forgejo.IssueClosedBy(ctx, repo.Owner, repo.Name, t.IssueNumber)
		switch {
		case err != nil:
			closeErr = fmt.Errorf("issue state: %w", err)
		case closer != "":
			if err := in.healClosed(ctx, t, closer, at, events); err != nil {
				return err
			}
		}
		if err := in.resyncComments(ctx, t, false, t.IssueNumber, events); err != nil {
			return err
		}
	}
	for _, e := range events {
		if err := in.signalEvent(ctx, t.ID, e, t.PRNumber); err != nil {
			return err
		}
		if err := in.resignalDecision(ctx, t, e); err != nil {
			return err
		}
	}
	return closeErr
}

// healPRClosed records and signals agent card t's pull request closed
// without a merge, unless the bot closed it: the factory's own close, as
// the webhook skips its sender (handlePullRequest), lands on a workflow
// that already knows. A closed pull request whose timeline names no closer
// counts as a human's close.
func (in *Intake) healPRClosed(ctx context.Context, t Task, repo Repo) error {
	closer, _, err := in.Forgejo.IssueClosedBy(ctx, repo.Owner, repo.Name, t.PRNumber)
	switch {
	case err != nil && !errors.Is(err, errNoCloser):
		return fmt.Errorf("pull request closer: %w", err)
	case err == nil && closer == in.BotUser:
		return nil
	}
	_, err = in.decide(ctx, t.ID, "pull_request_closed", healAuthor, t.PRNumber)
	return err
}

// resyncComments records and signals the comments on issue or pull request
// number that none of the task's known events cover. A comment event
// recorded before comment ids were (migration 0010) has id 0 and matches
// no comment, so any comment no newer than the latest such event counts
// as covered rather than recorded and signalled twice.
func (in *Intake) resyncComments(ctx context.Context, t Task, onPR bool, number int64, known []IntakeEvent) error {
	repo, err := SplitRepo(t.Repository)
	if err != nil {
		return err
	}
	comments, err := in.Forgejo.ListIssueComments(ctx, repo.Owner, repo.Name, number)
	if err != nil {
		return fmt.Errorf("comments: %w", err)
	}
	kind := "issue_comment"
	if onPR {
		kind = "pull_request_comment"
	}
	var idless time.Time
	for _, e := range known {
		if e.CommentID == 0 && (e.Kind == "issue_comment" || e.Kind == "pull_request_comment") && e.CreatedAt.After(idless) {
			idless = e.CreatedAt
		}
	}
	for _, c := range comments {
		if c.Author == in.BotUser || !c.CreatedAt.After(idless) || slices.ContainsFunc(known, func(e IntakeEvent) bool {
			return (e.Kind == kind || !onPR && e.Kind == IntakePosterComment) && e.CommentID == c.ID
		}) {
			continue
		}
		if err := in.recordComment(ctx, t, onPR, number, c, ""); err != nil {
			return err
		}
	}
	return nil
}

// refused tells issue why the intake made no card for it, once per
// reason, durably: a comment naming the holder and the way forward, the
// recorded reason and the state/refused label that keeps the heal pass
// off it (see refusedStale). A comment already on the issue (a crash
// before the record) is not posted again.
func (in *Intake) refused(ctx context.Context, via string, repo Repo, issue webhookIssue, r *Refusal) error {
	in.refuseMu.Lock()
	defer in.refuseMu.Unlock()
	full := repo.String()
	have, err := in.Store.IntakeRefusals(ctx, full, issue.Index)
	if err != nil {
		return err
	}
	text := in.refusalText(r)
	if !slices.ContainsFunc(have, func(h IntakeRefusal) bool { return h.Key == r.Key() }) {
		marker := fmt.Sprintf("<!-- factoryd refusal %s -->", r.Key())
		comments, err := in.Forgejo.ListIssueComments(ctx, repo.Owner, repo.Name, issue.Index)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(comments, func(c IssueComment) bool {
			return c.Author == in.BotUser && strings.HasSuffix(c.Body, marker)
		}) {
			if _, err := in.Forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, issue.Index, text+"\n\n"+marker); err != nil {
				return err
			}
			log.Printf("%s: issue #%d on %s: no card: %s", via, issue.Index, full, text)
		}
	}
	if err := in.Store.RecordRefusal(ctx, full, issue.Index, r.Key(), text, IssueSHA(issue.Title, issue.Body)); err != nil {
		return err
	}
	if !slices.Contains(labelNames(issue.Labels), StateRefused) {
		return in.Forgejo.SetStateLabel(ctx, repo.Owner, repo.Name, issue.Index, "refused")
	}
	return nil
}

// refusedStale tells whether the heal pass takes up issue, which carries
// state/refused, again: its text changed since its last refusal (a lost
// edit webhook), or that refusal is a day old.
func (in *Intake) refusedStale(ctx context.Context, repo string, issue webhookIssue) (bool, error) {
	have, err := in.Store.IntakeRefusals(ctx, repo, issue.Index)
	if err != nil || len(have) == 0 {
		return true, err
	}
	last := have[len(have)-1]
	return last.BodySHA != IssueSHA(issue.Title, issue.Body) || time.Since(last.At) >= 24*time.Hour, nil
}

// refusalText is what the issue's comment says to the human who filed
// it: which card holds the item, in which state, and the one step to a
// card by that state.
func (in *Intake) refusalText(r *Refusal) string {
	scrub := in.Scrub
	if scrub == nil {
		scrub = redact.New()
	}
	holder := fmt.Sprintf("#%d", r.HolderIssue)
	state := strings.ReplaceAll(r.Status, "-", " ")
	line := fmt.Sprintf("Add the line \"Refile of #%d\" to this issue's description. A comment does not count.", r.HolderIssue)
	var text string
	switch RoadmapHold(r.Status) {
	case "open":
		text = fmt.Sprintf("The factory made no card for this issue: card %s, %s, already builds roadmap item %d of %s. "+
			"Wait for it to end, or close it. The factory looks at this issue again within a day. %s", holder, state, r.Item, r.Repository, line)
	case "ended":
		text = fmt.Sprintf("The factory made no card for this issue: card %s, %s, still holds roadmap item %d of %s. %s", holder, state, r.Item, r.Repository, line)
	default:
		text = fmt.Sprintf("The factory made no card for this issue: card %s, %s, already built roadmap item %d of %s. "+
			"Change or remove the Roadmap line in this issue's description.", holder, state, r.Item, r.Repository)
	}
	return scrub.String(text)
}
