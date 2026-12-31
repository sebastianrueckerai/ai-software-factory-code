package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/manual"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/writingguide"
)

// Escalator hands an agent's question to the running session's supervision.
// Implemented by Factoryd; tests substitute a fake.
type Escalator interface {
	Escalate(ctx context.Context, taskID string, e Escalation) error
}

// Delegator files the delegate tool's child card with factoryd (roadmap
// 222, item 6).
type Delegator interface {
	Delegate(ctx context.Context, taskID string, d Delegation) (Delegated, error)
}

// Delegation is a delegate call: the child card's title, why line,
// summary and brief.
type Delegation struct {
	Title   string `json:"title"`
	Why     string `json:"why"`
	Summary string `json:"summary"`
	Brief   string `json:"brief"`
	// Acceptance lists the tests or checks that show the work is done, which
	// factoryd files as the brief's closing section.
	Acceptance []string `json:"acceptance"`
}

// Delegated is the child card factoryd filed.
type Delegated struct {
	Issue  int64  `json:"issue"`
	TaskID string `json:"task_id"`
}

// DelegateIn is the delegate tool's input; its title, why and summary
// carry the brief's field lines (withBriefLines).
type DelegateIn struct {
	Title   string `json:"title"`
	Why     string `json:"why"`
	Summary string `json:"summary"`
	Brief   string `json:"brief" jsonschema:"the brief a weaker model acts on alone: the files and the change"`
	// Acceptance is one item per test or check
	Acceptance []string `json:"acceptance,omitempty" jsonschema:"how the work is checked: one test or check per item, 1 to 10"`
}

// NoAcceptance is delegate's refusal of a call without an acceptance list.
const NoAcceptance = "delegate: the acceptance list is empty: add one item for each test or check that shows the work is done"

// TooMuchAcceptance is delegate's refusal of a list past
// policy.MaxCardAcceptance items.
func TooMuchAcceptance(n int) string {
	return fmt.Sprintf("delegate: the acceptance list holds %d items, at most %d: keep the %d checks that show the work is done", n, policy.MaxCardAcceptance, policy.MaxCardAcceptance)
}

// maxDelegateBrief bounds a delegate call's brief.
const maxDelegateBrief = 16 << 10

// ProofsFiler files a prover's tests (the file_proofs tool): factoryd
// checks each entry on its own against the proofs the plan owes and files
// each that passes, which runs at main once the session has ended.
// Implemented by Factoryd; tests substitute a fake.
type ProofsFiler interface {
	FileProofs(ctx context.Context, taskID string, proofs []ProofIn) (ProofsFiled, error)
}

// ProofsFiled is a filing's answer: its number, every finding that refused
// an entry, the proofs it filed, those the plan still owes and how many of
// the plan's proofs are stored.
type ProofsFiled struct {
	Filing   int      `json:"filing"`
	Findings []string `json:"findings"`
	Filed    []string `json:"filed,omitempty"`
	Owed     []string `json:"owed,omitempty"`
	Stored   int      `json:"stored,omitempty"`
	Gated    bool     `json:"gated,omitempty"`
}

// AnswerFiler files a session's answer object (the file_screening,
// file_repro and the planner's file_spec, file_criteria, file_cards,
// file_replan and file_revert tools, and the cards step's draft tools
// put_card, plan_list, plan_read and plan_drop): factoryd checks it and
// stores it. Implemented by Factoryd; tests substitute a fake.
type AnswerFiler interface {
	FileAnswer(ctx context.Context, taskID, tool string, answer json.RawMessage) (AnswerFiled, error)
}

// AnswerFiled is an answer filing's result: the findings that refused it,
// none when it is stored, and the text a draft tool answers. Gated: the
// findings refused the call before its answer was read, each with its own
// way on, so the refusal asks for no call again.
type AnswerFiled struct {
	Findings []string `json:"findings"`
	Text     string   `json:"text,omitempty"`
	Gated    bool     `json:"gated,omitempty"`
}

// DeploymentReader reads a Deployment of the task's project as the cluster
// reports it (the deployment_health tool). Implemented by Factoryd; tests
// substitute a fake.
type DeploymentReader interface {
	DeploymentHealth(ctx context.Context, taskID, deployment, namespace string) (string, error)
}

// CILogReader reads the log of one CI job of the task's own repository, a
// part of it (the ci_log tool). Implemented by Factoryd; tests substitute a
// fake.
type CILogReader interface {
	CILog(ctx context.Context, taskID string, in CILogIn) (string, error)
}

// ImageLooker has the task's vision model look at one image (the
// analyze_image tool). Implemented by Factoryd; tests substitute a fake.
type ImageLooker interface {
	LookAtImage(ctx context.Context, taskID string, in AnalyzeImageIn) (string, error)
}

// Digester has the Small model answer an ask over one workspace file (the
// digest tool): its answer and the number of Small calls it took.
// Implemented by Factoryd; tests substitute a fake.
type Digester interface {
	Digest(ctx context.Context, taskID string, in DigestIn) (string, int, error)
}

// CodeStater writes the text of the code_stats tool for one repository.
// Implemented by codehealth.Store; tests substitute a fake.
type CodeStater interface {
	Stats(ctx context.Context, repository, path string, detail bool, now time.Time) (string, error)
}

// Briefer reads a session's card brief at factoryd (GET /worker/brief),
// stores there the text session session's first model call got (POST
// /worker/session-brief) and reads factoryd's refusal of the session's
// hand-in (GET /worker/hand-in). Implemented by Factoryd; tests substitute
// a fake.
type Briefer interface {
	Brief(ctx context.Context, taskID string) (string, error)
	StoreSessionBrief(ctx context.Context, taskID, session, text string) error
	HandIn(ctx context.Context, taskID string) (string, error)
}

// Escalation is what an agent asks: a human (escalate: the
// question, why, what the agent would do and the answers it offers), the
// issue's author (request_info: the question, what it tried, what it
// needs), the factory for a tool (request_tool: the tool, what for) or
// the check-in for a cut of its card (request_cut: why, and the parts) or
// for its close (request_close: why, and the evidence), or the factory for the
// revert of a merged card (revert_card: the card, and why).
type Escalation struct {
	Kind           string   `json:"kind"`
	Question       string   `json:"question"`
	Reason         string   `json:"reason,omitempty"`
	Recommendation string   `json:"recommendation,omitempty"`
	Choices        []string `json:"choices,omitempty"`
	// Choice is the number from 1 of the choice the agent recommends, 0
	// for none.
	Choice int      `json:"choice,omitempty"`
	Tried  string   `json:"tried,omitempty"`
	Needs  string   `json:"needs,omitempty"`
	Tool   string   `json:"tool,omitempty"`
	Need   string   `json:"need,omitempty"`
	Parts  []string `json:"parts,omitempty"`
	// Evidence is what shows that the card needs no change (request_close).
	Evidence string `json:"evidence,omitempty"`
	// Card is the number of the merged card whose work comes off main
	// (revert_card).
	Card int64 `json:"card,omitempty"`
}

// Escalation kinds.
const (
	KindEscalation  = "escalation"
	KindInfoRequest = "info_request"
	KindMissingTool = "missing_tool"
	KindCut         = "cut"
	KindClose       = "close"
	KindRevert      = "revert"
)

var (
	_ Escalator        = (*Factoryd)(nil)
	_ ProofsFiler      = (*Factoryd)(nil)
	_ AnswerFiler      = (*Factoryd)(nil)
	_ DeploymentReader = (*Factoryd)(nil)
	_ ImageLooker      = (*Factoryd)(nil)
	_ Digester         = (*Factoryd)(nil)
	_ Briefer          = (*Factoryd)(nil)
)

// Factoryd is the gateway's client to factoryd's internal endpoint.
type Factoryd struct {
	BaseURL string // http://factoryd.factory.svc.cluster.local:8080
	Token   string // the shared bearer (secret factory/gateway-factoryd)
	HTTP    *http.Client
	// RetryFor and RetryEvery bound the retries while factoryd restarts (0:
	// up to factorydLastTry before the call's end, and factorydRetryEvery)
	RetryFor, RetryEvery time.Duration
}

const (
	factorydRetryEvery = time.Second
	factorydRetryMost  = 5 * time.Second
	// factorydLastTry is what a call's waits leave for its last try.
	factorydLastTry = 30 * time.Second
)

type beganKey struct{}

// fromCaller puts on each request's context when its caller sent it: what
// the identity proxy waited (policy.HeaderWaited) counts.
func fromCaller(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		waited, _ := time.ParseDuration(r.Header.Get(policy.HeaderWaited))
		began := time.Now().Add(-min(max(waited, 0), policy.ToolCallLimit))
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), beganKey{}, began)))
	})
}

// beganOf is when the caller of ctx's request sent it, now for a context
// of no request.
func beganOf(ctx context.Context) time.Time {
	if began, ok := ctx.Value(beganKey{}).(time.Time); ok {
		return began
	}
	return time.Now()
}

// ask posts body to path at factoryd. It ends FactorydTimeout after its
// caller sent the request, before the caller gives up and asks again. A
// try that again takes is made again while ctx stands; a try in flight,
// which factoryd may be carrying out, runs to its end or timeout.
func (f *Factoryd) ask(ctx context.Context, path string, timeout time.Duration, again func(error) bool, body any) (b []byte, err error) {
	end := beganOf(ctx).Add(FactorydTimeout)
	waits := retry.Waits{By: end.Add(-factorydLastTry), First: cmp.Or(f.RetryEvery, factorydRetryEvery), Most: factorydRetryMost}
	if f.RetryFor > 0 {
		waits.By = time.Now().Add(f.RetryFor)
	}
	err = retry.Do(ctx, waits, again, func() error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), min(timeout, time.Until(end)))
		defer cancel()
		b, err = call(ctx, f.HTTP, http.MethodPost, f.BaseURL+path, http.Header{"Authorization": {"Bearer " + f.Token}}, body)
		return err
	})
	return b, err
}

// unserved: no handler of factoryd saw the request, so a write too is safe
// to send again. The connection was refused, or factoryd, whose work does
// not run, answered 503 with Retry-After before any handler. Another 5xx
// and a cut answer are none of these: the write may have happened.
func unserved(err error) bool {
	var pe *providerError
	return retry.Unsent(err) || errors.As(err, &pe) && pe.status == http.StatusServiceUnavailable && pe.retryAfter
}

// Escalate hands the agent's ask over. A restarting factoryd is
// unreachable, or has no live session until the retried one reattaches
// (roadmap 222, item 2): the ask waits for it.
func (f *Factoryd) Escalate(ctx context.Context, taskID string, e Escalation) error {
	timeout := escalationTimeout
	if e.Kind == KindRevert { // factoryd tries the revert on a clone of main first
		timeout = FactorydTimeout
	}
	_, err := f.ask(ctx, "/internal/escalations", timeout, escalateRetries, struct {
		TaskID string `json:"task_id"`
		Escalation
	}{taskID, e})
	return err
}

// escalateRetries: a factoryd unreachable, erring or without the live
// session (409) is retried. A refusal of the escalation itself is not, nor
// a try that ran out of time, which factoryd may have taken.
func escalateRetries(err error) bool {
	var pe *providerError
	if !errors.As(err, &pe) {
		return !errors.Is(err, context.DeadlineExceeded)
	}
	return pe.status >= 500 || pe.status == http.StatusConflict
}

