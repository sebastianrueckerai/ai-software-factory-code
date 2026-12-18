// busy: a form in el is being filled in (a field focused, text typed, a
// choice changed), a fold in it is open or text in it is selected, so a
// swap of el would wipe, close or drop it. The card drawer sits outside the board, so an
// open drawer does not hold the board's swaps: the ages keep ticking. The
// find's box holds none, focused or holding text: its text applies as you
// type, and its form outlives every swap of the board (hx-preserve).
/** @param {HTMLElement} el */
function busy(el) {
  if (el.querySelector("details[open]")) return true;
  var s = getSelection();
  if (s && !s.isCollapsed && s.containsNode(el, true)) return true;
  var a = document.activeElement;
  if (a && a.id !== "q" && el.contains(a) && a.matches("input, textarea, select")) return true;
  for (const f of el.querySelectorAll("input, textarea")) {
    if (!(f instanceof HTMLInputElement || f instanceof HTMLTextAreaElement)) continue;
    if (f.type === "hidden" || f.id === "q") continue;
    if (
      f instanceof HTMLInputElement && (f.type === "radio" || f.type === "checkbox")
        ? f.checked !== f.defaultChecked
        : f.value !== f.defaultValue
    )
      return true;
  }
  return false;
}
// reads: the request of d, an htmx event's detail, is a read of the board
// the member asked for, the find or a column menu's choice, which lands on
// the board in place. Its requestConfig names the form that asked even
// once the swap has taken it off the page.
/** @param {HtmxDetail} d */
function reads(d) {
  var f = (d.requestConfig || d).elt;
  return f.id === "find" || f.classList.contains("menu-pop");
}
// pressAnswer: the request of d is the board a press's answer asks for
// (the board-refresh trigger), the press's answer itself.
/** @param {HtmxDetail} d */
function pressAnswer(d) {
  var t = d.requestConfig && d.requestConfig.triggeringEvent;
  return !!t && t.type === "board-refresh";
}
// The board's own requests, the swaps the stream asks for, skip a busy
// board. A press's board does not: hx-preserve keeps the typed fields.
document.addEventListener("htmx:beforeRequest", function (e) {
  if (e.detail.elt.id === "board" && !pressAnswer(e.detail) && busy(e.detail.elt))
    e.preventDefault();
});
// A board that loaded more finished cards keeps them: what answers the
// board, a swap or an action, reads as many of each column's as it shows.
// The find and the menus read the board anew, as a reload does, and their
// URL is the one they put in the address bar.
// the cases in view: a read of the board names, for each card that shows
// a case at the human, the case it shows, which the swap then keeps
function casesInView() {
  /** @type {string[]} */
  var out = [];
  document.querySelectorAll("#board [data-case]").forEach(function (k) {
    var v = k.dataset.card + ":" + k.dataset.case;
    if (out.indexOf(v) < 0) out.push(v);
  });
  return out;
}
document.addEventListener("htmx:configRequest", function (e) {
  if (
    e.detail.target &&
    e.detail.target.id === "board" &&
    e.detail.verb === "get" &&
    !reads(e.detail)
  ) {
    let shown = casesInView();
    if (shown.length) e.detail.parameters["case"] = shown;
  }
  if (!e.detail.target || e.detail.target.id !== "board" || reads(e.detail)) return;
  document.querySelectorAll("#board [data-finished]").forEach(function (col) {
    e.detail.parameters[col.dataset.finished + "-shown"] = String(
      col.querySelectorAll("[data-card]").length,
    );
  });
});

// A refused board action answers one sentence; htmx swaps nothing on an
// error, so show it, the instants its X-Times names in the browser's zone
// (time.js timed). Every answer of the console carries its
// Content-Security-Policy: a 502 to 504 without
// it, or no answer at all, is the router's while the console's pod rolls,
// and says so in place of the router's text. The board's own reads flash
// nothing: the stream reads the board again once it is back.
/** @param {HtmxEvent} e */
function refused(e) {
  var flash = document.getElementById("flash"),
    xhr = e.detail.xhr;
  if (!flash || e.detail.elt.id === "board") return;
  var rolling =
    !xhr.status ||
    (xhr.status >= 502 && xhr.status <= 504 && !xhr.getResponseHeader("Content-Security-Policy"));
  flash.textContent = rolling
    ? "The factory did not answer: it restarts after a deploy. Try again in a moment."
    : xhr.responseText.trim() || "The factory refused: " + xhr.status;
  var times = !rolling && xhr.getResponseHeader("X-Times");
  if (times) flash.innerHTML = timed(flash.innerHTML, JSON.parse(times));
  flash.hidden = false;
}
document.addEventListener("htmx:responseError", refused);
document.addEventListener("htmx:sendError", refused);
// An answer for a board that has left the page since it was asked for (a
// find answered first) is not swapped: htmx would still run hx-preserve on
// it and move the live find into the content it then throws away. Only the
// swap is skipped: a refusal still flashes and a redirect still leads. The
// guard sits on the targeted board, which htmx tells of the swap even once
// it left the page, knows its answer by the request's xhr, and goes when
// the xhr ends. The stream's reads and the cards' and the drawer's forms
// aimed at the board pass here; the find and the menus land on the board
// in place instead.
document.addEventListener("htmx:beforeRequest", function (e) {
  const t = e.detail.target,
    xhr = e.detail.xhr;
  if (e.defaultPrevented || !t || t.id !== "board" || reads(e.detail)) return;
  const guard = /** @param {HtmxEvent} ev */ (ev) => {
    if (ev.detail.xhr === xhr && !t.isConnected) ev.detail.shouldSwap = false;
  };
  t.addEventListener("htmx:beforeSwap", guard);
  xhr.addEventListener("loadend", function () {
    t.removeEventListener("htmx:beforeSwap", guard);
  });
});
document.addEventListener("htmx:beforeRequest", function (e) {
  var flash = document.getElementById("flash");
  if (flash && e.detail.elt.id !== "board") flash.hidden = true;
});

// The new-task form offers the tracks of the chosen project's process only.
function offerTracks() {
  var project = /** @type {HTMLSelectElement | null} */ (document.getElementById("project")),
    track = /** @type {HTMLSelectElement | null} */ (document.getElementById("track"));
  if (!project || !track) return;
  for (let i = 0; i < track.options.length; i++) {
    let o = /** @type {HTMLOptionElement} */ (track.options[i]);
    o.disabled =
      o.dataset.projects !== undefined && o.dataset.projects.split(" ").indexOf(project.value) < 0;
  }
  if (track.selectedOptions[0] && track.selectedOptions[0].disabled) track.value = "direct";
}
document.addEventListener("change", function (e) {
  var t = fieldOf(e);
  if (!t) return;
  if (t.id === "project") offerTracks();
  // a setting applies at once, with no button to press: the board's
  // project, a column's order and show, the routines shown, a card's
  // accent; a change of the routines' period chooses within
  var f = t.form;
  if (!f || !f.classList.contains("auto-submit")) return;
  var el = /** @type {PeriodControls} */ (f.elements);
  if (el.within && (t === el.within || t === el.unit)) el.routines.value = "within";
  f.requestSubmit();
});
document.addEventListener("DOMContentLoaded", offerTracks);
// A room's money box the human touched keeps their state: its mark goes
// with the readout's request, which the capture runs before.
document.addEventListener(
  "change",
  function (e) {
    var t = fieldOf(e);
    var mark =
      t && t.type === "checkbox" && t.form && t.form.elements.namedItem(t.name + "_touched");
    if (mark instanceof HTMLInputElement) mark.value = "yes";
  },
  true,
);

// The find narrows the board as you type: its form swaps the board around
// itself, which it outlives (hx-preserve). Its answer, as a menu's, lands
// on the board in place when it comes, which a stream swap may have
// replaced since it asked, and its good answer writes its query into the
// URL in place of the current entry, the open drawer's hash and the open
// document's doc= kept, so typing adds no history entry. A browser without moveBefore (Safari)
// takes the form out and puts it back at each swap of the board, which
// drops the box's focus: the swap gives it back with the caret.
(function () {
  /** @type {[number | null, number | null] | null} */
  var caret = null;
  /** @param {HTMLElement | null} target */
  function keep(target) {
    var a = document.activeElement;
    caret =
      target && target.id === "board" && a && a.id === "q"
        ? [
            /** @type {HTMLInputElement} */ (a).selectionStart,
            /** @type {HTMLInputElement} */ (a).selectionEnd,
          ]
        : null;
  }
  document.addEventListener("htmx:beforeOnLoad", function (e) {
    if (!reads(e.detail)) return;
    e.detail.target = document.getElementById("board");
    keep(e.detail.target);
  });
  document.addEventListener("htmx:beforeSwap", function (e) {
    keep(e.detail.target);
  });
  document.addEventListener("htmx:afterSwap", function (e) {
    var q = /** @type {HTMLInputElement | null} */ (document.getElementById("q")),
      c = caret;
    caret = null;
    if (
      !c ||
      !q ||
      !e.detail.target ||
      e.detail.target.id !== "board" ||
      document.activeElement === q
    )
      return;
    q.focus();
    q.setSelectionRange(c[0], c[1]);
  });
  document.addEventListener("htmx:afterRequest", function (e) {
    if (e.detail.elt.id !== "find" || !e.detail.successful) return;
    var u = new URL(e.detail.pathInfo.finalRequestPath, location.href),
      doc = new URLSearchParams(location.search).get("doc");
    if (doc !== null) u.searchParams.set("doc", doc);
    history.replaceState(history.state, "", u.pathname + u.search + location.hash);
  });
})();

// Top bar menu (C23): the More sheet closes on a click outside or the
// Escape key, which returns the focus to its summary.
(function () {
  const menu = document.querySelector("details.menu");
  if (!(menu instanceof HTMLDetailsElement)) return;
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (menu.open && !(t && menu.contains(t))) menu.removeAttribute("open");
  });
  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape" || !menu.open) return;
    menu.removeAttribute("open");
    must("summary", menu).focus();
  });
})();

// Theme selector (C15): the moon sets dark, the default, the sun sets
// light; the choice is remembered in localStorage, which theme.js applies
// before the first paint. aria-pressed names the theme in force.
(function () {
  var group = document.getElementById("theme-switch");
  if (!group) return;
  var buttons = group.querySelectorAll("button[data-theme-set]");
  /** @param {string | null} theme */
  function mark(theme) {
    buttons.forEach(function (b) {
      b.setAttribute("aria-pressed", String(b.dataset.themeSet === theme));
    });
  }
  mark(document.documentElement.getAttribute("data-theme"));
  group.addEventListener("click", function (e) {
    var b = targetOf(e)?.closest("button[data-theme-set]");
    if (!b) return;
    var theme = dataOf(b, "themeSet");
    document.documentElement.setAttribute("data-theme", theme);
    localStorage.setItem("theme", theme);
    mark(theme);
  });
  // the agent's view change sets the theme as its button does (282)
  document.addEventListener("view", function (e) {
    var d = e.detail || {};
    if (d.theme !== "dark" && d.theme !== "light") return;
    var b = document.querySelector('button[data-theme-set="' + d.theme + '"]');
    if (b) b.click();
  });
})();

