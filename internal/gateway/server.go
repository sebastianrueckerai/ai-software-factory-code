package gateway

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"

	"golang.org/x/sync/singleflight"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/health"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
)

// Authenticator is implemented by Auth; tests substitute a fake.
type Authenticator interface {
	Authenticate(r *http.Request) (Identity, error)
}

// KeyMinter mints a per-task LiteLLM virtual key for a slot (the task, or
// the task's factoryd slot) limited to models, a non-nil aliases telling
// LiteLLM which model serves each, and blocks a superseded one.
// Implemented by LiteLLM; tests substitute a fake.
type KeyMinter interface {
	Mint(ctx context.Context, slot, taskID string, models []string, aliases map[string]string) (string, error)
	Block(ctx context.Context, key string) error
}

// Pricer is an alias's worst-case price. Implemented by policy.PriceBook.
type Pricer interface {
	Price(ctx context.Context, alias string) (policy.Price, error)
}

var (
	_ Authenticator = (*Auth)(nil)
	_ KeyMinter     = (*LiteLLM)(nil)
	_ Pricer        = (*policy.PriceBook)(nil)
)

// cheaperThan: alias costs less per token than session, the session's
// alias, on some rate and more on none, so a call on it is bounded by the
// session's hold. An alias without a price, or priced the same, is not.
func (s *Server) cheaperThan(ctx context.Context, waits retry.Waits, alias, session string) bool {
	a, err := s.listPrice(ctx, waits, alias)
	if err != nil {
		return false
	}
	b, err := s.listPrice(ctx, waits, session)
	if err != nil {
		return false
	}
	return a.In <= b.In && a.Out <= b.Out && a.CacheRead <= b.CacheRead && (a.In < b.In || a.Out < b.Out)
}

// MaxModelBody caps a model call's body at the trust boundary. Large
// enough for 1M-token contexts (about 4 MB of text). A session's first
// message travels in one, so a session's stored text has the same bound:
// a longer one reached no model.
const MaxModelBody = 16 << 20

// maxBodyBytes is MaxModelBody, a var so tests can lower it.
var maxBodyBytes int64 = MaxModelBody

type ServerOptions struct {
	Auth       Authenticator
	Store      Store
	Minter     KeyMinter
	Prices     Pricer
	LiteLLMURL string
	HTTP       *http.Client     // proxy client; nil = no timeout, streaming-safe
	Now        func() time.Time // the server's clock; nil = time.Now
	// the MCP tools' connectors and the escalation hand-over
	Firecrawl *Firecrawl
	Replicate *Replicate
	Fal       *Fal
	// Labeler is the label model factoryd's label steps ask through the
	// tool door.
	Labeler   *Labeler
	Escalator Escalator
	// ProofsFiler is the file_proofs tool's hand-over to factoryd.
	ProofsFiler ProofsFiler
	// AnswerFiler is the hand-over of the filing tools that store one answer
	// object: file_screening, file_repro, answer_finding and the planner's five.
	AnswerFiler AnswerFiler
	// DeploymentReader is the deployment_health tool's read at factoryd.
	DeploymentReader DeploymentReader
	// CILogReader is the ci_log tool's read at factoryd.
	CILogReader CILogReader
	// ImageLooker is the analyze_image tool's look at factoryd.
	ImageLooker ImageLooker
	// Digester is the digest tool's Small call at factoryd.
	Digester Digester
	// CodeStats is the code_stats tool's read of the stored history.
	CodeStats CodeStater
	// StoreImages is the image store's list, the store_images tool's read;
	// nil is upstream-images.txt as compiled in.
	StoreImages []pins.Image
	// Delegator is the delegate tool's hand-over to factoryd.
	Delegator Delegator
	// Briefs is a session's read of its card's brief at factoryd, and the
	// store of the text the session's first model call got.
	Briefs Briefer
	// Cloud is the commissioning connector (the agent Hetzner project).
	Cloud *Cloud
	// Telemetry receives the spans and metrics; nil = none.
	Telemetry *Telemetry
	// FactorydToken is the gateway-factoryd token: with it factoryd calls a
	// model on a task's account for one of policy.Purposes.
	FactorydToken string
	// Spend prices a call whose caller left or whose upstream was cut from
	// LiteLLM's spend log; the read waits SettleWait (45s) at SettleEvery
	// (5s) for a row.
	Spend       SpendLog
	SettleWait  time.Duration
	SettleEvery time.Duration
	// UnreachedWait (4m) is how long a model call waits for a LiteLLM that
	// takes no connection, UnreachedEvery (1s) its first wait.
	UnreachedWait  time.Duration
	UnreachedEvery time.Duration
}

// factoryd names the task and the purpose of its model calls in these
// headers; the gateway answers a refusal's decision in HeaderDecision.
// ProxyBudgetRefusal opens the reason of a call LiteLLM's proxy-wide budget,
// the outer guard behind budget.month_eur, refused.
const ProxyBudgetRefusal = "litellm proxy budget exceeded (litellm_settings.max_budget, the proxy-wide monthly stop behind budget.month_eur): "

const (
	HeaderFactoryTask    = "X-Factory-Task"
	HeaderFactoryPurpose = "X-Factory-Purpose"
	HeaderDecision       = "X-Gateway-Decision"
	// HeaderUnsent marks the gateway's error for a model call that nothing is
	// booked for, so the same call may go again: it was never sent, since
	// LiteLLM or the database was away, or LiteLLM answered it with a 5xx
	// and no price. A 504 carries no mark: the provider may have run the call
	// past LiteLLM's wait.
	HeaderUnsent = "X-Gateway-Unsent"
	// HeaderFactoryThread names the chat thread a factoryd call serves
	// (roadmap 239): its audit row carries it, the thread's token read.
	HeaderFactoryThread = "X-Factory-Thread"
	// HeaderFactoryCase names the case a factoryd call judges, rung 1's
	// check-in's, whose ledger row then carries it: read behind factoryd's
	// token alone.
	HeaderFactoryCase = "X-Factory-Case"
	// HeaderFactoryFor names the card a factoryd call on another task's
	// account runs for, a check-in's on the project's chat task: its
	// ledger row carries it, read behind factoryd's token alone.
	HeaderFactoryFor = "X-Factory-For"
	// RefusedBrief is the HeaderDecision of factoryd's answer to an
	// agent's filing its door refused: the gateway audits it as such and
	// hands the lines to the agent to correct.
	RefusedBrief = "refused_brief"
	// HeaderFactoryCard names the classes of the card a factoryd call on
	// the project's chat task runs for, comma-separated: the brief's and
	// the check-in's, which the provider-limit hold holds under the card's
	// class (policy.Document.HeldClass).
	HeaderFactoryCard = "X-Factory-Card"
	// HeaderOutputLimit names the output limit an admitted call was
	// forwarded at, what it asked clamped to the alias's limit and the
	// free headroom: the caller of an answer cut at its limit reads the
	// limit it got.
	HeaderOutputLimit = "X-Gateway-Output-Limit"
	// HeaderCost names the cost the gateway books for an unstreamed
	// answer, LiteLLM's figure: the caller reads the ledger's number from
	// it, as a stream's caller reads it from the usage chunk.
	HeaderCost = "X-Gateway-Cost"
)

// RefusedContext is the decision of a call the provider refused for a
// prompt past its context window: typed, so the caller compacts and
// retries (roadmap 239).
const RefusedContext = "refused_context"

// maxThread bounds the thread and the card a call names.
const maxThread = 200

// factorydSA stands for the service account uid of factoryd's key slot.
const factorydSA = "factoryd"

// statusClientCanceled is nginx's "client closed request"; net/http defines
// no constant for it. It answers a call whose caller is already gone
// instead of 5xx, so an alert on 5xx-rate never counts a caller's own
// disconnect as an upstream fault.
const statusClientCanceled = 499

// auditFactoryd is the audit kind of a factoryd call refused before its
// purpose is known; it is no purpose.
const auditFactoryd = "factoryd"

// liveKey is a task's virtual key and what it was minted for: a new run
// or policy version mints a new key (its models follow from the version)
// and retires this one. A retired key is blocked once the calls still
// using it are done, so none of them fails on the block. A key carries no
// budget: the gateway's holds are the budget, and LiteLLM's proxy-wide
// max_budget the backstop.
type liveKey struct {
	key      string
	saUID    string
	version  int64
	inFlight int
	retired  bool
}

type Server struct {
	opts       ServerOptions
	tel        *Telemetry
	http       *http.Client
	mu         sync.Mutex
	keysByTask map[string]*liveKey
	mints      singleflight.Group
	scrub      *redact.Scrubber

	now   func() time.Time
	polMu sync.Mutex
	pol   policy.Version
	polAt time.Time // when pol was read; zero = never

	// the provider-limit class holds, in memory only: a restart forgets
	// them and the first call re-derives the hold from the provider.
	// known are the classes whose freeze rows this process has written or
	// read (endForgottenHold).
	flightMu sync.Mutex
	flights  map[string]*flight // provider account → its calls in flight

	holdMu sync.Mutex
	holds  map[string]*classHold
	known  map[string]bool
}

// PolicyTTL bounds how long the gateway enforces a policy version after
// reading it: a new version is in force within this time.
const PolicyTTL = 30 * time.Second

func NewServer(opts ServerOptions) *Server {
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{}
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.StoreImages == nil {
		opts.StoreImages = pins.Images()
	}
	tel := opts.Telemetry
	if tel == nil {
		tel = noTelemetry()
	}
	return &Server{opts: opts, tel: tel, http: opts.HTTP, keysByTask: map[string]*liveKey{}, holds: map[string]*classHold{}, flights: map[string]*flight{}, known: map[string]bool{}, scrub: redact.New(), now: opts.Now}
}