func (f *Factoryd) Delegate(ctx context.Context, taskID string, d Delegation) (Delegated, error) {
	var res Delegated
	b, err := f.ask(ctx, "/internal/delegations", escalationTimeout, unserved,
		struct {
			TaskID string `json:"task_id"`
			Delegation
		}{taskID, d})
	if err != nil {
		return res, err
	}
	err = json.Unmarshal(b, &res)
	return res, err
}

func (f *Factoryd) FileProofs(ctx context.Context, taskID string, proofs []ProofIn) (ProofsFiled, error) {
	var res ProofsFiled
	b, err := f.ask(ctx, "/internal/proofs", escalationTimeout, unserved,
		struct {
			TaskID string    `json:"task_id"`
			Proofs []ProofIn `json:"proofs"`
		}{taskID, proofs})
	if err != nil {
		return res, err
	}
	err = json.Unmarshal(b, &res)
	return res, err
}

func (f *Factoryd) FileAnswer(ctx context.Context, taskID, tool string, answer json.RawMessage) (AnswerFiled, error) {
	var res AnswerFiled
	b, err := f.ask(ctx, "/internal/answers", escalationTimeout, unserved,
		struct {
			TaskID string          `json:"task_id"`
			Tool   string          `json:"tool"`
			Answer json.RawMessage `json:"answer"`
		}{taskID, tool, answer})
	if err != nil {
		return res, err
	}
	err = json.Unmarshal(b, &res)
	return res, err
}

// DeploymentHealth returns factoryd's plain-text report. A refusal comes
// back as an error that is factoryd's one sentence, for the agent to
// correct its call by.
func (f *Factoryd) DeploymentHealth(ctx context.Context, taskID, deployment, namespace string) (string, error) {
	b, err := f.ask(ctx, "/internal/deployment-health", deploymentHealthTimeout, unserved,
		struct {
			TaskID     string `json:"task_id"`
			Deployment string `json:"deployment"`
			Namespace  string `json:"namespace,omitempty"`
		}{taskID, deployment, namespace})
	return factorydText(b, err)
}

// CILog returns factoryd's part of the job's log, as DeploymentHealth its
// report.
func (f *Factoryd) CILog(ctx context.Context, taskID string, in CILogIn) (string, error) {
	b, err := f.ask(ctx, "/internal/ci-log", ciLogTimeout, unserved,
		struct {
			TaskID string `json:"task_id"`
			CILogIn
		}{taskID, in})
	return factorydText(b, err)
}

// LookAtImage returns the vision model's answer on the image in names, as
// DeploymentHealth its report.
func (f *Factoryd) LookAtImage(ctx context.Context, taskID string, in AnalyzeImageIn) (string, error) {
	b, err := f.ask(ctx, "/internal/image-look", imageLookTimeout, unserved,
		struct {
			TaskID string `json:"task_id"`
			AnalyzeImageIn
		}{taskID, in})
	return factorydText(b, err)
}