// The board follows its project's event stream under the board's query,
// and no timer runs: an event swaps the cards it names from GET
// /cards/{id} at once, or the whole board when the card is not on it or
// its place changed, and card_filed, project_merged, event board (a face
// changed with time, or events came to a member who only reads) and a
// reconnect swap the board, whose answer carries the status line too.
// counters sets the status line and the columns' counts the server read;
// the agent's text and the steers reach the drawer's Chat. A swap a busy
// card or board would wipe waits until the focus lands outside a field, a
// fold or the drawer closes; the find's box, focused, holds none. A find
// or a menu's choice in flight holds them all until its answer is in, or
// its handling failed, and a read of the board in flight holds the next,
// which runs once it is in or its handling failed (htmx then never settles
// its promise): htmx would queue it behind the first and drop it with the
// board the first replaced. A find that changes the board's query moves
// the stream to it, whose first open reads the board as a reconnect does.
// The footer says when the stream is down, and a stream a refused connect
// closed (a roll's 503 gap, a session's end) the board reopens itself, as
// it does one closed or silent when the tab comes back. A page whose build
// the stream's ping does not name loads itself anew once it is hidden.
(function () {
  /** @type {Record<string, boolean>} */
  var missed = {};
  /** @type {Record<string, number>} */
  var latest = {};
  var asked = 0,
    finding = false,
    reading = false,
    following = "",
    heard = 0,
    outdated = false;
  /** @type {EventSource | null} */
  var es = null;
  /** @type {string | null} */
  var viewQ = null;
  function board() {
    return document.getElementById("board");
  }
  function retry() {
    var ids = Object.keys(missed);
    missed = {};
    ids.forEach(function (id) {
      if (id) swapCard(id);
      else swapBoard();
    });
  }
  // focus that moves on to another field holds the swap: it waits for focusin
  document.addEventListener("focusin", retry);
  document.addEventListener("focusout", function (e) {
    if (!e.relatedTarget) retry();
  });
  document.addEventListener("toggle", retry, true);
  document.addEventListener("drawerclosed", retry);
  document.addEventListener("selectionchange", function () {
    var s = getSelection();
    if (!s || s.isCollapsed) retry();
  });
  document.addEventListener("htmx:beforeRequest", function (e) {
    if (reads(e.detail)) finding = true;
  });
  // a read whose handling failed is let go once htmx has let go of the
  // board, after its error handler: a read asked for before would queue
  // behind the failed one and settle at once while still in flight
  /** @param {HtmxEvent} e */
  function released(e) {
    if (reads(e.detail)) {
      finding = false;
      retry();
    } else if (e.detail.elt.id === "board" && e.type === "htmx:onLoadError") {
      Promise.resolve().then(function () {
        reading = false;
        retry();
      });
    }
  }
  document.addEventListener("htmx:afterRequest", released);
  document.addEventListener("htmx:onLoadError", released);
  document.addEventListener("htmx:afterSwap", function () {
    var b = board();
    if (es && b && b.dataset.query !== following) follow(dataOf(b, "project"), dataOf(b, "query"));
  });
  function swapBoard() {
    var b = board();
    if (!b) return;
    if (finding || reading || busy(b)) {
      missed[""] = true;
      return;
    }
    // a view change's read carries its own q for the find's box, which the
    // swap would else leave holding the member's words: it goes in here,
    // where no find is in flight, at once or when a held read finally
    // runs, and only while it still names the query the board stands
    // under, for Back or a find may have taken both since
    if (viewQ !== null) {
      let i = /** @type {HTMLInputElement | null} */ (document.getElementById("q")),
        q = new URLSearchParams(dataOf(b, "query")).get("q") || "";
      if (i && viewQ === q && i.value !== q) i.value = q;
      viewQ = null;
    }
    reading = true;
    var done = function () {
      reading = false;
      retry();
    };
    htmx
      .ajax("GET", "/board" + dataOf(b, "query"), {
        source: "#board",
        target: "#board",
        swap: "outerHTML",
      })
      .then(done, done);
  }
  // the agent's view change (282): the merged query holds for this page
  // as a click's does, nothing stored, so it pushes the URL beside the
  // open document's doc= and the drawer's hash — only when the board's
  // query changes, for a card, a tab or the theme alone push no entry a
  // click would not — then reads the board under it, the
  // guards of a read holding as ever, and the find's box takes the
  // query's q as Back hands it the entry's
  document.addEventListener("view", function (e) {
    var d = e.detail || {},
      b = board();
    if (typeof d.query !== "string" || !b) return;
    viewQ = new URLSearchParams(d.query).get("q") || "";
    if (d.query !== b.dataset.query) {
      let u = new URL(location.href);
      u.search = d.query;
      let doc = new URLSearchParams(location.search).get("doc");
      if (doc !== null) u.searchParams.set("doc", doc);
      history.pushState(history.state, "", u.pathname + u.search + location.hash);
    }
    b.dataset.query = d.query;
    swapBoard();
  });
  // boardQuery is a URL's query in the form the board's own data-query
  // holds: doc= aside, the fields sorted, so two entries that differ only
  // in the docked document or the fields' order name the same board (282)
  /** @param {string | undefined} s */
  function boardQuery(s) {
    var p = new URLSearchParams(s);
    p.delete("doc");
    p.sort();
    var out = p.toString();
    return out ? "?" + out : "";
  }
  // Back and Forward follow the URL's query: the find's box takes the
  // entry's q without a run of the find, and the board reads the entry's
  // query when it differs, in that form, from the one it stands on
  window.addEventListener("popstate", function () {
    var q = new URLSearchParams(location.search).get("q") || "",
      i = /** @type {HTMLInputElement | null} */ (document.getElementById("q"));
    if (i && i.value !== q) i.value = q;
    var b = board(),
      entry = boardQuery(location.search);
    if (b && boardQuery(b.dataset.query) !== entry) {
      b.dataset.query = entry;
      swapBoard();
    }
  });
  /** @param {string} id */
  function swapCard(id) {
    var b = board();
    if (!b) return;
    if (finding) {
      missed[id] = true;
      return;
    }
    // a task waiting on an approval shares its data-card with the
    // approval's card, which holds no place of its own: the face's
    // fragment replaces no approval (a board swap refreshes those)
    var all = document.querySelectorAll('[data-card="' + CSS.escape(id) + '"]'),
      /** @type {HTMLElement[]} */
      cards = [];
    for (let i = 0; i < all.length; i++) {
      if (all[i].hasAttribute("data-place")) cards.push(all[i]);
    }
    if (!cards.length) return swapBoard();
    for (let i = 0; i < cards.length; i++) {
      if (busy(cards[i])) {
        missed[id] = true;
        return;
      }
    }
    var n = ++asked;
    latest[id] = n;
    var shown = casesInView().filter(function (v) {
        return v.indexOf(id + ":") === 0;
      }),
      query = new URLSearchParams(dataOf(b, "query"));
    shown.forEach(function (v) {
      query.append("case", v);
    });
    var qs = query.toString();
    fetch("/cards/" + encodeURIComponent(id) + (qs ? "?" + qs : ""))
      .then(function (r) {
        if (!r.ok) throw new Error("GET /cards/" + id + ": " + r.status);
        return r.text();
      })
      .then(function (html) {
        if (latest[id] !== n) return;
        var fresh = document.createElement("template");
        fresh.innerHTML = html;
        if (
          !fresh.content.firstElementChild ||
          /** @type {HTMLElement} */ (fresh.content.firstElementChild).dataset.place !==
            cards[0].dataset.place
        )
          return swapBoard();
        cards.forEach(function (k) {
          if (k.isConnected) htmx.swap(k, html, { swapStyle: "outerHTML" });
        });
      })
      .catch(swapBoard);
  }
  // counters are the status line and the columns' counts as the server
  // read them, set whatever the board's state
  /** @param {CountersMessage} d */
  function counters(d) {
    var line = document.getElementById("status-line"),
      counts = document.querySelectorAll("#board .count");
    // a swap under the keyboard's focus or an open confirm would drop it:
    // that panel waits for the next
    if (line && !line.contains(document.activeElement) && !confirming(line)) {
      line.innerHTML = d.status;
      localTimes(line);
    }
    if (counts.length === d.counts.length)
      d.counts.forEach(function (n, i) {
        counts[i].innerHTML = n;
      });
  }
  // chat loads the drawer's Chat again while it shows card id's session,
  // any card's for ""
  /** @param {string} id */
  function chat(id) {
    var log = document.getElementById("session-log");
    if (!log || (id && log.dataset.task !== id)) return;
    htmx.ajax("GET", "/cards/" + encodeURIComponent(dataOf(log, "task")) + "/drawer?tab=chat", {
      target: "#drawer",
      swap: "innerHTML",
    });
  }
  // said adds a steer to the drawer's Session tab while it shows that
  // card's session, once
  /** @param {FactoryEvent} e */
  function said(e) {
    var log = document.getElementById("session-log"),
      d = e.detail;
    if (!log || log.dataset.task !== e.task_id) return;
    var key = "e" + e.id,
      box = must("#drawer");
    if (log.querySelector('[data-key="' + CSS.escape(key) + '"]')) return;
    var end = box.scrollHeight - box.scrollTop - box.clientHeight < 160;
    var msg = log.appendChild(document.createElement("div"));
    msg.className = "msg you";
    msg.dataset.key = key;
    var av = msg.appendChild(document.createElement("span")),
      who = msg.appendChild(document.createElement("p")),
      text = msg.appendChild(document.createElement("p"));
    av.className = "av";
    av.setAttribute("aria-hidden", "true");
    av.textContent = String(e.actor || "")
      .charAt(0)
      .toUpperCase();
    who.className = "who";
    var name = who.appendChild(document.createElement("span")),
      when = who.appendChild(document.createElement("time")),
      at = new Date(e.at);
    name.className = "name";
    name.textContent = e.actor;
    when.dateTime = at.toISOString();
    var layout = "01-02 15:04 MST";
    when.dataset.layout = layout;
    when.textContent = localTime(at, layout);
    text.className = "said";
    text.textContent = d.text || "";
    if (end) box.scrollTop = box.scrollHeight;
  }
  // step takes a running session's event while the drawer's Session tab
  // shows that card's session: a step reads the rows after the tab's
  // newest and starts the thinking, a call's start says what runs, the
  // reasoning so far fills the fold under the now line; another session's
  // event loads the tab again
  /** @param {FactoryEvent} e */
  function step(e) {
    var log = document.getElementById("session-log"),
      d = e.detail,
      now = document.querySelector("#drawer .now");
    if (!log || log.dataset.task !== e.task_id) return;
    if (d.session !== log.dataset.session) return chat(e.task_id);
    if (now) {
      let mark = must(".thinking", now),
        chev = must("[data-think]", now),
        fold = must(".tfold", now);
      if (d.kind === "thinking") {
        chev.hidden = false;
        fold.textContent = d.text || "";
        return;
      }
      chev.hidden = fold.hidden = true;
      chev.setAttribute("aria-expanded", "false");
      fold.textContent = "";
      if (d.kind === "tool_running") {
        delete now.dataset.since;
        mark.textContent = d.now ?? "";
        return;
      }
      now.dataset.since = e.at;
      if (d.tokens) now.dataset.tokens = String(d.tokens);
      thinking();
    }
    if (d.kind !== "thinking" && d.kind !== "tool_running") rows(log);
  }
  // rows appends the session's steps after the log's newest, each once,
  // and folds the older; a session moved on loads the tab again
  /** @param {HTMLElement} log */
  function rows(log) {
    var task = dataOf(log, "task");
    fetch(
      "/cards/" +
        encodeURIComponent(task) +
        "/drawer?tab=chat&after=" +
        dataOf(log, "last") +
        "&session=" +
        encodeURIComponent(dataOf(log, "session")),
    )
      .then(function (r) {
        if (!r.ok) throw new Error(String(r.status));
        return r.text();
      })
      .then(function (html) {
        if (!log.isConnected) return;
        var box = must("#drawer"),
          end = box.scrollHeight - box.scrollTop - box.clientHeight < 160;
        var fresh = document.createElement("template");
        fresh.innerHTML = html;
        fresh.content.querySelectorAll("[data-n]").forEach(function (row) {
          if (+dataOf(row, "n") <= +dataOf(log, "last")) return;
          log.appendChild(row);
          log.dataset.last = dataOf(row, "n");
        });
        localTimes(log);
        foldSteps(log);
        if (end) box.scrollTop = box.scrollHeight;
      })
      .catch(function () {
        chat(task);
      });
  }
  // follow opens the stream; down says it was down before, as a drop is
  /**
   * @param {string} project
   * @param {string} query
   * @param {boolean} [down]
   */
  function follow(project, query, down) {
    var opened = es !== null;
    if (es) es.close();
    following = query;
    es = new EventSource("/projects/" + encodeURIComponent(project) + "/events/stream" + query);
    var s = es;
    s.onopen = function () {
      heard = Date.now();
      must("#live").textContent = "";
      // the replay after a reconnect holds at most the newest 500 events,
      // a stream moved to a new query replays none, and the agent's text
      // is never replayed: the board and the drawer's Chat are read again,
      // and after a time down the chat's thread too
      if (opened) {
        swapBoard();
        chat("");
        if (down) document.dispatchEvent(new CustomEvent("streamopen"));
      }
      opened = true;
      down = false;
    };
    s.onerror = function () {
      down = true;
      must("#live").textContent = "The live stream is down; it reconnects by itself.";
      // a connect the server refused (the 503 the router answers while the
      // console's pod rolls, the login page once the session ended) closes
      // the EventSource for good: the browser never retries it, so the
      // board reopens it itself
      if (s.readyState === EventSource.CLOSED)
        setTimeout(function () {
          if (es === s) reopen();
        }, 5000);
    };
    // the ping comes at the open and at every heartbeat, its data the
    // console's build
    s.addEventListener("ping", function (m) {
      heard = Date.now();
      outdated = outdated || m.data !== mustBe(HTMLMetaElement, 'meta[name="build"]').content;
      reload();
    });
    s.addEventListener("event", function (m) {
      /** @type {FactoryEvent} */
      var e = JSON.parse(m.data);
      document.dispatchEvent(new CustomEvent("factoryevent", { detail: e }));
      if (e.kind === "session_step") step(e);
      else if (e.kind === "doc_written")
        document.dispatchEvent(new CustomEvent("docwritten", { detail: e }));
      else if (!e.task_id || e.kind === "card_filed" || e.kind === "project_merged") swapBoard();
      else {
        if (e.kind === "card_steered") said(e);
        // a new status may end the session
        if (e.kind === "task_status") chat(e.task_id);
        swapCard(e.task_id);
      }
    });
    s.addEventListener("counters", function (m) {
      counters(JSON.parse(m.data));
    });
    s.addEventListener("board", function () {
      swapBoard();
    });
  }
  // reopen reads the board, which an ended session answers with the way
  // to the login (htmx follows it), and opens the stream anew, whose open
  // reads the board again for the events between
  function reopen() {
    var b = board();
    if (!b) return;
    swapBoard();
    follow(dataOf(b, "project"), dataOf(b, "query"), true);
  }
  // a tab back in front, the network back or a page restored from the
  // back-forward cache asks whether its stream still talks: one closed, or
  // silent past two heartbeats (a sleep or a network change can drop a
  // connection without a word), is reopened
  function check() {
    if (document.hidden || !es) return;
    if (
      es.readyState === EventSource.CLOSED ||
      (es.readyState === EventSource.OPEN && Date.now() - heard > 60000)
    )
      reopen();
  }
  // an outdated page loads itself anew while it is hidden and nothing on
  // it is being filled in or streams; a member looking at it keeps it
  // until they leave the tab
  function reload() {
    if (
      outdated &&
      document.hidden &&
      !busy(document.body) &&
      !document.querySelector('[aria-busy="true"]')
    )
      location.reload();
  }
  document.addEventListener("visibilitychange", check);
  document.addEventListener("visibilitychange", reload);
  window.addEventListener("online", check);
  window.addEventListener("pageshow", check);
  document.addEventListener("DOMContentLoaded", function () {
    var b = board();
    if (b && b.dataset.project) follow(b.dataset.project, dataOf(b, "query"));
  });
})();
// foldSteps folds a session's older rows into one row per 20, the chat's
// folded rows: the newest 20 to 39 stay open
/** @param {HTMLElement} log */
function foldSteps(log) {
  var open = [...log.children].filter(
    /** @returns {r is HTMLElement} */ (r) => r instanceof HTMLElement && r.className !== "calls",
  );
  while (open.length >= 40) {
    let group = open.splice(0, 20),
      box = document.createElement("details"),
      sum = box.appendChild(document.createElement("summary"));
    let ns = group
      .map(function (r) {
        return r.dataset.n;
      })
      .filter(Boolean);
    box.className = "calls";
    sum.textContent = ns.length ? "steps " + ns[0] + " to " + ns[ns.length - 1] : "20 earlier rows";
    log.insertBefore(box, group[0]);
    group.forEach(function (r) {
      box.appendChild(r);
    });
  }
}
// thinking writes the now line of a session between its calls, each
// second while there is one: the time since its newest step and the
// tokens in the model's context
/** @type {number} */
var ticking = 0;
function thinking() {
  var now = document.querySelector("#drawer .now[data-since]");
  if (!now) {
    if (ticking) clearInterval(ticking);
    ticking = 0;
    return;
  }
  var s = Math.max(0, Math.floor((Date.now() - new Date(dataOf(now, "since")).getTime()) / 1000)),
    t = Number(now.dataset.tokens);
  var spent =
    s < 60
      ? s + " s"
      : s < 3600
        ? Math.floor(s / 60) + " min " + (s % 60) + " s"
        : Math.floor(s / 3600) + " h " + Math.floor((s % 3600) / 60) + " min";
  must(".thinking", now).textContent =
    "thinking " +
    spent +
    (t ? ", " + (t >= 1000 ? Math.round(t / 1000) + "k" : t) + " tokens in context" : "");
  if (!ticking) ticking = setInterval(thinking, 1000);
}
// a running session's tab opens on its newest steps and its now line
document.addEventListener("htmx:afterSwap", function () {
  var log = document.getElementById("session-log");
  if (!log) return;
  foldSteps(log);
  thinking();
  if (document.querySelector("#drawer .now")) {
    const box = must("#drawer");
    box.scrollTop = box.scrollHeight;
  }
});
document.addEventListener("click", function (e) {
  var chev = targetOf(e)?.closest("#drawer .now [data-think]");
  var now = chev?.closest(".now");
  if (!chev || !now) return;
  var open = chev.getAttribute("aria-expanded") !== "true";
  chev.setAttribute("aria-expanded", String(open));
  must(".tfold", now).hidden = !open;
});