// classHold is one frozen model class: armed on a dated provider refusal
// and held until the earlier of the provider's reset and now plus policy's
// provider_recheck, so a call after a lapse probes the provider once. The
// gateway holds it in memory: a restart forgets it, the first call
// re-derives it, no store and no migration.
//
// Trace of the reset headers (plan A1 item 2): the stub rig sends a
// failing deployment's reset both as a header and in the body, and the
// parse reads a header first; but LiteLLM forwards the gateway's request
// fields, not the failing deployment's own rate-limit headers, so on a
// real refusal the body pattern is the source and the provider's
// provider_limits entry (zai's tz: Asia/Singapore) says what it writes.
type classHold struct {
	class string
	// until is the lapse moment: the earlier of the reset and the arm
	// plus provider_recheck. A call before it is answered locally.
	until time.Time
	// reset is the answered reset string: the parsed moment plus one
	// minute, RFC 3339.
	reset string
	words string // the provider's own words, answered verbatim
}

// holdFor returns the active hold on class, ending it when it has lapsed:
// the lapse writes a class_resumed event (reset, words) and the next
// arrival probes the provider once. nil when the class holds no hold. A
// lapse whose row the store refuses leaves the hold standing, and the
// next call ends it.
func (s *Server) holdFor(ctx context.Context, task Task, class string) *classHold {
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	h := s.holds[class]
	if h == nil || s.now().Before(h.until) {
		return h
	}
	if err := s.changeHold(ctx, task, class, nil, h); err != nil {
		log.Printf("the %s class's hold lapsed and stays until its row stands (task %s): %v", class, task.ID, err)
		return h
	}
	return nil
}

// armClassHold freezes class until the earlier of reset and now plus
// policy's provider_recheck, writing a class_frozen event on a fresh arm
// or a new reset; an unchanged re-arm stays quiet, factoryd's card reads
// the first event. An arm whose row the store refuses arms nothing: the
// provider's refusal is answered as it is, and the next call meets the
// provider again and arms then.
func (s *Server) armClassHold(ctx context.Context, pv *policy.Version, task Task, class, reset, words string) {
	recheck := pv.Tree.WaitsOf(task.Repository).ProviderRecheck
	if recheck <= 0 {
		recheck = policy.DefaultWaits.ProviderRecheck
	}
	untilReset, err := time.Parse(time.RFC3339, reset)
	if err != nil {
		return
	}
	until := untilReset
	if probe := s.now().Add(recheck); probe.Before(until) {
		until = probe
	}
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	to := &classHold{class: class, until: until, reset: reset, words: words}
	if old := s.holds[class]; old != nil && old.reset == reset {
		s.holds[class] = to
	} else if err := s.changeHold(ctx, task, class, to, nil); err != nil {
		log.Printf("the %s class's hold is not armed without its row (task %s): %v", class, task.ID, err)
	}
}

// ClearClassHold ends class's hold before its lapse, as the retry press
// does: the next call probes the provider. It writes the press's
// class_resumed event on task (reset, words as held), also when no hold
// is armed, as after a restart: the row's place among the class's
// class_frozen rows is what tells factoryd which arms the press answered.
// A row the store refuses is the error, and the hold stays.
func (s *Server) ClearClassHold(ctx context.Context, task Task, class string) error {
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	was := s.holds[class]
	if was == nil {
		was = &classHold{}
	}
	return s.changeHold(ctx, task, class, nil, was)
}

// changeHold is the one way class's hold changes, called with holdMu
// held: to to, armed with its class_frozen row, or to none, ended with
// the class_resumed row of was, the hold that ends. The row is written
// first and the hold changes only when the row stands, both under the
// lock: the rows are what factoryd reads, so they keep the order of the
// hold's changes and no hold stands without its row. eventWriteTimeout
// bounds how long a stalled store holds the lock.
func (s *Server) changeHold(ctx context.Context, task Task, class string, to, was *classHold) error {
	kind, row := "class_frozen", to
	if to == nil {
		kind, row = "class_resumed", was
	}
	if err := s.insertEvent(ctx, task, kind, class, row.reset, row.words); err != nil {
		return err
	}
	s.known[class] = true
	if to == nil {
		delete(s.holds, class)
	} else {
		s.holds[class] = to
	}
	return nil
}

// endForgottenHold ends a freeze of class that stands in the rows with no
// hold here, one a restart forgot: the call that was just answered says
// the class answers, so it writes the class_resumed row the hold's lapse
// would have written. It reads the rows once for each class, on the first
// answered call; a read or a row the store refuses is tried on the next.
func (s *Server) endForgottenHold(ctx context.Context, task Task, class string) {
	s.holdMu.Lock()
	defer s.holdMu.Unlock()
	if s.known[class] {
		return
	}
	reset, words, stands, err := s.opts.Store.FreezeStands(ctx, class)
	if err == nil && stands {
		err = s.insertEvent(ctx, task, "class_resumed", class, reset, words)
	}
	if err != nil {
		log.Printf("the %s class's freeze rows are not read (task %s): %v", class, task.ID, err)
		return
	}
	s.known[class] = true
}

// eventWriteTimeout bounds one events-table write, made under holdMu,
// which every model call takes.
const eventWriteTimeout = 3 * time.Second

func (s *Server) insertEvent(ctx context.Context, task Task, kind, class, reset, words string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), eventWriteTimeout)
	defer cancel()
	detail := map[string]any{"class": class}
	if reset != "" {
		detail["reset"] = reset
	}
	if words != "" {
		detail["words"] = words
	}
	return s.opts.Store.InsertEvent(ctx, EventRow{Repository: task.Repository, TaskID: task.ID, Kind: kind, Detail: detail})
}

// currentPolicy is the policy version in force, read from Postgres at most
// PolicyTTL ago. The gateway never parses the policy file: factoryd loads
// it, and an unreadable current version refuses every call.
func (s *Server) currentPolicy(ctx context.Context) (*policy.Version, error) {
	s.polMu.Lock()
	defer s.polMu.Unlock()
	if !s.polAt.IsZero() && s.now().Sub(s.polAt) < PolicyTTL {
		v := s.pol
		return &v, nil
	}
	v, ok, err := s.opts.Store.CurrentPolicy(ctx)
	if err != nil {
		return nil, fmt.Errorf("read current policy: %w", err)
	}
	if !ok {
		return nil, errors.New("no policy version loaded")
	}
	// a row this binary cannot read as a policy (one from before the
	// configuration tree) is no policy, not an empty one
	if err := v.Document.Validate(); err != nil {
		return nil, fmt.Errorf("policy version %d: %w", v.ID, err)
	}
	s.pol, s.polAt = v, s.now()
	return &v, nil
}

// Routes is the gateway's full HTTP surface: the model route, the MCP
// tools, the hold-clear door and the pinned healthz shape from
// internal/health.
func (s *Server) Routes(version string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /v1/chat/completions", http.HandlerFunc(s.handleChat))
	mux.Handle("GET /v1/window/{alias}", http.HandlerFunc(s.handleWindow))
	mux.Handle("GET /worker/brief", http.HandlerFunc(s.handleWorkerBrief))
	mux.Handle("GET /worker/hand-in", http.HandlerFunc(s.handleWorkerHandIn))
	mux.Handle("POST /worker/session-brief", http.HandlerFunc(s.handleWorkerSessionBrief))
	mux.Handle("POST /v1/tools/{tool}", http.HandlerFunc(s.handleChatTool))
	mux.Handle("POST /v1/hold/clear", http.HandlerFunc(s.handleHoldClear))
	mux.Handle("/mcp", s.mcpHandler())
	mux.Handle("/healthz", health.Handler("factory-gateway", version))
	return fromCaller(telemetry.Handler(s.tel.tp, "factory-gateway", mux))
}

// bodySlack covers the bytes the output limit adds to the body after the
// hold is taken.
const bodySlack = 64