// Digest returns the Small model's answer over the workspace file in in,
// as LookAtImage its look.
func (f *Factoryd) Digest(ctx context.Context, taskID string, in DigestIn) (string, int, error) {
	b, err := f.ask(ctx, "/internal/digest", FactorydTimeout, unserved,
		struct {
			TaskID string `json:"task_id"`
			DigestIn
		}{taskID, in})
	if err != nil {
		return "", 0, factorydErr(err)
	}
	var res struct {
		Text  string `json:"text"`
		Calls int    `json:"calls"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return "", 0, err
	}
	return res.Text, res.Calls, nil
}

// Brief returns factoryd's text of task taskID's card brief, which its
// session's worker reads.
func (f *Factoryd) Brief(ctx context.Context, taskID string) (string, error) {
	b, err := f.ask(ctx, "/internal/brief", FactorydTimeout, unserved,
		struct {
			TaskID string `json:"task_id"`
		}{taskID})
	return factorydText(b, err)
}

// HandIn reads factoryd's refusal of the hand-in of task taskID's
// session, "" for none.
func (f *Factoryd) HandIn(ctx context.Context, taskID string) (string, error) {
	b, err := f.ask(ctx, "/internal/hand-in", FactorydTimeout, unserved,
		struct {
			TaskID string `json:"task_id"`
		}{taskID})
	return factorydText(b, err)
}

// StoreSessionBrief stores at factoryd text, the first message of task
// taskID's session session, which its worker built.
func (f *Factoryd) StoreSessionBrief(ctx context.Context, taskID, session, text string) error {
	_, err := f.ask(ctx, "/internal/session-brief", FactorydTimeout, unserved,
		struct {
			TaskID  string `json:"task_id"`
			Session string `json:"session"`
			Text    string `json:"text"`
		}{taskID, session, text})
	return factorydErr(err)
}

// factorydText is the text of factoryd's {"text"} answer b; a refusal is
// factoryd's one sentence as the error (factorydErr).
func factorydText(b []byte, err error) (string, error) {
	if err != nil {
		return "", factorydErr(err)
	}
	var res struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return "", err
	}
	return res.Text, nil
}

// factorydRefusal is factoryd's refusal of the request the gateway
// carried for its caller: factoryd's 4xx status and its one sentence.
type factorydRefusal struct {
	status   int
	sentence string
}

func (e *factorydRefusal) Error() string { return e.sentence }

// factorydErr is err of a call to factoryd: a refusal (factorydRefusal) and
// factoryd's 502 (what it asked did not answer) are its one sentence;
// another 5xx says nothing an agent can act on. A 401 refuses the
// gateway's own bearer, so it is no refusal of the caller's request.
func factorydErr(err error) error {
	var pe *providerError
	if !errors.As(err, &pe) {
		return err
	}
	sentence := strings.TrimSpace(pe.body)
	if sentence == "" {
		return fmt.Errorf("factoryd answered %d", pe.status)
	}
	if pe.status/100 == 4 && pe.status != http.StatusUnauthorized {
		return &factorydRefusal{pe.status, sentence}
	}
	if pe.status < 500 || pe.status == http.StatusBadGateway {
		return errors.New(sentence)
	}
	return fmt.Errorf("factoryd answered %d", pe.status)
}

// factorydStatus is the gateway's status for err of a call to factoryd:
// factoryd's refusal of the caller's request at factoryd's status, any
// other failure 502.
func factorydStatus(err error) int {
	var r *factorydRefusal
	if errors.As(err, &r) {
		return r.status
	}
	return http.StatusBadGateway
}

// toolCaller is who an MCP request is for: the task, read per request,
// its session (Identity.Session) and the policy version it is decided
// under.
type toolCaller struct {
	pv      *policy.Version
	task    Task
	session string
	step    string
}

type callerKey struct{}

// callerOf is the caller mcpHandler put on the request's context.
func callerOf(ctx context.Context) *toolCaller {
	c, _ := ctx.Value(callerKey{}).(*toolCaller)
	return c
}

// mcpHandler serves the MCP tools (streamable HTTP, stateless: every
// request stands alone, so any gateway replica serves it) behind the same
// task-JWT check and task lookup as the model path.
func (s *Server) mcpHandler() http.Handler {
	srv := s.toolServer()
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		waits := s.unreached(ctx)
		pv, polErr := s.policyNow(ctx, waits)
		var pid *int64
		if pv != nil {
			pid = &pv.ID
		}
		id, err := s.opts.Auth.Authenticate(r)
		if err != nil {
			s.refuse(w, pid, id.TaskID, "", "refused_auth", err.Error(), "", http.StatusUnauthorized, "authentication_error")
			return
		}
		caller(ctx, id.TaskID)
		if polErr != nil {
			s.refuse(w, pid, id.TaskID, "", "error_policy", polErr.Error(), "", http.StatusServiceUnavailable, "server_error")
			return
		}
		task, ok, err := s.taskNow(ctx, waits, id.TaskID)
		if err != nil {
			s.refuse(w, pid, id.TaskID, "", "error_store", err.Error(), "", http.StatusInternalServerError, "server_error")
			return
		}
		if !ok {
			s.refuse(w, pid, id.TaskID, "", "refused_task_unknown", "no task row for "+id.TaskID, "", http.StatusNotFound, "invalid_request_error")
			return
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(ctx, callerKey{}, &toolCaller{pv: pv, task: task, session: id.Session, step: r.Header.Get("X-Factory-Step")})))
	})
}

type ScrapeIn struct {
	URL string `json:"url" jsonschema:"the http(s) page to fetch"`
}

type SearchIn struct {
	Query string `json:"query" jsonschema:"the search query"`
	Limit int    `json:"limit,omitempty" jsonschema:"results, 1 to 10 (default 5)"`
}

type ReplicateIn struct {
	Model   string         `json:"model" jsonschema:"the model as owner/name"`
	Version string         `json:"version,omitempty" jsonschema:"the 64-hex version id, default the latest"`
	Input   map[string]any `json:"input" jsonschema:"the model's input object"`
}

type FalIn struct {
	Endpoint string         `json:"endpoint" jsonschema:"the fal endpoint id, e.g. fal-ai/any-llm"`
	Input    map[string]any `json:"input" jsonschema:"the endpoint's input object"`
}

type EscalateIn struct {
	Question       string `json:"question" jsonschema:"what the human must answer or decide"`
	Reason         string `json:"reason"`
	Recommendation string `json:"recommendation" jsonschema:"what you would do and why, at most 2000 bytes"`
	// a choice a button cannot carry is refused; a list factoryd cannot offer is
	// dropped there
	Choices []string `json:"choices,omitempty" jsonschema:"2 to 5 short answers in plain words, each at most 60 characters, the human picks with one click; always leave free text possible"`
	Choice  string   `json:"choice,omitempty" jsonschema:"the choice you recommend, by label or number from 1"`
}

type RequestInfoIn struct {
	Question string `json:"question" jsonschema:"one question for the issue's author"`
	Tried    string `json:"tried" jsonschema:"what you tried to reproduce or find the fault"`
	Needs    string `json:"needs" jsonschema:"one sentence: what information would let you go on"`
}

type RequestToolIn struct {
	Tool string `json:"tool" jsonschema:"its Debian package or binary name, such as chromium, ffmpeg or python3"`
	Need string `json:"need" jsonschema:"what this card needs it for"`
}

type RequestCutIn struct {
	Reason string   `json:"reason" jsonschema:"why the card is bigger than one card should be"`
	Parts  []string `json:"parts" jsonschema:"2 to 5 parts you propose, each one card's work"`
}

type RequestCloseIn struct {
	Reason   string `json:"reason" jsonschema:"why the card needs no change"`
	Evidence string `json:"evidence" jsonschema:"what you ran or read that shows it: the command and its output, or the file and its line"`
}

type RevertCardIn struct {
	Card   int64  `json:"card" jsonschema:"the number of the merged card whose work broke main, such as 12"`
	Reason string `json:"reason" jsonschema:"what its work broke, and why a revert fits better than a fix"`
}

type ProofsIn struct {
	Proofs []ProofIn `json:"proofs" jsonschema:"one entry per criterion and extra promise your brief lists"`
}

type ProofIn struct {
	Criterion string `json:"criterion" jsonschema:"the criterion's or extra promise's id"`
	Path      string `json:"path" jsonschema:"the test file, relative to the repository's root"`
	Suite     string `json:"suite" jsonschema:"the package bash check test runs, such as ./proofs/size_bound"`
	Name      string `json:"name" jsonschema:"the test's name, such as TestSizeBound"`
	Code      string `json:"code,omitempty" jsonschema:"the test file's whole content, which the sandbox reads from path"`
	Artifact  string `json:"artifact,omitempty" jsonschema:"for a judgement or human criterion: the file the test writes under CHECK_ARTIFACTS"`
}

// maxProofsCall is the code one file_proofs call may carry, summed.
const maxProofsCall = 512 << 10

type DeploymentHealthIn struct {
	Deployment string `json:"deployment" jsonschema:"the Deployment's name, a DNS-1123 subdomain such as web-api"`
	Namespace  string `json:"namespace,omitempty" jsonschema:"a DNS-1123 label; omit to look in each of the project's namespaces"`
}

// CILogIn is the ci_log tool's input. Job is the job's number (a JSON
// number) or its name (a JSON string), left open in the schema because a
// list of two types is one some models' tool calls refuse.
type CILogIn struct {
	Run      int64 `json:"run" jsonschema:"the run's number, the N of /actions/runs/N"`
	Job      any   `json:"job" jsonschema:"the job's number as in its page link /jobs/<n>, counting from 0, or the job's name"`
	FromLine int   `json:"from_line,omitempty" jsonschema:"the line to read from, 1 or more; omit to read from the start"`
}

type AnalyzeImageIn struct {
	Path      string `json:"path,omitempty" jsonschema:"a workspace image file, such as your screenshot: absolute under /workspace or relative to the repository"`
	CardImage string `json:"card_image,omitempty" jsonschema:"an image on the card's issue or comments: its name, such as img1.png, or its /attachments/ link"`
	Ask       string `json:"ask,omitempty" jsonschema:"what to look for, at most 2000 characters; omit to have the image described"`
}

// The bounds of an image look's arguments.
const (
	maxImagePath = 4096
	maxCardImage = 512
	maxImageAsk  = 2000
)

type DigestIn struct {
	Path string `json:"path" jsonschema:"a workspace text file: absolute under /workspace or relative to the repository"`
	Ask  string `json:"ask,omitempty" jsonschema:"what you need from the file, at most 2000 characters; omit for a summary"`
}

// TaskCostsIn is the task_costs tool's input: without task_id the
// caller's own figures, with it those of that task of the caller's
// project, a read of the classes that supervise.
type TaskCostsIn struct {
	TaskID string `json:"task_id,omitempty" jsonschema:"another task of your project, a read for supervising classes (a plan session); omit for your own figures"`
}

// taskCostsAnswer is the task_costs tool's answer: the figures of the
// task it read.
type taskCostsAnswer struct {
	TaskID       string  `json:"task_id"`
	BudgetEUR    float64 `json:"budget_eur"`
	SpentEUR     float64 `json:"spent_eur"`
	RemainingEUR float64 `json:"remaining_eur"`
	Calls        int     `json:"calls"`
	PromptTokens int     `json:"prompt_tokens"`
	CachedTokens int     `json:"cached_tokens"`
	OutputTokens int     `json:"output_tokens"`
}

// CodeStatsIn is the code_stats tool's input.
type CodeStatsIn struct {
	Path   string `json:"path" jsonschema:"File or folder, relative to the repository root. \".\" is the whole repository."`
	Detail bool   `json:"detail,omitempty" jsonschema:"true: every number. Default: only the numbers where this path is among the project's 10 worst."`
}

// The bounds of a digest's arguments.
const (
	maxDigestPath = 4096
	maxDigestAsk  = 2000
)

// plainArrays is T's input schema with each list of strings or proofs a
// plain array: the inferred type list ["null", "array"] is one some
// models' tool calls refuse.
func plainArrays[T any]() *jsonschema.Schema {
	proof, err := jsonschema.For[ProofIn](nil)
	if err != nil {
		panic(err)
	}
	s, err := jsonschema.For[T](&jsonschema.ForOptions{TypeSchemas: map[reflect.Type]*jsonschema.Schema{
		reflect.TypeFor[[]string]():  {Type: "array", Items: &jsonschema.Schema{Type: "string"}},
		reflect.TypeFor[[]ProofIn](): {Type: "array", Items: proof}}})
	if err != nil {
		panic(err)
	}
	return s
}

// withBriefLines is s with the schema text of a brief's fields, the same
// three lines at every filing door.
func withBriefLines(s *jsonschema.Schema) *jsonschema.Schema {
	for name, line := range map[string]string{"title": writingguide.TitleLine, "why": writingguide.WhyLine, "summary": writingguide.SummaryLine} {
		s.Properties[name].Description = line
	}
	return s
}

// withAskLine is s with the escalate reason's line, the story the
// escalate skill asks for.
func withAskLine(s *jsonschema.Schema) *jsonschema.Schema {
	s.Properties["reason"].Description = writingguide.EscalateReasonLine
	return s
}

var (
	delegateSchema = withBriefLines(plainArrays[DelegateIn]())
	escalateSchema = withAskLine(plainArrays[EscalateIn]())
	cutSchema      = plainArrays[RequestCutIn]()
	proofsSchema   = plainArrays[ProofsIn]()
	proofsAsked    = withoutCode(plainArrays[ProofsIn]())
)

// withoutCode is s, the proofs' schema, as the model reads it: each proof
// without its code, which the sandbox adds from the file at its path.
func withoutCode(s *jsonschema.Schema) *jsonschema.Schema {
	delete(s.Properties["proofs"].Items.Properties, "code")
	return s
}

// maxQuestion bounds an escalation's question and reason and an
// information request's fields; maxRecommendation the recommendation.
const (
	maxQuestion       = 4000
	maxRecommendation = 2000
)

// maxChoices and maxChoicesBytes bound the choices passed on to factoryd,
// which checks each one where it stores them.
const (
	maxChoices      = 5
	maxChoicesBytes = 1 << 10
)

// toolServer is the MCP server every request shares: each handler reads
// its caller from the request's context. A list holds what the caller's
// classes allow; a call they, its caps or its headroom do not allow is
// refused with the reason, as a tool error the agent reads.
func (s *Server) toolServer() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "factory-tools", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolWebScrape, Description: "A page holds the answer - changelog, docs, an error's explanation? Fetch it as markdown."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ScrapeIn) (*mcp.CallToolResult, any, error) {
			return s.paid(ctx, callerOf(ctx), policy.ToolWebScrape, s.scrape(callerOf(ctx), in)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolWebSearch, Description: "Repository and module proxy do not settle a library's current behaviour? Search the web here."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in SearchIn) (*mcp.CallToolResult, any, error) {
			return s.paid(ctx, callerOf(ctx), policy.ToolWebSearch, s.search(callerOf(ctx), in)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolReplicate, Description: "Run a Replicate model on an input and wait up to about a minute for its output. Paid and capped per task; a refusal names the cap."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ReplicateIn) (*mcp.CallToolResult, any, error) {
			return s.paid(ctx, callerOf(ctx), policy.ToolReplicate, s.replicate(callerOf(ctx), in)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolFal, Description: "Run a fal.ai endpoint on an input and return its output. Paid and capped per task; a refusal names the cap."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in FalIn) (*mcp.CallToolResult, any, error) {
			return s.paid(ctx, callerOf(ctx), policy.ToolFal, s.fal(callerOf(ctx), in)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolEscalate, Description: "Decision or access you cannot settle yourself? Ask here with 2 to 5 choices. Your session ends. Higher levels answer, up to a human, and the card goes on.", InputSchema: escalateSchema},
		func(ctx context.Context, _ *mcp.CallToolRequest, in EscalateIn) (*mcp.CallToolResult, any, error) {
			return s.escalate(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolRequestInfo, Description: "Issue lacks a fact only its author knows? Ask the author here, do not guess. Say what you tried, what you need."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in RequestInfoIn) (*mcp.CallToolResult, any, error) {
			return s.requestInfo(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolRequestTool, Description: "Check needs a program the sandbox lacks? Name its Debian package and why. Your work is pushed, the sandbox's image gets the program, the card starts again."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in RequestToolIn) (*mcp.CallToolResult, any, error) {
			return s.requestTool(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolRequestCut, Description: "You see more work than one card should carry? Say why, name 2 to 5 parts. Your work is pushed, the planner makes cards for the rest.", InputSchema: cutSchema},
		func(ctx context.Context, _ *mcp.CallToolRequest, in RequestCutIn) (*mcp.CallToolResult, any, error) {
			return s.requestCut(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolRequestClose, Description: "Card needs no change, because its fault is gone or its work is already on main? Say why, show the evidence. The check-in reads your record, then closes the card or tells you to go on."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in RequestCloseIn) (*mcp.CallToolResult, any, error) {
			return s.requestClose(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolRevertCard, Description: "One merged card broke main, and its fix is not small or not clear? Name the card here. Your session ends, the factory puts the revert of its merge on your branch in place of your commits, and once that lands the card's work is filed again. At a conflict you get the commit to revert by hand."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in RevertCardIn) (*mcp.CallToolResult, any, error) {
			return s.revertCard(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolDelegate, Description: "Found work this card does not need, but someone should do? File it here as a new card, move on. A cheaper model builds it after your card merges.", InputSchema: delegateSchema},
		func(ctx context.Context, _ *mcp.CallToolRequest, in DelegateIn) (*mcp.CallToolResult, any, error) {
			return s.delegate(ctx, callerOf(ctx), in), nil, nil
		})
	// raw, since the sandbox's proxy adds each proof's code to the call after the model named its path
	proofs, err := proofsSchema.Resolve(nil)
	if err != nil {
		panic(err)
	}
	srv.AddTool(&mcp.Tool{Name: policy.ToolFileProofs, Description: "Name each test by criterion, path, suite and name; the sandbox sends each file as it is on disk. " +
		"Each test is filed on its own, or refused with its reason, and the answer lists what the plan still owes. A filed test is kept by the factory; " +
		"nothing else of this sandbox outlives the session. Once nothing is owed the session ends, and the factory runs each filed test at main.", InputSchema: proofsAsked},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var in ProofsIn
			if err := schemaRefusal(proofs, req.Params.Arguments); err != nil {
				return toolError(fmt.Sprintf("%s refused:\n- the arguments break %s's schema: %v. Give each proof's fields within the schema", policy.ToolFileProofs, policy.ToolFileProofs, err)), nil
			}
			if err := json.Unmarshal(req.Params.Arguments, &in); err != nil {
				return toolError(fmt.Sprintf("%s refused:\n- the arguments do not decode: %v", policy.ToolFileProofs, err)), nil
			}
			return s.fileProofs(ctx, callerOf(ctx), in), nil
		})
	mcp.AddTool(srv, filingTool[answers.ScreeningAnswer](policy.ToolFileScreening, "File your verdict on the issue. A stored verdict is your answer: end the session. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.ScreeningAnswer) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolFileScreening, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.ReproAnswer](policy.ToolFileRepro, "Call it before you end when an alert filed this card, or when you fixed a fault no command shows. "+
		"File `command`, the command that shows the fault, or `not_reproduced`, the fault in words. The gate reads this session's last filing. Your session goes on."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.ReproAnswer) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolFileRepro, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.FindingAnswer](policy.ToolAnswerFinding, "Answer a review finding of your card by its id: fixed, once your change addresses it, or refuted, with the evidence that shows it wrong. "+
		"Code reads each evidence when you file. The next review judges your answers, not your last message. Your session goes on."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.FindingAnswer) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolAnswerFinding, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.SpecAnswer](policy.ToolFileSpec, "File the stored spec, its stages and your questions. A stored spec is your answer: end the session. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.SpecAnswer) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolFileSpec, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.CriteriaAnswer](policy.ToolFileCriteria, "File the stored criteria. Stored criteria are your answer: end the session. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.CriteriaAnswer) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolFileCriteria, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.CardsAnswer](policy.ToolFileCards, "File the stored cards and your questions. A stored plan is your answer: end the session. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.CardsAnswer) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolFileCards, in), nil, nil
		})
	// raw, since a put names only the fields it sets: a typed decode would hand factoryd every field
	for _, raw := range []struct {
		tool *mcp.Tool
		of   string
	}{
		{putSchema[answers.SpecPut](policy.ToolPutSpec, "Store the spec's fields and the plan's summary, all or some. Give the fields to set; the rest stay. Free."), "the spec's"},
		{putSchema[answers.StagePut](policy.ToolPutStage, "Store one stage of the plan, new or changed: a block of work with its own cards and gate. Give the id and the fields to set; the rest stay. Free.", "id"), "the stage's"},
		{putSchema[answers.Criterion](policy.ToolPutCriterion, "Store one criterion, new or changed. A criterion states a property of the software that stays true after the card. Give the id and the fields to set; the rest stay. Free.", "id"), "the criterion's"},
		{putSchema[answers.Card](policy.ToolPutCard, "Store one card's row, new or changed: every field but its brief. Give the key and the fields to set; the rest stay. Free.", "key"), "the card's"},
		{filingTool[answers.ReplanAnswer](policy.ToolFileReplan, "File the replan: the draft's spec, stages, criteria and cards in place of the plan's, and your questions. A stored plan is your answer: end the session. Free."), "the replan's"},
	} {
		name := raw.tool.Name
		args, err := raw.tool.InputSchema.(*jsonschema.Schema).Resolve(nil)
		if err != nil {
			panic(err)
		}
		srv.AddTool(raw.tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if err := schemaRefusal(args, req.Params.Arguments); err != nil {
				return toolError(fmt.Sprintf("%s refused:\n- the arguments break %s's schema: %v. Give %s fields within the schema", name, name, err, raw.of)), nil
			}
			return s.fileAnswer(ctx, callerOf(ctx), name, req.Params.Arguments), nil
		})
	}
	mcp.AddTool(srv, filingTool[answers.BriefWrite](policy.ToolWriteBrief, "Store one card's whole brief, in place of the one stored. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.BriefWrite) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolWriteBrief, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.BriefEdit](policy.ToolEditBrief, "Replace one passage of a card's stored brief. The rest stays. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.BriefEdit) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolEditBrief, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.PlanList](policy.ToolPlanList, "The draft's rows, whether each card's brief is stored, and what the filing would still refuse. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.PlanList) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolPlanList, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.PlanRead](policy.ToolPlanRead, "Read one item of the draft, or every one of a kind, with its state and findings. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.PlanRead) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolPlanRead, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.PlanDrop](policy.ToolPlanDrop, "Drop one item from the draft, with the reason it is needless. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.PlanDrop) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolPlanDrop, in), nil, nil
		})
	mcp.AddTool(srv, filingTool[answers.RevertAnswer](policy.ToolFileRevert, "File the merged cards whose work comes off main. A stored list is your answer: end the session. Free."),
		func(ctx context.Context, _ *mcp.CallToolRequest, in answers.RevertAnswer) (*mcp.CallToolResult, any, error) {
			return s.fileAnswer(ctx, callerOf(ctx), policy.ToolFileRevert, in), nil, nil
		})
	srv.AddTool(manualTool(nil), func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var in struct {
			Topic string `json:"topic"`
		}
		json.Unmarshal(req.Params.Arguments, &in) // #nosec G104 -- a non-object answer is a call with no topic
		return s.manualRead(callerOf(ctx), in.Topic), nil
	})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolTaskCosts, Description: "Read the task's costs: budget, spent and remaining EUR, the number of model calls and their prompt, cached and output tokens. Free."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in TaskCostsIn) (*mcp.CallToolResult, any, error) {
			return s.taskCosts(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolCodeStats, Description: codehealth.ToolAbout},
		func(ctx context.Context, _ *mcp.CallToolRequest, in CodeStatsIn) (*mcp.CallToolResult, any, error) {
			return s.codeStats(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolDeploymentHealth, Description: "Pod of this project crashing or restarting? Read the deployment's state: pods, restarts, last terminations, the hour's events."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in DeploymentHealthIn) (*mcp.CallToolResult, any, error) {
			return s.deploymentHealth(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolCILog, Description: "Read the log of one CI job of this repository: run is the run's number, job the job's number or name. Long logs come in parts: from_line reads on."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in CILogIn) (*mcp.CallToolResult, any, error) {
			return s.ciLog(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolAnalyzeImage, Description: "Image in the issue or your work? Vision model describes it - say what to look for."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in AnalyzeImageIn) (*mcp.CallToolResult, any, error) {
			return s.analyzeImage(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolDigest, Description: "File too long to read whole? Ask one question about it here. Small model reads it - only the answer enters your context."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in DigestIn) (*mcp.CallToolResult, any, error) {
			return s.digest(ctx, callerOf(ctx), in), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: policy.ToolStoreImages, Description: "Read which images the factory's image store holds, and how your project's template writes one. " +
		"Use it before you change a base image in a Dockerfile or a deploy manifest, and when an image build cannot find its base image."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in StoreImagesIn) (*mcp.CallToolResult, any, error) {
			return s.storeImages(callerOf(ctx), in), nil, nil
		})
	if s.opts.Cloud != nil {
		s.addCloudTools(srv)
	}
	srv.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			c := callerOf(ctx)
			if call, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok {
				if res := s.gate(ctx, callerOf(ctx), call.Name); res != nil {
					return res, nil
				}
			}
			res, err := next(ctx, method, req)
			if list, ok := res.(*mcp.ListToolsResult); ok {
				list.Tools = slices.DeleteFunc(list.Tools, func(t *mcp.Tool) bool { return !c.allows(t.Name) })
				if i := slices.IndexFunc(list.Tools, func(t *mcp.Tool) bool { return t.Name == policy.ToolManual }); i >= 0 {
					list.Tools[i] = manualTool(c)
				}
			}
			return res, err
		}
	})
	return srv
}

// manualTool is the manual tool as c's step lists it: its topics are the
// step's. nil is the tool every server registers, before any caller.
func manualTool(c *toolCaller) *mcp.Tool {
	t := &mcp.Tool{Name: policy.ToolManual, Description: "Learn about the factory you work in: the card flow, the card states, the gates and how a plan becomes a feature.", InputSchema: &jsonschema.Schema{Type: "object"}}
	if c == nil {
		return t
	}
	if m, ok := prompts.ManualTool(c.step, c.change()); ok {
		t.Description = m.Description
		if b, err := json.Marshal(m.Parameters); err == nil {
			json.Unmarshal(b, t.InputSchema) // #nosec G104 -- the bytes are a marshalled schema, which always parse
		}
	}
	return t
}

// change is the project's change to the caller's step, without the tools
// of a skill that the task is not admitted to.
func (c *toolCaller) change() policy.StepChange {
	change := c.pv.StepChangeOf(c.task.Repository, c.step)
	change.RemoveTools = slices.Concat(change.RemoveTools, slices.DeleteFunc(prompts.SkillTools(c.step), c.allows))
	return change
}

// gate answers the first call of a tool with instructions in a session
// with the skill's text in place of running it, and nil for every other
// call: the session has the text once the manual tool or a tool of the
// same skill gave it. A read or a record that fails lets the call run, so
// a broken store never hands the text out on every call.
func (s *Server) gate(ctx context.Context, c *toolCaller, tool string) *mcp.CallToolResult {
	skill, text, ok := prompts.Gate(c.step, tool, c.change())
	if !ok || !c.allows(tool) || c.task.Status != "running" {
		return nil
	}
	has, err := s.opts.Store.HasAudit(ctx, c.task.ID, c.session, skill, DecisionSkillRead, DecisionSkillHanded)
	if err != nil {
		log.Printf("read the skills of session %s (task %s): %v", c.session, c.task.ID, err) // #nosec G706 -- both ids are the verified JWT's
	}
	if has || err != nil {
		return nil
	}
	if s.audited(c, tool, DecisionSkillHanded, skill, &c.task.SpentEUR, nil, "") != nil {
		return nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// allows is the one admission check of a tool, for tools/list and for
// every call: no refusal (refusal).
func (c *toolCaller) allows(tool string) bool {
	return c.refusal(tool) == ""
}

// refusal is why the task may not call tool, "" when it may: none of its
// classes lists it, the card may not call it (policy.CardToolRefusal), or it is
// deployment_health and the task's project lists no namespaces
// (policy.OffersTool).
func (c *toolCaller) refusal(tool string) string {
	_, p, _ := c.pv.ProjectOf(c.task.Repository)
	refusal := policy.CardToolRefusal(c.task.Source, c.task.ToolImage, tool)
	switch {
	case !c.pv.Document.AllowsTool(c.task.Classes, tool):
		return fmt.Sprintf("%s is not allowed for capability classes %q under policy version %d", tool, c.task.Classes, c.pv.ID)
	case refusal != "":
		return refusal
	case !policy.OffersTool(tool, p.Namespaces):
		return "this card's project lists no namespaces, so nothing of it runs in the cluster to read. " +
			"Go on without `deployment_health`. If the card needs a deployment's health, ask a human with `escalate`"
	}
	return ""
}

// paidCall is one paid tool call. prepare validates the arguments and
// prices the call's worst case, before any hold: an error refuses the
// call (refused_arguments or refused_price). run calls the provider and
// returns the agent's text and the cost, nil when unknown.
type paidCall struct {
	prepare func(ctx context.Context) (worst float64, refusal, reason string)
	run     func(ctx context.Context) (text string, cost *float64, err error)
}

// paid runs a paid tool call: the task is running, one of its classes
// allows the tool, its worst case is priced, held against the tool's caps
// and the task and day headroom, then the provider is called and the real
// cost (the hold when unknown) booked with the task's spend, audited
// under the policy version.
func (s *Server) paid(ctx context.Context, c *toolCaller, tool string, p paidCall) *mcp.CallToolResult {
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	toolCap, _ := c.pv.Document.ToolCap(c.task.Classes, tool)
	text, err := s.runPaid(ctx, c, tool, toolCap, p)
	var refused *toolRefusal
	switch {
	case err == nil:
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
	case errors.As(err, &refused):
		return s.refuseTool(c, tool, refused.decision, refused.reason)
	default:
		return toolError(err.Error())
	}
}

// runPaid holds, runs and books one paid tool call for either door: the
// call's worst case is held against the caps the caller read, the
// provider runs under the hold, and the real cost (the hold when unknown)
// is booked with the task's spend and audited under the policy version. A
// refusal comes back as a *toolRefusal; a failure is already audited.
func (s *Server) runPaid(ctx context.Context, c *toolCaller, tool string, toolCap policy.ToolCap, p paidCall) (string, error) {
	if c.task.Status != "running" {
		return "", &toolRefusal{"refused_task_status", "the task is " + c.task.Status}
	}
	return s.runHeld(ctx, c, tool, toolCap, p)
}

// runHeld is runPaid on a task of any status the hold takes
// (policy.TakesHold): a label step's call runs for a card before its
// session.
func (s *Server) runHeld(ctx context.Context, c *toolCaller, tool string, toolCap policy.ToolCap, p paidCall) (string, error) {
	worst, decision, reason := p.prepare(ctx)
	if decision != "" {
		return "", &toolRefusal{decision, reason}
	}
	project, projectEUR := c.pv.ProjectCap(c.task.Repository)
	req := policy.HoldRequest{
		TaskID: c.task.ID, Kind: policy.KindTool, Ref: tool, Session: c.session, EUR: worst, Cap: toolCap,
		DayEUR:   c.pv.Document.Budget.DayEUR,
		MonthEUR: c.pv.Document.Budget.MonthEUR,
		Project:  project, ProjectEUR: projectEUR,
	}
	if c.session != "" {
		// a session's paid tool call holds the card's gate reserve out
		// as any of its calls does, the planner's among them; the
		// callers with no session (the checkin) keep the full headroom
		req.ReserveEUR = c.pv.Document.Limits.GateReserve()
	}
	hold, err := s.takeHold(ctx, s.unreached(ctx), req)
	var refusal *policy.Refusal
	if errors.As(err, &refusal) {
		return "", &toolRefusal{refusal.Decision, refusal.Reason}
	}
	if err != nil {
		s.auditTool(c, tool, "error_store", err.Error(), nil, nil)
		return "", fmt.Errorf("the factory could not reserve the call's cost: %w", err)
	}
	ctx, up := s.tel.startCall(ctx, c.task, "tool", tool, hold.EUR)
	defer up.end()
	// a disconnecting agent must not cut a call the provider bills; the
	// connectors' client timeouts bound it
	up.asked = true
	text, cost, callErr := p.run(context.WithoutCancel(ctx))
	up.status = toolStatus(callErr)
	decision, note := "allowed", ""
	if cost == nil {
		note = fmt.Sprintf("; cost not reported, booked the hold %s EUR", textutil.EUR(hold.EUR))
	}
	if callErr != nil {
		decision, note = "error_tool", callErr.Error()+note
	}
	// the provider billed whether or not the agent is still listening; a
	// cost past the hold (the arguments were bounded to it) is booked in
	// full, so the caps refuse the next call from the true headroom
	s.release(hold, cost, policy.Usage{}, func(b policy.Booking, err error, waited bool) {
		if err != nil {
			note += fmt.Sprintf("; hold %d not released: %v", hold.ID, err)
			log.Printf("task %s: tool %s: hold %d not released: %v", c.task.ID, tool, hold.ID, err) // #nosec G706 -- the task id is the stored row's, found by the verified caller; tool is one of the policy constants
			b.Spent = c.task.SpentEUR
		}
		if !waited {
			up.booked(b.Booked, b.OverHold)
		}
		s.auditBooked(c, tool, decision, strings.TrimPrefix(note, "; "), &b.Spent, &hold.EUR, b.OverHold)
	})
	if callErr != nil {
		return "", fmt.Errorf("%s failed: %w", tool, callErr)
	}
	return text, nil
}

// toolRefusal is a paid tool call the policy refused before the provider
// ran; the doors word it for their callers.
type toolRefusal struct{ decision, reason string }

func (e *toolRefusal) Error() string { return e.decision + ": " + e.reason }

// maxDoorBody bounds a chat tool door request body: a query or a URL.
const maxDoorBody = maxURL + 1024

// handleChatTool is factoryd's tool door: the factoryd shared token on
// the factory-task header, as the completions door's identity check, runs
// one of the chat block's web tools on the chat task's account under its
// chat.tools caps, or a label step's call of the label model (policy.Label)
// on its card's account for a purpose the policy's labels name. The agent
// door at /mcp admits sandbox JWTs only; no sandbox opens this one.
func (s *Server) handleChatTool(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	waits := s.unreached(ctx)
	pv, polErr := s.policyNow(ctx, waits)
	var pid *int64
	if pv != nil {
		pid = &pv.ID
	}
	if !s.factorydBearer(r) {
		s.refuse(w, pid, r.Header.Get(HeaderFactoryTask), auditFactoryd, "refused_auth",
			"the chat's tool door accepts the factoryd shared token, not a sandbox token", "", http.StatusUnauthorized, "authentication_error")
		return
	}
	taskID := r.Header.Get(HeaderFactoryTask)
	if taskID == "" {
		s.refuse(w, pid, "", auditFactoryd, "refused_auth",
			"a factoryd call names its task in "+HeaderFactoryTask, "", http.StatusBadRequest, "invalid_request_error")
		return
	}
	if polErr != nil {
		s.refuse(w, pid, taskID, auditFactoryd, "error_policy", polErr.Error(), "", http.StatusServiceUnavailable, "server_error")
		return
	}
	task, ok, err := s.taskNow(ctx, waits, taskID)
	switch {
	case err != nil:
		s.refuse(w, pid, taskID, auditFactoryd, "error_store", err.Error(), "", http.StatusInternalServerError, "server_error")
		return
	case !ok:
		s.refuse(w, pid, taskID, auditFactoryd, "refused_task_unknown", "no task row for "+taskID, "", http.StatusNotFound, "invalid_request_error")
		return
	}
	tool := r.PathValue("tool")
	name, project, _ := pv.ProjectOf(task.Repository)
	c := &toolCaller{pv: pv, task: task}
	toolCap, listed := pv.Document.ChatOf(project).Tools[tool]
	ref, limit, run, where := tool, int64(maxDoorBody), s.runPaid, "chat.tools of "+cmp.Or(name, "the policy")
	reason := ""
	switch {
	case tool == policy.Label:
		// factoryd's label steps, on the card's own account
		purpose := r.Header.Get(HeaderFactoryPurpose)
		ref, limit, run, toolCap, where = policy.LedgerRef(purpose, policy.Label), int64(MaxLabelBody), s.runHeld, labelCap, "labels"
		if _, ok := pv.Document.Labels[purpose]; !ok {
			reason = fmt.Sprintf("the policy names the label model for no purpose %q: labels.%s in policy.yaml names it", purpose, purpose)
		}
	case !slices.Contains(task.Classes, policy.ClassChat):
		reason = "the web tools serve the chat task, and " + task.ID + " is not one"
	case !listed:
		reason = tool + " is not in the chat block's tools (chat.tools)"
	}
	if reason != "" {
		s.auditTool(c, ref, "refused_capability",
			fmt.Sprintf("%s on %s: %s (%s under policy version %d)", ref, task.ID, reason, where, pv.ID),
			&task.SpentEUR, nil)
		w.Header().Set(HeaderDecision, "refused_capability")
		writeError(w, http.StatusForbidden, "permission_error", reason)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		s.refuse(w, pid, taskID, auditFactoryd, "refused_arguments", err.Error(), "", http.StatusBadRequest, "invalid_request_error")
		return
	}
	refuseArgs := func(reason string) {
		s.auditTool(c, ref, "refused_arguments", reason, &task.SpentEUR, nil)
		w.Header().Set(HeaderDecision, "refused_arguments")
		writeError(w, http.StatusBadRequest, "invalid_request_error", reason)
	}
	if int64(len(body)) > limit {
		refuseArgs(fmt.Sprintf("the body is over %d bytes, the most the %s door reads: send a shorter one", limit, tool))
		return
	}
	var p paidCall
	switch tool {
	case policy.ToolWebSearch:
		var in SearchIn
		if json.Unmarshal(body, &in) != nil {
			refuseArgs("the body is not a `web_search` call: `{\"query\": string, \"limit\": 1 to 10}`")
			return
		}
		p = s.search(c, in)
	case policy.ToolWebScrape:
		var in ScrapeIn
		if json.Unmarshal(body, &in) != nil {
			refuseArgs("the body is not a `web_scrape` call: `{\"url\": string}`")
			return
		}
		p = s.scrape(c, in)
	case policy.Label:
		var in LabelIn
		if json.Unmarshal(body, &in) != nil {
			refuseArgs("label: the body is not a label call: send `{\"question\": string, \"choices\": [{\"name\", \"means\"}], \"input\": the state}`")
			return
		}
		p = s.label(c, in, len(body))
	}
	text, err := run(ctx, c, ref, toolCap, p)
	var refused *toolRefusal
	switch {
	case err == nil:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, text) // #nosec G104,G705 -- best-effort response write; served as text/plain, a browser renders the answer as text, not HTML
	case errors.As(err, &refused):
		s.auditTool(c, ref, refused.decision, refused.reason, &task.SpentEUR, nil)
		w.Header().Set(HeaderDecision, refused.decision)
		status, typ := http.StatusPaymentRequired, "budget_exceeded"
		switch refused.decision {
		case "refused_arguments":
			status, typ = http.StatusBadRequest, "invalid_request_error"
		case "refused_task_status":
			status, typ = http.StatusConflict, "invalid_request_error"
		}
		writeError(w, status, typ, refused.reason)
	default:
		writeError(w, http.StatusBadGateway, "upstream_error", err.Error())
	}
}