// The whole card opens the drawer (item 226): a click anywhere on the
// face that is not a link, a button or a field; the link over the face is
// the same door for the keyboard. A selection is left alone. A ghost opens
// its routine's drawer the same way, and so does a card's routine (C16).
document.addEventListener("click", function (e) {
  var t = targetOf(e);
  if (!t) return;
  var routine = t.closest("[data-routine], [data-open-routine]");
  if (routine) {
    location.hash =
      "#routine=" + (routine.dataset.routine || dataOf(routine, "openRoutine")) + ":overview";
    return;
  }
  if (t.closest("a, button, input, select, textarea, label, summary, form, details")) return;
  var ghost = t.closest("#board [data-ghost]"),
    door = ghost && ghost.querySelector("button[data-routine]");
  if (door && !selectedText()) {
    location.hash = "#routine=" + dataOf(door, "routine") + ":overview";
    return;
  }
  var card = t.closest("#board [data-card]");
  // a card without the open link belongs to a reader, who has no drawer
  if (!card || !card.querySelector("a.open") || selectedText()) return;
  location.hash = "#card=" + dataOf(card, "link");
});
// On the phone the columns are sections: Done starts folded, a tap on a
// column's title folds or unfolds it.
(function () {
  /** @type {Record<string, boolean>} */
  var folded = {};
  function narrow() {
    return window.innerWidth < 900;
  }
  function fold() {
    document.querySelectorAll("#board .column.fold").forEach(function (c) {
      var id = c.getAttribute("aria-labelledby") || "",
        h = c.querySelector(":scope > h3");
      if (!(id in folded)) folded[id] = narrow();
      c.classList.toggle("folded", folded[id]);
      if (!h) return;
      h.setAttribute("aria-expanded", String(!folded[id]));
      if (narrow()) {
        h.setAttribute("role", "button");
        h.tabIndex = 0;
      } else {
        h.removeAttribute("role");
        h.removeAttribute("tabindex");
      }
    });
  }
  /** @param {HTMLElement} h */
  function toggle(h) {
    var c = h.parentElement;
    if (!c) return;
    var id = c.getAttribute("aria-labelledby") || "";
    folded[id] = !folded[id];
    fold();
  }
  document.addEventListener("DOMContentLoaded", fold);
  document.addEventListener("htmx:afterSettle", fold);
  window.addEventListener("resize", fold);
  document.addEventListener("click", function (e) {
    var h = targetOf(e)?.closest("#board .column.fold > h3");
    if (h && narrow()) toggle(h);
  });
  document.addEventListener("keydown", function (e) {
    var h = targetOf(e)?.closest("#board .column.fold > h3");
    if (h && narrow() && (e.key === "Enter" || e.key === " ")) {
      e.preventDefault();
      toggle(h);
    }
  });
})();

// An answer of the opened card whose press opens fields: the press opens
// them under it with their Send and closes every other answer's, whose
// fields then post nothing; a second press closes them again. An answer
// without fields is a submit button and sends at once.
document.addEventListener("click", function (e) {
  var b = targetOf(e)?.closest("button.pick[aria-controls]");
  if (!b) return;
  var box = document.getElementById(attrOf(b, "aria-controls"));
  if (!box) return;
  var card = b.closest(".opened") || document;
  card.querySelectorAll('button.pick[aria-expanded="true"]').forEach(function (o) {
    if (o === b) return;
    o.setAttribute("aria-expanded", "false");
    var other = document.getElementById(attrOf(o, "aria-controls"));
    if (other) other.hidden = true;
  });
  var open = b.getAttribute("aria-expanded") !== "true";
  b.setAttribute("aria-expanded", String(open));
  box.hidden = !open;
  if (open) {
    let f = box.querySelector(
      "textarea, input:not([type=hidden]):not([type=radio]), input[type=radio]:checked, select",
    );
    if (f) f.focus();
  }
});