// handleChat admits a call only if its worst case fits the task's and the
// day's free headroom: the output limit is clamped to what the headroom can
// pay for at the alias's LiteLLM price, and that worst case is held until
// the call's cost is booked. A call must leave room for its output: a
// reasoning model spends tokens thinking before it answers, so a call that
// cannot fit policy.MinCallTokens is refused.
func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	waits := s.unreached(ctx)

	pv, polErr := s.policyNow(ctx, waits)
	var pid *int64
	if pv != nil {
		pid = &pv.ID
	}

	id, purpose, err := s.identify(r)
	if err != nil {
		s.refuse(w, pid, id.TaskID, purpose, "refused_auth", err.Error(), "", http.StatusUnauthorized, "authentication_error")
		return
	}
	caller(ctx, id.TaskID)
	if polErr != nil {
		markUnsent(w, polErr)
		s.refuse(w, pid, id.TaskID, purpose, "error_policy", polErr.Error(), "", http.StatusServiceUnavailable, "server_error")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		s.refuse(w, pid, id.TaskID, purpose, "refused_body", "request body too large or unreadable", "", http.StatusRequestEntityTooLarge, "invalid_request_error")
		return
	}
	chatReq, err := parseChat(body, purpose)
	if err != nil {
		s.refuse(w, pid, id.TaskID, purpose, "refused_body", err.Error(), chatReq.Model, http.StatusBadRequest, "invalid_request_error")
		return
	}
	orderTools(chatReq.fields, prompts.ToolOrder(r.Header.Get("X-Factory-Step")))
	task, ok, err := s.taskNow(ctx, waits, id.TaskID)
	if err != nil {
		markUnsent(w, err)
		s.refuse(w, pid, id.TaskID, purpose, "error_store", err.Error(), chatReq.Model, http.StatusInternalServerError, "server_error")
		return
	}
	if !ok {
		s.refuse(w, pid, id.TaskID, purpose, "refused_task_unknown", "no task row for "+id.TaskID, chatReq.Model, http.StatusNotFound, "invalid_request_error")
		return
	}
	// factoryd's calls run in review too: the hold admits a running or
	// in-review task
	if purpose == "" && task.Status != "running" {
		s.refuse(w, pid, id.TaskID, purpose, "refused_task_status", "task status is "+task.Status+", not running: the card ended or paused, so the session ends. The session's work did not cause it",
			chatReq.Model, http.StatusConflict, "invalid_request_error")
		return
	}

	// the provider-limit hold speaks first: a class frozen by a dated
	// refusal answers every work call locally, no upstream call, until
	// the hold lapses
	var card []string
	if purpose != "" {
		card = strings.Split(r.Header.Get(HeaderFactoryCard), ",")
	}
	held, heldLimit := pv.Document.HeldClass(task.Classes, purpose, chatReq.Model, card)
	held = policyClass(&pv.Document, held)
	if held != "" {
		if h := s.holdFor(ctx, task, held); h != nil {
			s.audit(pid, task.ID, purpose, RefusedProviderLimit,
				"provider limit hold for class "+held+": reset "+h.reset+": "+h.words, chatReq.Model, &task.SpentEUR)
			w.Header().Set(HeaderDecision, RefusedProviderLimit)
			writeProviderLimit(w, held, h.reset, h.words)
			return
		}
	}

	if purpose == "" && !pv.Document.AllowsModel(task.Classes, chatReq.Model) {
		s.refuse(w, pid, id.TaskID, purpose, "refused_capability",
			fmt.Sprintf("model %q is not allowed for capability classes %q under policy version %d", chatReq.Model, task.Classes, pv.ID),
			chatReq.Model, http.StatusForbidden, "permission_error")
		return
	}
	// a stronger model comes only by the climb; a cheaper alias of the
	// class runs on the session's key
	if purpose == "" && chatReq.Model != task.ModelAlias && !s.cheaperThan(ctx, waits, chatReq.Model, task.ModelAlias) {
		s.refuse(w, pid, id.TaskID, purpose, "refused_capability",
			fmt.Sprintf("model %q is not the model %q of the task's session (`tasks.model_alias`). A stronger model comes only by the climb", chatReq.Model, task.ModelAlias),
			chatReq.Model, http.StatusForbidden, "permission_error")
		return
	}
	if want := pv.Document.PurposeModels(task.Classes, purpose); purpose != "" && !slices.Contains(want, chatReq.Model) {
		s.refuse(w, pid, id.TaskID, purpose, "refused_capability",
			fmt.Sprintf("model %q is not among the %s models %q of capability classes %q under policy version %d", chatReq.Model, purpose, want, task.Classes, pv.ID),
			chatReq.Model, http.StatusForbidden, "permission_error")
		return
	}
	served := chatReq.Model
	chatReq.fields["model"] = json.RawMessage(strconv.Quote(served))
	price, err := s.price(ctx, waits, pv, task, served)
	if err != nil {
		markUnsent(w, err)
		s.refuse(w, pid, id.TaskID, purpose, "error_price", s.scrub.String(err.Error()), chatReq.Model, http.StatusServiceUnavailable, "server_error")
		return
	}

	if chatReq.Stream {
		if err := withStreamUsage(chatReq.fields); err != nil {
			s.refuse(w, pid, id.TaskID, purpose, "refused_body", "`stream_options` is not a JSON object", chatReq.Model, http.StatusBadRequest, "invalid_request_error")
			return
		}
	}
	if body, err = json.Marshal(chatReq.fields); err != nil {
		s.refuse(w, pid, id.TaskID, purpose, "refused_body", err.Error(), chatReq.Model, http.StatusBadRequest, "invalid_request_error")
		return
	}

	slot, models := task.ID, pv.Document.Models(task.Classes)
	if purpose != "" {
		slot, models = task.ID+"/"+factorydSA, pv.Document.FactoryModels(task.Classes)
	}
	project, projectEUR := pv.ProjectCap(task.Repository)
	req := policy.HoldRequest{
		TaskID: task.ID, Kind: policy.KindModel, Ref: policy.LedgerRef(purpose, chatReq.Model), Session: id.Session,
		Bytes: len(body) + bodySlack - chatReq.image.stripped, ImageTokens: chatReq.image.tokens, Price: price, WantOut: chatReq.WantOut,
		DayEUR:   pv.Document.Budget.DayEUR,
		MonthEUR: pv.Document.Budget.MonthEUR,
		Project:  project, ProjectEUR: projectEUR,
	}
	if chatReq.Model == policy.Premium {
		req.PremiumEUR = pv.Document.Budget.PremiumMonthEUR
	}
	if purpose != "" && purpose != auditFactoryd {
		// read only behind factoryd's token: a sandbox names no case
		req.CaseID, _ = strconv.ParseInt(r.Header.Get(HeaderFactoryCase), 10, 64)
		if card := r.Header.Get(HeaderFactoryFor); card != task.ID && len(card) <= maxThread {
			req.Card = card
		}
	}
	if id.Session != "" {
		// a session's call holds the card's gate reserve out of its
		// headroom: the review and the audit of a card whose sessions
		// spend to the ceiling still run (Limits.GateReserve); a
		// factoryd call keeps the full headroom
		req.ReserveEUR = pv.Document.Limits.GateReserve()
	}
	hold, err := s.takeHold(ctx, waits, req)
	var refusal *policy.Refusal
	var note string
	if errors.As(err, &refusal) && refusal.Decision == policy.RefusedPremiumCap {
		// at the premium cap the call is served on big
		note = refusal.Reason + "; served on " + policy.Big
		chatReq.Model = policy.Big
		served = policy.Big
		chatReq.fields["model"] = json.RawMessage(strconv.Quote(served))
		if req.Price, err = s.price(ctx, waits, pv, task, served); err != nil {
			markUnsent(w, err)
			s.refuse(w, pid, id.TaskID, purpose, "error_price", s.scrub.String(err.Error()), chatReq.Model, http.StatusServiceUnavailable, "server_error")
			return
		}
		req.Ref, req.PremiumEUR = policy.LedgerRef(purpose, policy.Big), 0
		hold, err = s.takeHold(ctx, waits, req)
	}
	if errors.As(err, &refusal) {
		reason := refusal.Reason
		if note != "" {
			reason = note + ", which refused it: " + reason
		}
		s.refuseSpend(w, pid, task, purpose, refusal.Decision, chatReq.Model, reason)
		return
	}
	if err != nil {
		markUnsent(w, err)
		s.refuse(w, pid, id.TaskID, purpose, "error_store", err.Error(), chatReq.Model, http.StatusInternalServerError, "server_error")
		return
	}
	call := &modelCall{pid: pid, task: task, hold: hold, alias: served, kind: purpose, held: held, heldLimit: heldLimit,
		slot: slot, saUID: id.SAUID, models: models, pv: pv, started: s.now(), imgStripped: chatReq.image.stripped, note: note,
		inFlight: req.Price.InFlight, waits: waits}
	if purpose != "" && purpose != auditFactoryd {
		// read only behind factoryd's token: a sandbox names no thread
		if th := r.Header.Get(HeaderFactoryThread); len(th) <= maxThread {
			call.thread = th
		}
	}

	if body, err = chatReq.withOutputLimit(hold.MaxOut); err != nil {
		s.finish(call, zeroCost, "")
		s.refuse(w, pid, id.TaskID, purpose, "refused_body", err.Error(), chatReq.Model, http.StatusBadRequest, "invalid_request_error")
		return
	}
	key, err := s.keyFor(ctx, waits, slot, task, id.SAUID, models, pv)
	if err != nil {
		s.finish(call, zeroCost, "")
		if r.Context().Err() != nil {
			s.refuse(w, pid, id.TaskID, purpose, "client_canceled", err.Error(), chatReq.Model, statusClientCanceled, "client_canceled")
			return
		}
		markUnsent(w, err)
		s.refuse(w, pid, id.TaskID, purpose, "error_mint", err.Error(), chatReq.Model, http.StatusBadGateway, "upstream_error")
		return
	}
	call.key = key
	// the key can be re-minted mid-call (a blocked key); end the call on
	// whichever key it finished with
	defer func() {
		if call.key != nil {
			s.doneWith(slot, call.key)
		}
	}()

	s.proxy(w, r, call, body, chatReq.Stream)
}

// handleWindow serves the alias's context window and the exact model its
// deployments name out of the price book's /model/info poll: the window
// is the figure the chat's and the worker's compaction read, the model
// the one its own line names. A caller the gateway cannot identify
// answers 401, an alias the book cannot price 404 with its reason; the
// caller decides how it runs without a window. No task row and no hold:
// it answers a question, no call is made.
func (s *Server) handleWindow(w http.ResponseWriter, r *http.Request) {
	if _, _, err := s.identify(r); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	alias := r.PathValue("alias")
	price, err := s.opts.Prices.Price(r.Context(), alias)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct { // #nosec G104 -- best-effort response write
		Window int    `json:"window"`
		Model  string `json:"model"`
	}{price.Window, price.Model})
}

// handleWorkerBrief answers a session's worker its card's brief, read at
// factoryd: the brief of the task its ServiceAccount token names, and no
// other. factoryd's own bearer reads none.
func (s *Server) handleWorkerBrief(w http.ResponseWriter, r *http.Request) {
	s.workerText(w, r, "the card's brief", s.opts.Briefs.Brief)
}

// handleWorkerHandIn answers a session's worker factoryd's refusal of its
// hand-in, "" for none: of the task its ServiceAccount token names.
func (s *Server) handleWorkerHandIn(w http.ResponseWriter, r *http.Request) {
	s.workerText(w, r, "the hand-in", s.opts.Briefs.HandIn)
}