func toolError(msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}
}

// refuseTool audits a refusal and tells the agent it was the policy, not
// the tool. A refusal of the call's arguments names the corrected call,
// which is the fitting action; any other is not retried.
func (s *Server) refuseTool(c *toolCaller, tool, decision, reason string) *mcp.CallToolResult {
	s.auditTool(c, tool, decision, reason, &c.task.SpentEUR, nil)
	tail := ". The tool did not run. Do not retry this call."
	if decision == "refused_arguments" {
		tail = ". The tool did not run."
	}
	return toolError("refused by policy (" + decision + "): " + strings.TrimSuffix(reason, ".") + tail)
}

// refuseBrief audits factoryd's refusal of a brief and hands its lines to
// the agent whole: each names a fault and its fix, and the corrected call
// files.
func (s *Server) refuseBrief(c *toolCaller, tool, lines string) *mcp.CallToolResult {
	s.auditTool(c, tool, RefusedBrief, lines, &c.task.SpentEUR, nil)
	return toolError(lines)
}

func (s *Server) auditTool(c *toolCaller, tool, decision, reason string, spend, hold *float64) {
	s.auditBooked(c, tool, decision, reason, spend, hold, "")
}

// auditBooked audits a tool call after its booking, with the booking's
// over-hold flag.
func (s *Server) auditBooked(c *toolCaller, tool, decision, reason string, spend, hold *float64, overHold string) {
	_ = s.audited(c, tool, decision, reason, spend, hold, overHold)
}