// A card's press acts at once (C31): the card moves to the column that
// holds the status its form's data-to names, sliding there, and leaves
// the board when no column holds it; a form without one moves nothing. From the press on the card is locked: its
// buttons, on the board and in the drawer, take no press, and a second
// action on it is dropped, so one press registers. The move holds across
// the board's swaps until the factory's board shows the card out of the
// columns it left: an approval's answer does at once, a workflow's step
// seconds later; then a drawer showing the card's open need loads again.
// A refusal or a lost request puts the card back at once, and so does a
// factory that has not moved it within a minute: the card returning to
// its waiting column is the signal, no line above the board.
(function () {
  /**
   * @typedef {object} Act
   * @property {string} id
   * @property {XMLHttpRequest | null} xhr
   * @property {string} to
   * @property {(string | null)[]} from
   * @property {{ el: HTMLElement, parent: Node, next: ChildNode | null }[]} moved
   * @property {HTMLButtonElement[]} off
   * @property {HTMLElement[]} busy
   * @property {boolean} [ok]
   * @property {HTMLElement | null} [board]
   * @property {ReturnType<typeof setTimeout>} [timer]
   */
  /** @type {Record<string, Act>} */
  var acts = {};
  var wait = 60000;
  function board() {
    return document.getElementById("board");
  }
  // own are the card's, or the routine's, elements a column's cards hold
  /** @param {string} id */
  function own(id) {
    var q = CSS.escape(id);
    return ':scope > [data-card="' + q + '"], :scope > [data-ghost="' + q + '"]';
  }
  /** @param {string} id */
  function onBoard(id) {
    /** @type {HTMLElement[]} */
    var out = [];
    document.querySelectorAll("#board .cards").forEach(function (c) {
      out.push(...c.querySelectorAll(own(id)));
    });
    return out;
  }
  /** @param {HTMLElement} el */
  function colOf(el) {
    var col = el.closest(".column");
    return col && col.getAttribute("aria-labelledby");
  }
  /**
   * @param {Act} a
   * @param {HTMLElement} el
   */
  function lock(a, el) {
    el.setAttribute("aria-busy", "true");
    a.busy.push(el);
    for (const b of el.querySelectorAll("button:not(:disabled)")) {
      if (!(b instanceof HTMLButtonElement)) continue;
      b.disabled = true;
      a.off.push(b);
    }
  }
  /** @param {Act} a */
  function lockAll(a) {
    var q = CSS.escape(a.id);
    onBoard(a.id).forEach(function (el) {
      lock(a, el);
    });
    document
      .querySelectorAll(
        '#drawer [data-drawer="' +
          q +
          '"] .o-answers, #drawer [data-routine-drawer^="' +
          q +
          ':"] .o-answers',
      )
      .forEach(function (el) {
        lock(a, el);
      });
  }
  /**
   * @param {HTMLElement} el
   * @param {DOMRect} was
   */
  function glide(el, was) {
    if (matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    var r = el.getBoundingClientRect();
    el.animate(
      [
        { transform: "translate(" + (was.left - r.left) + "px, " + (was.top - r.top) + "px)" },
        { transform: "none" },
      ],
      { duration: 200, easing: "ease-out" },
    );
  }
  // place moves the card out of the columns it left: one copy to the top
  // of its new column unless the card stands there already, the others
  // hidden. The mark is data-sent, not a class: htmx settles a swapped
  // element's classes from the one of its id it replaced.
  /**
   * @param {Act} a
   * @param {boolean} slide
   */
  function place(a, slide) {
    var to = a.to ? document.querySelector("#board .column" + a.to + " > .cards") : null;
    var there = to && to.querySelector(own(a.id));
    onBoard(a.id).forEach(function (el) {
      if (a.from.indexOf(colOf(el)) < 0 || el.hasAttribute("data-sent") || !el.parentNode) return;
      a.moved.push({ el: el, parent: el.parentNode, next: el.nextSibling });
      el.setAttribute("data-sent", "");
      if (to && !there) {
        let was = slide && el.getBoundingClientRect();
        to.prepend(el);
        there = el;
        if (was) glide(el, was);
      } else el.hidden = true;
    });
    a.board = board();
    lockAll(a);
  }
  /** @param {Act} a */
  function free(a) {
    delete acts[a.id];
    if (a.timer) clearTimeout(a.timer);
    a.off.forEach(function (b) {
      b.disabled = false;
    });
    a.busy.forEach(function (el) {
      el.removeAttribute("aria-busy");
    });
  }
  /** @param {Act} a */
  function back(a) {
    for (let i = a.moved.length - 1; i >= 0; i--) {
      let m = a.moved[i];
      if (!m.el.isConnected) continue;
      m.parent.insertBefore(m.el, m.next && m.next.parentNode === m.parent ? m.next : null);
      m.el.hidden = false;
      m.el.removeAttribute("data-sent");
    }
    free(a);
  }
  // the factory's board shows the card out of the columns it left: the
  // move is the factory's now
  /** @param {Act} a */
  function landed(a) {
    free(a);
    var q = CSS.escape(a.id);
    if (document.querySelector('#drawer [data-drawer="' + q + '"] .o-ask')) {
      htmx.ajax("GET", "/cards/" + encodeURIComponent(a.id) + "/drawer", {
        target: "#drawer",
        swap: "innerHTML",
      });
    }
  }
  /** @param {XMLHttpRequest} xhr */
  function actOf(xhr) {
    for (var id in acts) if (acts[id].xhr === xhr) return acts[id];
    return null;
  }
  // the answer is in: a refusal goes back, a board that answers it (a
  // stale plan) standing as the truth; an accepted press without a move
  // is done once the board its answer asks for lands, or at once when it
  // asks for none; one with a move waits for the board that shows it
  /**
   * @param {Act} a
   * @param {XMLHttpRequest} xhr
   * @param {boolean} swaps
   */
  function answered(a, xhr, swaps) {
    a.xhr = null;
    if (xhr.status >= 200 && xhr.status < 400) {
      a.ok = true;
      if (
        !a.from.length &&
        (xhr.getResponseHeader("HX-Trigger") || "").indexOf("board-refresh") < 0
      )
        landed(a);
    } else if (swaps) free(a);
    else back(a);
  }
  document.addEventListener("htmx:beforeRequest", function (e) {
    var f = e.detail.elt,
      k = f.closest("[data-card], [data-ghost], [data-drawer], [data-routine-drawer]");
    if (e.defaultPrevented || e.detail.requestConfig.verb !== "post" || !k) return;
    var key = k.dataset.card || k.dataset.ghost || k.dataset.drawer || k.dataset.routineDrawer;
    if (key === undefined) return;
    var id = key.split(":")[0];
    if (acts[id]) {
      e.preventDefault();
      return;
    }
    /** @type {Act} */
    var a = { id: id, xhr: e.detail.xhr, to: "", from: [], moved: [], off: [], busy: [] };
    acts[id] = a;
    if (f.dataset.to) a.to = '[data-holds~="' + CSS.escape(f.dataset.to) + '"]';
    if (a.to) {
      let to = document.querySelector("#board .column" + a.to),
        cols = onBoard(id).map(colOf);
      a.from = cols.filter(function (c, i) {
        return cols.indexOf(c) === i && (!to || c !== to.getAttribute("aria-labelledby"));
      });
    }
    a.timer = setTimeout(function () {
      if (acts[id] === a) back(a);
    }, wait);
    place(a, true);
  });
  document.addEventListener("htmx:beforeSwap", function (e) {
    var a = actOf(e.detail.xhr);
    if (a) answered(a, e.detail.xhr, e.detail.shouldSwap);
  });
  document.addEventListener("htmx:afterRequest", function (e) {
    var a = actOf(e.detail.xhr);
    if (a) answered(a, e.detail.xhr, false);
  });
  document.addEventListener("htmx:afterSwap", function () {
    var b = board();
    Object.keys(acts).forEach(function (id) {
      var a = acts[id];
      if (
        a.ok &&
        a.board !== b &&
        !onBoard(id).some(function (el) {
          return a.from.indexOf(colOf(el)) >= 0;
        })
      )
        landed(a);
      else place(a, false);
    });
  });
})();

// The card drawer docked at the right edge over the board: #card=<link> in
// the URL opens it, on load too, and a card links there; <link> is the
// card's project and number, ai-software-factory-code/2442, or the task id
// of a card without a number. #card=<link>:<section> opens it with that
// section of the overview open. A routine's drawer
// opens the same way from #routine=<project>/<name>:<tab>. Escape or its
// ✕ closes it.
// Its tabs and related cards load into it by hx-get, and the URL follows
// the card or the routine it shows.
/** @returns {HTMLElement | null} */
function drawer() {
  return document.getElementById("drawer");
}
/** @type {((e: HtmxEvent) => void) | undefined} */
var drawerSettled;
function showDrawer() {
  const d = drawer(),
    m = /^#card=([^:]+)(?::([a-z]+)|:press=([a-z_\/]+))?$/.exec(location.hash),
    rt = /^#routine=([a-z0-9-]+\/[a-z0-9-]+)(?::([a-z]+))?$/.exec(location.hash);
  if (drawerSettled) document.removeEventListener("htmx:afterSettle", drawerSettled);
  if (!d) return;
  d.setAttribute("aria-label", rt ? "The routine" : "The card");
  document.body.classList.toggle("drawer-open", !!(m || rt));
  d.hidden = !(m || rt);
  if (rt) {
    htmx
      .ajax("GET", "/routines/" + rt[1] + "/drawer" + (rt[2] ? "?tab=" + rt[2] : ""), {
        target: "#drawer",
        swap: "innerHTML",
      })
      .then(function () {
        var h = d.querySelector("h2");
        if (h) h.focus();
      });
    return;
  }
  if (!m) {
    d.textContent = "";
    document.dispatchEvent(new Event("drawerclosed"));
    return;
  }
  var link;
  try {
    link = decodeURIComponent(m[1]);
  } catch {
    closeDrawer();
    return;
  }
  // the card's face on the board holds the task id its cases go by
  var face = document.querySelector('#board [data-link="' + CSS.escape(link) + '"]'),
    id = face ? dataOf(face, "card") : link;
  var url = "/cards/" + encodeURIComponent(id) + "/drawer" + (m[2] || m[3] ? "?tab=overview" : ""),
    shown = casesInView().filter(function (v) {
      return v.indexOf(id + ":") === 0;
    });
  if (m[3]) url += "&press=" + encodeURIComponent(m[3]);
  if (shown.length) url += (m[2] || m[3] ? "&" : "?") + "case=" + encodeURIComponent(shown[0]);
  // htmx wires the swapped nodes at the settle, after the swap's promise:
  // a fold opened before it fires its toggle to no listener. Only this
  // request's settle counts, not a tab's or an earlier card's.
  /** @param {HtmxEvent} e */
  const settled = function (e) {
    var rc = e.detail && e.detail.requestConfig;
    if (e.target !== d || !rc || rc.path !== url || rc.elt !== document.body) return;
    document.removeEventListener("htmx:afterSettle", settled);
    var sec = m[2] ? d.querySelector('details[data-sec="' + m[2] + '"]') : null;
    if (sec instanceof HTMLDetailsElement) {
      sec.open = true;
      must("summary", sec).focus();
      return;
    }
    var pressed = m[3] ? d.querySelector('button.pick[aria-expanded="true"]') : null;
    if (pressed) {
      pressed.focus();
      return;
    }
    var h = d.querySelector("h2");
    if (h) h.focus({ preventScroll: true });
  };
  drawerSettled = settled;
  document.addEventListener("htmx:afterSettle", settled);
  htmx.ajax("GET", url, { target: "#drawer", swap: "innerHTML" });
}
function closeDrawer() {
  if (location.hash.indexOf("#card=") !== 0 && location.hash.indexOf("#routine=") !== 0) return;
  history.replaceState(null, "", location.pathname + location.search);
  showDrawer();
}
window.addEventListener("hashchange", showDrawer);
document.addEventListener("DOMContentLoaded", showDrawer);
// a drawer refused or unreachable closes, so the board moves again
/** @param {HtmxEvent} e */
function drawerFailed(e) {
  if (e.detail.target && e.detail.target.id === "drawer" && e.detail.requestConfig.verb === "get")
    closeDrawer();
}
document.addEventListener("htmx:responseError", drawerFailed);
document.addEventListener("htmx:sendError", drawerFailed);
// a fold of the card's life whose read failed says so in place of its
// loading line, which htmx keeps on an error
/** @param {HtmxEvent} e */
function lifeFailed(e) {
  var t = e.detail.target,
    line = t && e.detail.elt.dataset.sec === "life" && t.querySelector("p");
  if (line)
    line.textContent =
      "The card's life could not be read: " +
      (e.type === "htmx:sendError" ? "the factory did not answer" : "the read failed") +
      ". Open the card again, or read the card on its issue.";
}
document.addEventListener("htmx:responseError", lifeFailed);
document.addEventListener("htmx:sendError", lifeFailed);
// after a tab the focus is on the tab shown
document.addEventListener("htmx:afterSwap", function (e) {
  var t = e.detail.target;
  if (!t || t.id !== "drawer") return;
  var shown = t.querySelector("[data-drawer], [data-routine-drawer]");
  if (!shown) return;
  var hash = shown.dataset.drawer
    ? "#card=" + dataOf(shown, "link")
    : "#routine=" + dataOf(shown, "routineDrawer");
  if (location.hash !== hash) history.replaceState(null, "", hash);
  if (e.detail.requestConfig.elt.getAttribute("role") === "tab")
    must("[role=tab][aria-selected=true]", t).focus();
});

// the agent's view change opens the drawer's card as its link does, the
// tab clicked once the drawer's own settle is in (a click inside the
// swap reaches no htmx event), a second event before that settle
// replacing the shot, and card "" closes it (282)
/** @type {((ev: HtmxEvent) => void) | null | undefined} */
var pendingTabShot;
document.addEventListener("view", function (e) {
  var d = e.detail || {};
  if (d.card === "") return closeDrawer();
  if (typeof d.card !== "string") return;
  var want = "#card=" + d.card;
  if (location.hash === want) showDrawer();
  else location.hash = want;
  if (!d.tab || d.tab === "overview") return;
  if (pendingTabShot) document.removeEventListener("htmx:afterSettle", pendingTabShot);
  /** @param {HtmxEvent} ev */
  const shot = function (ev) {
    var t = targetOf(ev);
    if (!t || t.id !== "drawer") return;
    document.removeEventListener("htmx:afterSettle", shot);
    pendingTabShot = null;
    var b = t.querySelector('button[hx-get*="tab=' + d.tab + '"]');
    if (b) b.click();
  };
  pendingTabShot = shot;
  document.addEventListener("htmx:afterSettle", shot);
});

// The board's keys, listed by ?: Escape closes the list or the drawer, f
// finds on the board.
(function () {
  function keys() {
    return document.getElementById("keys");
  }
  /** @param {boolean} open */
  function showKeys(open) {
    var k = keys();
    if (!k) return;
    k.hidden = !open;
    if (open) must("#keys-close").focus();
  }
  document.addEventListener("keydown", function (e) {
    var t = targetOf(e);
    if (!t || !document.getElementById("board") || e.ctrlKey || e.metaKey || e.altKey) return;
    // Escape in the find box clears it when it holds a find, else leaves it
    if (e.key === "Escape" && t instanceof HTMLInputElement && t.id === "q") {
      if (t.value) {
        t.value = "";
        t.form?.submit();
      } else t.blur();
      return;
    }
    if (e.key === "Escape") {
      const k = keys();
      if (k && !k.hidden) showKeys(false);
      else {
        closeDrawer();
        let dr = document.getElementById("drawer");
        let fbtn = document.getElementById("chat-full");
        if ((!dr || dr.hidden) && fbtn && must("#screen").classList.contains("chat-only"))
          fbtn.click();
      }
      return;
    }
    if (t.closest("input, textarea, select, [contenteditable]")) return;
    if (e.key === "?") {
      e.preventDefault();
      showKeys(true);
    } else if (e.key === "f") {
      let q = document.getElementById("q");
      if (!(q instanceof HTMLInputElement)) return;
      e.preventDefault();
      q.focus();
      q.select();
    }
  });
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    if (t.closest("#keys-toggle")) showKeys(true);
    else if (t.closest("#keys-close") || t.id === "keys") showKeys(false);
    else if (t.closest("#drawer-close, .drawer-back")) closeDrawer();
  });
})();