// workerText answers a session's worker read's {"text"} for the task its
// ServiceAccount token names, and no other.
func (s *Server) workerText(w http.ResponseWriter, r *http.Request, what string, read func(ctx context.Context, taskID string) (string, error)) {
	id, err := s.opts.Auth.Authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	text, err := read(r.Context(), id.TaskID)
	if err != nil {
		http.Error(w, what+" of "+id.TaskID+": "+err.Error(), factorydStatus(err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct { // #nosec G104 -- best-effort response write
		Text string `json:"text"`
	}{text})
}

// handleWorkerSessionBrief stores at factoryd the text a session's worker
// gives its first model call, the request's body: as the task and the
// session its ServiceAccount token names, and no other. A token bound to
// no session's pod stores none, and a text past a model call's bound is
// refused whole.
func (s *Server) handleWorkerSessionBrief(w http.ResponseWriter, r *http.Request) {
	id, err := s.opts.Auth.Authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if id.Session == "" {
		http.Error(w, "only a session's worker pod stores the text its session got: this token is bound to none", http.StatusForbidden)
		return
	}
	text, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		http.Error(w, fmt.Sprintf("the session's text is over %d bytes, the bound of a model call's body, so no model read it", maxBodyBytes), http.StatusRequestEntityTooLarge)
		return
	case err != nil || len(text) == 0:
		http.Error(w, "the body holds no text", http.StatusBadRequest)
		return
	}
	if err := s.opts.Briefs.StoreSessionBrief(r.Context(), id.TaskID, id.Session, string(text)); err != nil {
		http.Error(w, "the session's brief of "+id.TaskID+": "+err.Error(), factorydStatus(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHoldClear is the retry switch's door: factoryd, by the
// gateway-factoryd token on the pressing card's task, ends the class's
// provider-limit hold at once (ClearClassHold) and is answered the
// cleared class; a class with no armed hold is a success too, and each
// clear writes its class_resumed row or fails. No sandbox opens it, no
// call is made and nothing is booked.
func (s *Server) handleHoldClear(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	taskID := r.Header.Get(HeaderFactoryTask)
	if !s.factorydBearer(r) {
		s.refuse(w, nil, taskID, auditFactoryd, "refused_auth",
			"the hold-clear door accepts the factoryd shared token, not a sandbox token", "", http.StatusUnauthorized, "authentication_error")
		return
	}
	if taskID == "" {
		s.refuse(w, nil, "", auditFactoryd, "refused_auth",
			"a factoryd call names its task in "+HeaderFactoryTask, "", http.StatusBadRequest, "invalid_request_error")
		return
	}
	var req struct {
		Class string `json:"class"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxDoorBody)).Decode(&req); err != nil || req.Class == "" {
		writeError(w, http.StatusBadRequest, "invalid_request_error", `the body names the class to clear: {"class": string}`)
		return
	}
	task, ok, err := s.opts.Store.Task(ctx, taskID)
	switch {
	case err != nil:
		s.refuse(w, nil, taskID, auditFactoryd, "error_store", err.Error(), "", http.StatusInternalServerError, "server_error")
		return
	case !ok:
		s.refuse(w, nil, taskID, auditFactoryd, "refused_task_unknown", "no task row for "+taskID, "", http.StatusNotFound, "invalid_request_error")
		return
	}
	if err := s.ClearClassHold(ctx, task, req.Class); err != nil {
		s.refuse(w, nil, taskID, auditFactoryd, "error_store", err.Error(), "", http.StatusInternalServerError, "server_error")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct { // #nosec G104 -- best-effort response write
		Class string `json:"class"`
	}{req.Class})
}

// price is alias's LiteLLM price under the version's output limit; a
// missing price refuses every call of the alias.
func (s *Server) price(ctx context.Context, waits retry.Waits, pv *policy.Version, task Task, alias string) (policy.Price, error) {
	price, err := s.listPrice(ctx, waits, alias)
	if err == nil {
		price, err = pv.Document.Limited(alias, price)
	}
	if err != nil {
		log.Printf("PRICE MISSING: task %s, model %s: %s; every call of this alias is refused", task.ID, alias, s.scrub.String(err.Error()))
	}
	return price, err
}

// listPrice is alias's price in LiteLLM's table, read within waits.
func (s *Server) listPrice(ctx context.Context, waits retry.Waits, alias string) (price policy.Price, err error) {
	err = reach(ctx, waits, func() error {
		price, err = s.opts.Prices.Price(ctx, alias)
		return err
	})
	return price, err
}

// unreachedWait bounds a model call's whole wait for LiteLLM and the
// database, from when its caller sent it. opencode's runtime ends a request
// that reads no byte for 5 minutes (policy.ToolCallLimit), so the rest is
// the answer's start.
const unreachedWait = policy.ToolCallLimit - time.Minute

// unreached is the waits of the request of ctx.
func (s *Server) unreached(ctx context.Context) retry.Waits {
	return retry.Waits{By: beganOf(ctx).Add(cmp.Or(s.opts.UnreachedWait, unreachedWait)), First: cmp.Or(s.opts.UnreachedEvery, time.Second), Most: 10 * time.Second}
}

// reach runs ask, one question of a call to LiteLLM or the database, again
// within waits while the other side is away.
func reach(ctx context.Context, waits retry.Waits, ask func() error) error {
	return retry.Do(ctx, waits, func(err error) bool {
		if !StoreAway(err) {
			return false
		}
		log.Printf("a call waits for LiteLLM or the database until %s: %v", waits.By.UTC().Format(time.RFC3339), err)
		return true
	}, ask)
}

// markUnsent sets HeaderUnsent when err, which ended a call before it was
// sent, says that LiteLLM or the database is away.
func markUnsent(w http.ResponseWriter, err error) {
	if StoreAway(err) {
		w.Header().Set(HeaderUnsent, "1")
	}
}

// policyNow is currentPolicy within waits.
func (s *Server) policyNow(ctx context.Context, waits retry.Waits) (v *policy.Version, err error) {
	err = reach(ctx, waits, func() error {
		v, err = s.currentPolicy(ctx)
		return err
	})
	return v, err
}

// taskNow is the store's Task within waits.
func (s *Server) taskNow(ctx context.Context, waits retry.Waits, id string) (t Task, ok bool, err error) {
	err = reach(ctx, waits, func() error {
		t, ok, err = s.opts.Store.Task(ctx, id)
		return err
	})
	return t, ok, err
}

// takeHold is the store's TakeHold within waits. A try whose commit got no
// answer may have left its hold, which goes at 0 EUR before the next try
// counts the headroom.
func (s *Server) takeHold(ctx context.Context, waits retry.Waits, req policy.HoldRequest) (h policy.Hold, err error) {
	var unsure policy.Hold
	err = reach(ctx, waits, func() error {
		if unsure.ID != 0 {
			if _, err := s.opts.Store.ReleaseHold(ctx, unsure, zeroCost, policy.Usage{}); err != nil {
				return err
			}
			unsure = policy.Hold{}
		}
		h, err = s.opts.Store.TakeHold(ctx, req, s.now())
		if err != nil && h.ID != 0 {
			unsure = h
			// no call ran: a tool's release books a row even at 0 EUR, which
			// counts as a request
			unsure.Kind = policy.KindModel
		}
		return err
	})
	if unsure.ID != 0 {
		s.release(unsure, zeroCost, policy.Usage{}, func(policy.Booking, error, bool) {})
	}
	return h, err
}

// releaseFor bounds the tries of a hold's release while the database is
// away: well inside policy.HoldTTL, after which the sweep books the hold in full.
const releaseFor = 10 * time.Minute

// release books h and runs then with what came of it. While the database is
// away it goes on in the background, and then learns that it waited.
func (s *Server) release(h policy.Hold, cost *float64, u policy.Usage, then func(b policy.Booking, err error, waited bool)) {
	var b policy.Booking
	book := func() (err error) {
		b, err = s.opts.Store.ReleaseHold(context.Background(), h, cost, u)
		return err
	}
	err := book()
	if err == nil || !StoreAway(err) {
		then(b, err, false)
		return
	}
	log.Printf("task %s: hold %d is released once the database answers: %v", h.TaskID, h.ID, err)
	go func() {
		waits := retry.Waits{By: time.Now().Add(releaseFor), First: cmp.Or(s.opts.UnreachedEvery, time.Second), Most: 10 * time.Second}
		err := retry.Do(context.Background(), waits, StoreAway, book)
		then(b, err, true)
	}()
}

// identify is the caller: factoryd by the gateway-factoryd token, with
// the task and one of policy.Purposes in its headers, or a sandbox by its
// ServiceAccount JWT (purpose ""), whose headers name nothing. A factoryd
// call without a known purpose is refused as kind auditFactoryd.
func (s *Server) identify(r *http.Request) (Identity, string, error) {
	if !s.factorydBearer(r) {
		id, err := s.opts.Auth.Authenticate(r)
		return id, "", err
	}
	id := Identity{TaskID: r.Header.Get(HeaderFactoryTask), SAUID: factorydSA}
	purpose := r.Header.Get(HeaderFactoryPurpose)
	if id.TaskID == "" || !slices.Contains(policy.Purposes, purpose) {
		return id, auditFactoryd, fmt.Errorf("a factoryd call names its task in %s and one of %q in %s", HeaderFactoryTask, policy.Purposes, HeaderFactoryPurpose)
	}
	return id, purpose, nil
}

// factorydBearer reports whether r carries the gateway-factoryd shared
// token, read in constant time; the completions and tool doors take it,
// and no sandbox token stands in for it.
func (s *Server) factorydBearer(r *http.Request) bool {
	raw, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return s.opts.FactorydToken != "" && subtle.ConstantTimeCompare([]byte(strings.TrimSpace(raw)), []byte(s.opts.FactorydToken)) == 1
}

// forwardedFields are the request fields LiteLLM receives: the OpenAI chat
// parameters. Everything else is refused, above all LiteLLM's own routing
// overrides (fallbacks, context_window_fallbacks, content_policy_fallbacks,
// router_settings_override, mock_testing_*), which would reach aliases
// outside the task's classes, and its allowed_openai_params, which the
// gateway sets itself (passedParams).
var forwardedFields = map[string]bool{
	"model": true, "messages": true, "stream": true, "stream_options": true,
	"max_tokens": true, "max_completion_tokens": true, "n": true,
	"temperature": true, "top_p": true, "stop": true, "seed": true,
	"presence_penalty": true, "frequency_penalty": true, "logit_bias": true,
	"logprobs": true, "top_logprobs": true, "user": true,
	"tools": true, "tool_choice": true, "parallel_tool_calls": true,
	"response_format": true, "reasoning_effort": true,
}

// passedParams are the fields a LiteLLM provider config that does not
// list them drops (the aliases run with drop_params) unless the call's
// allowed_openai_params names them: the gateway names those a call
// carries, so JSON mode and a bounded thinking depth reach every provider.
var passedParams = []string{"reasoning_effort", "response_format"}

// smallThinking is how deep the small class thinks on a call of purpose,
// with tools or without, set on every small call over what its caller
// sent. An agent session's call in a sandbox (purpose "") with tools
// codes or explores and thinks high; one without tools is the harness
// compacting the session's context. That and factoryd's own calls
// summarise, extract or pick a label the label model left open, and
// think at the lowest depth z.ai offers. LiteLLM forwards
// reasoning_effort to z.ai, and its router drops a deployment's thinking
// setting beside it.
func smallThinking(purpose string, tools bool) string {
	if purpose == "" && tools {
		return "high"
	}
	return "minimal"
}

type chatRequest struct {
	Model  string
	Stream bool
	// WantOut is the caller's output limit, the smaller of max_tokens and
	// max_completion_tokens; 0 = none.
	WantOut int
	// image is the one image a vision call carries, priced by its sniffed
	// tokens with its payload out of Bytes.
	image  imagePart
	fields map[string]json.RawMessage
}

// imagePart is the one image a vision-purpose call may carry: the
// characters its data URL's payload adds to the body, which Bytes drops,
// and the worst-case tokens its sniffed dimensions bill.
type imagePart struct {
	stripped int
	tokens   int
}

// parseChat reads model and stream by exact key, as LiteLLM does (Go's
// struct decoding would also match "MODEL" or "Stream"). A repeated key keeps
// its last value here, and the gateway forwards the re-encoded fields, so
// the body LiteLLM parses holds each key once, with the value checked here.
func parseChat(body []byte, purpose string) (chatRequest, error) {
	req := chatRequest{}
	if err := json.Unmarshal(body, &req.fields); err != nil || req.fields == nil {
		return req, errors.New("request body is not a JSON object")
	}
	if raw, ok := req.fields["model"]; ok {
		if err := json.Unmarshal(raw, &req.Model); err != nil {
			return req, errors.New("model is not a string")
		}
	}
	var refused []string
	for k := range req.fields {
		if !forwardedFields[k] {
			refused = append(refused, k)
		}
	}
	if len(refused) > 0 {
		slices.Sort(refused)
		return req, fmt.Errorf("fields %q are not accepted", refused)
	}
	if raw, ok := req.fields["stream"]; ok {
		if err := json.Unmarshal(raw, &req.Stream); err != nil {
			return req, errors.New("stream is not a boolean")
		}
	}
	if req.Model == policy.Small {
		var tools []json.RawMessage
		_ = json.Unmarshal(req.fields["tools"], &tools)
		req.fields["reasoning_effort"], _ = json.Marshal(smallThinking(purpose, len(tools) > 0))
	}
	var passed []string
	for _, f := range passedParams {
		if raw, ok := req.fields[f]; ok && string(raw) != "null" {
			passed = append(passed, f)
		}
	}
	if passed != nil {
		req.fields["allowed_openai_params"], _ = json.Marshal(passed)
	}
	if err := checkTools(req.fields); err != nil {
		return req, err
	}
	image, err := checkMessages(req.fields["messages"], purpose)
	if err != nil {
		return req, err
	}
	req.image = image
	if raw, ok := req.fields["n"]; ok && string(raw) != "null" {
		var n int
		if err := json.Unmarshal(raw, &n); err != nil || n != 1 {
			return req, errors.New("n must be 1")
		}
	}
	for _, f := range []string{"max_tokens", "max_completion_tokens"} {
		raw, ok := req.fields[f]
		if !ok || string(raw) == "null" {
			continue
		}
		var n int
		if err := json.Unmarshal(raw, &n); err != nil || n <= 0 {
			return req, fmt.Errorf("%s is not a positive integer", f)
		}
		if req.WantOut == 0 || n < req.WantOut {
			req.WantOut = n
		}
	}
	return req, nil
}

// checkTools admits function tools only: a provider's built-in tools (web
// search, retrieval, code interpreter) are billed per use outside token
// prices and reach the internet past the sandbox's egress policy. Keys are
// read exactly, as the provider reads them.
func checkTools(fields map[string]json.RawMessage) error {
	if raw, ok := fields["tools"]; ok && string(raw) != "null" {
		var tools []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &tools); err != nil {
			return errors.New("tools is not an array of objects")
		}
		for i, t := range tools {
			if string(t["type"]) != `"function"` {
				return fmt.Errorf("tools[%d] has type %s; only function tools are accepted", i, t["type"])
			}
		}
	}
	raw, ok := fields["tool_choice"]
	if !ok || string(raw) == "null" {
		return nil
	}
	var mode string
	if json.Unmarshal(raw, &mode) == nil {
		if mode == "auto" || mode == "none" || mode == "required" {
			return nil
		}
		return fmt.Errorf("tool_choice %q is not accepted", mode)
	}
	var choice map[string]json.RawMessage
	if err := json.Unmarshal(raw, &choice); err != nil || string(choice["type"]) != `"function"` {
		return errors.New("tool_choice must be auto, none, required or a function")
	}
	return nil
}

// orderTools sorts a request's tools into order, the tools order lacks
// last in the request's own order. checkTools has admitted the list.
func orderTools(fields map[string]json.RawMessage, order []string) {
	var tools []json.RawMessage
	if len(order) == 0 || json.Unmarshal(fields["tools"], &tools) != nil {
		return
	}
	rank := func(tool json.RawMessage) int {
		var t struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		_ = json.Unmarshal(tool, &t)
		if i := slices.Index(order, t.Function.Name); i >= 0 {
			return i
		}
		return len(order)
	}
	slices.SortStableFunc(tools, func(a, b json.RawMessage) int { return cmp.Compare(rank(a), rank(b)) })
	if b, err := json.Marshal(tools); err == nil {
		fields["tools"] = b
	}
}

// checkMessages admits text content, and for the vision purpose one
// image_url part besides: a data URL of PNG, JPEG, WebP or GIF, so no URL
// is fetched and no other part type is billed unbounded. Any other part
// is refused — an image is billed far above its bytes, and only a sized
// image's worst case fits the hold.
func checkMessages(raw json.RawMessage, purpose string) (imagePart, error) {
	var msgs []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &msgs); err != nil {
		return imagePart{}, errors.New("messages is not an array of objects")
	}
	var image imagePart
	for i, m := range msgs {
		c, ok := m["content"]
		if !ok || string(c) == "null" {
			continue
		}
		var text string
		if json.Unmarshal(c, &text) == nil {
			continue
		}
		var parts []map[string]json.RawMessage
		if err := json.Unmarshal(c, &parts); err != nil {
			return imagePart{}, fmt.Errorf("messages[%d].content is neither text nor an array of parts", i)
		}
		for j, p := range parts {
			if string(p["type"]) == `"text"` {
				continue
			}
			if string(p["type"]) != `"image_url"` || purpose != policy.PurposeVision {
				return imagePart{}, fmt.Errorf("messages[%d].content[%d] has type %s; only text parts are accepted", i, j, p["type"])
			}
			if image.tokens != 0 {
				return imagePart{}, fmt.Errorf("messages[%d].content[%d]: one image rides a call", i, j)
			}
			var iu struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(p["image_url"], &iu); err != nil || iu.URL == "" {
				return imagePart{}, fmt.Errorf("messages[%d].content[%d]: an image part needs an image_url.url string", i, j)
			}
			payload, prefix, ok := dataImage(iu.URL)
			if !ok {
				return imagePart{}, fmt.Errorf("messages[%d].content[%d]: an image must be a data URL of PNG, JPEG, WebP or GIF", i, j)
			}
			tokens, err := imageTokens(payload)
			if err != nil {
				return imagePart{}, fmt.Errorf("messages[%d].content[%d]: %v", i, j, err)
			}
			image = imagePart{stripped: len(iu.URL) - prefix, tokens: tokens}
		}
	}
	return image, nil
}

// The worst-case tokens of an image: 627 pixels per token, a 28x28-pixel
// patch with a quarter margin, floored at a small image's bill and capped
// at a 16k-patch image's — no provider promise is trusted, so the cap is
// the largest patch count a vision alias bills.
const (
	visionPatchPx   = 627
	visionMinTokens = 256
	visionMaxTokens = 20480
)

// imageTokens answers the worst-case tokens the decoded image bills from
// its sniffed dimensions, or refuses when the header names none.
func imageTokens(data []byte) (int, error) {
	w, h, ok := imageDims(data)
	if !ok || w <= 0 || h <= 0 {
		return 0, errors.New("cannot size the image from its header")
	}
	t := (w*h + visionPatchPx - 1) / visionPatchPx
	return min(max(t, visionMinTokens), visionMaxTokens), nil
}

// dataImage decodes u as a base64 data URL of an image type the chat
// admits, answering the payload and the length of the URL's prefix.
func dataImage(u string) ([]byte, int, bool) {
	const scheme = "data:"
	if !strings.HasPrefix(u, scheme) {
		return nil, 0, false
	}
	comma := strings.Index(u, ",")
	if comma < 0 {
		return nil, 0, false
	}
	meta := u[len(scheme):comma]
	semi := strings.Index(meta, ";")
	if semi < 0 || meta[semi+1:] != "base64" {
		return nil, 0, false
	}
	if !slices.Contains(policy.LookTypes, strings.ToLower(meta[:semi])) {
		return nil, 0, false
	}
	payload, err := base64.StdEncoding.DecodeString(u[comma+1:])
	if err != nil {
		return nil, 0, false
	}
	return payload, comma + 1, true
}

// imageDims answers the pixel dimensions a raster header carries, before
// any pixel data: PNG's IHDR, JPEG's first SOF, WebP's VP8, VP8L or VP8X,
// GIF's logical screen.
func imageDims(b []byte) (int, int, bool) {
	switch {
	case len(b) >= 24 && string(b[:8]) == "\x89PNG\r\n\x1a\n":
		return int(binary.BigEndian.Uint32(b[16:20])), int(binary.BigEndian.Uint32(b[20:24])), true
	case len(b) >= 10 && string(b[:6]) == "GIF89a" || string(b[:6]) == "GIF87a":
		return int(binary.LittleEndian.Uint16(b[6:8])), int(binary.LittleEndian.Uint16(b[8:10])), true
	case len(b) >= 2 && b[0] == 0xff && b[1] == 0xd8:
		for p := 2; p+9 < len(b); {
			if b[p] != 0xff {
				return 0, 0, false
			}
			m := b[p+1]
			if m == 0xff { // fill bytes may pad any marker
				p++
				continue
			}
			switch m {
			case 0xc0, 0xc1, 0xc2, 0xc3, 0xc5, 0xc6, 0xc7, 0xc9, 0xca, 0xcb, 0xcd, 0xce, 0xcf:
				return int(binary.BigEndian.Uint16(b[p+7 : p+9])), int(binary.BigEndian.Uint16(b[p+5 : p+7])), true
			}
			p += 2 + int(binary.BigEndian.Uint16(b[p+2:p+4]))
		}
	case len(b) >= 25 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		switch string(b[12:16]) {
		case "VP8 ":
			if len(b) >= 30 {
				return int(binary.LittleEndian.Uint16(b[26:28]) & 0x3fff), int(binary.LittleEndian.Uint16(b[28:30]) & 0x3fff), true
			}
		case "VP8L":
			bits := binary.LittleEndian.Uint32(b[21:25])
			return int(bits&0x3fff) + 1, int((bits>>14)&0x3fff) + 1, true
		case "VP8X":
			if len(b) >= 30 { // the canvas fields hold the size minus one
				return (int(b[24]) | int(b[25])<<8 | int(b[26])<<16) + 1, (int(b[27]) | int(b[28])<<8 | int(b[29])<<16) + 1, true
			}
		}
	}
	return 0, 0, false
}

// withOutputLimit writes the clamped output limit into the field(s) the
// caller used, max_tokens when it used neither, and re-encodes the body.
func (c chatRequest) withOutputLimit(limit int) ([]byte, error) {
	set := false
	for _, f := range []string{"max_tokens", "max_completion_tokens"} {
		if raw, ok := c.fields[f]; ok && string(raw) != "null" {
			c.fields[f] = json.RawMessage(strconv.Itoa(limit))
			set = true
		}
	}
	if !set {
		c.fields["max_tokens"] = json.RawMessage(strconv.Itoa(limit))
	}
	return json.Marshal(c.fields)
}

// withStreamUsage makes a streaming request end with a usage chunk, which
// LiteLLM stamps with the call's cost: the only place a stream's cost shows.
func withStreamUsage(req map[string]json.RawMessage) error {
	opts := map[string]json.RawMessage{}
	if raw, ok := req["stream_options"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &opts); err != nil {
			return err
		}
	}
	opts["include_usage"] = json.RawMessage("true")
	var err error
	req["stream_options"], err = json.Marshal(opts)
	return err
}

// keyFor returns the virtual key of the task's current run and policy
// version, or mints one, limited to the aliases the task's classes allow
// (so LiteLLM refuses any other target), every alias served by the model
// the task's project names in model_alias_target when it names one. The
// key counts the call as in flight until doneWith.
func (s *Server) keyFor(ctx context.Context, waits retry.Waits, slot string, task Task, saUID string, models []string, pv *policy.Version) (*liveKey, error) {
	want := liveKey{saUID: saUID, version: pv.ID}
	// a key minted here and superseded before this call takes it is rare
	// (a version change within the mint); three rounds cover it
	for range 3 {
		if k := s.acquire(slot, want); k != nil {
			return k, nil
		}
		// one mint per run at a time, and no task waits on another's mint
		mint := func() (any, error) {
			s.mu.Lock()
			fresh := s.matches(s.keysByTask[slot], want)
			s.mu.Unlock()
			if fresh {
				return nil, nil
			}
			ctx := context.WithoutCancel(ctx)
			key, err := s.opts.Minter.Mint(ctx, slot, task.ID, models, pv.ModelAliases(task.Repository, models))
			if err != nil {
				return nil, fmt.Errorf("mint virtual key: %w", err)
			}
			k := want
			k.key = key
			s.mu.Lock()
			old := s.keysByTask[slot]
			s.keysByTask[slot] = &k
			idle := old != nil && old.inFlight == 0
			if old != nil {
				old.retired = true
			}
			s.mu.Unlock()
			if idle {
				s.block(slot, old)
			}
			return nil, nil
		}
		err := reach(ctx, waits, func() error {
			_, err, _ := s.mints.Do(fmt.Sprintf("%s\x00%s\x00%d", slot, saUID, pv.ID), mint)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return nil, errors.New("mint virtual key: superseded while minting")
}

func (s *Server) matches(k *liveKey, want liveKey) bool {
	return k != nil && k.saUID == want.saUID && k.version == want.version
}

// dropKey removes the slot's cached key after LiteLLM answered that it is
// blocked, so the next keyFor mints. A key another call already replaced is
// left in place.
func (s *Server) dropKey(slot string, k *liveKey) {
	s.mu.Lock()
	if s.keysByTask[slot] == k {
		delete(s.keysByTask, slot)
	}
	s.mu.Unlock()
}

// acquire returns the slot's current key if it matches want, counting one
// more call in flight on it.
func (s *Server) acquire(slot string, want liveKey) *liveKey {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.keysByTask[slot]
	if !s.matches(k, want) {
		return nil
	}
	k.inFlight++
	return k
}

// doneWith ends a call on k; the last call on a retired key blocks it.
func (s *Server) doneWith(slot string, k *liveKey) {
	s.mu.Lock()
	k.inFlight--
	last := k.retired && k.inFlight == 0
	s.mu.Unlock()
	if last {
		s.block(slot, k)
	}
}

func (s *Server) block(slot string, k *liveKey) {
	if err := s.opts.Minter.Block(context.Background(), k.key); err != nil {
		log.Printf("key slot %s: block superseded key (version %d): %v", slot, k.version, err)
	}
}

// modelCall is one admitted call: its hold is released exactly once.
type modelCall struct {
	waits  retry.Waits // the call's waits for a LiteLLM that takes no connection
	pid    *int64
	task   Task
	hold   policy.Hold
	alias  string
	kind   string // the factoryd purpose, "" for an agent's call
	thread string // the chat thread a factoryd call serves, "" for none
	// held is the class a dated refusal of the call freezes and heldLimit
	// its provider's entry, read at the door on the requested model
	// (policy.Document.HeldClass): "" and nil when the call holds none
	held       string
	heldLimit  *policy.ProviderLimit
	slot       string // the key slot: the task, or the task's factoryd slot
	saUID      string // what the slot's key was minted for, to re-mint it
	models     []string
	pv         *policy.Version
	key        *liveKey
	overHold   string         // the booking's flag, on every audit row after it
	deployment string         // the LiteLLM deployment that answered
	up         *upstreamCall  // nil until the call goes upstream
	inFlight   map[string]int // the price's bounds on calls in flight per provider account
	usage      policy.Usage   // the provider's, booked with the cost
	// the call row's own truth (roadmap 198 item 1): when it was admitted
	// and what it ended with — the upstream status once it answered, the
	// modeled cost finish booked (nil until then, and when none was
	// reported) and how long it ran.
	started  time.Time
	status   string
	callCost *float64
	duration time.Duration
	note     string // why finish booked what it did, on the audit row

	// imgStripped is the image payload the hold left out of Bytes; the
	// settled usage leaves it out too, so later calls calibrate on text.
	imgStripped int
}

// addNote adds n to the audit row's note, after a note the call already
// carries (the premium cap's).
func (c *modelCall) addNote(n string) {
	if c.note != "" {
		c.note += "; "
	}
	c.note += n
}

var zero = 0.0

// zeroCost is the cost of a call that never reached a provider.
var zeroCost = &zero

// finish releases the call's hold into the ledger, at cost or, when the
// cost is unknown (nil), at the hold's full amount, and audits the call
// unless it was refused on the way (decision ""). Booking runs on a
// background context: the billing happened, so it must be recorded even if
// the caller disconnected.
func (s *Server) finish(c *modelCall, cost *float64, decision string) {
	cost = policy.KnownCost(cost)
	c.callCost, c.duration = cost, s.now().Sub(c.started)
	reason := c.note
	if cost == nil {
		reason = fmt.Sprintf("cost not reported, booked the hold %s EUR", textutil.EUR(c.hold.EUR))
		if c.note != "" {
			reason = c.note + ": " + reason
		}
	}
	// a release that goes on in the background has its own copy: the caller
	// goes on with c, and its span ends
	late := *c
	late.up = nil
	s.release(c.hold, cost, c.usage, func(b policy.Booking, err error, waited bool) {
		c, reason := c, reason
		if waited {
			c = &late
		}
		if err != nil {
			reason = fmt.Sprintf("hold %d not released: %v", c.hold.ID, err)
			log.Printf("task %s: %s", c.task.ID, reason)
			b.Spent = c.task.SpentEUR
		}
		c.overHold = b.OverHold
		if c.up != nil {
			c.up.booked(b.Booked, b.OverHold)
		}
		if decision != "" {
			s.auditCall(c, decision, reason, &b.Spent)
		}
	})
}

const (
	defaultSettleWait  = 45 * time.Second
	defaultSettleEvery = 5 * time.Second
)

// upstreamCut is the decision of a call whose upstream answer ended before
// its end: a stream before its [DONE] line, a JSON answer short of its body.
const upstreamCut = "upstream_stream_cut"

// settle books a call that ended without its cost, from LiteLLM's spend
// log: the rows' sum when they appear within the wait, zero when the log is
// readable and holds none, the full hold when it cannot be read. It audits
// the call as decision, its note led by cause.
func (s *Server) settle(c *modelCall, decision, cause string) {
	var cost *float64
	var readErr error
	if s.opts.Spend == nil {
		readErr = errors.New("no spend log configured")
	} else {
		wait, every := cmp.Or(s.opts.SettleWait, defaultSettleWait), cmp.Or(s.opts.SettleEvery, defaultSettleEvery)
		deadline := time.Now().Add(wait)
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			v, found, err := s.readSpend(ctx, c)
			cancel()
			readErr = err
			if found {
				cost = &v
				c.addNote(fmt.Sprintf("%s; priced from LiteLLM's spend log: %s EUR", cause, textutil.EUR(v)))
				break
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(every)
		}
	}
	switch {
	case cost != nil:
	case readErr != nil:
		c.addNote(fmt.Sprintf("%s; spend log unreadable (%v)", cause, readErr))
	default:
		cost = zeroCost
		c.addNote(cause + "; no spend record for the call: booked 0 EUR")
	}
	s.finish(c, cost, decision)
}

// readSpend prices this call alone: the hold id tags the call in LiteLLM's
// log, so a key re-minted mid-call cannot move a spend row to another key.
func (s *Server) readSpend(ctx context.Context, c *modelCall) (float64, bool, error) {
	return s.opts.Spend.CallSpend(ctx, c.key.key, c.hold.ID, c.started)
}

func (s *Server) proxy(w http.ResponseWriter, r *http.Request, c *modelCall, body []byte, stream bool) {
	ctx, up := s.tel.startCall(r.Context(), c.task, "model", c.alias, c.hold.EUR)
	c.up = up
	defer up.end()
	c.usage.BodyBytes = len(body) - c.imgStripped

	release, err := s.takeFlights(ctx, c.inFlight)
	if err != nil {
		s.finish(c, zeroCost, "")
		s.refuse(w, c.pid, c.task.ID, c.kind, "client_canceled", err.Error(), c.alias, statusClientCanceled, "client_canceled")
		return
	}
	defer release()

	// a cached key can have been blocked under this call (factoryd's
	// reconcile blocks the task's keys): drop it, mint a fresh one and
	// retry once, so a blocked key never turns a call into a refusal
	for attempt := 0; ; attempt++ {
		upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.opts.LiteLLMURL+"/v1/chat/completions", bytes.NewReader(body))
		if err != nil {
			s.finish(c, zeroCost, "")
			s.refuse(w, c.pid, c.task.ID, c.kind, "error_upstream", err.Error(), c.alias, http.StatusBadGateway, "upstream_error")
			return
		}
		upReq.Header.Set("Content-Type", contentType(r))
		upReq.Header.Set("Authorization", "Bearer "+c.key.key)
		upReq.Header.Set("X-LiteLLM-Spend-Logs-Metadata", fmt.Sprintf(`{"hold_id":%d}`, c.hold.ID))

		up.asked = true
		// a request that got no connection reached no provider
		var connected atomic.Bool
		var res *http.Response
		upReq = upReq.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}))
		err = retry.Do(ctx, c.waits, func(err error) bool { return !connected.Load() && StoreAway(err) }, func() error {
			upReq.Body, _ = upReq.GetBody() // #nosec G104 -- a bytes.Reader's GetBody returns no error
			res, err = s.http.Do(upReq)     // #nosec G704 -- the URL is the server's configured LiteLLM address and the tainted body is the payload the proxy forwards; the probe's dispute, stood 2026-10-19
			return err
		})
		if err != nil {
			unsent := !connected.Load() || retry.Unsent(err)
			if unsent {
				w.Header().Set(HeaderUnsent, "1")
			}
			if r.Context().Err() != nil {
				if unsent {
					c.addNote("caller left before LiteLLM was reached: booked 0 EUR")
					s.finish(c, zeroCost, "client_canceled")
				} else {
					s.settle(c, "client_canceled", "caller left")
				}
				w.Header().Set(HeaderDecision, "client_canceled")
				writeError(w, statusClientCanceled, "client_canceled", err.Error())
				return
			}
			// once it was sent the provider may have run part of the call:
			// book the hold
			var cost *float64
			if unsent {
				cost = zeroCost
			}
			s.finish(c, cost, "")
			s.refuse(w, c.pid, c.task.ID, c.kind, "error_upstream", err.Error(), c.alias, http.StatusBadGateway, "upstream_error")
			return
		}
		up.status = strconv.Itoa(res.StatusCode)
		c.status = up.status
		c.deployment = res.Header.Get(HeaderDeployment)
		up.deployment = c.deployment

		if res.StatusCode/100 != 2 {
			respBody, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			_ = res.Body.Close()
			if res.StatusCode == http.StatusUnauthorized && attempt == 0 && isKeyBlocked(respBody) {
				if err := s.rekey(ctx, c); err != nil {
					s.finish(c, zeroCost, "")
					if r.Context().Err() != nil {
						s.refuse(w, c.pid, c.task.ID, c.kind, "client_canceled", err.Error(), c.alias, statusClientCanceled, "client_canceled")
						return
					}
					markUnsent(w, err)
					s.refuse(w, c.pid, c.task.ID, c.kind, "error_mint", err.Error(), c.alias, http.StatusBadGateway, "upstream_error")
					return
				}
				continue
			}
			// a failure LiteLLM still priced (partial provider work) is booked;
			// an unpriced one is not, or every transient 503 would burn budget
			cost := zeroCost
			if v, err := strconv.ParseFloat(res.Header.Get("x-litellm-response-cost"), 64); err == nil {
				cost = &v
			}
			s.finish(c, cost, "")
			if res.StatusCode == http.StatusTooManyRequests && isBudgetExceeded(respBody) {
				var liteErr struct {
					Error struct {
						Message string `json:"message"`
					} `json:"error"`
				}
				json.Unmarshal(respBody, &liteErr) // #nosec G104 -- best-effort message extraction; an empty liteErr.Error.Message on failure still refuses the spend
				// no key has a budget: LiteLLM's one is the proxy-wide stop
				decision, reason := policy.RefusedMonthCap, ProxyBudgetRefusal+liteErr.Error.Message
				s.auditCall(c, decision, reason, &c.task.SpentEUR)
				w.Header().Set(HeaderDecision, decision)
				writeError(w, http.StatusPaymentRequired, "budget_exceeded", reason)
				return
			}
			if isContextOverflow(res.StatusCode, respBody) {
				reason := "the prompt is past the model's context window: " + s.upstreamMessage(respBody)
				s.auditCall(c, RefusedContext, reason, &c.task.SpentEUR)
				w.Header().Set(HeaderDecision, RefusedContext)
				writeError(w, http.StatusBadRequest, "context_length_exceeded", reason)
				return
			}
			// a dated provider limit freezes the class: the parse reads an
			// absolute reset, a bare or relative error keeps the ladder
			if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusPaymentRequired {
				if class, entry := c.held, c.heldLimit; entry != nil {
					if reset, ok := ParseProviderReset(res.Header, respBody, entry); ok {
						until := reset.Add(time.Minute).UTC().Format(time.RFC3339)
						words := s.upstreamMessage(respBody)
						// the class freezes: the next calls on it are
						// answered locally until the hold lapses
						s.armClassHold(ctx, c.pv, c.task, class, until, words)
						reason := "provider limit for class " + class + ": reset " + until + ": " + words
						s.auditCall(c, RefusedProviderLimit, reason, &c.task.SpentEUR)
						w.Header().Set(HeaderDecision, RefusedProviderLimit)
						writeProviderLimit(w, class, until, words)
						return
					}
				}
			}
			s.auditCall(c, "error_upstream", fmt.Sprintf("upstream %d: %s", res.StatusCode, cmp.Or(s.upstreamMessage(respBody), "(empty body)")), &c.task.SpentEUR)
			if res.StatusCode >= 500 && res.StatusCode != http.StatusGatewayTimeout && *cost == 0 {
				w.Header().Set(HeaderUnsent, "1")
			}
			w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
			w.WriteHeader(res.StatusCode)
			w.Write(respBody) // #nosec G104 -- best-effort response write, client disconnect is the only failure mode
			return
		}

		defer res.Body.Close()

		w.Header().Set("Content-Type", res.Header.Get("Content-Type"))
		w.Header().Set(HeaderOutputLimit, strconv.Itoa(c.hold.MaxOut))
		if c.kind != "" && c.deployment != "" {
			w.Header().Set(HeaderDeployment, c.deployment)
		}
		var cost *float64
		if !stream {
			if v, err := strconv.ParseFloat(res.Header.Get("x-litellm-response-cost"), 64); err == nil {
				cost = policy.KnownCost(&v)
			}
			if cost != nil {
				w.Header().Set(HeaderCost, strconv.FormatFloat(*cost, 'f', -1, 64))
			}
		}
		w.WriteHeader(res.StatusCode)

		// Each call's own cost is booked onto the task. x-litellm-key-spend is
		// not: it is a cached read that lags, and a stream's headers leave before
		// its cost exists. A stream's cost arrives in its final usage chunk; a
		// stream the client broke off or the upstream cut never shows it: the
		// spend log prices it (settle). Any other answer is one JSON document
		// with its usage.
		scan := &usageScanner{doc: !stream}
		cutErr, leftErr := s.stream(w, io.TeeReader(res.Body, scan))
		if stream {
			cost = scan.usage.Cost
		} else {
			scan.parse(scan.pending)
		}
		c.usage.PromptTokens, c.usage.CachedTokens, c.usage.OutputTokens = scan.usage.Prompt, scan.usage.Details.Cached, scan.usage.Output
		// a write that fails is a caller gone before the server saw it go
		left := r.Context().Err() != nil || leftErr != nil
		if cost == nil && left {
			s.settle(c, "client_canceled", "caller left")
			return
		}
		if !left && (cutErr != nil || stream && !scan.done) {
			up.status = "cut"
			cause := "upstream stream cut before [DONE]"
			if cutErr != nil {
				cause = "upstream stream cut: " + cutErr.Error()
			}
			if cost != nil {
				c.addNote(cause)
				s.finish(c, cost, upstreamCut)
			} else {
				s.settle(c, upstreamCut, cause)
			}
			// the client's answer breaks off as the upstream's did: it
			// must never read as a finished one
			panic(http.ErrAbortHandler)
		}
		if c.held != "" {
			s.endForgottenHold(ctx, c.task, c.held)
		}
		s.finish(c, cost, "allowed")
		return
	}
}

// flight counts one provider account's calls in flight; changed closes
// when one ends, waking the calls that wait for a slot.
type flight struct {
	n       int
	changed chan struct{}
}

// takeFlights takes a slot of every account in bounds (account → its bound
// on calls in flight), waiting within ctx while an account is at its
// bound. Accounts are taken in name order, so no two calls each hold a
// slot the other waits for. A call counts against the bound its own price
// read named: when the bound changes, calls in flight end into the same
// count and new calls wait for the new bound.
func (s *Server) takeFlights(ctx context.Context, bounds map[string]int) (release func(), err error) {
	var taken []string
	release = func() {
		for _, account := range taken {
			s.endFlight(account)
		}
	}
	for _, account := range slices.Sorted(maps.Keys(bounds)) {
		if bounds[account] <= 0 {
			continue
		}
		if err := s.startFlight(ctx, account, bounds[account]); err != nil {
			release()
			return nil, fmt.Errorf("waited for a slot of provider account %s, which bounds its calls in flight at %d: %w", account, bounds[account], err)
		}
		taken = append(taken, account)
	}
	return release, nil
}

func (s *Server) startFlight(ctx context.Context, account string, bound int) error {
	s.flightMu.Lock()
	for {
		f := s.flights[account]
		if f == nil {
			f = &flight{changed: make(chan struct{})}
			s.flights[account] = f
		}
		if f.n < bound {
			f.n++
			s.flightMu.Unlock()
			return nil
		}
		changed := f.changed
		s.flightMu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
		s.flightMu.Lock()
	}
}

func (s *Server) endFlight(account string) {
	s.flightMu.Lock()
	defer s.flightMu.Unlock()
	if f := s.flights[account]; f != nil {
		f.n--
		close(f.changed)
		f.changed = make(chan struct{})
	}
}

// isKeyBlocked reports whether LiteLLM refused the key because it is blocked
// (a reconcile or an admin blocked it between two calls).
func isKeyBlocked(body []byte) bool {
	return bytes.Contains(body, []byte("Key is blocked"))
}

// rekey retires the slot's blocked cached key and mints a fresh one for the
// same call, holding the same hold. It is the retry path of a 401 "Key is
// blocked": the old key is dropped from the cache and its in-flight count
// released, then keyFor mints through the regular path.
func (s *Server) rekey(ctx context.Context, c *modelCall) error {
	old := c.key
	s.dropKey(c.slot, old)
	s.doneWith(c.slot, old)
	c.key = nil
	key, err := s.keyFor(ctx, c.waits, c.slot, c.task, c.saUID, c.models, c.pv)
	if err != nil {
		return err
	}
	c.key = key
	return nil
}

// HeaderDeployment names the deployment that answered (its litellm_params
// model, e.g. qwen3.8-max). LiteLLM rewrites the body's model to the alias
// the client asked for, so the header is the only place it shows; the
// gateway passes it on to factoryd's calls.
const HeaderDeployment = "x-litellm-model-name"

// maxSSELine bounds what usageScanner buffers of one line. The usage chunk
// is small; a longer line is content, passed through but not inspected.
const maxSSELine = 1 << 20

// usage is a completion's usage as LiteLLM reports it: the provider's
// tokens and, in a stream, LiteLLM's cost.
type usage struct {
	Cost    *float64 `json:"cost"`
	Prompt  int      `json:"prompt_tokens"`
	Output  int      `json:"completion_tokens"`
	Details struct {
		Cached int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// usageScanner watches an SSE stream for the usage chunk and the [DONE]
// line that ends it, or with doc keeps a JSON answer, up to maxSSELine, to
// parse once it ends.
type usageScanner struct {
	doc      bool
	pending  []byte
	skipping bool // the current line outgrew maxSSELine
	usage    usage
	done     bool
}

func (u *usageScanner) Write(p []byte) (int, error) {
	n := len(p)
	if u.doc {
		if !u.skipping {
			u.pending = append(u.pending, p...)
			if len(u.pending) > maxSSELine {
				u.pending, u.skipping = nil, true
			}
		}
		return n, nil
	}
	for {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			if !u.skipping {
				u.pending = append(u.pending, p...)
				if len(u.pending) > maxSSELine {
					u.pending, u.skipping = nil, true
				}
			}
			return n, nil
		}
		if !u.skipping {
			u.line(append(u.pending, p[:i]...))
		}
		u.pending, u.skipping = u.pending[:0], false
		p = p[i+1:]
	}
}

func (u *usageScanner) line(l []byte) {
	if data, ok := bytes.CutPrefix(bytes.TrimSpace(l), []byte("data:")); ok {
		u.done = u.done || string(bytes.TrimSpace(data)) == "[DONE]"
		u.parse(data)
	}
}

func (u *usageScanner) parse(data []byte) {
	if !bytes.Contains(data, []byte(`"usage"`)) {
		return
	}
	var ev struct {
		Usage *usage `json:"usage"`
	}
	if json.Unmarshal(data, &ev) == nil && ev.Usage != nil {
		u.usage = *ev.Usage
	}
}

// stream copies the upstream body with per-write flushes so SSE streaming
// responses pass through unbuffered. It returns the error that ended the
// copy: cut, the upstream's read, or left, the write to the client; both
// nil at the body's end.
func (s *Server) stream(w http.ResponseWriter, body io.Reader) (cut, left error) {
	flusher, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return nil, werr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err == io.EOF {
			return nil, nil
		}
		if err != nil {
			return err, nil
		}
	}
}

// contextOverflow are the words a provider's or LiteLLM's refusal of a
// prompt past the model's window carries: LiteLLM's mapped
// ContextWindowExceededError, OpenAI's and DashScope's code and sentence,
// Anthropic's, and the GLM family's.
var contextOverflow = []string{"contextwindowexceedederror", "context_length_exceeded", "maximum context length",
	"prompt is too long", "input is too long", "exceeds the model's maximum context", "context window", "range of input length"}

// isContextOverflow reports whether an upstream refusal is one of a
// prompt past the model's window: a 400, 413 or 422 that names it.
func isContextOverflow(status int, body []byte) bool {
	if status != http.StatusBadRequest && status != http.StatusRequestEntityTooLarge && status != http.StatusUnprocessableEntity {
		return false
	}
	lower := strings.ToLower(string(body))
	return slices.ContainsFunc(contextOverflow, func(w string) bool { return strings.Contains(lower, w) })
}

// maxUpstreamMessage bounds the provider's words an audit reason keeps.
const maxUpstreamMessage = 500

// upstreamMessage is an upstream error body's message, the body itself
// when it is no error object, scrubbed and cut at maxUpstreamMessage bytes:
// it lands in the audit table, so no key a provider echoes stays in it.
func (s *Server) upstreamMessage(body []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	msg := strings.TrimSpace(string(body))
	if json.Unmarshal(body, &e) == nil && e.Error.Message != "" {
		msg = e.Error.Message
	}
	return textutil.Truncate(s.scrub.String(msg), maxUpstreamMessage)
}

func isBudgetExceeded(body []byte) bool {
	var e struct {
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &e) == nil && e.Error.Type == "budget_exceeded"
}

func contentType(r *http.Request) string {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		return ct
	}
	return "application/json"
}

// refuseSpend writes a 402 refusal: the task's budget, the day or the
// month cap. The
// gateway refuses with 402; LiteLLM's 429 + budget_exceeded is only the
// backstop mapped onto it.
func (s *Server) refuseSpend(w http.ResponseWriter, pid *int64, task Task, kind, decision, alias, reason string) {
	s.audit(pid, task.ID, kind, decision, reason, alias, &task.SpentEUR)
	w.Header().Set(HeaderDecision, decision)
	writeError(w, http.StatusPaymentRequired, "budget_exceeded", reason)
}

func (s *Server) refuse(w http.ResponseWriter, pid *int64, taskID, kind, decision, reason, alias string, status int, typ string) {
	s.audit(pid, taskID, kind, decision, reason, alias, nil)
	w.Header().Set(HeaderDecision, decision)
	writeError(w, status, typ, reason)
}

// auditCall audits an admitted call with its output limit and hold, and
// the call row's own truth: the usage the provider reported, the modeled
// cost it was booked at (nil when none was reported), how long it ran and
// the status the upstream answered.
func (s *Server) auditCall(c *modelCall, decision, reason string, spend *float64) {
	if err := s.opts.Store.InsertAudit(context.Background(), AuditRow{
		TaskID: c.task.ID, Kind: c.kind, Thread: c.thread, Decision: decision, Reason: reason, ModelAlias: c.alias, SpendEUR: spend,
		PolicyVersion: c.pid, OutputLimit: &c.hold.MaxOut, HoldEUR: &c.hold.EUR, OverHold: c.overHold, Deployment: c.deployment,
		PromptTokens: c.usage.PromptTokens, CachedTokens: c.usage.CachedTokens, OutputTokens: c.usage.OutputTokens,
		CallCostEUR: c.callCost, DurationMS: int(c.duration.Milliseconds()), Status: c.status,
	}); err != nil {
		log.Printf("insert audit row (task %s, decision %s): %v", c.task.ID, decision, err)
	}
}

// audit persists the decision on a background context: audit rows are the
// record of what the gateway did and must survive the caller disconnecting.
func (s *Server) audit(pid *int64, taskID, kind, decision, reason, alias string, spend *float64) {
	if err := s.opts.Store.InsertAudit(context.Background(), AuditRow{
		TaskID:        taskID,
		Kind:          kind,
		Decision:      decision,
		Reason:        reason,
		ModelAlias:    alias,
		SpendEUR:      spend,
		PolicyVersion: pid,
	}); err != nil {
		log.Printf("insert audit row (task %q, decision %s): %v", taskID, decision, err) // #nosec G706 -- %q escapes every control character; the task id may be a refused header's string
	}
}

// writeProviderLimit writes the named refusal's 429 body: the provider's
// words and the class, the reset (parsed plus one minute) it named.
func writeProviderLimit(w http.ResponseWriter, class, until, words string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusTooManyRequests)
	json.NewEncoder(w).Encode(map[string]any{ // #nosec G104 -- best-effort response write
		"error": map[string]any{"message": words, "type": "provider_limit", "param": nil, "code": "429"},
		"class": class,
		"reset": until,
		"words": words,
	})
}

func writeError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{ // #nosec G104 -- best-effort response write
		"error": map[string]any{
			"message": msg,
			"type":    typ,
			"param":   nil,
			"code":    strconv.Itoa(status),
		},
	})
}