// audited writes a tool call's audit row and returns the store's error,
// which it logs.
func (s *Server) audited(c *toolCaller, tool, decision, reason string, spend, hold *float64, overHold string) error {
	err := s.opts.Store.InsertAudit(context.Background(), AuditRow{
		TaskID: c.task.ID, Session: c.session, Step: c.step, Decision: decision, Reason: reason, Tool: tool, SpendEUR: spend,
		PolicyVersion: &c.pv.ID, HoldEUR: hold, OverHold: overHold,
	})
	if err != nil {
		log.Printf("insert audit row (task %s, tool %s, decision %s): %v", c.task.ID, tool, decision, err) // #nosec G706 -- the task id is the stored row's, found by the verified JWT; tool and decision are constants
	}
	return err
}

func refusedArgs(reason string) (float64, string, string) { return 0, "refused_arguments", reason }
func refusedPrice(err error) (float64, string, string)    { return 0, "refused_price", err.Error() }

// perCredit books Firecrawl credits at the policy's price; nil credits
// (not reported) leave the cost unknown, a 4xx with none cost nothing.
func perCredit(eur float64, credits *int, err error) *float64 {
	if credits != nil {
		v := float64(*credits) * eur
		return &v
	}
	if billedNothing(err) {
		return &zero
	}
	return nil
}

// maxURL and maxQuery bound web_scrape's url and web_search's query.
const (
	maxURL   = 2048
	maxQuery = 1000
)

// publicTLD is a top-level label of the public DNS: letters, or an IDN.
var publicTLD = regexp.MustCompile(`^([a-z]{2,63}|xn--[a-z0-9-]{1,59})$`)