// The column menus (C13): a choice submits the menu's form (auto-submit),
// which reads the board under it in place, adds the query it stands on to
// the history as a click does, and opens the menu again, the focus where
// it was; Escape or a click outside closes an open menu. An open menu
// holds the board's swaps, as any open disclosure does.
(function () {
  /** @type {{ menu: string, focus: string | null } | null} */
  var again = null;
  document.addEventListener("htmx:beforeSwap", function (e) {
    var f = e.detail.requestConfig.elt,
      a = document.activeElement;
    if (!f.classList.contains("menu-pop")) return;
    again = {
      menu:
        'input[type=radio][name="' +
        CSS.escape(mustBe(HTMLInputElement, "input[type=radio]", f).name) +
        '"]',
      focus:
        a instanceof HTMLInputElement && f.contains(a) && a.name
          ? a.tagName +
            '[name="' +
            CSS.escape(a.name) +
            '"]' +
            (a.type === "radio" ? '[value="' + CSS.escape(a.value) + '"]' : "")
          : null,
    };
  });
  document.addEventListener("htmx:afterSwap", function () {
    var g = again;
    again = null;
    if (!g) return;
    var r = document.querySelector("#board .menu-pop " + g.menu),
      d = r?.closest("details");
    if (!(d instanceof HTMLDetailsElement)) return;
    var f = g.focus && d.querySelector(g.focus);
    d.open = true;
    if (f) f.focus();
  });
  document.addEventListener("htmx:afterRequest", function (e) {
    if (!e.detail.requestConfig.elt.classList.contains("menu-pop") || !e.detail.successful) return;
    var u = new URL(location.href),
      doc = new URLSearchParams(location.search).get("doc");
    u.search = dataOf(must("#board"), "query");
    if (doc !== null) u.searchParams.set("doc", doc);
    history.pushState(history.state, "", u.pathname + u.search + location.hash);
  });
})();
document.addEventListener("click", function (e) {
  var t = targetOf(e);
  document.querySelectorAll("details.col-menu[open]").forEach(function (d) {
    if (d instanceof HTMLDetailsElement && !d.contains(t)) d.open = false;
  });
});
document.addEventListener(
  "keydown",
  function (e) {
    if (e.key !== "Escape") return;
    var d = targetOf(e)?.closest("details.col-menu[open]");
    if (!(d instanceof HTMLDetailsElement)) return;
    d.open = false;
    must("summary", d).focus();
    e.stopPropagation();
  },
  true,
);

