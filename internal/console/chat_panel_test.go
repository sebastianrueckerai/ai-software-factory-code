package console

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
)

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
  querySelector: function (sel) { return sel[0] === "#" && !/\s/.test(sel) ? document.getElementById(sel.slice(1)) : el(); }, querySelectorAll: function () { return []; },
  documentElement: el(), body: el(), activeElement: null};
byId["chat-form"] = el();
byId["chat-form"].elements = {csrf: {value: "tok"}, namedItem: function (n) { return this[n]; }};
function Any() {}
Object.defineProperty(Any, Symbol.hasInstance, {value: function () { return true; }});
var sandbox = {document: document, Element: Any, HTMLElement: Any, HTMLFormElement: Any, HTMLInputElement: Any, HTMLTextAreaElement: Any, HTMLButtonElement: Any, console: {log: function () {}, error: function () {}},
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
vm.runInNewContext(fs.readFileSync("static/dom.js", "utf8") + fs.readFileSync("static/time.js", "utf8") + fs.readFileSync(process.argv[1], "utf8"), sandbox);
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