// localTLDs never resolve on the public internet.
var localTLDs = []string{"localhost", "local", "internal", "lan", "home", "corp", "arpa", "test", "invalid", "example"}

// publicURL refuses what Firecrawl can only fail on or must never be
// pointed at: IP literals (loopback, RFC 1918, link-local, metadata and
// their numeric spellings), single-label and cluster or private names.
func publicURL(raw string) error {
	if len(raw) > maxURL {
		return fmt.Errorf("url is longer than %d bytes", maxURL)
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("url must be an absolute http(s) URL")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	labels := strings.Split(host, ".")
	tld := labels[len(labels)-1]
	if len(labels) < 2 || !publicTLD.MatchString(tld) || slices.Contains(localTLDs, tld) {
		return fmt.Errorf("url host %q is not a public DNS name (IP addresses, local and cluster names are refused)", u.Hostname())
	}
	return nil
}

func (s *Server) scrape(c *toolCaller, in ScrapeIn) paidCall {
	fc := c.pv.Document.Prices.Firecrawl
	return paidCall{
		prepare: func(context.Context) (float64, string, string) {
			if err := publicURL(in.URL); err != nil {
				return refusedArgs(err.Error())
			}
			return float64(fc.ScrapeCredits) * fc.EURPerCredit, "", ""
		},
		run: func(ctx context.Context) (string, *float64, error) {
			text, credits, err := s.opts.Firecrawl.Scrape(ctx, in.URL)
			return text, perCredit(fc.EURPerCredit, credits, err), err
		},
	}
}

// maxSearchResults bounds a search; Firecrawl bills 2 credits per 10.
const maxSearchResults = 10

func (s *Server) search(c *toolCaller, in SearchIn) paidCall {
	fc := c.pv.Document.Prices.Firecrawl
	limit := in.Limit
	if limit == 0 {
		limit = 5
	}
	return paidCall{
		prepare: func(context.Context) (float64, string, string) {
			if strings.TrimSpace(in.Query) == "" || len(in.Query) > maxQuery {
				return refusedArgs(fmt.Sprintf("query must be 1 to %d bytes", maxQuery))
			}
			if limit < 1 || limit > maxSearchResults {
				return refusedArgs(fmt.Sprintf("limit must be 1 to %d", maxSearchResults))
			}
			return float64(fc.SearchCredits) * fc.EURPerCredit, "", ""
		},
		run: func(ctx context.Context) (string, *float64, error) {
			text, credits, err := s.opts.Firecrawl.Search(ctx, in.Query, limit)
			return text, perCredit(fc.EURPerCredit, credits, err), err
		},
	}
}

func (s *Server) replicate(c *toolCaller, in ReplicateIn) paidCall {
	rp := c.pv.Document.Prices.Replicate
	var rate float64
	return paidCall{
		prepare: func(context.Context) (float64, string, string) {
			if !replicateModel.MatchString(in.Model) || (in.Version != "" && !replicateVersion.MatchString(in.Version)) {
				return refusedArgs("model must be owner/name and version, when given, a 64-hex version id")
			}
			if in.Input == nil {
				return refusedArgs("input must be a JSON object")
			}
			sku, ok := rp.Models[in.Model]
			if !ok {
				return 0, "refused_price", fmt.Sprintf("replicate model %s has no hardware in the policy (prices.replicate.models), so its cost cannot be bounded", in.Model)
			}
			if rate = rp.EURPerSecond[sku]; rate <= 0 {
				return 0, "refused_price", fmt.Sprintf("replicate hardware %s has no rate in the policy", sku)
			}
			return rate * rp.MaxSeconds, "", ""
		},
		// the version lookup runs under the hold: the shared key does no
		// work the task's request cap does not count
		run: func(ctx context.Context) (string, *float64, error) {
			version, err := s.opts.Replicate.Version(ctx, in.Model, in.Version)
			if err != nil {
				return "", &zero, err
			}
			text, seconds, err := s.opts.Replicate.Predict(ctx, version, in.Input, rp.MaxSeconds)
			var cost *float64
			switch {
			case seconds != nil:
				v := *seconds * rate
				cost = &v
			case billedNothing(err):
				cost = &zero
			}
			return text, cost, err
		},
	}
}

func (s *Server) fal(c *toolCaller, in FalIn) paidCall {
	var price falPrice
	var input map[string]any
	return paidCall{
		prepare: func(ctx context.Context) (float64, string, string) {
			if !falEndpoint.MatchString(in.Endpoint) || strings.Contains(in.Endpoint, "..") {
				return refusedArgs("endpoint must be a fal endpoint id such as fal-ai/any-llm")
			}
			if in.Input == nil {
				return refusedArgs("input must be a JSON object")
			}
			var err error
			if price, err = s.opts.Fal.Price(ctx, in.Endpoint); err != nil {
				return refusedPrice(err)
			}
			worst, err := falWorst(price, c.pv.Document.Prices.Fal)
			if err != nil {
				return refusedPrice(err)
			}
			input = in.Input
			if price.unit == falUnitMegapixels {
				if input, err = falBoundImages(in.Input, c.pv.Document.Prices.Fal.MaxMegapixels); err != nil {
					return refusedArgs(err.Error())
				}
			}
			return worst, "", ""
		},
		run: func(ctx context.Context) (string, *float64, error) {
			text, units, err := s.opts.Fal.Run(ctx, in.Endpoint, input, price.unit)
			var cost *float64
			switch {
			case err == nil && units != nil:
				v := *units * price.unitPrice
				cost = &v
			case billedNothing(err):
				cost = &zero
			}
			return text, cost, err
		},
	}
}

// escalationTimeout bounds one try of a filing at factoryd.
const escalationTimeout = 30 * time.Second

// deploymentHealthTimeout bounds one try of the read at factoryd.
const deploymentHealthTimeout = 20 * time.Second

// ciLogTimeout bounds one try of the read of a job's log at factoryd, which reads it
// from Forgejo whole.
const ciLogTimeout = 30 * time.Second

// imageLookTimeout bounds one try of an image look at factoryd: the image's read and
// the vision call, whose answer the policy holds at 4096 tokens, inside
// opencode's MCP timeout.
const imageLookTimeout = 145 * time.Second

// FactorydTimeout bounds every hand-over to factoryd (the gateway's
// Factoryd client) with its retries, so each answer reaches the harness inside
// policy.ToolCallLimit; the longest is a digest, whose reads and parts
// factoryd keeps within policy.DigestBudget.
const FactorydTimeout = policy.ToolCallLimit - 10*time.Second

// admitTool refuses a tool the task may not call, with why (refusal).
func (s *Server) admitTool(c *toolCaller, tool string) *mcp.CallToolResult {
	if why := c.refusal(tool); why != "" {
		return s.refuseTool(c, tool, "refused_capability", why)
	}
	return nil
}

// escalate hands the agent's question to factoryd, which stops the session
// the way a supervisor's escalate does. Free, for the classes that list it.
func (s *Server) escalate(ctx context.Context, c *toolCaller, in EscalateIn) *mcp.CallToolResult {
	tool := policy.ToolEscalate
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	q, why, rec := strings.TrimSpace(in.Question), strings.TrimSpace(in.Reason), strings.TrimSpace(in.Recommendation)
	for _, f := range []struct {
		name, value, empty string
		max                int
	}{
		{"question", q, "ask the one question a human must answer", maxQuestion},
		{"reason", why, "tell the story in three short lines: what was planned, what happened with its numbers and exact error text, and what is left", maxQuestion},
		{"recommendation", rec, "give the fact that decides it for you", maxRecommendation},
	} {
		if f.value == "" {
			return s.refuseTool(c, tool, "refused_arguments", "escalate: "+f.name+" is empty: "+f.empty)
		}
		if len(f.value) > f.max {
			return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("escalate: %s holds %d bytes, at most %d: shorten it", f.name, len(f.value), f.max))
		}
	}
	if n := strings.Count(q, "\n") + 1; n > 1 {
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("escalate: the question holds %d lines, 1 is needed: keep the question and move the rest to reason", n))
	}
	if n := strings.Count(q, "?"); n > 1 {
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("escalate: the question holds %d questions, 1 is needed: ask the one whose answer decides the other", n))
	}
	choices, size := in.Choices, 0
	switch n := len(choices); {
	case n == 0:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("escalate: 0 choices, 2 to %d are needed: give each course of action as one choice", maxChoices))
	case n == 1:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("escalate: 1 choice, 2 to %d are needed: add the course of action you would not take", maxChoices))
	case n > maxChoices:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("escalate: %d choices, 2 to %d are needed: merge two, or drop the weakest", n, maxChoices))
	}
	for _, ch := range choices {
		size += len(ch)
		// a choice is a button a human reads: the agent writes it again
		if faults := writingguide.ChoiceFaults(ch); len(faults) > 0 {
			return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf(
				"choice %q: %s Each choice is a short answer in plain words, at most %d characters.", ch, strings.Join(faults, " "), writingguide.MaxChoice))
		}
	}
	pick, refusal := pickOf(strings.TrimSpace(in.Choice), choices)
	if refusal != "" {
		return s.refuseTool(c, tool, "refused_arguments", refusal)
	}
	if size > maxChoicesBytes {
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("escalate: the choices hold %d bytes, at most %d: shorten them", size, maxChoicesBytes))
	}
	if pick == 0 {
		// the session's second call without a choice goes on with no button marked
		refused, err := s.opts.Store.HasAudit(ctx, c.task.ID, c.session, policy.EscalateChoiceMissing, "refused_arguments")
		if err != nil {
			log.Printf("task %s: read the session's refused escalate calls: %v", c.task.ID, err) // #nosec G706 -- the task id is the verified JWT's
		}
		if err == nil && !refused {
			return s.refuseTool(c, tool, "refused_arguments", policy.EscalateChoiceMissing)
		}
	}
	return s.handOver(ctx, c, tool, Escalation{Kind: KindEscalation, Question: q, Reason: why, Recommendation: rec, Choices: choices, Choice: pick}, "escalated",
		"escalated; this session will end. Policy decides who answers; an ask nothing settles always reaches a human, and the task resumes with the answer. Stop working now.")
}

// pickOf is the number from 1 of the one of choices pick names, by its
// label or its number; 0 for no pick, and a refusal naming the choices
// for a pick that names none of them.
func pickOf(pick string, choices []string) (int, string) {
	if pick == "" {
		return 0, ""
	}
	if n, err := strconv.Atoi(pick); err == nil && n >= 1 && n <= len(choices) {
		return n, ""
	}
	if i := slices.IndexFunc(choices, func(c string) bool { return strings.TrimSpace(c) == pick }); i >= 0 {
		return i + 1, ""
	}
	named := make([]string, len(choices))
	for i, c := range choices {
		named[i] = fmt.Sprintf("%d %q", i+1, strings.TrimSpace(c))
	}
	list := named[len(named)-1]
	if len(named) > 1 {
		list = strings.Join(named[:len(named)-1], ", ") + " or " + list
	}
	return 0, fmt.Sprintf("choice %q names none of your choices: name one by label or number, %s.", pick, list)
}

// requestInfo hands the agent's information request to factoryd, which
// stops the session and asks the issue's author on the issue. Free, for
// the classes that list it.
func (s *Server) requestInfo(ctx context.Context, c *toolCaller, in RequestInfoIn) *mcp.CallToolResult {
	tool := policy.ToolRequestInfo
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	q, tried, needs := strings.TrimSpace(in.Question), strings.TrimSpace(in.Tried), strings.TrimSpace(in.Needs)
	if q == "" || tried == "" || needs == "" || len(q) > maxQuestion || len(tried) > maxQuestion || len(needs) > maxQuestion {
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("pass question, tried and needs, each of at most %d bytes", maxQuestion))
	}
	return s.handOver(ctx, c, tool, Escalation{Kind: KindInfoRequest, Question: q, Tried: tried, Needs: needs}, "info_requested",
		"asked the issue's author; this session will end. The task resumes with the author's answer. Stop working now.")
}