// The project's documents (roadmap 277, the 2026-10-15 plan): the
// Documents button and a document's own links open one in the view docked
// over the board — never over the chat — rendered from
// GET /projects/{name}/docs/{path}. ?doc=<path> in the URL holds it, so a
// reload and the back button stand where you were, and a card's #card=
// hash takes the slot: the document hides while the card's drawer shows
// and comes back when it closes. Under the head the path line carries the
// document's path, its short commit and its time of day; the pins row
// holds a tab per pinned document — the backlog file pinned by default —
// in localStorage per project. Recent documents and each one's scroll
// are remembered per project; a hover of a link peeks its first
// paragraph after 400ms, never on a coarse pointer or a narrow screen.
(function () {
  /** @type {{ stack: string[], index: number }} */
  var nav = { stack: [], index: -1 };
  /** @type {Record<string, string>} */
  var peeks = {};
  /** @type {ReturnType<typeof setTimeout> | null} */
  var hoverTimer = null;
  /** @type {HTMLElement | null} */
  var peekEl = null;
  /** @type {HTMLElement | null} */
  var peekFor = null;
  // the editor (the 2026-10-15 plan, item 3): versions hold each
  // document's last read or landed save — its text, content hash, commit
  // and time — saves each path's save state (busy, queued, the refusal
  // with its theirs, the landed commit), and edit is the open document's
  // mode. The draft itself lives in localStorage, so it outlives the tab;
  // the dot — on the path line, the pins, Recent and the Documents
  // button — says a draft is there from the first keystroke to the save
  // that lands. changed holds each path's outside change the stream
  // reported (item 6): who and when, until a reload or a load of theirs.
  // theirs is the refused save's read-only view of master's text with
  // its clashing lines marked (item 5).
  /** @type {Record<string, DocVersion | null>} */
  var versions = {};
  /**
   * @typedef {object} DocSave
   * @property {boolean} [busy]
   * @property {boolean} [queued]
   * @property {{ why: string, current: string | null, who: string, at: string, lines: [number, number][] | null, retry: boolean } | null} [err]
   * @property {{ sha: string, at: string, merged: string } | null} [landed]
   */
  /** @type {Record<string, DocSave>} */
  var saves = {};
  /** @type {Record<string, { by: string, at: string } | null>} */
  var changed = {};
  var theirs = { path: "", open: false };
  var edit = { path: "", mode: "read" };
  /** @type {{ at: string, load?: string } | null} */
  var confirmAsk = null;
  var restoredFor = "";

  function view() {
    return document.getElementById("doc-view");
  }
  function board() {
    return document.getElementById("board");
  }
  function project() {
    var b = board();
    return (b && b.dataset.project) || "";
  }
  function visible() {
    var v = view();
    return !!v && !v.hidden;
  }
  /** @param {string} path */
  function label(path) {
    return path.slice(path.lastIndexOf("/") + 1).replace(/\.md$/, "");
  }
  function current() {
    return nav.stack[nav.index] || "";
  }
  /** @param {string} [at] */
  function timeOfDay(at) {
    var d = at ? new Date(at) : new Date();
    return ("0" + d.getHours()).slice(-2) + ":" + ("0" + d.getMinutes()).slice(-2);
  }

  // the draft: localStorage per project and path, the text and the time
  // it began
  /** @param {string} path */
  function draftKey(path) {
    return "doc:" + project() + ":draft:" + path;
  }
  /**
   * @param {string} path
   * @returns {{ text: string, at: string } | null}
   */
  function draftOf(path) {
    try {
      let v = localStorage.getItem(draftKey(path));
      let d = v ? JSON.parse(v) : null;
      return d && typeof d.text === "string" ? d : null;
    } catch {
      return null;
    }
  }
  /**
   * @param {string} path
   * @param {string} text
   */
  function keepDraft(path, text) {
    try {
      let d = draftOf(path);
      localStorage.setItem(
        draftKey(path),
        JSON.stringify({ text: text, at: d ? d.at : timeOfDay() }),
      );
    } catch {}
  }
  /** @param {string} path */
  function dropDraft(path) {
    try {
      localStorage.removeItem(draftKey(path));
    } catch {}
  }
  function anyDraft() {
    try {
      let pre = "doc:" + project() + ":draft:";
      for (let i = 0; i < localStorage.length; i++) {
        if (localStorage.key(i)?.indexOf(pre) === 0) return true;
      }
    } catch {}
    return false;
  }

  /**
   * @template T
   * @param {string} key
   * @param {T} fallback
   * @returns {T}
   */
  function load(key, fallback) {
    try {
      let v = sessionStorage.getItem("doc:" + project() + ":" + key);
      return v ? JSON.parse(v) : fallback;
    } catch {
      return fallback;
    }
  }
  /**
   * @param {string} key
   * @param {unknown} value
   */
  function store(key, value) {
    try {
      sessionStorage.setItem("doc:" + project() + ":" + key, JSON.stringify(value));
    } catch {}
  }
  // the pins outlive the tab: localStorage, with the backlog file pinned
  // until the member pins another
  /** @returns {string[]} */
  function pins() {
    try {
      let v = localStorage.getItem("doc:" + project() + ":pins");
      let p = v ? JSON.parse(v) : null;
      if (Array.isArray(p) && p.length) return p;
    } catch {}
    return ["docs/roadmap.md"];
  }
  /** @param {string[]} list */
  function storePins(list) {
    try {
      localStorage.setItem("doc:" + project() + ":pins", JSON.stringify(list));
    } catch {}
  }
  function syncPins() {
    const navEl = document.getElementById("doc-pins");
    if (!navEl) return;
    var current = nav.stack[nav.index] || "";
    navEl.textContent = "";
    var l = navEl.appendChild(document.createElement("span"));
    l.className = "doc-pins-l";
    l.setAttribute("aria-hidden", "true");
    l.textContent = "pins";
    var list = pins();
    list.forEach(function (p) {
      var b = navEl.appendChild(document.createElement("button"));
      b.type = "button";
      b.className = "doc-pin";
      b.dataset.doc = p;
      b.title = p;
      if (p === current) b.setAttribute("aria-current", "page");
      if (draftOf(p)) {
        b.appendChild(dotSpan());
        b.appendChild(document.createTextNode(" "));
      }
      b.appendChild(document.createTextNode(label(p)));
    });
    if (current && list.indexOf(current) < 0) {
      let add = navEl.appendChild(document.createElement("button"));
      add.type = "button";
      add.className = "doc-pin-add";
      add.title = "Pin " + current;
      add.textContent = "+ pin";
    }
  }
  function pinOpen() {
    var path = nav.stack[nav.index];
    if (!path) return;
    var list = pins();
    if (list.indexOf(path) < 0) {
      list.push(path);
      storePins(list);
    }
    syncPins();
  }
  /** @param {string} path */
  function docURL(path) {
    return (
      "/projects/" +
      encodeURIComponent(project()) +
      "/docs/" +
      path.split("/").map(encodeURIComponent).join("/")
    );
  }
  /** @param {string | null} path */
  function urlPath(path) {
    var u = new URL(location.href);
    if (path) u.searchParams.set("doc", path);
    else u.searchParams.delete("doc");
    return u.pathname + u.search;
  }
  function docParam() {
    var m = /[?&]doc=([^&#]*)/.exec(location.search || "");
    if (!m) return "";
    try {
      return decodeURIComponent(m[1]);
    } catch {
      return m[1];
    }
  }
  // the draft's dot: the accent colour everywhere it shows — the path
  // line, a pin, a Recent row, the Documents button
  function dotSpan() {
    var d = document.createElement("span");
    d.className = "doc-dot";
    d.setAttribute("role", "img");
    d.setAttribute("aria-label", "unsaved");
    d.textContent = "●";
    return d;
  }
  /** @param {boolean} open */
  function syncButton(open) {
    var b = document.getElementById("documents");
    if (!b) return;
    b.setAttribute("aria-expanded", String(open));
    // the dot: a draft waits in the editor
    b.textContent = "";
    if (anyDraft()) {
      b.appendChild(dotSpan());
      b.appendChild(document.createTextNode(" "));
    }
    b.appendChild(document.createTextNode("Documents"));
  }
  function syncNav() {
    var back = document.getElementById("doc-back"),
      fwd = document.getElementById("doc-fwd");
    if (!(back instanceof HTMLButtonElement && fwd instanceof HTMLButtonElement)) return;
    var prev = nav.index > 0 ? nav.stack[nav.index - 1] : "",
      next = nav.index < nav.stack.length - 1 ? nav.stack[nav.index + 1] : "";
    back.disabled = !prev;
    fwd.disabled = !next;
    back.setAttribute("aria-label", prev ? "Back to " + label(prev) : "Nothing back");
    back.title = prev ? "Back: " + label(prev) : "Nothing back";
    fwd.setAttribute("aria-label", next ? "Forward to " + label(next) : "Nothing forward");
    fwd.title = next ? "Forward: " + label(next) : "Nothing forward";
  }
  /** @param {string} current */
  function syncRecent(current) {
    const menu = document.getElementById("doc-recent-menu");
    if (!menu) return;
    menu.textContent = "";
    /** @type {string[]} */
    var list = load("recent", []);
    if (!list.length) {
      const none = menu.appendChild(document.createElement("span"));
      none.className = "doc-recent-none";
      none.textContent = "Nothing yet";
      return;
    }
    list.forEach(function (p) {
      var row = menu.appendChild(document.createElement("button"));
      row.type = "button";
      row.className = "doc-recent-row";
      row.dataset.doc = p;
      row.setAttribute("role", "menuitem");
      var name = row.appendChild(document.createElement("span"));
      name.className = "doc-recent-label";
      // ✓ the open document, ● a draft of it waiting in the editor
      if (p === current) name.appendChild(document.createTextNode("✓ "));
      if (draftOf(p)) {
        name.appendChild(dotSpan());
        name.appendChild(document.createTextNode(" "));
      }
      name.appendChild(document.createTextNode(label(p)));
    });
  }
  /** @param {string} path */
  function remember(path) {
    /** @type {string[]} */
    var recent = load("recent", []);
    var list = recent.filter(function (p) {
      return p !== path;
    });
    list.unshift(path);
    store("recent", list.slice(0, 6));
    syncRecent(path);
  }
  function keepScroll() {
    var v = view(),
      path = nav.stack[nav.index];
    if (v && path) store("scroll:" + path, must("#doc-article", v).scrollTop);
  }

  /**
   * @param {DocAnswer} d
   * @param {string} [frag]
   * @param {string} [heading]
   */
  function show(d, frag, heading) {
    var v = view(),
      art = document.getElementById("doc-article");
    if (!v || !art) return;
    var path = d.path,
      draft = draftOf(path);
    versions[path] = {
      text: null,
      html: d.html,
      sha256: d.sha256,
      commit: d.commit,
      at: d.at,
      forgejo: d.forgejo,
      title: d.title,
    };
    // the read version is the newest: an outside change it covers is gone
    changed[path] = null;
    art.textContent = "";
    art.innerHTML = d.html;
    var pathEl = must("#doc-path");
    pathEl.textContent = d.path;
    pathEl.title = d.path;
    var link = mustBe(HTMLAnchorElement, "#doc-forgejo");
    if (d.forgejo) {
      link.hidden = false;
      link.href = d.forgejo;
    } else link.hidden = true;
    v.classList.toggle("wide", !!load("wide", false));
    must("#doc-wide").setAttribute("aria-pressed", String(v.classList.contains("wide")));
    syncNav();
    art.scrollTop = 0;
    var at = frag ? art.querySelector('[id="' + CSS.escape(frag) + '"]') : null;
    if (at) at.scrollIntoView();
    // the chat's open lands at the heading it names, the first whose
    // text matches case-insensitively, else the top; a document's own
    // open stands where the member left it
    else if (heading === undefined) art.scrollTop = load("scroll:" + d.path, 0) || 0;
    else if (heading) {
      let hs = art.querySelectorAll("h1,h2,h3,h4,h5,h6"),
        want = heading.trim().toLowerCase();
      for (let i = 0; i < hs.length; i++) {
        if (hs[i].textContent?.trim().toLowerCase() === want) {
          hs[i].scrollIntoView();
          break;
        }
      }
    }
    // a draft reopens in the editor, the note saying it was restored
    if (draft) {
      restoredFor = path;
      enterEdit();
    } else setMode("read");
    v.focus({ preventScroll: true });
  }
  /**
   * @param {string} text
   * @param {number | undefined} status
   */
  function failDoc(text, status) {
    var art = document.getElementById("doc-article");
    if (!art) return;
    art.textContent = "";
    var none = art.appendChild(document.createElement("p"));
    none.className = "doc-none";
    none.textContent = text.trim() || "The document cannot be read (" + status + ").";
  }

  // the editor and its states (the 2026-10-15 plan, item 3): the mode
  // buttons, the textarea with its row — Save as commit, Cancel, Discard,
  // based on — and the note line under the head. The path line carries
  // the state: the dot from the first keystroke, saving…, the amber
  // reason a save refused, the landed commit, else the version's commit
  // and time. One save is in flight; one more is queued behind it and
  // only runs when the member kept typing.
  /** @param {string} mode */
  function setMode(mode) {
    edit.mode = mode;
    var art = document.getElementById("doc-article"),
      box = document.getElementById("doc-edit");
    var read = document.getElementById("doc-mode-read"),
      ed = document.getElementById("doc-mode-edit");
    if (!art || !box || !(read instanceof HTMLButtonElement) || !ed) return;
    var ver = versions[current()];
    art.hidden = mode !== "read";
    box.hidden = mode !== "edit";
    read.setAttribute("aria-pressed", String(mode === "read"));
    ed.setAttribute("aria-pressed", String(mode === "edit"));
    read.disabled = !ver;
    read.title = ver ? "" : "Not saved yet";
    syncDoc();
  }
  function enterEdit() {
    const path = current(),
      ver = versions[path],
      draft = draftOf(path);
    const ed = document.getElementById("doc-editor");
    if (!(ed instanceof HTMLTextAreaElement)) return;
    // the text the editor starts from: the draft, else the version's,
    // fetched raw — a new file starts from nothing
    if (draft) {
      ed.value = draft.text;
      setMode("edit");
      ed.focus({ preventScroll: true });
      return;
    }
    if (ver && ver.text !== null) {
      ed.value = ver.text;
      setMode("edit");
      ed.focus({ preventScroll: true });
      return;
    }
    ed.value = ver ? "Reading " + label(path) + "…" : "";
    setMode("edit");
    if (!ver) {
      ed.value = "";
      ed.focus({ preventScroll: true });
      return;
    }
    fetch(docURL(path) + "?raw=1")
      .then(function (r) {
        return r.ok ? r.text() : Promise.reject(r.status);
      })
      .then(function (text) {
        if (current() !== path || versions[path] !== ver) return;
        ver.text = text;
        if (!draftOf(path)) {
          ed.value = text;
          syncDoc();
        }
        ed.focus({ preventScroll: true });
      })
      .catch(function () {
        if (current() === path) {
          ed.value = "";
          syncDoc();
        }
      });
  }
  // the path line's state and the dot before the path
  function syncDoc() {
    var path = current(),
      ver = versions[path],
      s = saves[path] || {};
    var draft = !!draftOf(path);
    var dot = document.getElementById("doc-dot");
    if (dot) dot.hidden = !draft;
    var facts = document.getElementById("doc-facts");
    if (facts) {
      facts.textContent = "";
      facts.className = "doc-facts";
      facts.title = "";
      if (s.busy) facts.textContent = "· saving…";
      else if (s.err) {
        // only the reason keeps the refusal colour; retry is its own
        // button, so the keyboard reaches it, and a change that met the
        // member's own lines adds the theirs view and load-theirs. Retry
        // stands only on a passing failure — the door never judged the
        // save — a clash would refuse again
        let why = facts.appendChild(document.createElement("span"));
        why.className = "doc-refused";
        why.textContent =
          "not saved: " + s.err.why + (s.err.at ? " (" + timeOfDay(s.err.at) + ")" : "");
        if (s.err.current != null && s.err.who) {
          facts.appendChild(document.createTextNode(" · "));
          let show = facts.appendChild(
            noteLink("theirs", theirs.path === path && theirs.open ? "hide theirs" : "show theirs"),
          );
          show.setAttribute("aria-expanded", String(theirs.path === path && theirs.open));
          facts.appendChild(document.createTextNode(" · "));
          facts.appendChild(noteLink("load-theirs", "load theirs"));
        }
        if (s.err.retry) {
          facts.appendChild(document.createTextNode(" · "));
          facts.appendChild(noteLink("retry", "retry"));
          facts.title = "the save did not land; retry sends it again";
        }
      } else if (s.landed) {
        facts.className = "doc-facts doc-saved";
        facts.textContent =
          "Saved: " +
          s.landed.sha.slice(0, 7) +
          " on master · " +
          s.landed.at +
          (s.landed.merged ? " · " + s.landed.merged : "");
        facts.title = "commit " + s.landed.sha;
      } else if (ver && !draft && ver.commit) {
        facts.textContent = ver.commit.slice(0, 7) + " · " + timeOfDay(ver.at);
        facts.title = "content " + ver.sha256 + "\ncommit " + ver.commit;
      }
    }
    syncPins();
    syncRecent(path);
    syncNote();
    syncEditRow();
    syncTheirs();
    syncButton(visible());
  }
  // the note line: a confirm ask, else the restored draft, else — beside
  // it — the outside change the stream reported for the open document:
  // who and when, with a reload in Read or a load-theirs in Edit, whose
  // save will merge (item 6)
  function syncNote() {
    var note = document.getElementById("doc-note");
    if (!note) return;
    note.textContent = "";
    note.hidden = true;
    if (!current()) return;
    if (confirmAsk && confirmAsk.at === "note") {
      note.hidden = false;
      note.appendChild(confirmHTML());
      return;
    }
    var draft = draftOf(current());
    if (restoredFor === current() && draft) {
      note.hidden = false;
      note.appendChild(document.createTextNode("draft from " + draft.at + " restored · "));
      note.appendChild(noteLink("discard", "discard"));
    }
    var ch = changed[current()];
    if (ch) {
      note.hidden = false;
      if (note.firstChild) note.appendChild(document.createTextNode(" · "));
      note.appendChild(document.createTextNode("changed by " + ch.by + " " + ch.at + " · "));
      if (edit.mode === "edit") {
        note.appendChild(document.createTextNode("your save will merge · "));
        note.appendChild(noteLink("load-theirs", "load theirs"));
      } else {
        note.appendChild(noteLink("reload", "reload"));
      }
    }
  }
  /**
   * @param {string} act
   * @param {string} text
   */
  function noteLink(act, text) {
    var b = document.createElement("button");
    b.type = "button";
    b.className = "linkbtn";
    b.dataset.act = act;
    b.textContent = text;
    return b;
  }
  // confirmHTML is the ask of the moment: Discard your changes?, or the
  // load-theirs one, Discard your changes and load the version of <time>?
  // — Load takes master's text, Keep mine keeps the member's own
  function confirmHTML() {
    var loadAt = confirmAsk && confirmAsk.load;
    var load = !!loadAt;
    var span = document.createElement("span");
    span.className = "doc-confirm";
    span.setAttribute("role", "group");
    span.setAttribute("aria-label", load ? "Load the version on master?" : "Discard your changes?");
    var q = span.appendChild(document.createElement("span"));
    q.className = "doc-confirm-q";
    q.textContent = load
      ? "Discard your changes and load the version of " + loadAt + "?"
      : "Discard your changes?";
    var yes = span.appendChild(document.createElement("button"));
    yes.type = "button";
    yes.className = "deny";
    yes.dataset.act = load ? "load-theirs-yes" : "discard-yes";
    yes.textContent = load ? "Load" : "Discard";
    var no = span.appendChild(document.createElement("button"));
    no.type = "button";
    no.dataset.act = "confirm-no";
    no.textContent = load ? "Keep mine" : "Keep";
    return span;
  }
  // the editor's row: the ask while one is open, else Save as commit,
  // Cancel, Discard when a draft is there, and what it is based on
  function syncEditRow() {
    var row = document.getElementById("doc-edit-row");
    if (!row || edit.mode !== "edit" || !current()) return;
    row.textContent = "";
    if (confirmAsk && confirmAsk.at === "row") {
      row.appendChild(confirmHTML());
      return;
    }
    var save = row.appendChild(document.createElement("button"));
    save.type = "button";
    save.className = "primary";
    save.dataset.act = "save";
    save.title = "Ctrl+S";
    save.setAttribute("aria-keyshortcuts", "Control+S Meta+S");
    save.textContent = "Save as commit";
    var cancel = row.appendChild(document.createElement("button"));
    cancel.type = "button";
    cancel.dataset.act = "cancel";
    cancel.textContent = "Cancel";
    if (draftOf(current())) {
      let drop = row.appendChild(document.createElement("button"));
      drop.type = "button";
      drop.className = "linkbtn doc-discard";
      drop.dataset.act = "discard";
      drop.textContent = "Discard";
    }
    var base = row.appendChild(document.createElement("span"));
    base.className = "doc-base";
    var ver = versions[current()];
    base.textContent =
      ver && ver.commit
        ? "based on " + ver.commit.slice(0, 7)
        : "a new file: the first save creates it";
  }
  // the refused save's theirs view (item 5): master's text read-only
  // under the editor, its clashing lines marked with the amber rule,
  // scrolled to the first clash
  function syncTheirs() {
    var w = document.getElementById("doc-theirs-slot");
    if (!w) return;
    var path = current(),
      s = saves[path] || {};
    var err =
      theirs.path === path && theirs.open && edit.mode === "edit" && s.err && s.err.current != null
        ? s.err
        : null;
    var theirText = err && err.current;
    if (!err || theirText === null) {
      w.hidden = true;
      w.textContent = "";
      return;
    }
    w.hidden = false;
    w.textContent = "";
    var l = w.appendChild(document.createElement("span"));
    l.className = "doc-theirs-l";
    l.textContent = "theirs: the file on master now, read-only";
    var box = w.appendChild(document.createElement("div"));
    box.className = "doc-theirs";
    box.tabIndex = 0;
    box.setAttribute("role", "region");
    box.setAttribute("aria-label", "Theirs: the file on master now, read-only");
    /** @type {Record<number, boolean>} */
    var clash = {};
    (err.lines || []).forEach(function (r) {
      for (let i = r[0]; i <= (r[1] || r[0]); i++) clash[i] = true;
    });
    theirText.split("\n").forEach(function (line, i) {
      var d = box.appendChild(document.createElement("div"));
      d.className = "doc-tl" + (clash[i + 1] ? " doc-clash" : "");
      d.textContent = line;
    });
    var first = box.querySelector(".doc-clash");
    if (first) box.scrollTop = first.offsetTop - 8;
  }

  // the text a save would take: the editor's, else the draft's
  /** @param {string} path */
  function typedText(path) {
    var ed = document.getElementById("doc-editor");
    if (ed instanceof HTMLTextAreaElement && edit.mode === "edit" && current() === path)
      return ed.value;
    var d = draftOf(path);
    return d ? d.text : (versions[path] && versions[path].text) || "";
  }
  /** @param {string} path */
  function saveDoc(path) {
    if (!path) return;
    saves[path] = saves[path] || {};
    var s = saves[path];
    if (s.busy) {
      s.queued = true;
      return;
    }
    var ver = versions[path];
    var text = typedText(path);
    s.busy = true;
    s.queued = false;
    s.err = null;
    s.landed = null;
    confirmAsk = null;
    syncDoc();
    var csrf = document.querySelector('input[name="csrf"]');
    fetch(docURL(path), {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
        "X-CSRF-Token": csrf instanceof HTMLInputElement ? csrf.value : "",
      },
      body: JSON.stringify({
        text: text,
        base: ver ? ver.sha256 || "" : "",
        commit: ver ? ver.commit || "" : "",
      }),
    })
      .then(function (r) {
        return r
          .json()
          .catch(function () {
            return {};
          })
          .then(function (j) {
            if (!r.ok) throw j;
            return j;
          });
      })
      .then(function (ans) {
        landed(path, text, ans);
      })
      .catch(function (j) {
        failed(path, j);
      });
  }
  // a save landed: the answer's hash, commit and time become the
  // version; a merged one lays its text — master's change and the
  // member's own as one — into the editor when nothing more was typed.
  // The draft goes when nothing more was typed, and one queued save runs
  // when something was. With nothing typed since, the view returns to
  // Read and renders the saved version, the path line keeping its Saved
  // line, saying the merge when one ran
  /**
   * @param {string} path
   * @param {string} sent
   * @param {DocSaved} ans
   */
  function landed(path, sent, ans) {
    saves[path] = saves[path] || {};
    var s = saves[path];
    s.busy = false;
    var text = ans && ans.merged && typeof ans.text === "string" ? ans.text : sent;
    versions[path] = { text: text, html: null, sha256: ans.sha256, commit: ans.commit, at: ans.at };
    s.landed = { sha: ans.commit, at: timeOfDay(ans.at), merged: ans.merged || "" };
    changed[path] = null;
    if (restoredFor === path) restoredFor = "";
    var typed = typedText(path);
    if (ans.merged && current() === path && edit.mode === "edit" && typed === sent) {
      let ed = document.getElementById("doc-editor");
      if (ed instanceof HTMLTextAreaElement) ed.value = text;
      typed = text;
    }
    if (typed === text) dropDraft(path);
    else keepDraft(path, typed);
    if (s.queued) {
      s.queued = false;
      if (typed !== text) {
        saveDoc(path);
        return;
      }
    }
    if (typed === text && edit.mode === "edit" && current() === path && visible()) {
      readMode();
      return;
    }
    syncDoc();
  }
  /**
   * @param {string} path
   * @param {DocRefused | null} j
   */
  function failed(path, j) {
    saves[path] = saves[path] || {};
    var s = saves[path];
    s.busy = false;
    s.queued = false;
    // a change the door refused to merge names who changed it, when, the
    // current text and the clashing lines: the theirs view and
    // load-theirs stand on them, and no retry — it would refuse again
    s.err = {
      why: (j && j.reason) || "the save did not land; try again",
      current: j && typeof j.current === "string" ? j.current : null,
      who: (j && j.who) || "",
      at: (j && j.at) || "",
      lines: (j && j.lines) || null,
      retry: !(j && typeof j.current === "string"),
    };
    changed[path] = null;
    syncDoc();
  }
  /**
   * @param {string} path
   * @param {{ frag?: string, heading?: string, push?: boolean }} [opts]
   */
  function openDoc(path, opts = {}) {
    var v = view();
    if (!v || !project() || !path) return;
    if (location.hash.indexOf("#card=") === 0) closeDrawer();
    hidePeek();
    if (nav.stack[nav.index] !== path) {
      nav.stack = nav.stack.slice(0, nav.index + 1);
      nav.stack.push(path);
      nav.index = nav.stack.length - 1;
    }
    v.hidden = false;
    v.scrollTop = 0;
    syncButton(true);
    var art = must("#doc-article");
    art.textContent = "";
    var none = art.appendChild(document.createElement("p"));
    none.className = "doc-none";
    none.textContent = "Reading " + label(path) + "…";
    art.hidden = false;
    must("#doc-edit").hidden = true;
    confirmAsk = null;
    cancelNew();
    restoredFor = "";
    theirs = { path: "", open: false };
    var pathEl = must("#doc-path");
    pathEl.textContent = path;
    pathEl.title = path;
    must("#doc-facts").textContent = "";
    syncPins();
    fetch(docURL(path), { headers: { Accept: "application/json" } })
      .then(function (r) {
        if (!r.ok)
          return r.text().then(function (t) {
            throw { status: r.status, text: t };
          });
        return r.json();
      })
      .then(function (d) {
        show(d, opts.frag, opts.heading);
      })
      .catch(function (e) {
        if (e && e.status === 404) {
          // a draft of a file master does not hold: a new file, opened in
          // the editor for its first save to create, its draft seeded with
          // the name the member gave
          if (!draftOf(path) && seedTitle) {
            keepDraft(path, "# " + seedTitle + "\n\n");
            seedTitle = "";
            restoredFor = "";
          }
          if (draftOf(path)) {
            versions[path] = null;
            restoredFor = "";
            must("#doc-article").textContent = "";
            enterEdit();
            return;
          }
        }
        failDoc((e && e.text) || "", e && e.status);
      });
    if (opts.push !== false) history.pushState({ doc: path }, "", urlPath(path));
    remember(path);
  }
  /** @param {boolean} [push] */
  function closeDoc(push) {
    var v = view();
    if (!v || !visible()) return;
    keepScroll();
    hidePeek();
    closeRecent();
    cancelNew();
    confirmAsk = null;
    v.hidden = true;
    syncButton(false);
    if (push !== false) history.pushState({ doc: null }, "", urlPath(null));
    var b = document.getElementById("documents");
    if (b) b.focus();
  }
  function openFromURL() {
    if (location.hash.indexOf("#card=") === 0 || visible()) return;
    var path = docParam();
    if (path) openDoc(path, { push: false });
  }

  // an outside change of the open document the stream reported (item 6):
  // the note says who and when — a reload in Read, a load-theirs in
  // Edit, whose save will merge. Our own save's event is the answer's,
  // not the note's: one in flight or already landed says nothing.
  document.addEventListener("docwritten", function (m) {
    var e = m.detail,
      d = e.detail,
      path = d.path;
    if (!path || path !== current()) return;
    var s = saves[path] || {},
      ver = versions[path];
    if (s.busy || (d.commit && ver && d.commit === ver.commit)) return;
    changed[path] = { by: e.actor || "someone", at: timeOfDay(e.at) };
    syncDoc();
  });
  // load theirs: master's text becomes the editor's, the draft and the
  // change gone, the version the one on master now. The draft's dot goes
  // with the draft, at once: the editor still holds the member's text
  // until master's lands, and it is no longer a draft
  /** @param {string} path */
  function loadTheirs(path) {
    confirmAsk = null;
    changed[path] = null;
    theirs = { path: "", open: false };
    dropDraft(path);
    saves[path] = {};
    syncDoc();
    fetch(docURL(path), { headers: { Accept: "application/json" } })
      .then(function (r) {
        return r.ok ? r.json() : Promise.reject(r.status);
      })
      .then(function (d) {
        if (current() !== path) return;
        show(d);
        enterEdit();
      })
      .catch(function () {
        syncDoc();
      });
  }

  // the Documents button: where you left it, else the roadmap
  document.addEventListener("click", function (e) {
    if (!targetOf(e)?.closest("#documents")) return;
    /** @type {string[]} */
    var recent = load("recent", []);
    openDoc(nav.stack[nav.index] || recent[0] || "docs/roadmap.md");
  });
  // the chat's view event — show_doc's open riding the turn's stream, a
  // docref's press — opens the document it names, a history entry pushed
  // as the panel's own links do; a named heading scrolls to its first
  // match, case-insensitively, else the document opens at its top
  document.addEventListener("view", function (e) {
    var d = e.detail || {};
    if (!d.doc) return;
    openDoc(d.doc, { heading: d.heading || "" });
  });
  // a document's own links and a card's link to a document: a data-doc
  // link opens in the view at its heading, a quiet one goes nowhere
  document.addEventListener("click", function (e) {
    var a = targetOf(e)?.closest("#doc-view a, a.doc-link[data-doc]");
    if (!a) return;
    var doc = a.dataset.doc;
    if (doc) {
      e.preventDefault();
      let frag = "",
        href = a.getAttribute("href") || "",
        i = href.indexOf("#");
      if (i >= 0) frag = href.slice(i + 1);
      openDoc(doc, { frag: frag });
    } else if (a.classList.contains("doc-missing")) e.preventDefault();
  });
  // the head's buttons
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var wideBtn = t.closest("#doc-wide"),
      recent = t.closest(".doc-recent-row"),
      pin = t.closest(".doc-pin");
    if (t.closest("#doc-close")) closeDoc();
    else if (t.closest("#doc-back") && nav.index > 0) openDoc(nav.stack[nav.index - 1]);
    else if (t.closest("#doc-fwd") && nav.index < nav.stack.length - 1)
      openDoc(nav.stack[nav.index + 1]);
    else if (wideBtn) {
      let v = must("#doc-view"),
        wide = !v.classList.contains("wide");
      v.classList.toggle("wide", wide);
      wideBtn.setAttribute("aria-pressed", String(wide));
      store("wide", wide);
    } else if (recent) openDoc(dataOf(recent, "doc"));
    else if (pin) openDoc(dataOf(pin, "doc"));
    else if (t.closest(".doc-pin-add")) pinOpen();
    else if (t.closest("#doc-new")) openNew();
    else if (t.closest("#doc-new-cancel")) cancelNew();
    else if (t.closest("#doc-mode-read")) readMode();
    else if (t.closest("#doc-mode-edit")) {
      confirmAsk = null;
      enterEdit();
    }
  });
  // a new document: docs/<name>.md, its draft seeded with the name, the
  // first save creating it; a name master already holds opens the file
  // itself, read, nothing seeded
  var seedTitle = "";
  function openNew() {
    var form = document.getElementById("doc-new-form"),
      line = document.getElementById("doc-pathline");
    if (!form || !line || edit.mode !== "read") return;
    form.hidden = false;
    line.hidden = true;
    var i = mustBe(HTMLInputElement, "#doc-name");
    i.value = "";
    i.focus();
  }
  function cancelNew() {
    var form = document.getElementById("doc-new-form"),
      line = document.getElementById("doc-pathline");
    if (form) form.hidden = true;
    if (line) line.hidden = false;
  }
  /** @param {string} name */
  function createDoc(name) {
    name = name.trim().replace(/\.md$/i, "");
    var slug = name
      .toLowerCase()
      .replace(/[^a-z0-9]+/g, "-")
      .replace(/^-+|-+$/g, "");
    if (!slug) {
      must("#doc-name").focus();
      return;
    }
    cancelNew();
    seedTitle = name.charAt(0).toUpperCase() + name.slice(1);
    openDoc("docs/" + slug + ".md");
  }
  document.addEventListener("submit", function (e) {
    if (targetOf(e)?.id !== "doc-new-form") return;
    e.preventDefault();
    createDoc(mustBe(HTMLInputElement, "#doc-name").value);
  });
  // Read: back to the rendered document — the control marks Read at
  // once, even while a landed save's fresh rendering is fetched again
  function readMode() {
    var path = current(),
      ver = versions[path];
    if (!path || !ver) return;
    confirmAsk = null;
    setMode("read");
    if (!ver.html) openDoc(path, { push: false });
  }
  // leave an unsaved new file: back, else closed; the draft stays, the
  // dot says so
  function leaveNew() {
    if (nav.index > 0) openDoc(nav.stack[nav.index - 1]);
    else closeDoc();
  }
  // the editor's row and the note's links: save, retry, cancel, discard
  // with its ask
  document.addEventListener("click", function (e) {
    var b = targetOf(e)?.closest("[data-act]");
    if (!b || !b.closest("#doc-view")) return;
    var path = current(),
      ver = versions[path];
    var act = dataOf(b, "act");
    if (act === "save" || act === "retry") {
      saveDoc(path);
      let ed = document.getElementById("doc-editor");
      if (ed && act === "retry") ed.focus({ preventScroll: true });
    } else if (act === "reload") {
      // the outside change of the read view: read the new version where
      // the member stood
      changed[path] = null;
      keepScroll();
      openDoc(path, { push: false });
    } else if (act === "theirs") {
      theirs = { path: path, open: !(theirs.path === path && theirs.open) };
      syncDoc();
    } else if (act === "load-theirs") {
      // ask before the member's own goes: the change's time names the
      // version Load would take
      let ch = changed[path],
        at = ch ? ch.at : "",
        s = saves[path] || {};
      if (!at && s.err && s.err.at) at = timeOfDay(s.err.at);
      confirmAsk = { at: b.closest("#doc-edit-row") ? "row" : "note", load: at || timeOfDay() };
      syncDoc();
      let no = document.querySelector('#doc-view [data-act="confirm-no"]');
      if (no) no.focus();
    } else if (act === "load-theirs-yes") {
      loadTheirs(path);
    } else if (act === "cancel") {
      confirmAsk = null;
      if (ver) readMode();
      else leaveNew();
    } else if (act === "discard") {
      confirmAsk = { at: b.closest("#doc-edit-row") ? "row" : "note" };
      syncDoc();
      let no = document.querySelector('#doc-view [data-act="confirm-no"]');
      if (no) no.focus();
    } else if (act === "discard-yes") {
      dropDraft(path);
      saves[path] = {};
      confirmAsk = null;
      restoredFor = "";
      if (ver) readMode();
      else leaveNew();
    } else if (act === "confirm-no") {
      confirmAsk = null;
      syncDoc();
    }
  });
  // every keystroke is the draft; typing back the saved text drops it
  document.addEventListener("input", function (e) {
    var t = e.target;
    if (!(t instanceof HTMLTextAreaElement) || t.id !== "doc-editor" || !current()) return;
    var path = current(),
      ver = versions[path];
    if (ver && ver.text !== null && t.value === ver.text) dropDraft(path);
    else keepDraft(path, t.value);
    var s = saves[path];
    if (s) s.landed = null;
    syncDoc();
  });
  // Ctrl+S in the editor saves; Escape leaves the ask or the new form,
  // and never closes the view from inside a field
  document.addEventListener("keydown", function (e) {
    if (
      targetOf(e)?.id === "doc-editor" &&
      (e.ctrlKey || e.metaKey) &&
      e.key.toLowerCase() === "s"
    ) {
      e.preventDefault();
      saveDoc(current());
    }
  });
  function closeRecent() {
    var d = document.getElementById("doc-recent");
    if (d instanceof HTMLDetailsElement) d.open = false;
  }
  document.addEventListener("click", function (e) {
    if (!targetOf(e)?.closest("#doc-recent")) closeRecent();
  });
  // a card takes the slot: the document hides while the drawer shows and
  // comes back when it closes
  window.addEventListener("hashchange", function () {
    var v = view();
    if (!v || location.hash.indexOf("#card=") !== 0 || !visible()) return;
    keepScroll();
    hidePeek();
    v.hidden = true;
    syncButton(false);
  });
  document.addEventListener("drawerclosed", openFromURL);
  window.addEventListener("popstate", function () {
    var path = docParam();
    if (path) openDoc(path, { push: false });
    else if (visible()) closeDoc(false);
  });
  // Escape: the Recent menu, the peek, the editor's ask and the new
  // form, the document — the keys list closes first,
  // and from inside a field the view stays open, the draft with it
  document.addEventListener(
    "keydown",
    function (e) {
      if (e.key !== "Escape") return;
      var keys = document.getElementById("keys");
      if (keys && !keys.hidden) return;
      var t = targetOf(e);
      var d = t?.closest("#doc-recent");
      if (d instanceof HTMLDetailsElement && d.open) {
        d.open = false;
        e.stopPropagation();
        return;
      }
      if (peekEl) {
        hidePeek();
        e.stopPropagation();
        return;
      }
      var field = t?.closest("#doc-editor, #doc-name");
      var form = document.getElementById("doc-new-form");
      if (confirmAsk) {
        confirmAsk = null;
        syncDoc();
        e.stopPropagation();
        return;
      }
      if (form && !form.hidden) {
        cancelNew();
        e.stopPropagation();
        return;
      }
      if (field) {
        e.stopPropagation();
        return;
      }
      if (visible() && location.hash.indexOf("#card=") !== 0) {
        closeDoc();
        e.stopPropagation();
      }
    },
    true,
  );

  // the peek: 400ms of hover over a document's link shows its first
  // paragraph, never on a coarse pointer or a narrow screen
  function finePointer() {
    return (
      window.matchMedia("(hover: hover) and (pointer: fine)").matches && window.innerWidth >= 900
    );
  }
  function hidePeek() {
    if (hoverTimer) {
      clearTimeout(hoverTimer);
      hoverTimer = null;
    }
    if (peekEl) {
      peekEl.remove();
      peekEl = null;
    }
    peekFor = null;
  }
  document.addEventListener("mouseover", function (e) {
    const a = targetOf(e)?.closest("#doc-view a[data-doc]");
    if (!a || !finePointer() || peekFor === a) return;
    hidePeek();
    peekFor = a;
    hoverTimer = setTimeout(function () {
      showPeek(a);
    }, 400);
  });
  document.addEventListener("mouseout", function (e) {
    if (targetOf(e)?.closest("#doc-view a[data-doc]")) hidePeek();
  });
  window.addEventListener("scroll", hidePeek, true);
  /** @param {HTMLElement} a */
  function showPeek(a) {
    var path = dataOf(a, "doc");
    /** @param {string} text */
    var go = function (text) {
      if (peekFor !== a || !a.isConnected || peekEl) return;
      var peek = document.createElement("div");
      peekEl = peek;
      peek.className = "doc-peek";
      peek.textContent = text || "";
      document.body.appendChild(peek);
      var r = a.getBoundingClientRect();
      peek.style.top =
        Math.max(8, Math.min(r.bottom + 8, window.innerHeight - peek.offsetHeight - 8)) + "px";
      peek.style.left =
        Math.max(8, Math.min(r.left, window.innerWidth - peek.offsetWidth - 8)) + "px";
    };
    if (peeks[path] !== undefined) return go(peeks[path]);
    fetch(docURL(path) + "?peek=1")
      .then(function (r) {
        return r.ok ? r.text() : "";
      })
      .then(function (t) {
        peeks[path] = t;
        go(t);
      });
  }

  // the board's swaps bring a fresh Documents button: say what it opens
  document.addEventListener("htmx:afterSettle", function () {
    syncButton(visible());
  });
})();

