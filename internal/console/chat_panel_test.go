package console

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The project agent's panel sits beside the board. A writer's project page holds it with
// the input, a reader's without the input, the history or the keys. A human who writes
// none of the projects, and a console without the chat's model, get no panel.
func TestChatPanel(t *testing.T) {
	r, _, _ := newChatRig(t)
	r.repoWriters["linkshort/linkshort"] = []string{"sebastian", "alice"}
	r.forgetWriters()
	ck, s := r.loggedIn(t)
	page := func(ck *http.Cookie, path string) string {
		t.Helper()
		rec := r.do(httptest.NewRequest(http.MethodGet, path, nil), ck)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		return rec.Body.String()
	}
	const code = "/?project=ai-software-factory-code"
	body := page(ck, code)
	for _, want := range []string{
		`<div id="screen" class="main with-chat">
<button type="button" class="edge-tab" data-tip="The board back; Esc also works">board</button>
<section id="chat" class="chat with-threads sw-collapsed" aria-labelledby="chat-title"`,
		`<section id="chat" class="chat with-threads sw-collapsed" aria-labelledby="chat-title" data-project="ai-software-factory-code" data-login="sebastian">
<div class="chat-head"><h2 id="chat-title">Chat</h2> <span class="chat-who">project agent · ai-software-factory-code</span> <button type="button" id="chat-full" class="wctl" aria-pressed="false" aria-label="Chat and board" data-tip="Grow the chat to the whole screen; the glyph flips, click again or press Esc for the board back"><svg viewBox="0 0 16 16" aria-hidden="true"><path class="exp" d="M9.5 2.5h4v4M6.5 13.5h-4v-4M3 13l10-10" fill="none" stroke="currentColor" stroke-width="1.5"/><path class="col" d="M13.5 6.5v-4h-4M2.5 9.5v4h4M13 3L3 13" fill="none" stroke="currentColor" stroke-width="1.5"/></svg></button> <button type="button" id="intake-btn" class="intake" data-intake="open" aria-pressed="false" data-tip="The project's intake: closed, the roadmap is not pulled and the agent takes no work off it on its own; every ask and need still files.">intake <span class="intake-name">open</span></button> <button type="button" id="chat-new" class="chat-new" data-tip="Start a new thread">New</button></div>
<nav id="switcher" class="ttable" aria-label="Your threads"><div class="thr"><span aria-hidden="true">mark · thread · last</span><button type="button" class="swtg" data-swtoggle aria-expanded="false" aria-label="Unfold the threads" data-tip="Unfold the threads">›</button></div>
<div id="thread-rows" class="trows"></div></nav>
<button type="button" class="sw-sum" data-swtoggle aria-expanded="false" aria-controls="switcher" hidden></button>
<div class="chat-main">
<div id="thread-head" class="thead"></div>
<p class="chat-start" title="Ask or tell the project agent. It reads, explains, files, answers, steers and approves as you, through the console's own actions; it runs no code.">Ask or tell the project agent. It reads, explains, files, answers, steers and approves as you, through the console's own actions; it runs no code.</p>
<div id="chat-log" class="chat-log" role="log" aria-label="The conversation with the project agent">
</div>
<div id="chat-answer" class="answer" role="group" aria-label="Answer" hidden></div>
<form id="chat-form" class="chat-form composer" method="post" action="/projects/ai-software-factory-code/chat">
<input type="hidden" name="csrf" value="` + s.csrf + `">
<p class="arch-note" hidden>archived, read-only <button type="button" class="linkbtn" data-restore-open>restore</button></p>
<p class="inbox-note" hidden>The factory's thread. Answer with its buttons, and write in a thread of your own. <button type="button" class="linkbtn" data-new-thread>New thread</button></p>
<div id="chat-palette" class="palette" role="listbox" aria-label="Commands" hidden></div>
<script type="application/json" id="chat-commands">[{"name":"compact","words":"the older turns of this thread become a summary"},{"name":"new","words":"a new thread"}]</script>
<ol id="chat-images" class="chat-images" aria-label="Images riding your next message" title="Each rides the message you send next, named for your text to point at; × drops one. A reload drops them all." hidden></ol>
<ol id="chat-docs" class="chat-docs" aria-label="Documents riding your next message" title="Each rides the message you send next, named for your text to point at; × drops one. A reload drops them all." hidden></ol>
<div class="prompt"><span class="ps" aria-hidden="true">›</span><label for="chat-input" class="visually-hidden">Your message to the project agent</label>
<textarea id="chat-input" name="message" rows="3" maxlength="8192" placeholder="Ask or tell the project… (Enter sends, Shift+Enter breaks the line, / lists the commands)" aria-keyshortcuts="/" aria-controls="chat-palette" aria-expanded="false"></textarea>
<button type="submit">Send</button></div>
<div class="own"><div class="own-l"><span class="cmds"><button type="button" class="cmd" data-cmd="compact" title="the older turns of this thread become a summary">/compact</button><button type="button" class="cmd" data-cmd="new" title="a new thread">/new</button></span></div></div>
</form>
</div><script src="/static/chat.js" defer></script>
</section>
<div id="chat-divider" role="separator" aria-orientation="vertical" aria-label="Drag it, or press the arrow keys, to resize the chat and the board" tabindex="0" data-tip="Drag to resize; the arrow keys step it"><span class="grip" aria-hidden="true">⤥</span></div>
<div id="board" data-project="ai-software-factory-code"`,
		`<dt><kbd>/</kbd></dt><dd>write to the project agent; <kbd>/</kbd> at the start of the box lists the commands</dd>
<dt><kbd>Ctrl</kbd>+<kbd>k</kbd></dt><dd>the threads: open one, or the inbox</dd>
<dt><kbd>Enter</kbd></dt><dd>send the message; <kbd>Shift</kbd>+<kbd>Enter</kbd> breaks the line</dd>
<dt><kbd>Escape</kbd></dt><dd>in the chat: stop the turn in flight; in the input when none runs: leave it</dd>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the writer's page lacks\n%s", want)
		}
	}
	if band, screen := strings.Index(body, `<details id="status-line" class="status"`), strings.Index(body, `<div id="screen" class="main with-chat">`); band < 0 || screen < 0 || band > screen {
		t.Errorf("the status band does not stand right above the screen")
	}
	rec := r.do(httptest.NewRequest(http.MethodGet, "/static/chat.js", nil))
	if js, _ := io.ReadAll(rec.Body); rec.Code != http.StatusOK || !strings.Contains(string(js), "var chatView = ") {
		t.Fatalf("GET /static/chat.js = %d, %d bytes", rec.Code, len(js))
	}

	// alice writes linkshort and reads the code project's repository
	r.c.cfg.HTTP = &http.Client{Transport: readerForgejo{http.DefaultTransport}}
	ak, _ := memberLogin(t, r, "alice")
	body = page(ak, code)
	if want := `<section id="chat" class="chat" aria-labelledby="chat-title">
<div class="chat-head"><h2 id="chat-title">Chat</h2> <span class="chat-who">project agent · ai-software-factory-code</span> <button type="button" id="chat-full" class="wctl" aria-pressed="false" aria-label="Chat and board" data-tip="Grow the chat to the whole screen; the glyph flips, click again or press Esc for the board back"><svg viewBox="0 0 16 16" aria-hidden="true"><path class="exp" d="M9.5 2.5h4v4M6.5 13.5h-4v-4M3 13l10-10" fill="none" stroke="currentColor" stroke-width="1.5"/><path class="col" d="M13.5 6.5v-4h-4M2.5 9.5v4h4M13 3L3 13" fill="none" stroke="currentColor" stroke-width="1.5"/></svg></button></div>
<div class="chat-main">
<p class="chat-start" title="You read this project: its writers chat with its agent.">You read this project: its writers chat with its agent.</p>
<div id="chat-log" class="chat-log" role="log" aria-label="The conversation with the project agent">
</div>
</div><script src="/static/chat.js" defer></script>
</section>
<div id="chat-divider" role="separator" aria-orientation="vertical" aria-label="Drag it, or press the arrow keys, to resize the chat and the board" tabindex="0" data-tip="Drag to resize; the arrow keys step it"><span class="grip" aria-hidden="true">⤥</span></div>`; !strings.Contains(body, want) {
		t.Errorf("the reader's page lacks\n%s", want)
	}
	for _, unwanted := range []string{"chat-form", "chat-input", "data-login", "<kbd>/</kbd>", "switcher", "thread-head"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("the reader's page holds %s", unwanted)
		}
	}

	r.repoWriters["sf/infra"] = []string{"bob"}
	bk, _ := memberLogin(t, r, "bob")
	if body := page(bk, "/"); !strings.Contains(body, `id="chat"`) || !strings.Contains(body, `<span class="chat-who">project agent · ai-software-factory-infra</span>`) {
		t.Error("bob, who writes the infra project, has no panel with its agent")
	}
	r.projects.rows = append(r.projects.rows, kernel.Project{Name: "unborn", Repository: "unborn/unborn", MergeRule: "human", Objects: "factory", Agents: "coder", File: true})
	r.repoWriters["unborn/unborn"] = []string{"carol"}
	cc, _ := memberLogin(t, r, "carol")
	none := func(who, body string) {
		t.Helper()
		for _, unwanted := range []string{`id="chat"`, "with-chat", "chat.js"} {
			if strings.Contains(body, unwanted) {
				t.Errorf("%s: the page holds %s", who, unwanted)
			}
		}
	}
	none("carol, who writes none of the projects factoryd works on", page(cc, "/"))
	r.c.cfg.Operator = nil
	none("a console without the model", page(ck, code))
}

// The panel stops a turn in flight. A press on the thinking mark's button and Escape
// each post the open thread's stop with its number and owner. Run under node, which the
// test needs.
func TestChatPanelStopsATurn(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	const driver = `var fs = require("fs"), vm = require("vm");
var listeners = [], posts = [], gets = 0, made = [], stopFails = false, byId = {};
function el() {
  var e = {textContent: "", innerHTML: "", hidden: false, className: "", value: "", disabled: false, blurred: false,
    dataset: {login: "sebastian", project: "p"}, style: {setProperty: function () {}},
    classList: {add: function () {}, remove: function () {}, toggle: function () {}, contains: function () { return false; }},
    setAttribute: function () {}, focus: function () {}, blur: function () { e.blurred = true; }, remove: function () {},
    appendChild: function (c) { return c; }, insertBefore: function (c) { return c; }, contains: function () { return true; },
    closest: function () { return null; }, firstChild: null, previousElementSibling: null,
    querySelector: function () { return el(); }, querySelectorAll: function () { return []; },
    getBoundingClientRect: function () { return {left: 0, width: 0}; }, clientWidth: 0};
  e.addEventListener = function (kind, fn) { listeners.push({el: e, kind: kind, fn: fn}); };
  return e;
}
var document = {title: "Factory console", hidden: false,
  createElement: function (tag) { var t = el();
    if (tag === "template") { var html = ""; t.content = {firstElementChild: el()};
      Object.defineProperty(t, "innerHTML", {get: function () { return html; }, set: function (v) { html = v; made.push(v); }}); }
    return t; },
  getElementById: function (id) {
    if (id === "img-zoom" || id === "thread-dialog" || id === "screen" || id === "chat-divider") return null;
    return byId[id] || (byId[id] = el());
  },
  addEventListener: function (kind, fn) { listeners.push({el: document, kind: kind, fn: fn}); },
  querySelector: function () { return el(); }, querySelectorAll: function () { return []; },
  documentElement: el(), body: el(), activeElement: null};
byId["chat-form"] = el();
byId["chat-form"].elements = {csrf: {value: "tok"}};
var sandbox = {document: document, console: {log: function () {}, error: function () {}},
  fetch: function (url, opts) {
    var u = String(url);
    if (opts && opts.method === "POST") {
      if (/\/chat\/stop$/.test(u)) {
        posts.push({url: u, body: String(opts.body), csrf: opts.headers["X-CSRF-Token"]});
        return stopFails ? Promise.reject(new Error("the stop did not reach the console")) : Promise.resolve({ok: true});
      }
      return new Promise(function () {}); // the turn that never ends
    }
    if (/\/chat(\?|$)/.test(u)) gets++;
    return Promise.resolve({ok: true, json: function () {
      return Promise.resolve(/\/conversations$/.test(u) ? [] :
        {conversation: 3, messages: [], thread: {number: 3, title: "", state: "active", working: true}});
    }});
  },
  setInterval: function () { return 0; }, setTimeout: function () { return 0; }, clearTimeout: function () {}, clearInterval: function () {},
  localStorage: {getItem: function () { return null; }, setItem: function () {}},
  URL: {createObjectURL: function () { return ""; }}, FormData: function () { return {append: function () {}}; },
  URLSearchParams: function (p) { this.toString = function () { return Object.keys(p).map(function (k) { return k + "=" + p[k]; }).join("&"); }; },
  getComputedStyle: function () { return {fontSize: "16px"}; }};
sandbox.window = sandbox;
sandbox.location = {hash: "", pathname: "/", search: ""};
vm.createContext(sandbox);
vm.runInNewContext(fs.readFileSync("static/time.js", "utf8") + fs.readFileSync(process.argv[1], "utf8"), sandbox);
var fire = function (on, kind, e) { listeners.forEach(function (l) { if (l.el === on && l.kind === kind) l.fn(e); }); };
var stopButton = function () { return {closest: function (sel) { return sel === "[data-stop]" ? this : null; }}; };
var tick = function () { return new Promise(function (done) { setTimeout(done, 0); }); };
var out = {};
Promise.resolve().then(function () {
  fire(byId["chat-input"], "keydown", {key: "Escape", stopPropagation: function () {}});
  out.idleEscapeLeaves = byId["chat-input"].blurred && posts.length === 0;
}).then(function () {
  return tick(); // the opening read settles: the thread takes its number
}).then(function () {
  fire(byId["chat-log"], "click", {target: stopButton()});
  out.stopWithoutStream = posts.length === 1 && posts[0].url === "/projects/p/chat/stop" &&
    posts[0].body === "conversation=3&owner=" && posts[0].csrf === "tok";
  return tick(); // the stop with no stream open reloads the thread
}).then(function () {
  out.reloadedAfterStop = gets === 2;
  byId["chat-input"].value = "what is open?";
  fire(byId["chat-form"], "submit", {preventDefault: function () {}});
  return tick(); // the turn starts and streams
}).then(function () {
  fire(byId["chat-log"], "click", {target: stopButton()});
  out.stopByClick = posts.length === 2;
}).then(function () {
  fire(byId["chat-input"], "keydown", {key: "Escape", stopPropagation: function () {}});
  out.stopByEscapeInInput = posts.length === 3;
}).then(function () {
  fire(byId["chat"], "keydown", {key: "Escape", stopPropagation: function () {}});
  out.stopByEscapeInPanel = posts.length === 4;
}).then(function () {
  stopFails = true;
  fire(byId["chat-log"], "click", {target: stopButton()});
  return tick().then(tick); // the failed stop's error row lands in the log
}).then(function () {
  out.failedStopShowsError = made.some(function (h) { return /chat-error/.test(h) && /stop did not reach/.test(h); });
}).then(function () {
  console.log(JSON.stringify(out));
});`
	cmd := exec.CommandContext(t.Context(), node, "-e", driver, "static/chat.js")
	cmd.Env = append(os.Environ(), "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var got struct {
		IdleEscapeLeaves, StopWithoutStream, ReloadedAfterStop, StopByClick, StopByEscapeInInput, StopByEscapeInPanel, FailedStopShowsError bool
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node said %s: %v", out, err)
	}
	if !got.IdleEscapeLeaves {
		t.Error("Escape with no turn in flight does not only leave the input")
	}
	if !got.StopWithoutStream {
		t.Error("a press on the mark's button posts no stop of the working thread")
	}
	if !got.ReloadedAfterStop {
		t.Error("a stop with no stream open does not reload the thread")
	}
	if !got.StopByClick {
		t.Error("a press on the mark's button during a turn posts no stop")
	}
	if !got.StopByEscapeInInput {
		t.Error("Escape in the chat's input during a turn posts no stop")
	}
	if !got.StopByEscapeInPanel {
		t.Error("Escape elsewhere in the chat panel during a turn posts no stop")
	}
	if !got.FailedStopShowsError {
		t.Error("a stop POST that fails shows no error row in the open thread")
	}
}

// A set_pool offer renders the operation, the cent-precision EUR input holding the
// suggestion, and the ceiling the change would stand at. Do it on an edited amount posts
// the correction object, and a malformed edit posts nothing. Run under node.
func TestPoolProposalPanel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	const driver = `var fs = require("fs"), vm = require("vm");
var listeners = [], posts = [], made = [], sends = [], byId = {};
function el() {
  var e = {textContent: "", innerHTML: "", hidden: false, className: "", value: "", disabled: false,
    dataset: {login: "sebastian", project: "p"}, style: {setProperty: function () {}},
    classList: {add: function () {}, remove: function () {}, toggle: function () {}, contains: function () { return false; }},
    setAttribute: function () {}, focus: function () {}, blur: function () {}, remove: function () { e.gone = true; },
    appendChild: function (c) { return c; }, insertBefore: function (c) { return c; }, after: function (c) { e.aftered = c; },
    contains: function () { return true; }, closest: function () { return null; }, firstChild: null, previousElementSibling: null,
    querySelector: function () { return el(); }, querySelectorAll: function () { return []; },
    getBoundingClientRect: function () { return {left: 0, width: 0}; }, clientWidth: 0};
  e.addEventListener = function (kind, fn) { listeners.push({el: e, kind: kind, fn: fn}); };
  return e;
}
var document = {title: "Factory console", hidden: false,
  createElement: function (tag) { var t = el();
    if (tag === "template") { var html = ""; t.content = {firstElementChild: el()};
      Object.defineProperty(t, "innerHTML", {get: function () { return html; }, set: function (v) { html = v; made.push(v); }}); }
    return t; },
  getElementById: function (id) {
    if (id === "img-zoom" || id === "thread-dialog" || id === "screen" || id === "chat-divider") return null;
    return byId[id] || (byId[id] = el());
  },
  addEventListener: function (kind, fn) { listeners.push({el: document, kind: kind, fn: fn}); },
  querySelector: function () { return el(); }, querySelectorAll: function () { return []; },
  documentElement: el(), body: el(), activeElement: null};
byId["chat-form"] = el();
byId["chat-form"].elements = {csrf: {value: "tok"}};
byId["chat-form"].parentNode = el();
function sse(text) { var sent = false; return {read: function () {
  if (!sent) { sent = true; return Promise.resolve({done: false, value: text}); }
  return Promise.resolve({done: true}); }}; }
var sandbox = {document: document, console: {log: function () {}, error: function () {}},
  fetch: function (url, opts) {
    var u = String(url);
    if (opts && opts.method === "POST") {
      posts.push({url: u, body: opts.body === undefined ? "" : String(opts.body),
        type: (opts.headers || {})["Content-Type"] || "", csrf: (opts.headers || {})["X-CSRF-Token"]});
      if (/\/chat\/(seen|stop)$/.test(u)) return Promise.resolve({ok: true});
      return Promise.resolve({ok: true, headers: {get: function (h) { return String(h).toLowerCase() === "content-type" ? "text/event-stream" : null; }},
        body: {getReader: function () { return sse("event: done\ndata: {}\n\n"); }}});
    }
    return Promise.resolve({ok: true, json: function () {
      return Promise.resolve(/\/conversations$/.test(u) ? [] :
        {conversation: 3, messages: [], thread: {number: 3, title: "", state: "active"}}); }});
  },
  setInterval: function () { return 0; }, setTimeout: function (done) { done(); return 0; }, clearTimeout: function () {}, clearInterval: function () {},
  localStorage: {getItem: function () { return null; }, setItem: function () {}},
  URL: {createObjectURL: function () { return ""; }},
  FormData: function () { var f = {parts: []}; f.append = function (k, v) { f.parts.push([k, String(v)]); }; sends.push(f); return f; },
  URLSearchParams: function (p) { this.toString = function () { return Object.keys(p).map(function (k) { return k + "=" + p[k]; }).join("&"); }; },
  TextDecoder: function () { this.decode = function (v) { return v == null ? "" : String(v); }; },
  getComputedStyle: function () { return {fontSize: "16px"}; }};
sandbox.window = sandbox;
sandbox.location = {hash: "", pathname: "/", search: ""};
vm.createContext(sandbox);
vm.runInNewContext(fs.readFileSync("static/time.js", "utf8") + fs.readFileSync(process.argv[1], "utf8"), sandbox);
var tick = function () { return new Promise(function (done) { setTimeout(done, 0); }); };
var chatView = sandbox.chatView;
var fire = function (on, kind, e) { listeners.forEach(function (l) { if (l.el === on && l.kind === kind) l.fn(e); }); };
function cardFake(tok, pool) {
  var preview = el(), input = {value: String(pool.eur)};
  var edit = {dataset: {action: pool.action, from: String(pool.from_eur), suggested: String(pool.eur)},
    elements: {eur: input},
    querySelector: function (sel) { return sel === "[data-pool-preview]" ? preview : null; }};
  var foot = el(), card = {dataset: {proposal: tok}, gone: false,
    querySelector: function (sel) { return sel === ".pfoot" ? foot : sel === "form[data-pool]" ? (pool && edit) : null; },
    remove: function () { card.gone = true; }};
  var btn = function (attr) { return {hasAttribute: function (a) { return a === attr; },
    closest: function (sel) { return sel === "button" ? this : sel === ".proposal" ? card : null; }}; };
  return {card: card, foot: foot, edit: edit, input: input, preview: preview, doit: btn("data-doit"), skip: btn("data-skip")};
}
var poolSet = {action: "set", eur: 10, from_eur: 0, to_eur: 10, reason: "the month's two verified findings"};
var cleared = null, brokenEnter = null, enterPrevented = false;
var out = {setHTML: chatView.proposalHTML({id: "tok1", tool: "set_pool", arguments: '{"action":"set","eur":10,"reason":"the month\'s two verified findings"}',
  description: "Set the pool", pool: poolSet})};
Promise.resolve().then(function () {
  return tick(); // the opening read settles
}).then(function () {
  var card = cardFake("tok9", poolSet);
  fire(byId["chat-log"], "click", {target: card.skip});
  out.skipRemoved = card.card.gone === true;
  out.renderAndSkipAskNothing = posts.length === 0;
  var card = cardFake("tok1", poolSet);
  card.input.value = "12";
  fire(byId["chat-log"], "click", {target: card.doit});
  return tick(); // the corrected press runs
}).then(function () {
  var press = posts.filter(function (p) { return /\/proposals\/tok1$/.test(p.url); })[0];
  out.correctionBody = !!press && press.body === '{"correction":{"eur":12}}' && press.type === "application/json" && press.csrf === "tok";
  cleared = cardFake("tok1", poolSet);
  cleared.input.value = "";
  fire(byId["chat-log"], "click", {target: cleared.doit});
  brokenEnter = cardFake("tok1", poolSet);
  brokenEnter.input.value = "12";
  fire(byId["chat-log"], "submit", {target: {closest: function (sel) { return sel === "form[data-pool]" ? brokenEnter.edit : null; }},
    preventDefault: function () { enterPrevented = true; }});
  return tick().then(tick); // the refused press and the Enter ask nothing
}).then(function () {
  out.clearedPostsNothing = posts.filter(function (p) { return /\/proposals\//.test(p.url); }).length === 1;
  out.clearedKeepsCard = !!cleared.foot.aftered && made.join("\n").indexOf("Enter a valid EUR amount") >= 0 && cleared.card.gone !== true;
  out.enterKeepsEdit = enterPrevented === true && brokenEnter.input.value === "12";
  console.log(JSON.stringify(out));
});`
	cmd := exec.CommandContext(t.Context(), node, "-e", driver, "static/chat.js")
	cmd.Env = append(os.Environ(), "TZ=UTC")
	outBytes, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(outBytes, &got); err != nil {
		t.Fatalf("node said %s: %v", outBytes, err)
	}
	if want := `<div class="proposal pool" data-proposal="tok1"><p class="ptitle">I will:</p><ul><li>Set the pool</li></ul>` +
		`<form class="pool-edit" data-pool data-action="set" data-from="0" data-suggested="10">` +
		`<label>Set the pool at, EUR <input type="number" name="eur" step="0.01" min="0.01" value="10" aria-label="Set the pool at, EUR"></label>` +
		`<p class="pool-reason">reason (fixed): the month's two verified findings</p>` +
		`<p class="pool-preview" data-pool-preview>the pool would stand at 10.00 EUR</p></form>` +
		`<p class="pfoot"><button type="button" class="doit" data-doit>Do it</button> <button type="button" class="skip" data-skip>Skip</button></p></div>`; got["setHTML"] != want {
		t.Errorf("the set_pool proposal =\n%s\nwant\n%s", got["setHTML"], want)
	}
	for _, c := range []struct{ name, why string }{
		{"skipRemoved", "Skip does not take the proposal away"},
		{"renderAndSkipAskNothing", "rendering or Skip asked the console for something"},
		{"correctionBody", "a Do it on the corrected EUR 12 does not post exactly the correction object"},
		{"clearedPostsNothing", "a cleared amount posts to the proposal anyway"},
		{"clearedKeepsCard", "a cleared amount does not leave the refusal line on a pending card"},
		{"enterKeepsEdit", "Enter on the pool-edit form navigates away instead of keeping the edit"},
	} {
		if got[c.name] != true {
			t.Error(c.why)
		}
	}
}

// The top-up proposal's increment input holds the suggestion, and the preview follows
// the edited number before any confirmation. The corrected press posts the increment
// alone, and a malformed increment posts nothing. Run under node.
func TestPoolTopUpPanel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	const driver = `var fs = require("fs"), vm = require("vm");
var listeners = [], posts = [], made = [], byId = {};
function el() {
  var e = {textContent: "", innerHTML: "", hidden: false, className: "", value: "", disabled: false,
    dataset: {login: "sebastian", project: "p"}, style: {setProperty: function () {}},
    classList: {add: function () {}, remove: function () {}, toggle: function () {}, contains: function () { return false; }},
    setAttribute: function () {}, focus: function () {}, blur: function () {}, remove: function () { e.gone = true; },
    appendChild: function (c) { return c; }, insertBefore: function (c) { return c; }, after: function (c) { e.aftered = c; },
    contains: function () { return true; }, closest: function () { return null; }, firstChild: null, previousElementSibling: null,
    querySelector: function () { return el(); }, querySelectorAll: function () { return []; },
    getBoundingClientRect: function () { return {left: 0, width: 0}; }, clientWidth: 0};
  e.addEventListener = function (kind, fn) { listeners.push({el: e, kind: kind, fn: fn}); };
  return e;
}
var document = {title: "Factory console", hidden: false,
  createElement: function (tag) { var t = el();
    if (tag === "template") { var html = ""; t.content = {firstElementChild: el()};
      Object.defineProperty(t, "innerHTML", {get: function () { return html; }, set: function (v) { html = v; made.push(v); }}); }
    return t; },
  getElementById: function (id) {
    if (id === "img-zoom" || id === "thread-dialog" || id === "screen" || id === "chat-divider") return null;
    return byId[id] || (byId[id] = el());
  },
  addEventListener: function (kind, fn) { listeners.push({el: document, kind: kind, fn: fn}); },
  querySelector: function () { return el(); }, querySelectorAll: function () { return []; },
  documentElement: el(), body: el(), activeElement: null};
byId["chat-form"] = el();
byId["chat-form"].elements = {csrf: {value: "tok"}};
function sse(text) { var sent = false; return {read: function () {
  if (!sent) { sent = true; return Promise.resolve({done: false, value: text}); }
  return Promise.resolve({done: true}); }}; }
var sandbox = {document: document, console: {log: function () {}, error: function () {}},
  fetch: function (url, opts) {
    var u = String(url);
    if (opts && opts.method === "POST") {
      posts.push({url: u, body: opts.body === undefined ? "" : String(opts.body), type: (opts.headers || {})["Content-Type"] || ""});
      if (/\/chat\/(seen|stop)$/.test(u)) return Promise.resolve({ok: true});
      return Promise.resolve({ok: true, headers: {get: function (h) { return String(h).toLowerCase() === "content-type" ? "text/event-stream" : null; }},
        body: {getReader: function () { return sse("event: done\ndata: {}\n\n"); }}});
    }
    return Promise.resolve({ok: true, json: function () {
      return Promise.resolve(/\/conversations$/.test(u) ? [] :
        {conversation: 3, messages: [], thread: {number: 3, title: "", state: "active"}}); }});
  },
  setInterval: function () { return 0; }, setTimeout: function (done) { done(); return 0; }, clearTimeout: function () {}, clearInterval: function () {},
  localStorage: {getItem: function () { return null; }, setItem: function () {}},
  URL: {createObjectURL: function () { return ""; }},
  FormData: function () { return {append: function () {}}; },
  URLSearchParams: function (p) { this.toString = function () { return Object.keys(p).map(function (k) { return k + "=" + p[k]; }).join("&"); }; },
  TextDecoder: function () { this.decode = function (v) { return v == null ? "" : String(v); }; },
  getComputedStyle: function () { return {fontSize: "16px"}; }};
sandbox.window = sandbox;
sandbox.location = {hash: "", pathname: "/", search: ""};
vm.createContext(sandbox);
vm.runInNewContext(fs.readFileSync("static/time.js", "utf8") + fs.readFileSync(process.argv[1], "utf8"), sandbox);
var tick = function () { return new Promise(function (done) { setTimeout(done, 0); }); };
var chatView = sandbox.chatView;
var fire = function (on, kind, e) { listeners.forEach(function (l) { if (l.el === on && l.kind === kind) l.fn(e); }); };
function cardFake(tok, pool) {
  var preview = el(), input = {value: String(pool ? pool.eur : "")};
  var edit = pool ? {dataset: {action: pool.action, from: String(pool.from_eur), suggested: String(pool.eur)},
    elements: {eur: input},
    querySelector: function (sel) { return sel === "[data-pool-preview]" ? preview : null; }} : null;
  var foot = el(), card = {dataset: {proposal: tok}, gone: false,
    querySelector: function (sel) { return sel === ".pfoot" ? foot : sel === "form[data-pool]" ? edit : null; },
    remove: function () { card.gone = true; }};
  var btn = function (attr) { return {hasAttribute: function (a) { return a === attr; },
    closest: function (sel) { return sel === "button" ? this : sel === ".proposal" ? card : null; }}; };
  return {card: card, foot: foot, edit: edit, input: input, preview: preview, doit: btn("data-doit"), skip: btn("data-skip")};
}
var topUp = {action: "top_up", eur: 5, from_eur: 10, to_eur: 15, reason: "a second verified finding"};
var malformed = null;
var out = {topUpHTML: chatView.proposalHTML({id: "tok7", tool: "set_pool", arguments: "{}", description: "Top up the pool", pool: topUp}),
  plainHTML: chatView.proposalHTML({id: "tok2", tool: "new_card", arguments: '{"title":"Cache metrics","track":"direct"}',
    description: "File a card, title Cache metrics, track direct"})};
Promise.resolve().then(function () {
  return tick();
}).then(function () {
  var card = cardFake("tok7", topUp);
  card.input.value = "4";
  fire(byId["chat-log"], "input", {target: {closest: function (sel) { return sel === "form[data-pool]" ? card.edit : null; }}});
  out.previewFollows = card.preview.textContent === "the pool would stand at 14.00 EUR";
  out.previewAsksNothing = posts.length === 0;
  fire(byId["chat-log"], "click", {target: card.doit});
  return tick(); // the corrected press runs
}).then(function () {
  var press = posts.filter(function (p) { return /\/proposals\/tok7$/.test(p.url); })[0];
  out.correctedIncrement = !!press && press.body === '{"correction":{"eur":4}}' && press.type === "application/json";
  var plain = cardFake("tok2", null);
  fire(byId["chat-log"], "click", {target: plain.doit});
  return tick(); // the unrelated proposal's press runs
}).then(function () {
  var press = posts.filter(function (p) { return /\/proposals\/tok2$/.test(p.url); })[0];
  out.plainEmptyBody = !!press && press.body === "" && press.type === "application/x-www-form-urlencoded";
  malformed = cardFake("tok7", topUp);
  malformed.input.value = "abc";
  fire(byId["chat-log"], "click", {target: malformed.doit});
  return tick().then(tick); // the malformed press refuses before any request
}).then(function () {
  out.nonFinitePostsNothing = posts.filter(function (p) { return /\/proposals\/tok7$/.test(p.url); }).length === 1 &&
    !!malformed.foot.aftered && made.join("\n").indexOf("Enter a valid EUR amount") >= 0;
  console.log(JSON.stringify(out));
});`
	cmd := exec.CommandContext(t.Context(), node, "-e", driver, "static/chat.js")
	cmd.Env = append(os.Environ(), "TZ=UTC")
	outBytes, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(outBytes, &got); err != nil {
		t.Fatalf("node said %s: %v", outBytes, err)
	}
	if want := `<div class="proposal pool" data-proposal="tok7"><p class="ptitle">I will:</p><ul><li>Top up the pool</li></ul>` +
		`<form class="pool-edit" data-pool data-action="top_up" data-from="10" data-suggested="5">` +
		`<label>Top up the pool by, EUR <input type="number" name="eur" step="0.01" min="0.01" value="5" aria-label="Top up the pool by, EUR"></label>` +
		`<p class="pool-reason">reason (fixed): a second verified finding</p>` +
		`<p class="pool-preview" data-pool-preview>the pool would stand at 15.00 EUR</p></form>` +
		`<p class="pfoot"><button type="button" class="doit" data-doit>Do it</button> <button type="button" class="skip" data-skip>Skip</button></p></div>`; got["topUpHTML"] != want {
		t.Errorf("the top_up proposal =\n%s\nwant\n%s", got["topUpHTML"], want)
	}
	if want := `<div class="proposal" data-proposal="tok2"><p class="ptitle">I will:</p><ul><li>File a card, title Cache metrics, track direct</li></ul>` +
		`<details class="args"><summary>new_card arguments</summary><pre>{&quot;title&quot;:&quot;Cache metrics&quot;,&quot;track&quot;:&quot;direct&quot;}</pre></details>` +
		`<p class="pfoot"><button type="button" class="doit" data-doit>Do it</button> <button type="button" class="skip" data-skip>Skip</button></p></div>`; got["plainHTML"] != want {
		t.Errorf("the unrelated proposal =\n%s\nwant\n%s", got["plainHTML"], want)
	}
	for _, c := range []struct{ name, why string }{
		{"previewFollows", "an edited increment of 4 against EUR 10 does not preview EUR 14"},
		{"previewAsksNothing", "the preview asked the console for something before the confirmation"},
		{"correctedIncrement", "a Do it on the corrected increment does not post exactly the correction object"},
		{"plainEmptyBody", "an unrelated proposal's Do it does not post an empty body as before"},
		{"nonFinitePostsNothing", "a malformed increment posts to the proposal instead of the refusal line"},
	} {
		if got[c.name] != true {
			t.Error(c.why)
		}
	}
}

// An answer's document path and its Markdown links render as docref anchors. A code
// path, an external link and a code span stay text.
func TestChatPanelDocrefs(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	const driver = `var chatView = require("vm").runInNewContext(require("fs").readFileSync("static/time.js", "utf8") + require("fs").readFileSync(process.argv[1], "utf8") + "\nchatView",
  {document: {getElementById: function () { return null; }}});
console.log(JSON.stringify([
  chatView.md("The backlog plan is docs/plans/2026-09-24-build-plan.md."),
  chatView.md("See [the build plan](docs/plans/2026-09-24-build-plan.md)."),
  chatView.md("See [the plan](plans/2026-09-24-build-plan.md)."),
  chatView.md("The change is internal/console/chat.go, the [wiki](https://example.com/wiki) aside."),
  chatView.md("The roadmap is ` + "`docs/roadmap.md`" + ` in code.")
]));`
	cmd := exec.CommandContext(t.Context(), node, "-e", driver, "static/chat.js")
	cmd.Env = append(os.Environ(), "TZ=UTC")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("node said %s: %v", out, err)
	}
	const anchor = `<a class="docref" data-doc="docs/plans/2026-09-24-build-plan.md" href="?doc=docs/plans/2026-09-24-build-plan.md">`
	want := []string{
		`<p>The backlog plan is ` + anchor + `docs/plans/2026-09-24-build-plan.md</a>.</p>`,
		`<p>See ` + anchor + `the build plan</a>.</p>`,
		`<p>See ` + anchor + `the plan</a>.</p>`,
		`<p>The change is internal/console/chat.go, the [wiki](https://example.com/wiki) aside.</p>`,
		`<p>The roadmap is <code>docs/roadmap.md</code> in code.</p>`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("chatView.md under node:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