// requestTool hands the agent's request for a tool to factoryd, which
// stops the session and parks the card on an image with the tool. Free,
// for the classes that list it.
func (s *Server) requestTool(ctx context.Context, c *toolCaller, in RequestToolIn) *mcp.CallToolResult {
	tool := policy.ToolRequestTool
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	name, need := strings.TrimSpace(in.Tool), strings.TrimSpace(in.Need)
	if refusal := policy.ToolAskRefusal(name, need); refusal != "" {
		return s.refuseTool(c, tool, "refused_arguments", refusal)
	}
	return s.handOver(ctx, c, tool, Escalation{Kind: KindMissingTool, Tool: name, Need: need}, "tool_requested",
		"asked for "+name+"; this session will end. Your work in progress is pushed; the card restarts on an image with the tool once it is built, "+
			"or the next session is told why not. Stop working now.")
}

// requestCut hands the agent's ask to cut its card to factoryd, whose
// check-in judges it while the session goes on. Free, for the classes that
// list it.
func (s *Server) requestClose(ctx context.Context, c *toolCaller, in RequestCloseIn) *mcp.CallToolResult {
	tool := policy.ToolRequestClose
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	why, evidence := strings.TrimSpace(in.Reason), strings.TrimSpace(in.Evidence)
	if refusal := policy.CloseAskRefusal(why, evidence); refusal != "" {
		return s.refuseTool(c, tool, "refused_arguments", refusal)
	}
	return s.handOver(ctx, c, tool, Escalation{Kind: KindClose, Reason: why, Evidence: evidence}, "close_requested",
		"asked to close the card; the check-in judges it. Go on with the work until it answers.")
}

// revertCard hands the revert of a merged card to factoryd, which stops the
// session once the revert applies. Free, for the classes that list it.
func (s *Server) revertCard(ctx context.Context, c *toolCaller, in RevertCardIn) *mcp.CallToolResult {
	tool := policy.ToolRevertCard
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	why := strings.TrimSpace(in.Reason)
	if refusal := policy.RevertAskRefusal(in.Card, why); refusal != "" {
		return s.refuseTool(c, tool, "refused_arguments", refusal)
	}
	return s.handOver(ctx, c, tool, Escalation{Kind: KindRevert, Card: in.Card, Reason: why}, "revert_requested",
		fmt.Sprintf("the merge of card #%d reverts cleanly; this session will end. The factory puts the revert on this card's branch in place of what it holds, and opens the pull request. Stop working now.", in.Card))
}

func (s *Server) requestCut(ctx context.Context, c *toolCaller, in RequestCutIn) *mcp.CallToolResult {
	tool := policy.ToolRequestCut
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	why, parts := strings.TrimSpace(in.Reason), make([]string, len(in.Parts))
	for i, p := range in.Parts {
		parts[i] = strings.TrimSpace(p)
	}
	if refusal := policy.CutAskRefusal(why, parts); refusal != "" {
		return s.refuseTool(c, tool, "refused_arguments", refusal)
	}
	return s.handOver(ctx, c, tool, Escalation{Kind: KindCut, Reason: why, Parts: parts}, "cut_requested",
		"asked to cut the card; the check-in judges it. Go on with the work until it answers.")
}