// C23: the open page's word in the bar carries the cyan. The header is
// never swapped, so marking once per load is enough; More and the phone
// sheet repeat the destinations and are marked the same way.
(function () {
  var path = location.pathname;
  document.querySelectorAll("header.top a[href]").forEach(function (a) {
    if (a instanceof HTMLAnchorElement && new URL(a.href, location.href).pathname === path)
      a.classList.add("open");
  });
})();
// a Copy button copies the text of the element it names, the shown-once
// chat token and its line (C43), and says so for 2 s through its live
// label; where the clipboard refuses, it selects the text for the human's
// own copy and says that
document.addEventListener("click", function (e) {
  const b = targetOf(e)?.closest("[data-copy]");
  if (!b) return;
  const el = document.getElementById(dataOf(b, "copy"));
  if (!el) return;
  /** @param {string} word */
  var say = function (word) {
    b.textContent = word;
    clearTimeout(b.copyBack);
    b.copyBack = setTimeout(function () {
      b.textContent = "Copy";
    }, 2000);
  };
  var pick = function () {
    getSelection()?.selectAllChildren(el);
    say("Selected");
  };
  if (!navigator.clipboard) return pick();
  navigator.clipboard.writeText(el.textContent ?? "").then(function () {
    say("Copied");
  }, pick);
});

// A confirm's Cancel closes the fold that holds it, and a press sent
// closes every open one in the status line; while one stands open the
// board's refreshes leave the status line as it is.
document.addEventListener("click", function (e) {
  var b = targetOf(e)?.closest("button[data-cancel]");
  var d = b && b.closest("details.rst");
  if (d) d.removeAttribute("open");
});
document.addEventListener("submit", function (e) {
  var line = document.getElementById("status-line"),
    t = targetOf(e);
  if (!line || !t || !line.contains(t)) return;
  line.querySelectorAll("details.rst[open]").forEach(function (d) {
    d.removeAttribute("open");
  });
});
/** @param {HTMLElement} line */
function confirming(line) {
  return !!line.querySelector("details.rst[open]");
}
document.addEventListener("htmx:oobBeforeSwap", function (e) {
  var t = e.detail.target;
  if (t && t.id === "status-line" && confirming(t)) e.preventDefault();
});

// A screen's times read in the browser's zone (time.js).
localTimes(document);
document.addEventListener("htmx:load", function (e) {
  if (e.target instanceof Element) localTimes(e.target);
});