// manualRead answers the manual tool. The topic factory is the factory
// manual from internal/manual, the one source the project agent's manual
// reads too. Any other topic is a skill of the session's step, and the read
// is audited so that the gate knows the session holds the text. No topic is
// the list of topics, or the factory manual for a step with no skill.
// Free, for the classes that list it.
func (s *Server) manualRead(c *toolCaller, topic string) *mcp.CallToolResult {
	tool := policy.ToolManual
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	text := manual.Text()
	if _, topics := prompts.ManualTool(c.step, c.change()); topic == "" && topics {
		text = prompts.ManualIndex(c.step, c.change())
	} else if topic != "" && topic != prompts.ManualFactory {
		skill, body, ok := prompts.Skill(c.step, topic, c.change())
		if !ok {
			return s.refuseTool(c, tool, "refused_arguments", body)
		}
		s.auditTool(c, tool, DecisionSkillRead, skill, &c.task.SpentEUR, nil)
		text = body
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// taskCosts answers the caller's own figures, or those of a named task
// of the caller's project for the classes that supervise (a plan
// session). Free, for the classes that list it.
func (s *Server) taskCosts(ctx context.Context, c *toolCaller, in TaskCostsIn) *mcp.CallToolResult {
	tool := policy.ToolTaskCosts
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	task := c.task
	if id := strings.TrimSpace(in.TaskID); id != "" {
		if !slices.ContainsFunc(c.task.Classes, func(name string) bool {
			class, ok := c.pv.Document.Classes[name]
			return ok && class.Session == policy.SessionPlan
		}) {
			return s.refuseTool(c, tool, "refused_capability",
				"`task_id` is a read for supervising classes (a plan session): omit it for your own figures")
		}
		named, ok, err := s.opts.Store.Task(ctx, id)
		switch {
		case err != nil:
			s.auditTool(c, tool, "error_store", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
			return toolError(err.Error())
		case !ok:
			return s.refuseTool(c, tool, "refused_arguments", "no such task "+id)
		}
		// the same scoping the chat's card read makes: the named task's
		// repository must resolve to the caller's own project
		project, _, _ := c.pv.ProjectOf(c.task.Repository)
		if namedProject, _, ok := c.pv.ProjectOf(named.Repository); !ok || namedProject != project {
			return s.refuseTool(c, tool, "refused_capability", fmt.Sprintf("task %s is not in your project", id))
		}
		task = named
	}
	totals, ok, err := s.opts.Store.TaskCosts(ctx, task.ID)
	if err != nil {
		s.auditTool(c, tool, "error_store", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
		return toolError(err.Error())
	}
	if !ok {
		return s.refuseTool(c, tool, "refused_arguments", "no such task "+task.ID)
	}
	s.auditTool(c, tool, "costs_read", task.ID, &c.task.SpentEUR, nil)
	b, _ := json.Marshal(taskCostsAnswer{
		TaskID: task.ID, BudgetEUR: task.BudgetEUR, SpentEUR: task.SpentEUR, RemainingEUR: task.BudgetEUR - task.SpentEUR,
		Calls: totals.Calls, PromptTokens: totals.PromptTokens, CachedTokens: totals.CachedTokens, OutputTokens: totals.OutputTokens,
	})
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}

// codeStats reads the stored history of the task's own repository, never
// another. Free, for the classes that list it.
func (s *Server) codeStats(ctx context.Context, c *toolCaller, in CodeStatsIn) *mcp.CallToolResult {
	tool := policy.ToolCodeStats
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	if s.opts.CodeStats == nil {
		return s.refuseTool(c, tool, "refused_capability", "no code statistics are wired")
	}
	text, err := s.opts.CodeStats.Stats(ctx, c.task.Repository, in.Path, in.Detail, s.opts.Now())
	var refusal codehealth.Refusal
	switch {
	case errors.As(err, &refusal):
		return s.refuseTool(c, tool, "refused_arguments", string(refusal))
	case err != nil:
		s.auditTool(c, tool, "error_store", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
		return toolError(err.Error())
	}
	s.auditTool(c, tool, "stats_read", strings.TrimSpace(in.Path), &c.task.SpentEUR, nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

var (
	dnsSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$`)
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
)

// deploymentHealth has factoryd read one Deployment of the task's project.
// Free, for the classes that list it.
func (s *Server) deploymentHealth(ctx context.Context, c *toolCaller, in DeploymentHealthIn) *mcp.CallToolResult {
	tool := policy.ToolDeploymentHealth
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	dep, ns := strings.TrimSpace(in.Deployment), strings.TrimSpace(in.Namespace)
	if len(dep) > 253 || !dnsSubdomain.MatchString(dep) {
		return s.refuseTool(c, tool, "refused_arguments", "pass deployment: a DNS-1123 subdomain of at most 253 bytes (lowercase letters, digits, '-' and '.', starting and ending alphanumeric)")
	}
	if ns != "" && (len(ns) > 63 || !dnsLabel.MatchString(ns)) {
		return s.refuseTool(c, tool, "refused_arguments", "namespace must be omitted or a DNS-1123 label of at most 63 bytes (lowercase letters, digits and '-', starting and ending alphanumeric)")
	}
	text, err := s.opts.DeploymentReader.DeploymentHealth(ctx, c.task.ID, dep, ns)
	if err != nil {
		s.auditTool(c, tool, "error_deployment_health", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
		return toolError(err.Error())
	}
	s.auditTool(c, tool, "deployment_read", dep, &c.task.SpentEUR, nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// ciLog has factoryd read one part of the log of a CI job of the task's own
// repository. Free, for the classes that list it.
func (s *Server) ciLog(ctx context.Context, c *toolCaller, in CILogIn) *mcp.CallToolResult {
	tool := policy.ToolCILog
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	switch j := in.Job.(type) {
	case float64:
		if j < 0 || j != math.Trunc(j) {
			in.Job = nil
		}
	case string:
		in.Job = strings.TrimSpace(j)
		if in.Job == "" {
			in.Job = nil
		}
	default:
		in.Job = nil
	}
	switch {
	case in.Run < 1:
		return s.refuseTool(c, tool, "refused_arguments", "pass run: the run's number, the N of its link /actions/runs/N")
	case in.Job == nil:
		return s.refuseTool(c, tool, "refused_arguments", "pass job: the job's number as in its link /jobs/<n>, counting from 0, or the job's name")
	case in.FromLine < 0:
		return s.refuseTool(c, tool, "refused_arguments", "`from_line` must be 1 or more, or be left out to read from the start")
	}
	text, err := s.opts.CILogReader.CILog(ctx, c.task.ID, in)
	if err != nil {
		s.auditTool(c, tool, "error_ci_log", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
		return toolError(err.Error())
	}
	s.auditTool(c, tool, "ci_log_read", fmt.Sprintf("run %d job %v", in.Run, in.Job), &c.task.SpentEUR, nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// analyzeImage has factoryd look at the image in names with the task's
// vision model. Free, for the classes that list it; the look spends on the
// task's account as a model call.
func (s *Server) analyzeImage(ctx context.Context, c *toolCaller, in AnalyzeImageIn) *mcp.CallToolResult {
	tool := policy.ToolAnalyzeImage
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	in.Path, in.CardImage, in.Ask = strings.TrimSpace(in.Path), strings.TrimSpace(in.CardImage), strings.TrimSpace(in.Ask)
	switch {
	case (in.Path == "") == (in.CardImage == ""):
		return s.refuseTool(c, tool, "refused_arguments", "name exactly one of `path` (a workspace file) and `card_image` (an image on the card's issue)")
	case len(in.Path) > maxImagePath:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("path is longer than %d bytes", maxImagePath))
	case len(in.CardImage) > maxCardImage:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("`card_image` is longer than %d bytes: name the image or paste its /attachments/ link", maxCardImage))
	case utf8.RuneCountInString(in.Ask) > maxImageAsk:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("ask is longer than %d characters", maxImageAsk))
	}
	text, err := s.opts.ImageLooker.LookAtImage(ctx, c.task.ID, in)
	if err != nil {
		s.auditTool(c, tool, "error_image_look", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
		return toolError(err.Error())
	}
	s.auditTool(c, tool, "image_looked", cmp.Or(in.CardImage, in.Path), &c.task.SpentEUR, nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// digest has factoryd read one workspace file and answer the ask over it
// with the Small model. Free, for the classes that list it; the call
// books on the task's account as a model call.
func (s *Server) digest(ctx context.Context, c *toolCaller, in DigestIn) *mcp.CallToolResult {
	tool := policy.ToolDigest
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	in.Path, in.Ask = strings.TrimSpace(in.Path), strings.TrimSpace(in.Ask)
	switch {
	case in.Path == "":
		return s.refuseTool(c, tool, "refused_arguments", "pass path: a workspace text file, absolute under /workspace or relative to the repository")
	case len(in.Path) > maxDigestPath:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("path is longer than %d bytes", maxDigestPath))
	case utf8.RuneCountInString(in.Ask) > maxDigestAsk:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("ask is longer than %d characters: ask for the one thing you need from the file", maxDigestAsk))
	}
	text, calls, err := s.opts.Digester.Digest(ctx, c.task.ID, in)
	if err != nil {
		s.auditTool(c, tool, "error_digest", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
		return toolError(err.Error())
	}
	s.auditTool(c, tool, "digested", fmt.Sprintf("%s, calls: %d", in.Path, calls), &c.task.SpentEUR, nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// fileProofs hands a prover's filing to factoryd, which checks each entry
// against the proofs the plan owes: the answer names what it filed, carries
// every finding back into the session and names what the plan still owes,
// and a filing after which it owes nothing ends the session. The audit
// names the filing and counts its proofs and findings, never their words,
// which may name a hold-out. Free, for the classes that list it.
func (s *Server) fileProofs(ctx context.Context, c *toolCaller, in ProofsIn) *mcp.CallToolResult {
	tool := policy.ToolFileProofs
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	code := 0
	for _, p := range in.Proofs {
		code += len(p.Code)
	}
	switch {
	case len(in.Proofs) == 0:
		return s.refuseTool(c, tool, "refused_arguments", "pass proofs: one entry for each test you file, of a proof your brief lists as owed")
	case code > maxProofsCall:
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("the proofs carry %d bytes of code, and one call carries at most %d", code, maxProofsCall))
	case s.opts.ProofsFiler == nil:
		return s.refuseTool(c, tool, "refused_capability", "no proofs hand-over is wired")
	}
	res, err := s.opts.ProofsFiler.FileProofs(ctx, c.task.ID, in.Proofs)
	if err != nil {
		s.auditTool(c, tool, "error_proofs", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
		return toolError("the filing did not reach factoryd. Call `file_proofs` again with the same tests.")
	}
	if res.Gated {
		s.auditTool(c, tool, "proofs_refused", fmt.Sprintf("filing %d, %d findings", res.Filing, len(res.Findings)), &c.task.SpentEUR, nil)
		return toolError(refusedFindings(tool, res.Findings, res.Gated))
	}
	var b strings.Builder
	if len(res.Filed) > 0 {
		fmt.Fprintf(&b, "filing %d filed %s for the run at main.", res.Filing, textutil.AndList(res.Filed))
	} else {
		fmt.Fprintf(&b, "filing %d filed nothing.", res.Filing)
	}
	if len(res.Findings) > 0 {
		b.WriteString(" Refused:")
		for _, f := range res.Findings {
			b.WriteString("\n- " + strings.TrimPrefix(f, tool+": "))
		}
		b.WriteString("\n")
	} else {
		b.WriteString(" ")
	}
	fmt.Fprintf(&b, "The plan's store holds %s.", textutil.Plural(res.Stored, "proof", "proofs"))
	if len(res.Owed) > 0 {
		fmt.Fprintf(&b, " It still owes %s: file each once its test is written.", textutil.AndList(res.Owed))
	} else {
		b.WriteString(" It owes nothing more: the session ends here. The factory runs each filed test at main once and stores it with its result.")
	}
	outcome := "proofs_filed"
	if len(res.Findings) > 0 {
		outcome = "proofs_refused"
	}
	s.auditTool(c, tool, outcome, fmt.Sprintf("filing %d, %d proofs filed, %d findings, %d owed", res.Filing, len(res.Filed), len(res.Findings), len(res.Owed)), &c.task.SpentEUR, nil)
	if len(res.Findings) > 0 {
		return toolError(b.String())
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: b.String()}}}
}

// filingTool is the tool name files a T answer through: its schema is the
// answer tool's of T.
func filingTool[T any](name, description string) *mcp.Tool {
	b, err := json.Marshal(prompts.AnswerTool(reflect.TypeFor[T]()).Parameters)
	if err != nil {
		panic(err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(b, &schema); err != nil {
		panic(err)
	}
	return &mcp.Tool{Name: name, Description: description, InputSchema: &schema}
}

// putSchema is the tool name stores one T through: the answer tool's
// schema of T with address, the field that names the item, its one
// required field, none for the draft's one spec.
func putSchema[T any](name, description string, address ...string) *mcp.Tool {
	t := filingTool[T](name, description)
	t.InputSchema.(*jsonschema.Schema).Required = address
	return t
}

// schemaRefusal is why raw, a raw tool's arguments, breaks schema, the
// check a typed tool's arguments pass in the SDK; nil when they fit.
func schemaRefusal(schema *jsonschema.Resolved, raw json.RawMessage) error {
	v := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &v); err != nil {
			return err
		}
	}
	return schema.Validate(v)
}

// refusedFindings is tool's refusal of findings, each without the
// "<tool>: " it starts with; a filing, a file_ tool, ends with the way on
// unless its findings are gated, as each names its own.
func refusedFindings(tool string, findings []string, gated bool) string {
	var b strings.Builder
	b.WriteString(tool + " refused:")
	for _, f := range findings {
		b.WriteString("\n- " + strings.TrimPrefix(f, tool+": "))
	}
	if strings.HasPrefix(tool, "file_") && !gated {
		b.WriteString("\nFix each finding and call " + tool + " again.")
	}
	return b.String()
}

// fileAnswer hands a session's answer to factoryd, which checks it against
// the task it answers for: a refusal carries every finding back into the
// session, a stored answer is the session's answer, a stored
// reproduction leaves the session going, and a draft tool's text is its
// answer. Free, for the classes that list the tool.
func (s *Server) fileAnswer(ctx context.Context, c *toolCaller, tool string, answer any) *mcp.CallToolResult {
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	if s.opts.AnswerFiler == nil {
		return s.refuseTool(c, tool, "refused_capability", "no answer hand-over is wired")
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return s.refuseTool(c, tool, "refused_arguments", err.Error())
	}
	res, err := s.opts.AnswerFiler.FileAnswer(ctx, c.task.ID, tool, raw)
	if err != nil {
		s.auditTool(c, tool, "error_answer", textutil.Truncate(err.Error(), 500), &c.task.SpentEUR, nil)
		return toolError("the answer did not reach factoryd: " + err.Error() + ". Call " + tool + " again with the same arguments.")
	}
	if len(res.Findings) > 0 {
		s.auditTool(c, tool, "answer_refused", fmt.Sprintf("%d findings", len(res.Findings)), &c.task.SpentEUR, nil)
		return toolError(refusedFindings(tool, res.Findings, res.Gated))
	}
	s.auditTool(c, tool, "answer_stored", "", &c.task.SpentEUR, nil)
	stored := "stored as this session's answer: the session ends here."
	switch {
	case res.Text != "":
		stored = res.Text
	case tool == policy.ToolFileRepro:
		stored = "Stored. The reproduction gate reads it after your session ends. A new filing replaces it. Carry on with the card."
	case tool == policy.ToolAnswerFinding:
		stored = "Stored. The next review reads it beside the finding. A new answer to the same finding replaces it. Carry on with the card."
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: stored}}}
}

// delegate files the child card with factoryd; the session goes on.
func (s *Server) delegate(ctx context.Context, c *toolCaller, in DelegateIn) *mcp.CallToolResult {
	tool := policy.ToolDelegate
	if c.task.Status != "running" {
		return s.refuseTool(c, tool, "refused_task_status", "the task is "+c.task.Status)
	}
	if r := s.admitTool(c, tool); r != nil {
		return r
	}
	title, brief := strings.TrimSpace(in.Title), strings.TrimSpace(in.Brief)
	if title == "" || len(title) > 255 || brief == "" || len(brief) > maxDelegateBrief {
		return s.refuseTool(c, tool, "refused_arguments", fmt.Sprintf("title (1 to 255 characters) and brief (at most %d bytes) are required", maxDelegateBrief))
	}
	acceptance := slices.DeleteFunc(slices.Clone(in.Acceptance), func(item string) bool { return strings.TrimSpace(item) == "" })
	if len(acceptance) == 0 {
		return s.refuseTool(c, tool, "refused_arguments", NoAcceptance)
	}
	if len(acceptance) > policy.MaxCardAcceptance {
		return s.refuseTool(c, tool, "refused_arguments", TooMuchAcceptance(len(acceptance)))
	}
	if s.opts.Delegator == nil {
		return s.refuseTool(c, tool, "refused_capability", "no delegation hand-over is wired")
	}
	res, err := s.opts.Delegator.Delegate(ctx, c.task.ID, Delegation{Title: in.Title, Why: in.Why, Summary: in.Summary, Brief: brief, Acceptance: acceptance})
	var pe *providerError
	if errors.As(err, &pe) && pe.decision == RefusedBrief {
		return s.refuseBrief(c, tool, strings.TrimSpace(pe.body))
	}
	if err != nil {
		s.auditTool(c, tool, "error_delegate", err.Error(), &c.task.SpentEUR, nil)
		return toolError("the card did not reach factoryd: " + err.Error())
	}
	s.auditTool(c, tool, "delegated", fmt.Sprintf("issue #%d, task %s", res.Issue, res.TaskID), &c.task.SpentEUR, nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{
		Text: fmt.Sprintf("filed as issue #%d (card %s) on the cheap rung; it starts when this card has landed. Carry on with this card.", res.Issue, res.TaskID)}}}
}

// handOver gives factoryd what the agent asks, which stops the session,
// or for a cut asks the check-in.
func (s *Server) handOver(ctx context.Context, c *toolCaller, tool string, e Escalation, decision, answer string) *mcp.CallToolResult {
	if err := s.opts.Escalator.Escalate(ctx, c.task.ID, e); err != nil {
		// factoryd refuses what this session cannot ask, as a report
		// session's request_tool or one whose card cannot park
		var pe *providerError
		switch {
		case errors.As(err, &pe) && pe.status == http.StatusUnprocessableEntity:
			return s.refuseTool(c, tool, "refused_session", strings.TrimSpace(pe.body))
		case errors.As(err, &pe) && pe.decision == RefusedBrief:
			return s.refuseBrief(c, tool, strings.TrimSpace(pe.body))
		}
		s.auditTool(c, tool, "error_escalate", err.Error(), &c.task.SpentEUR, nil)
		return toolError("the escalation did not reach factoryd: " + err.Error())
	}
	asked := e.Question
	switch e.Kind {
	case KindMissingTool:
		asked = e.Tool + ": " + e.Need
	case KindCut, KindClose:
		asked = e.Reason
	case KindRevert:
		asked = fmt.Sprintf("#%d: %s", e.Card, e.Reason)
	}
	s.auditTool(c, tool, decision, textutil.Truncate(asked, 500), &c.task.SpentEUR, nil)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: answer}}}
}
