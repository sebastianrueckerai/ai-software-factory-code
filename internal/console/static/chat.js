// The project agent's panel beside the board (proposal-v2, "The chat as a
// surface"): the member's conversation from GET /projects/{name}/chat, a
// turn streamed from POST .../chat, a proposal's Do it and Skip, an applied
// line's Undo. The board is the events stream's alone: what a tool did
// reaches it as a button's act would.

// chatView renders the panel's parts as markup. Text from the model is
// escaped first; only then do paragraphs, **bold**, `code`, lists and #n
// (a link to card n's drawer) render, so no markup of the model's ever
// reaches the page.
var chatView = (function () {
  /** @param {unknown} s */
  function esc(s) {
    return String(s)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }
  // a document path in the model's text opens the document view (280): a
  // bare docs/….md path, or a Markdown link whose target, its #fragment
  // and a leading / or ./ stripped, ends in .md — a target without the
  // docs/ prefix resolves against the document root docs/. One pass, so
  // an anchor's own path is never linkified again; code spans never
  // reach it, and other paths and external targets stay text.
  var docrefRe = /\[([^\]]*)\]\(([^)\s]*)\)|(^|[^&\w])(docs\/[\w.\/-]*\.md)\b/g;
  /**
   * @param {string} all
   * @param {string | undefined} label
   * @param {string} target
   * @param {string} pre
   * @param {string} path
   */
  function docref(all, label, target, pre, path) {
    if (label === undefined)
      return (
        pre + '<a class="docref" data-doc="' + path + '" href="?doc=' + path + '">' + path + "</a>"
      );
    var t = target.split("#")[0].replace(/^\.?\/+/, "");
    if (!/\.md$/.test(t)) return all;
    if (t.indexOf("docs/") !== 0) t = "docs/" + t;
    return '<a class="docref" data-doc="' + t + '" href="?doc=' + t + '">' + label + "</a>";
  }
  // inline renders one escaped line
  /** @param {string} s */
  function inline(s) {
    return s
      .split(/(`[^`]+`)/)
      .map(function (part, i) {
        if (i % 2) return "<code>" + part.slice(1, -1) + "</code>";
        return part
          .replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>")
          .replace(docrefRe, docref)
          .replace(
            /(^|[^&\w])(PR\s+)?#(\d+)\b/g,
            function (
              /** @type {string} */ all,
              /** @type {string} */ pre,
              /** @type {string | undefined} */ pr,
              /** @type {string} */ n,
            ) {
              // "PR #969" names a pull request, not a card, so it stays text
              return pr
                ? all
                : pre +
                    '<a href="#issue-' +
                    n +
                    '" class="cardref" data-issue="' +
                    n +
                    '">#' +
                    n +
                    "</a>";
            },
          );
      })
      .join("");
  }
  /** @param {string} text */
  function md(text) {
    /** @type {string[]} */
    var out = [];
    /** @type {string[]} */
    var para = [];
    /** @type {{ tag: string, items: string[] } | null} */
    var list = null;
    function flush() {
      if (para.length) out.push("<p>" + para.map(inline).join("<br>") + "</p>");
      if (list)
        out.push(
          "<" +
            list.tag +
            ">" +
            list.items
              .map(function (item) {
                return "<li>" + inline(item) + "</li>";
              })
              .join("") +
            "</" +
            list.tag +
            ">",
        );
      para = [];
      list = null;
    }
    esc(text)
      .split(/\r?\n/)
      .forEach(function (line) {
        var item = /^\s*(?:([-*])|\d+[.)])\s+(.*)$/.exec(line);
        if (!line.trim()) {
          flush();
        } else if (item) {
          let tag = item[1] ? "ul" : "ol";
          if (para.length || (list && list.tag !== tag)) flush();
          list = list || { tag: tag, items: [] };
          list.items.push(item[2]);
        } else {
          if (list) flush();
          para.push(line);
        }
      });
    flush();
    return out.join("");
  }
  // stamp is the <time> of a turn as the drawer shows a session's (time.js)
  /** @param {string | Date} at */
  function stamp(at) {
    var d = new Date(at);
    return Number.isNaN(d.getTime()) ? "<time></time>" : timeHTML(d, "01-02 15:04 MST");
  }
  // a turn: a 22 px avatar at the left (the agent a cyan ring with a dot,
  // the member a filled circle with their initial), the name and the time
  // on one line above the text, the text at the full width
  /**
   * @param {string} name
   * @param {string | Date} at
   * @param {string} [via]
   */
  function whoHTML(name, at, via) {
    return (
      '<p class="who"><span class="name">' +
      esc(name) +
      "</span>" +
      (via || "") +
      " " +
      stamp(at) +
      "</p>"
    );
  }
  // a row a chat token sent carries the token's name (C43): its avatar a
  // dashed ring, "via" and the name after the human's in the who line
  /**
   * @param {string} login
   * @param {string} text
   * @param {string | Date} at
   * @param {boolean} queued
   * @param {ChatFile[]} [images]
   * @param {ChatFile[]} [docs]
   * @param {string} [token]
   */
  function userHTML(login, text, at, queued, images, docs, token) {
    // the row's images: their own names as thumbnails, the optimistic
    // object URLs until the read carries the stored ids; its documents:
    // link chips of file name and size, the same object URLs until then
    var thumbs = (images || [])
      .map(function (im) {
        var src = im.url;
        return (
          '<a class="thumb" href="' +
          esc(src) +
          '" target="_blank" rel="noopener"><img loading="lazy" src="' +
          esc(src) +
          '" alt="' +
          esc(im.name || "an image") +
          '"></a>'
        );
      })
      .join("");
    var chips = (docs || [])
      .map(function (d) {
        return (
          '<a class="chip" href="' +
          esc(d.url) +
          '" target="_blank" rel="noopener">' +
          esc(d.fileName || d.file_name) +
          " · " +
          sizeHTML(d.bytes || 0) +
          "</a>"
        );
      })
      .join("");
    return (
      '<div class="msg you' +
      (token ? " tok" : "") +
      '"><span class="av" aria-hidden="true">' +
      esc(String(login).charAt(0).toUpperCase()) +
      "</span>" +
      whoHTML(
        login,
        at,
        token
          ? ' <span class="via" title="' +
              esc("sent by the chat token " + token) +
              '">via ' +
              esc(token) +
              "</span>"
          : "",
      ) +
      '<p class="said">' +
      esc(text) +
      "</p>" +
      (thumbs ? '<div class="chat-thumbs">' + thumbs + "</div>" : "") +
      (chips ? '<div class="chat-chips">' + chips + "</div>" : "") +
      (queued ? queuedHTML : "") +
      "</div>"
    );
  }
  // queuedHTML marks a member's row the agent has not read yet: the turn in
  // flight reads it after its current step, else its own turn does;
  // readHTML replaces it when the turn in flight reads it
  var queuedHTML =
    '<p class="meta chat-queued">not read yet: the agent reads it after its current step</p>';
  var readHTML = '<p class="meta chat-read">✓ read by the agent</p>';
  // sizeHTML is n bytes as the chips show it, the replay line's own format.
  /** @param {number} n */
  function sizeHTML(n) {
    if (n < 1024) return n + " B";
    if (n < 1048576) return (n / 1024).toFixed(1) + " KiB";
    return (n / 1048576).toFixed(1) + " MiB";
  }
  // factoryHTML is a row factoryd wrote itself (C14): a poke or an
  // escalation by "the factory", its choices as buttons, its decider line
  // when the agent acted alone; a summary turn after /compact; a budget
  // row, where a turn stopped for money; a refusal of the agent's reply.
  // fund, the stopped chat's fund
  // state on its newest open fund row, adds the fund control. A settled
  // row folds to one line — its reason, then the first words of what it
  // said — and opens on a click to the full quiet row (round 06's pick).
  // The times its words and its reason name read in the browser's zone.
  /**
   * @param {ChatRow} m
   * @param {ChatBudget | null} [fund]
   */
  function factoryHTML(m, fund) {
    if (m.kind === "summary") {
      return (
        '<div class="msg sum"><span class="av" aria-hidden="true">≡</span>' +
        whoHTML("summary", m.at) +
        saidHTML(m.content) +
        "</div>"
      );
    }
    var esc1 = m.kind === "escalation";
    var meta =
      '<p class="who"><span class="name">the factory</span> ' +
      stamp(m.at) +
      (m.repeats ? ' <span class="rep">' + (m.repeats + 1) + " times</span>" : "") +
      (esc1 && !m.settled ? ' <span class="esc-l">needs you</span>' : "") +
      (m.thread
        ? ' <button type="button" class="chip linkbtn" data-open-thread="' +
          esc(m.thread) +
          '"' +
          (m.thread_owner ? ' data-thread-owner="' + esc(m.thread_owner) + '"' : "") +
          ">thread ↗</button>"
        : "") +
      "</p>";
    var body = timed(m.short ? foldedHTML(m.short, m.content) : saidHTML(m.content), m.times);
    if (m.decider)
      body +=
        '<p class="decider"><span class="visually-hidden">Decided by: </span>' +
        esc(m.decider) +
        "</p>";
    if (m.reason)
      body +=
        '<p class="settled-why"><span class="visually-hidden">Settled: </span>' +
        reasonHTML(m) +
        "</p>";
    if (m.choices && m.choices.length && !esc1 && !m.settled) {
      body +=
        '<p class="choices">' +
        m.choices
          .map(function (c) {
            return '<button type="button" data-answer="' + esc(c) + '">' + esc(c) + "</button>";
          })
          .join(" ") +
        "</p>";
    }
    if (fund) body += fundHTML(fund);
    var fold = "";
    if (m.settled)
      fold =
        '<p class="fold" role="button" tabindex="0" aria-expanded="false" data-fold>' +
        '<span class="visually-hidden">Settled: </span><span class="fw">' +
        reasonHTML(m) +
        "</span>" +
        '<span class="ft">' +
        timed(esc(m.content), m.times) +
        "</span></p>";
    return (
      '<div class="msg agent poke' +
      (esc1 ? " esc" : "") +
      (m.settled ? " settled" : "") +
      '"' +
      (m.task_id ? ' data-card="' + esc(m.task_id) + '"' : "") +
      ' data-message="' +
      esc(m.id) +
      '"><span class="av" aria-hidden="true"></span>' +
      meta +
      (esc1 ? '<div class="esc-b">' + body + "</div>" : body) +
      fold +
      "</div>"
    );
  }
  // reasonHTML is settled row m's reason and the time that settled it, read
  // in the browser's zone
  /** @param {ChatRow} m */
  function reasonHTML(m) {
    return (
      (m.reason ? timed(esc(m.reason), m.reason_times) : "seen") +
      (m.settled_at ? " · " + timeHTML(new Date(m.settled_at), "15:04 MST") : "")
    );
  }
  // fundHTML is the fund control of a stopped chat (b, GET /chat's
  // budget): the amount, prefilled with the suggested one, and one click
  // that funds and lets the stopped turns go on; a member who may not fund
  // reads who may
  /** @param {ChatBudget} b */
  function fundHTML(b) {
    if (!b.can_fund)
      return '<p class="settled-why">Only an approver of the project funds the chat.</p>';
    return (
      '<form class="choices fund" data-fund><label>Raise the judgment budget by, EUR <input type="number" name="eur" step="0.01" min="0.01" ' +
      'required value="' +
      esc(b.suggest_eur) +
      '"></label> <button type="submit">Fund and go on</button></form>'
    );
  }
  // fundRow says m asks for the chat's fund: the stop row, or the inbox's
  // poke of it
  /** @param {ChatRow} m */
  function fundRow(m) {
    return m.birth_kind === "chat_budget_spent" && (m.kind === "budget" || m.kind === "poke");
  }
  /**
   * @param {string | Date} at
   * @param {string} parts
   */
  function agentHTML(at, parts) {
    return (
      '<div class="msg agent"><span class="av" aria-hidden="true"></span>' +
      whoHTML("project agent", at) +
      parts +
      "</div>"
    );
  }
  /** @param {string} text */
  function saidHTML(text) {
    return '<div class="said">' + md(text) + "</div>";
  }
  // toolHTML is a tool call folded to its name, its duration when known
  // and its result's first line; a refusal (the policy's or the role's) is
  // the agent's line instead; the research tool's trail folds behind the
  // result as its own steps
  /**
   * @param {string} name
   * @param {unknown} args
   * @param {number | null} ms
   * @param {string | undefined} result
   * @param {string} [trail]
   */
  function toolHTML(name, args, ms, result, trail) {
    result = String(result || "");
    if (result.indexOf("Refused: ") === 0)
      return '<p class="refused"><code>' + esc(name) + "</code> " + esc(result) + "</p>";
    var first = result.split("\n")[0];
    return (
      '<details class="tool"><summary>🔧 ' +
      esc(name) +
      (ms == null ? "" : " · " + Number(ms) + " ms") +
      (first ? " · " + esc(first) : "") +
      "</summary><pre>" +
      esc(typeof args === "string" ? args : JSON.stringify(args)) +
      (result ? "\n\n" + esc(result) : "") +
      "</pre>" +
      (trail
        ? '<details class="trail"><summary>the researcher\'s steps</summary><pre>' +
          esc(trail) +
          "</pre></details>"
        : "") +
      "</details>"
    );
  }
  // callsHTML joins a message's parts, a tool call's as {call: html}: each
  // run of calls shows its newest, the earlier ones folded behind one line
  /** @param {(string | { call: string })[]} parts */
  function callsHTML(parts) {
    /** @type {string[]} */
    var out = [];
    /** @type {string[]} */
    var run = [];
    function flush() {
      if (run.length > 1)
        out.push(
          '<details class="calls"><summary>' +
            earlierCalls(run.length - 1) +
            "</summary>" +
            run.slice(0, -1).join("") +
            "</details>",
        );
      if (run.length) out.push(run[run.length - 1]);
      run = [];
    }
    parts.forEach(function (p) {
      if (typeof p !== "string") {
        run.push(p.call);
        return;
      }
      flush();
      out.push(p);
    });
    flush();
    return out.join("");
  }
  /** @param {number} n */
  function earlierCalls(n) {
    return n + " earlier " + (n === 1 ? "call" : "calls");
  }
  // thinkingHTML ends a message whose turn is in flight: the mark is the
  // stop control (the chat-stop plan), a press or Escape ends the turn,
  // and the chevron beside it opens the fold of live reasoning (the
  // thinking-fold plan) — closed until reasoning arrives, for none is
  // stored to refill it from
  var thinkingHTML =
    '<span class="turn-tail"><button type="button" class="tthink" data-think title="Show the thinking" aria-expanded="false" hidden></button>' +
    '<button type="button" class="thinking" data-stop aria-label="Stop" title="Stop">thinking</button><div class="tfold" hidden></div></span>';
  // trimThink keeps a fold's newest 16 K characters — the units a page's
  // own strings count — the front falling off at a line boundary
  /** @param {string} s */
  function trimThink(s) {
    if (s.length <= 16384) return s;
    var cut = s.slice(s.length - 16384),
      nl = cut.indexOf("\n");
    return nl >= 0 && nl < cut.length - 1 ? cut.slice(nl + 1) : cut;
  }
  // stoppedMarkHTML is the grey mark a stopped turn leaves where the
  // thinking one ran, on the cut answer's row
  var stoppedMarkHTML = '<span class="thinking stopped" aria-hidden="true">stopped</span>';
  // poolPreview is a pool proposal's resulting ceiling at eur, the
  // suggested one while none reads: a set stands at eur, a top-up on the
  // captured allowance plus it — whole figures shown to the cent
  /**
   * @param {{ action: string, from_eur: number, eur: number }} pool
   * @param {number | string} [eur]
   */
  function poolPreview(pool, eur) {
    var v = typeof eur === "number" ? eur : Number(eur);
    if (!Number.isFinite(v)) v = Number(pool.eur);
    var to = pool.action === "top_up" ? Number(pool.from_eur) + v : v;
    return "the pool would stand at " + to.toFixed(2) + " EUR";
  }
  // poolFormHTML is a set_pool proposal's own half: the operation, the
  // cent-precision amount the member may correct, the reason fixed at the
  // capture, and the ceiling the change would stand at (pool-preview)
  /** @param {PoolPreview} pool */
  function poolFormHTML(pool) {
    var op = pool.action === "top_up" ? "Top up the pool by, EUR" : "Set the pool at, EUR";
    return (
      '<form class="pool-edit" data-pool data-action="' +
      esc(pool.action) +
      '" data-from="' +
      esc(pool.from_eur) +
      '" data-suggested="' +
      esc(pool.eur) +
      '">' +
      "<label>" +
      op +
      ' <input type="number" name="eur" step="0.01" min="0.01" value="' +
      esc(pool.eur) +
      '" aria-label="' +
      op +
      '"></label>' +
      '<p class="pool-reason">reason (fixed): ' +
      esc(pool.reason) +
      "</p>" +
      '<p class="pool-preview" data-pool-preview>' +
      poolPreview(pool) +
      "</p></form>"
    );
  }
  /** @param {ChatProposal} p */
  function proposalHTML(p) {
    var body = p.pool
      ? poolFormHTML(p.pool)
      : '<details class="args"><summary>' +
        esc(p.tool) +
        " arguments</summary><pre>" +
        esc(typeof p.arguments === "string" ? p.arguments : JSON.stringify(p.arguments)) +
        "</pre></details>";
    return (
      '<div class="proposal' +
      (p.pool ? " pool" : "") +
      '" data-proposal="' +
      esc(p.id) +
      '"><p class="ptitle">I will:</p><ul><li>' +
      inline(esc(p.description)) +
      "</li></ul>" +
      body +
      '<p class="pfoot"><button type="button" class="doit" data-doit>Do it</button> <button type="button" class="skip" data-skip>Skip</button></p></div>'
    );
  }
  // appliedHTML is a write that took effect, or an undo's when undone
  /**
   * @param {{ tool: string, result: string, undo?: string }} a
   * @param {boolean} undone
   */
  function appliedHTML(a, undone) {
    return (
      '<p class="applied">' +
      (undone ? '<span class="undone">↶ undone</span>' : '<span class="ok">✓ applied</span>') +
      " <code>" +
      esc(a.tool) +
      "</code> · " +
      inline(esc(a.result)) +
      (a.undo
        ? ' <button type="button" class="undo" data-undo="' + esc(a.undo) + '">Undo</button>'
        : "") +
      "</p>"
    );
  }
  // historyHTML is the stored conversation, oldest first: each member's
  // line, and the agent's rows between two of them as one message. A wake
  // the factory started itself is one row of its own, folded to its first
  // line (the main agent concept). A proposed call whose state in
  // proposals is pending offers its Do it as the stream's does; a used or
  // expired one says so under its block. While budget, the stopped chat's
  // fund state, stands, the newest open fund row offers the fund.
  /**
   * @param {ChatMessage[]} msgs
   * @param {string} login
   * @param {ChatProposalState[] | undefined} proposals
   * @param {ChatBudget | null} [budget]
   */
  function historyHTML(msgs, login, proposals, budget) {
    /** @type {Record<string, string>} */
    var states = {};
    /** @type {Record<string, PoolPreview | undefined>} */
    var pools = {};
    var fundAt = -1;
    (proposals || []).forEach(function (p) {
      states[p.token] = p.state;
      pools[p.token] = p.pool;
    });
    if (budget)
      msgs.forEach(function (m, i) {
        if (fundRow(m) && !m.settled) fundAt = i;
      });
    /** @type {string[]} */
    var out = [];
    /** @type {(string | { call: string })[] | null} */
    var parts = null;
    var at = "";
    /** @type {{ text: string, line: string, at: string, parts: (string | { call: string })[] } | null} */
    var wake = null;
    function close() {
      if (wake) out.push(wakeHTML(wake));
      wake = null;
      if (parts) out.push(agentHTML(at, callsHTML(parts)));
      parts = null;
    }
    msgs.forEach(function (m, i) {
      // a row the factory wrote itself renders as its own whatever its
      // role: a card thread's first row is the ask, seeded as a user row
      if (
        m.kind === "poke" ||
        m.kind === "escalation" ||
        m.kind === "summary" ||
        m.kind === "budget" ||
        m.kind === "stop" ||
        m.kind === "refusal"
      ) {
        close();
        out.push(factoryHTML(m, i === fundAt ? budget : null));
        return;
      }
      if (m.role === "user") {
        close();
        if (m.line) {
          wake = { text: m.content, line: m.line, at: m.at, parts: [] };
          return;
        }
        /** @type {ChatFile[]} */
        let ims = [];
        /** @type {ChatFile[]} */
        let docs = [];
        (m.attachments || []).forEach(function (a) {
          (/^image\//.test(a.content_type) ? ims : docs).push(a);
        });
        out.push(userHTML(login, m.content, m.at, !!m.queued, ims, docs, m.token));
        return;
      }
      // an ask of the agent's is for the human: it stands out of the
      // wake's fold
      if (wake && m.kind === "ask") close();
      var found = wake ? wake.parts : parts;
      if (!found) {
        found = [];
        parts = found;
        at = m.at;
      }
      const dst = found;
      if (m.content) dst.push(m.short ? foldedHTML(m.short, m.content) : saidHTML(m.content));
      if (m.cut) dst.push(stoppedMarkHTML);
      (m.tool_calls || []).forEach(function (c) {
        var token = c.proposal,
          state = token ? states[token] : undefined;
        if (token && state === "pending") {
          dst.push(
            proposalHTML({
              id: token,
              tool: c.name,
              arguments: c.arguments,
              pool: pools[token],
              description: c.result
                .replace(/^Proposed to [^:]*: /, "")
                .replace(/\. Nothing runs until they press Do it\.$/, ""),
            }),
          );
          return;
        }
        dst.push({ call: toolHTML(c.name, c.arguments, null, c.result, c.trail) });
        if (state) dst.push('<p class="pfoot"><span class="expired">' + esc(state) + "</span></p>");
      });
    });
    close();
    return out.join("");
  }
  // wakeHTML is one note of the factory's to the agent with the agent's
  // reply (the main agent concept): they fold to the server's one quiet
  // line and open on a click to the whole turn, the settled row's fold
  /** @param {{ text: string, line: string, at: string, parts: (string | { call: string })[] }} w */
  function wakeHTML(w) {
    return (
      '<div class="msg agent wake"><span class="av" aria-hidden="true"></span>' +
      whoHTML("the factory", w.at) +
      '<div class="wake-b">' +
      saidHTML(w.text) +
      callsHTML(w.parts) +
      "</div>" +
      '<p class="fold" role="button" tabindex="0" aria-expanded="false" data-fold>' +
      '<span class="ft">' +
      inline(esc(w.line)) +
      "</span></p></div>"
    );
  }
  // foldedHTML is a long message's opening above a "more" fold that holds
  // the rest (m.short, the server's cut)
  /**
   * @param {string} short
   * @param {string} content
   */
  function foldedHTML(short, content) {
    return (
      saidHTML(short) +
      '<details class="more"><summary>more</summary>' +
      saidHTML(content.slice(short.length)) +
      "</details>"
    );
  }
  // threadHTML is a thread's log: the rows Clear old swept from view name
  // their count in one line at the top; after a compaction its rows up to
  // the summary fold behind one line, the summary turn follows, then the
  // rows after it (C14); budget is the stopped chat's fund state
  // openQuestionHTML is the thread's question a reply passed (card #1345),
  // shown while the next turn's prompt carries it; no reply is checked for
  // an answer, so the line asserts none
  /** @param {string | undefined} q */
  function openQuestionHTML(q) {
    return q ? '<p class="meta chat-open">question that may be open: ' + esc(q) + "</p>" : "";
  }
  /**
   * @param {ChatMessage[]} msgs
   * @param {string} login
   * @param {ChatProposalState[] | undefined} proposals
   * @param {ChatThread | undefined} thread
   * @param {ChatBudget | null} [budget]
   */
  function threadHTML(msgs, login, proposals, thread, budget) {
    var swept =
      thread && thread.cleared
        ? '<p class="meta chat-cleared">cleared: ' +
          thread.cleared +
          " older " +
          (thread.cleared === 1 ? "message" : "messages") +
          " out of view</p>"
        : "";
    var upto = thread && thread.summary ? thread.summary_upto || 0 : 0;
    if (!thread || !upto) return swept + historyHTML(msgs, login, proposals, budget);
    var old = msgs.filter(function (m) {
        return m.id <= upto;
      }),
      rest = msgs.filter(function (m) {
        return m.id > upto;
      });
    var at = old.length ? old[old.length - 1].at : rest.length ? rest[0].at : "";
    return (
      swept +
      (old.length
        ? '<details class="compacted"><summary>' +
          old.length +
          " earlier " +
          (old.length === 1 ? "message" : "messages") +
          ", compacted</summary>" +
          historyHTML(old, login, proposals) +
          "</details>"
        : "") +
      factoryHTML({ kind: "summary", content: thread.summary || "", at: at }) +
      historyHTML(rest, login, proposals, budget)
    );
  }
  // paletteOf is the commands the box's value names: those whose /name
  // starts with it while it is a slash and one word; null otherwise
  /**
   * @param {ChatCommand[]} commands
   * @param {string} value
   */
  function paletteOf(commands, value) {
    if (value.charAt(0) !== "/" || /\s/.test(value)) return null;
    return commands.filter(function (c) {
      return ("/" + c.name).indexOf(value) === 0;
    });
  }
  /**
   * @param {ChatCommand[]} list
   * @param {number} sel
   */
  function paletteHTML(list, sel) {
    return list
      .map(function (c, i) {
        return (
          '<button type="button" role="option" id="cmd-' +
          esc(c.name) +
          '" aria-selected="' +
          (i === sel) +
          '" data-cmd="' +
          esc(c.name) +
          '"><b>/' +
          esc(c.name) +
          "</b><span>" +
          esc(c.words) +
          "</span></button>"
        );
      })
      .join("");
  }
  // expand is text as the turn sends it: a command's /name its message
  /**
   * @param {ChatCommand[]} commands
   * @param {string} text
   */
  function expand(commands, text) {
    var c = commands.filter(function (c) {
      return c.message && "/" + c.name === text;
    })[0];
    return c && c.message ? c.message : text;
  }
  // when is a thread's last turn as the switcher shows it: the time today,
  // yesterday, else n days ago; now is the reader's clock
  /**
   * @param {string | undefined} at
   * @param {Date} now
   */
  function when(at, now) {
    var d = new Date(at ?? "");
    if (Number.isNaN(d.getTime())) return "";
    var day = function (/** @type {Date} */ x) {
      return Math.floor((x.getTime() - x.getTimezoneOffset() * 60000) / 864e5);
    };
    var n = day(now) - day(d);
    if (n <= 0)
      return String(d.getHours()).padStart(2, "0") + ":" + String(d.getMinutes()).padStart(2, "0");
    return n === 1 ? "yesterday" : n + " days ago";
  }
  /** @param {ChatThread} t */
  function titleOf(t) {
    return t.title || (t.inbox ? "Inbox" : "New thread");
  }
  // markHTML is a thread's mark (C14): the inbox's house, a turn in flight's
  // breathing dot, else nothing
  /** @param {ChatThread} t */
  function markHTML(t) {
    if (t.inbox) return '<span class="tmark inbox" aria-hidden="true">⌂</span>';
    if (t.working)
      return '<span class="tmark working"><i class="dot" aria-hidden="true"></i><span class="visually-hidden">a turn in flight</span></span>';
    return '<span class="tmark" aria-hidden="true"></span>';
  }
  // splitOf is thread t's split as words (the settle concept's badge):
  // the asks still open need the member, the unread rows that are no open
  // ask are new
  /** @param {{ needs_you?: number, new_rows?: number }} t */
  function splitOf(t) {
    return (
      (t.needs_you ? t.needs_you + " needs you" : "") +
      (t.needs_you && t.new_rows ? " · " : "") +
      (t.new_rows ? t.new_rows + " new" : "")
    );
  }
  // badgeHTML is the split as pills (round 06's pick): amber for the
  // open asks, a bordered one for the new rows, either alone when only
  // its side counts
  /** @param {{ needs_you?: number, new_rows?: number }} t */
  function badgeHTML(t) {
    if (!t.needs_you && !t.new_rows) return "";
    var label = esc(splitOf(t));
    if (t.needs_you && t.new_rows) {
      return (
        '<span class="bsplit" aria-label="' +
        label +
        '"><span class="badge">' +
        esc(t.needs_you) +
        "</span>" +
        '<span class="badge new">' +
        esc(t.new_rows) +
        "</span></span>"
      );
    }
    var n = t.needs_you || t.new_rows;
    return (
      '<span class="badge' +
      (t.needs_you ? "" : " new") +
      '" aria-label="' +
      label +
      '">' +
      esc(n) +
      "</span>"
    );
  }
  // rowsHTML is the switcher's rows: the member's own inbox first, their
  // active threads, the other members' with their names, then the
  // archived under their rule; open is the open thread's number and owner
  /**
   * @param {ChatThread[] | undefined} list
   * @param {number} open
   * @param {string} openOwner
   * @param {string} login
   * @param {Date} now
   */
  function rowsHTML(list, open, openOwner, login, now) {
    var mine = function (/** @type {ChatThread} */ t) {
      return !t.login || t.login === login;
    };
    var on = function (/** @type {ChatThread} */ t) {
      return t.number === open && (t.login && t.login !== login ? t.login : "") === openOwner;
    };
    var active = (list || []).filter(function (t) {
      return t.state !== "archived";
    });
    var archived = (list || []).filter(function (t) {
      return t.state === "archived";
    });
    var rows = active
      .filter(mine)
      .map(function (t) {
        var here = on(t),
          mark = badgeHTML(t);
        var tip =
          titleOf(t) + (mark ? ", " + splitOf(t) : "") + (t.working ? ", a turn in flight" : "");
        return (
          '<button type="button" class="trow' +
          (here ? " on" : "") +
          (mark ? " unread" : "") +
          (t.inbox ? " inbox" : "") +
          '" data-thread="' +
          esc(t.number) +
          '" aria-current="' +
          here +
          '" title="' +
          esc(tip) +
          '">' +
          markHTML(t) +
          '<span class="ttitle">' +
          esc(titleOf(t)) +
          "</span>" +
          (mark ? mark : '<span class="tat">' + esc(when(t.last_at, now)) + "</span>") +
          "</button>"
        );
      })
      .join("");
    var others = active.filter(function (t) {
      return !mine(t);
    });
    rows += others
      .map(function (t) {
        var here = on(t);
        var tip =
          titleOf(t) + ", " + t.login + "'s thread" + (t.working ? ", a turn in flight" : "");
        return (
          '<button type="button" class="trow others' +
          (here ? " on" : "") +
          '" data-thread="' +
          esc(t.number) +
          '" data-owner="' +
          esc(t.login) +
          '" aria-current="' +
          here +
          '" title="' +
          esc(tip) +
          '">' +
          markHTML(t) +
          '<span class="ttitle">' +
          esc(titleOf(t)) +
          ' <span class="twhose">' +
          esc(t.login) +
          "'s</span></span>" +
          '<span class="tat">' +
          esc(when(t.last_at, now)) +
          "</span></button>"
        );
      })
      .join("");
    if (archived.length) {
      rows +=
        '<div class="tarch"><span class="tarch-l">archived</span>' +
        archived
          .map(function (t) {
            return (
              '<span class="trow arch' +
              (on(t) ? " on" : "") +
              '"><span class="tmark" aria-hidden="true">arc</span>' +
              '<button type="button" class="ttitle open-arch" data-thread="' +
              esc(t.number) +
              '"' +
              (mine(t) ? "" : ' data-owner="' + esc(t.login) + '"') +
              ' aria-current="' +
              on(t) +
              '">' +
              esc(titleOf(t)) +
              (mine(t) ? "" : " · " + esc(t.login) + "'s") +
              "</button>" +
              (mine(t)
                ? '<button type="button" class="linkbtn restore" data-restore="' +
                  esc(t.number) +
                  '">restore</button>'
                : "") +
              "</span>"
            );
          })
          .join("") +
        "</div>";
    }
    return rows;
  }
  // sumHTML is the folded switcher's one row on the phone, its split as
  // the badge's pills
  /**
   * @param {ChatThread[] | undefined} list
   * @param {string} login
   * @param {boolean} folded
   */
  function sumHTML(list, login, folded) {
    var active = (list || []).filter(function (t) {
      return t.state !== "archived" && (!t.login || t.login === login);
    });
    var needs = active.reduce(function (n, t) {
      return n + (t.needs_you || 0);
    }, 0);
    var fresh = active.reduce(function (n, t) {
      return n + (t.new_rows || 0);
    }, 0);
    var sum = { needs_you: needs, new_rows: fresh };
    var mark = badgeHTML(sum);
    var working = active.filter(function (t) {
      return t.working;
    }).length;
    return (
      'Threads <span class="n">' +
      active.length +
      "</span>" +
      (mark ? " · " + mark : "") +
      (working
        ? ' · <span class="tmark working"><i class="dot" aria-hidden="true"></i></span> ' +
          working +
          " working"
        : "") +
      '<span class="chev" aria-hidden="true">' +
      (folded ? "⌄" : "⌃") +
      "</span>"
    );
  }
  // unreadOf is the tab title's count: the member's own threads' cards
  // that wait for them now, nothing when none does
  /**
   * @param {ChatThread[] | undefined} list
   * @param {string} login
   */
  function unreadOf(list, login) {
    var own = (list || []).filter(function (t) {
      return !t.login || t.login === login;
    });
    return own.reduce(function (n, t) {
      return n + (t.waits_you || 0);
    }, 0);
  }
  // headHTML is the open thread's head: its title (a click renames it),
  // its last turn or the inbox's line or the archived note, and its acts:
  // Clear old sweeps the old rows from view on any thread with more than
  // one row, greyed while no row came since the last sweep; Archive and
  // Delete… on an active thread with rows, never on the inbox (C14)
  /**
   * @param {ChatThread} t
   * @param {string} login
   * @param {Date} now
   */
  function headHTML(t, login, now) {
    var mine = !t.login || t.login === login;
    var hint = t.inbox
      ? "the factory's thread: it speaks here uninvited, you answer with its buttons"
      : !mine
        ? t.login + "'s thread: read it and talk in it"
        : t.state === "archived"
          ? "archived, read-only"
          : when(t.last_at, now);
    var acts =
      mine && (t.messages || 0) >= 2
        ? '<button type="button" data-clear' +
          (t.unswept ? "" : " disabled") +
          ' title="Hide the old rows from view; the record keeps them">Clear old</button>'
        : "";
    if (mine && !t.inbox && t.state !== "archived" && t.messages) {
      acts +=
        '<button type="button" data-archive>Archive</button><button type="button" class="danger" data-delete>Delete…</button>';
    }
    var title = esc(titleOf(t)) + (mine ? "" : " · " + esc(t.login) + "'s");
    return (
      '<h3 class="ttl">' +
      (t.inbox ? '<span class="tmark inbox" aria-hidden="true">⌂</span>' : "") +
      (t.inbox || t.state === "archived" || !mine
        ? title
        : '<button type="button" class="rename" data-rename title="Rename the thread">' +
          esc(titleOf(t)) +
          "</button>") +
      '</h3><span class="thint' +
      (t.inbox || t.state === "archived" ? "" : " when") +
      '">' +
      esc(hint) +
      "</span>" +
      (acts ? '<span class="tacts">' + acts + "</span>" : "")
    );
  }
  // pendingOf is the row the thread's answer row offers: its newest open
  // question, an escalation's to every member or the chat's own ask to
  // this one — settled, the row's reason line stands in its place (the
  // settle concept)
  /** @param {ChatMessage[] | undefined} msgs */
  function pendingOf(msgs) {
    /** @type {ChatMessage | null} */
    var m = null;
    for (const x of msgs || []) {
      if ((x.kind === "escalation" || x.kind === "ask") && !x.settled) m = x;
    }
    return m && m.choices && m.choices.length ? m : null;
  }
  // answerHTML is m's answer row, every choice a press through /answer;
  // the inbox takes no words, so only another thread offers them below.
  // A bound ask (its proposal token set) says in words that its buttons
  // alone answer it — a typed message resolves nothing.
  /**
   * @param {ChatMessage} m
   * @param {boolean} inbox
   */
  function answerHTML(m, inbox) {
    return (
      '<span class="answer-l">Answer:</span>' +
      (m.choices || [])
        .map(function (c) {
          return '<button type="button" data-answer="' + esc(c) + '">' + esc(c) + "</button>";
        })
        .join("") +
      (inbox
        ? ""
        : m.proposal
          ? '<span class="answer-or">a bound ask: your words below deliver a message but answer nothing — this ask answers by its buttons alone</span>'
          : '<span class="answer-or">or in your words below</span>')
    );
  }
  // answerBody is the /answer post of a press of choice on ask row m
  /**
   * @param {ChatMessage} m
   * @param {string} choice
   * @param {number} conversation
   * @param {string} owner
   */
  function answerBody(m, choice, conversation, owner) {
    return {
      conversation: String(conversation),
      message: String(m.id),
      choice: choice,
      owner: owner,
    };
  }
  // levelMenuHTML is the level control's menu (C14, C32): its head, then
  // the four states with their words, the current one checked
  /**
   * @param {ChatLevel[]} levels
   * @param {string | undefined} cur
   */
  function levelMenuHTML(levels, cur) {
    return (
      '<p class="lp-head"><span>autonomy</span><span>one click sets it</span></p>' +
      levels
        .map(function (l) {
          var on = l.name === cur;
          return (
            '<button type="button" role="menuitemradio" aria-checked="' +
            on +
            '" data-lvl="' +
            esc(l.name) +
            '"><i aria-hidden="true"></i><b>' +
            esc(l.name) +
            '</b><span class="ck" aria-hidden="true">' +
            (on ? "✓" : "") +
            '</span><span class="lw">' +
            esc(l.words) +
            "</span></button>"
          );
        })
        .join("")
    );
  }
  // deleteHTML is the hard delete's warning for thread t (C14)
  /** @param {ChatThread} t */
  function deleteHTML(t) {
    var n = t.messages || 0;
    return (
      '<div id="thread-dialog" class="overlay" role="dialog" aria-modal="true" aria-labelledby="dlg-title"><div class="overlay-box">' +
      '<h2 id="dlg-title">Delete “' +
      esc(titleOf(t)) +
      "”?</h2><p>Its " +
      n +
      (n === 1 ? " message goes" : " messages go") +
      " for good: a hard delete, no archive. One event will name you, the thread and the count. What the chat did stays in the events, the audit and git, " +
      'so no decision and no merged card goes with it.</p><div class="acts"><button type="button" class="danger" data-dlg="delete">Delete the thread</button>' +
      '<button type="button" data-dlg="keep">Keep it</button></div></div></div>'
    );
  }
  // zoomHTML is the full-size view of a thumbnail the member clicked:
  // the screen dims behind the image; a click on it or Escape closes
  /**
   * @param {string} src
   * @param {string} [alt]
   */
  function zoomHTML(src, alt) {
    return (
      '<div id="img-zoom" class="overlay imgbox" role="dialog" aria-modal="true" ' +
      'aria-label="the image full size; click or Escape closes"><img src="' +
      esc(src) +
      '" alt="' +
      esc(alt || "an image") +
      '"></div>'
    );
  }
  /** @param {string | null} contentType */
  function eventStream(contentType) {
    return /^text\/event-stream/.test(contentType || "");
  }
  // sse splits an event stream's text into its whole events and the rest
  /** @param {string} text */
  function sse(text) {
    var blocks = text.split("\n\n"),
      rest = blocks.pop() ?? "";
    /** @type {{ event: string, data: string }[]} */
    var events = [];
    blocks.forEach(function (block) {
      var event = "message";
      /** @type {string[]} */
      var data = [];
      block.split("\n").forEach(function (line) {
        var i = line.indexOf(":"),
          field = i < 0 ? line : line.slice(0, i),
          value = i < 0 ? "" : line.slice(i + 1).replace(/^ /, "");
        if (field === "event") event = value;
        else if (field === "data") data.push(value);
      });
      if (data.length) events.push({ event: event, data: data.join("\n") });
    });
    return { events: events, rest: rest };
  }
  // clampShare bounds the chat pane's width for the divider drag: the
  // chat keeps 18rem and the board 30rem of availPx.
  /**
   * @param {number} chatPx
   * @param {number} availPx
   * @param {number} remPx
   */
  function clampShare(chatPx, availPx, remPx) {
    var min = 24 * remPx,
      max = availPx - 30 * remPx;
    return Math.max(min, Math.min(max, chatPx));
  }
  return {
    esc: esc,
    md: md,
    stamp: stamp,
    userHTML: userHTML,
    agentHTML: agentHTML,
    saidHTML: saidHTML,
    toolHTML: toolHTML,
    proposalHTML: proposalHTML,
    appliedHTML: appliedHTML,
    historyHTML: historyHTML,
    factoryHTML: factoryHTML,
    threadHTML: threadHTML,
    deleteHTML: deleteHTML,
    levelMenuHTML: levelMenuHTML,
    pendingOf: pendingOf,
    answerHTML: answerHTML,
    answerBody: answerBody,
    paletteOf: paletteOf,
    paletteHTML: paletteHTML,
    expand: expand,
    when: when,
    rowsHTML: rowsHTML,
    sumHTML: sumHTML,
    unreadOf: unreadOf,
    headHTML: headHTML,
    eventStream: eventStream,
    sse: sse,
    sizeHTML: sizeHTML,
    clampShare: clampShare,
    queuedHTML: queuedHTML,
    readHTML: readHTML,
    callsHTML: callsHTML,
    earlierCalls: earlierCalls,
    thinkingHTML: thinkingHTML,
    trimThink: trimThink,
    stoppedMarkHTML: stoppedMarkHTML,
    zoomHTML: zoomHTML,
    poolPreview: poolPreview,
    openQuestionHTML: openQuestionHTML,
  };
})();

(function () {
  const panelEl = document.getElementById("chat");
  if (!panelEl) return;
  const panel = panelEl;
  const log = must("#chat-log");

  // the screen's two panes: the divider drags (or the arrow keys move) the
  // boundary, every side keeping its minimum, Full hands the whole screen
  // to the chat, Grow heights the input for a long message; the boundary
  // and Full outlive the page in localStorage
  const screenEl = document.getElementById("screen"),
    divider = document.getElementById("chat-divider");
  if (divider && screenEl) {
    let remPx = parseFloat(getComputedStyle(document.documentElement).fontSize) || 16;
    let share = function (/** @type {number} */ chatPx) {
      var avail = screenEl.clientWidth,
        px = chatView.clampShare(chatPx, avail, remPx);
      screenEl.style.setProperty(
        "--chat-share",
        (px / Math.max(1, avail - 10 - px)).toFixed(3) + "fr",
      );
      try {
        localStorage.setItem("chat-share", (px / avail).toFixed(4));
      } catch {}
    };
    let storedShare = 0;
    try {
      storedShare = parseFloat(localStorage.getItem("chat-share") ?? "") || 0;
    } catch {}
    if (storedShare) share(storedShare * screenEl.clientWidth);
    divider.addEventListener("pointerdown", function (e) {
      e.preventDefault();
      if (divider.setPointerCapture) divider.setPointerCapture(e.pointerId);
    });
    divider.addEventListener("pointermove", function (e) {
      if (!divider.hasPointerCapture || !divider.hasPointerCapture(e.pointerId)) return;
      share(e.clientX - screenEl.getBoundingClientRect().left);
    });
    divider.addEventListener("keydown", function (e) {
      if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
      e.preventDefault();
      var step = screenEl.clientWidth * 0.03;
      var chat = screenEl.querySelector(".chat");
      share(
        (chat ? chat.getBoundingClientRect().width : 0) + (e.key === "ArrowLeft" ? -step : step),
      );
    });
  }
  const full = document.getElementById("chat-full");
  if (full && screenEl) {
    let setFull = function (/** @type {boolean} */ on) {
      screenEl.classList.toggle("chat-only", on);
      full.setAttribute("aria-pressed", String(on));
      try {
        localStorage.setItem("chat-only", on ? "1" : "0");
      } catch {}
    };
    let wasFull = false;
    try {
      wasFull = localStorage.getItem("chat-only") === "1";
    } catch {}
    setFull(wasFull);
    full.addEventListener("click", function () {
      setFull(!screenEl.classList.contains("chat-only"));
    });
    let edge = document.querySelector(".edge-tab");
    if (edge)
      edge.addEventListener("click", function () {
        setFull(false);
      });
  }
  // a reader's panel holds the layout above and no composer
  const formEl = document.getElementById("chat-form");
  if (!(formEl instanceof HTMLFormElement)) return;
  const form = formEl;
  const input = mustBe(HTMLTextAreaElement, "#chat-input");
  const fresh = must("#chat-new"),
    rowsEl = must("#thread-rows"),
    head = must("#thread-head"),
    answerRow = must("#chat-answer"),
    palette = must("#chat-palette"),
    sum = must(".sw-sum", panel);
  /** @type {ChatMessage | null} */
  var pending = null;
  var sending = false;
  /** @type {{ list: ChatCommand[] | null, sel: number }} */
  var pal = { list: null, sel: 0 };
  var commandsEl = document.getElementById("chat-commands");
  /** @type {ChatCommand[]} */
  var commands = commandsEl ? JSON.parse(commandsEl.textContent || "null") || [] : [];
  const login = dataOf(panel, "login"),
    base = "/projects/" + encodeURIComponent(dataOf(panel, "project")) + "/chat";
  var baseTitle = document.title;
  // threads is the switcher's list; open the shown thread and its row;
  // running counts each thread's streams in this page; inboxOpen says the
  // open thread is an inbox, which takes presses and no words
  /** @type {ChatThread[]} */
  var threads = [];
  var open = 0;
  var openOwner = "";
  /** @type {ChatThread} */
  var openThread = { number: 0, title: "", state: "" };
  /** @type {Record<string, number>} */
  var running = {};
  var readOnly = false;
  var inboxOpen = false;
  var foldKey = "chat-fold:" + login;
  // the console's check token, the one hidden field of the composer
  const csrf = () => inputOf(form, "csrf").value;

  // sized is set when the member sizes the box by hand, by the drag or
  // its arrow keys: that height is theirs, and words that fit inside it
  // leave it. Only the bar's double-click and a sent message give the
  // height back to the words.
  var sized = false;
  if (form && input) {
    let bar = document.createElement("div");
    bar.className = "growbar";
    bar.setAttribute("role", "separator");
    bar.setAttribute("aria-orientation", "horizontal");
    bar.setAttribute("tabindex", "0");
    form.insertBefore(bar, form.firstChild);
    let y0 = 0,
      h0 = 0,
      sizing = false;
    bar.addEventListener("pointerdown", function (e) {
      sizing = true;
      y0 = e.clientY;
      h0 = input.getBoundingClientRect().height;
      try {
        bar.setPointerCapture(e.pointerId);
      } catch {}
      e.preventDefault();
    });
    bar.addEventListener("pointermove", function (e) {
      if (!sizing) return;
      sized = true;
      input.style.height =
        Math.round(Math.max(44, Math.min(window.innerHeight * 0.6, h0 + (y0 - e.clientY)))) + "px";
    });
    ["pointerup", "pointercancel"].forEach(function (n) {
      bar.addEventListener(n, function () {
        sizing = false;
      });
    });
    bar.addEventListener("dblclick", function () {
      sized = false;
      input.style.height = "";
    });
    bar.addEventListener("keydown", function (e) {
      if (e.key !== "ArrowUp" && e.key !== "ArrowDown") return;
      sized = true;
      input.style.height =
        Math.round(
          Math.max(
            44,
            Math.min(
              window.innerHeight * 0.6,
              input.getBoundingClientRect().height + (e.key === "ArrowUp" ? 24 : -24),
            ),
          ),
        ) + "px";
      e.preventDefault();
    });
    input.addEventListener("input", function () {
      if (!sized) input.style.height = "";
      if (input.scrollHeight > input.clientHeight) {
        input.style.height =
          Math.min(Math.round(window.innerHeight * 0.6), input.scrollHeight) + "px";
      }
    });
  }

  // the images and documents riding the next message: pasted into the
  // input or dropped on the composer, named img1.. and doc1.. in arrival
  // order — the names the text refers to and the server keeps —
  // removable until Send, gone with the message. They live in this
  // page: a reload drops them.
  var imagesEl = document.getElementById("chat-images");
  /** @type {(ChatFile & { file: File, name: string, url: string })[]} */
  var pendingImages = [];
  var docsEl = document.getElementById("chat-docs");
  /** @type {(ChatFile & { file: File, name: string, url: string, fileName: string, bytes: number })[]} */
  var pendingDocs = [];
  function drawImages() {
    if (!imagesEl) return;
    imagesEl.innerHTML = pendingImages
      .map(function (im, i) {
        return (
          '<li><img src="' +
          chatView.esc(im.url) +
          '" alt="" width="22" height="22"><span>' +
          chatView.esc(im.name) +
          "</span>" +
          '<button type="button" class="queued-remove" data-unimage="' +
          i +
          '" aria-label="Remove ' +
          chatView.esc(im.name) +
          '">×</button></li>'
        );
      })
      .join("");
    imagesEl.hidden = pendingImages.length === 0;
  }
  /** @param {File[] | FileList} files */
  function addImages(files) {
    var dropped = 0;
    for (let i = 0; i < files.length; i++) {
      let f = files[i];
      if (
        pendingImages.length >= 4 ||
        !f ||
        !/^image\/(png|jpeg|gif|webp)$/.test(f.type) ||
        f.size > 8 * 1024 * 1024
      ) {
        dropped++;
        continue;
      }
      pendingImages.push({
        name: "img" + (pendingImages.length + 1),
        file: f,
        url: URL.createObjectURL(f),
      });
    }
    drawImages();
    // a drop the composer makes silently is a drop the member cannot
    // know to retry: the note names the bounds
    if (dropped)
      failed(
        "Dropped " +
          dropped +
          (dropped === 1 ? " image" : " images") +
          ": at most 4 ride a message, each a png, jpeg, gif or webp of at most 8 MiB.",
      );
  }
  function drawDocs() {
    if (!docsEl) return;
    docsEl.innerHTML = pendingDocs
      .map(function (d, i) {
        return (
          "<li><span>" +
          chatView.esc(d.name + " " + d.fileName + " " + chatView.sizeHTML(d.bytes)) +
          "</span>" +
          '<button type="button" class="queued-remove" data-undoc="' +
          i +
          '" aria-label="Remove ' +
          chatView.esc(d.fileName) +
          '">×</button></li>'
        );
      })
      .join("");
    docsEl.hidden = pendingDocs.length === 0;
  }
  /** @param {File[] | FileList} files */
  function addDocuments(files) {
    var dropped = 0;
    for (let i = 0; i < files.length; i++) {
      let f = files[i];
      if (pendingDocs.length >= 4 || !f) {
        dropped++;
        continue;
      }
      pendingDocs.push({
        name: "doc" + (pendingDocs.length + 1),
        file: f,
        url: URL.createObjectURL(f),
        fileName: f.name,
        bytes: f.size,
      });
    }
    drawDocs();
    // a drop the composer makes silently is a drop the member cannot
    // know to retry: the note names the bound (kind and size stay the
    // server's words, at Send)
    if (dropped)
      failed(
        "Dropped " +
          dropped +
          (dropped === 1 ? " document" : " documents") +
          ": at most 4 ride a message.",
      );
  }
  // routeFiles splits files by what they are: images to the image chips,
  // everything else to the document chips — the server refuses at Send
  // what rides wrong, with its own words.
  /** @param {File[] | FileList} files */
  function routeFiles(files) {
    /** @type {File[]} */
    var ims = [];
    /** @type {File[]} */
    var docs = [];
    for (let i = 0; i < files.length; i++) {
      if (/^image\//.test(files[i].type)) ims.push(files[i]);
      else docs.push(files[i]);
    }
    if (ims.length) addImages(ims);
    if (docs.length) addDocuments(docs);
  }
  if (input)
    input.addEventListener("paste", function (e) {
      if (inboxOpen) return;
      var files = [];
      for (
        let i = 0;
        e.clipboardData && e.clipboardData.items && i < e.clipboardData.items.length;
        i++
      ) {
        let it = e.clipboardData.items[i],
          f = it.getAsFile();
        if (it.kind === "file" && f) files.push(f);
      }
      if (files.length) {
        e.preventDefault();
        routeFiles(files);
      }
    });
  if (form) {
    form.addEventListener("dragover", function (e) {
      e.preventDefault();
    });
    form.addEventListener("drop", function (e) {
      e.preventDefault();
      if (!inboxOpen && e.dataTransfer && e.dataTransfer.files.length)
        routeFiles(e.dataTransfer.files);
    });
  }
  if (imagesEl)
    imagesEl.addEventListener("click", function (e) {
      var b = targetOf(e)?.closest("[data-unimage]");
      if (!b) return;
      pendingImages.splice(Number(dataOf(b, "unimage")), 1);
      // the names stay dense img1..imgN, what the server hands back
      pendingImages.forEach(function (im, i) {
        im.name = "img" + (i + 1);
      });
      drawImages();
      input.focus();
    });
  if (docsEl)
    docsEl.addEventListener("click", function (e) {
      var b = targetOf(e)?.closest("[data-undoc]");
      if (!b) return;
      pendingDocs.splice(Number(dataOf(b, "undoc")), 1);
      // the names stay dense doc1..docN, what the server hands back
      pendingDocs.forEach(function (d, i) {
        d.name = "doc" + (i + 1);
      });
      drawDocs();
      input.focus();
    });

  /** @param {boolean} [force] */
  function scrollEnd(force) {
    if (force || log.scrollHeight - log.scrollTop - log.clientHeight < 160)
      log.scrollTop = log.scrollHeight;
  }
  // add puts html at the end of into, before the thinking mark, and
  // returns the row it put there
  /**
   * @param {HTMLElement} into
   * @param {string} html
   */
  function add(into, html) {
    var t = document.createElement("template");
    t.innerHTML = html;
    var el = t.content.firstElementChild;
    if (!(el instanceof HTMLElement)) throw new Error("the chat's markup holds no row");
    into.insertBefore(t.content, into.querySelector(":scope > .turn-tail"));
    scrollEnd();
    return el;
  }
  // ref is a thread's key: its number and its owner, "" the member's own
  /**
   * @param {number | string} n
   * @param {string} [owner]
   */
  function ref(n, owner) {
    return n + "@" + (owner || "");
  }
  function openRef() {
    return ref(open, openOwner);
  }
  /** @param {ChatThread} t */
  function threadOwner(t) {
    return t && t.login && t.login !== login ? t.login : "";
  }
  /** @param {string} k */
  function busy(k) {
    return !!running[k];
  }
  // lock disables the box, Send and the command chips while the open
  // thread is read-only, and the log's buttons while a turn of the open
  // thread streams — the stop button alone stays live, it is what ends it
  function lock() {
    form.querySelectorAll(".prompt textarea, .prompt button, .cmd").forEach(function (el) {
      if (el instanceof HTMLTextAreaElement || el instanceof HTMLButtonElement)
        el.disabled = readOnly;
    });
    log.setAttribute("aria-busy", String(busy(openRef())));
    log.querySelectorAll("button").forEach(function (b) {
      if (b instanceof HTMLButtonElement) b.disabled = busy(openRef()) && !b.closest(".turn-tail");
    });
  }
  /**
   * @param {ReadableStreamDefaultReader<Uint8Array>} reader
   * @param {(ev: { event: string, data: string }) => void} onEvent
   * @returns {Promise<void>}
   */
  function read(reader, onEvent) {
    var decoder = new TextDecoder(),
      buf = "";
    return reader.read().then(
      /** @returns {Promise<void> | undefined} */ function next(chunk) {
        buf += decoder.decode(chunk.value || new Uint8Array(0), { stream: !chunk.done });
        var parsed = chatView.sse(buf);
        buf = parsed.rest;
        parsed.events.forEach(onEvent);
        if (!chunk.done) return reader.read().then(next);
      },
    );
  }
  // run POSTs body to url as a turn of thread n and renders its stream into
  // into: queued while the turn before it runs, then text pieces, tool
  // blocks, proposals and applied lines, until done or error. A message
  // the turn in flight takes instead (joined) leaves its row sent marked
  // until that turn's stream says it read it (heard): the row moves below
  // what the turn did so far, and the turn answers in a message under it.
  // A 404 is onMissing's when given; a stream that ends without either
  // says the connection was lost. A thread switched away from keeps its
  // stream: the turn ends and marks the thread, and a log drawn again
  // meanwhile is read again.
  /**
   * @param {number} n
   * @param {string} owner
   * @param {string} url
   * @param {string | FormData} body
   * @param {HTMLElement} into
   * @param {(() => void) | null} [onMissing]
   * @param {HTMLElement | null} [sent]
   */
  function run(n, owner, url, body, into, onMissing, sent) {
    var k = ref(n, owner);
    var ended = false,
      joined = false,
      stale = false,
      stopped = false,
      answer = "";
    /** @type {HTMLElement | null} */
    var said = null;
    /** @type {ReadableStreamDefaultReader<Uint8Array> | null} */
    var reader = null;
    /** @type {HTMLElement | null} */
    var wait = null;
    const cursor = elementOf(chatView.thinkingHTML);
    // the tail's two controls: the chevron keeps the fold of live
    // reasoning, closed until the first think event opens its possibility
    const chev = must("[data-think]", cursor),
      fold = must(".tfold", cursor);
    chev.hidden = true;
    fold.hidden = true;
    var thought = "";
    chev.addEventListener("click", function () {
      fold.hidden = !fold.hidden;
      chev.setAttribute("aria-expanded", String(!fold.hidden));
      chev.title = fold.hidden ? "Show the thinking" : "Hide the thinking";
      if (!fold.hidden) {
        drawThink();
        scrollEnd(true);
      }
    });
    into.appendChild(cursor);
    running[k] = (running[k] || 0) + 1;
    lock();
    listThreads();
    // a string body posts urlencoded — the correction of a pool proposal's
    // press, one JSON object, posts json; a FormData one (the send with
    // images) leaves the type to the browser, which sets the multipart
    // boundary
    /** @type {Record<string, string>} */
    var headers = { "X-CSRF-Token": csrf() };
    if (typeof body === "string")
      headers["Content-Type"] =
        body.charAt(0) === "{" ? "application/json" : "application/x-www-form-urlencoded";
    // drawThink puts the kept reasoning in the fold and follows its
    // newest line while it is open
    function drawThink() {
      fold.textContent = thought;
      fold.scrollTop = fold.scrollHeight;
      scrollEnd();
    }
    /** @param {{ event: string, data: string }} frame */
    function event(frame) {
      const ev = /** @type {ChatStreamEvent} */ ({
        event: frame.event,
        data: JSON.parse(frame.data),
      });
      if (wait && ev.event !== "queued" && ev.event !== "ping") {
        wait.remove();
        wait = null;
      }
      switch (ev.event) {
        case "joined":
          joined = true;
          into.remove();
          if (sent) {
            sent.dataset.joined = String(ev.data.id);
            sent.insertAdjacentHTML("beforeend", chatView.queuedHTML);
          }
          return;
        case "heard":
          if (!log.contains(into)) return;
          ev.data.ids.forEach(function (id) {
            var row = log.querySelector('.msg.you[data-joined="' + id + '"]');
            if (!row) {
              stale = true;
              return;
            }
            delete row.dataset.joined;
            must(".chat-queued", row).outerHTML = chatView.readHTML;
            log.appendChild(row);
          });
          into = add(log, chatView.agentHTML(new Date(), ""));
          into.appendChild(cursor);
          said = null;
          scrollEnd();
          return;
        case "compacted":
          add(
            into,
            '<p class="meta chat-queued">compacted: ' +
              chatView.esc(ev.data.messages) +
              " earlier messages summarised</p>",
          );
          return;
        case "queued":
          wait = add(
            into,
            '<p class="meta chat-queued">queued: place ' +
              chatView.esc(ev.data.position) +
              ", it starts when the turn before it ends</p>",
          );
          return;
        // the provider's wait: the line stays while the turn waits, pings
        // aside, and goes at the turn's next event
        case "wait":
          wait = add(into, '<p class="meta chat-queued">' + chatView.esc(ev.data.message) + "</p>");
          return;
        case "ping":
          return;
        case "think":
          // the reasoning rides the bus only: it shows in the fold, no row
          // keeps it
          if (chev.hidden) chev.hidden = false;
          thought = chatView.trimThink(thought + ev.data.text);
          if (!fold.hidden) drawThink();
          return;
        case "text":
          if (!said) {
            said = add(into, '<div class="said"></div>');
            answer = "";
          }
          answer += ev.data.text;
          said.innerHTML = chatView.md(answer);
          scrollEnd();
          return;
      }
      said = null;
      switch (ev.event) {
        case "tool":
          foldCall(cursor.previousElementSibling);
          add(
            into,
            chatView.toolHTML(
              ev.data.name,
              ev.data.arguments,
              ev.data.duration_ms,
              ev.data.result,
              ev.data.trail,
            ),
          );
          break;
        case "proposal":
          add(into, chatView.proposalHTML(ev.data));
          break;
        case "applied":
          add(into, chatView.appliedHTML(ev.data, into.classList.contains("undoing")));
          break;
        // the press of a closed ask lands no row of the human's, only the
        // factory's note why: the thread is read again
        case "note":
          stale = true;
          break;
        case "view":
          document.dispatchEvent(new CustomEvent("view", { detail: ev.data }));
          break;
        case "budget": {
          // the stop row lands under the turn, the only fund control on it;
          // a turn that said nothing before it leaves no empty message
          log.querySelectorAll("[data-fund]").forEach(function (f) {
            f.remove();
          });
          let host = into.closest(".msg") || into;
          host.insertAdjacentHTML(
            "afterend",
            chatView.factoryHTML(ev.data.message, ev.data.budget || null),
          );
          if (host === into && !into.querySelector(":scope > :not(.av):not(.who):not(.turn-tail)"))
            into.remove();
          scrollEnd();
          break;
        }
        case "stopped": {
          // the stop row lands under the turn, as a budget row's does; the
          // mark goes grey where it ran when the stream ends
          stopped = true;
          let host = into.closest(".msg") || into;
          host.insertAdjacentHTML("afterend", chatView.factoryHTML(ev.data.message));
          if (host === into && !into.querySelector(":scope > :not(.av):not(.who):not(.turn-tail)"))
            into.remove();
          scrollEnd();
          break;
        }
        case "error":
          add(into, '<p class="chat-error">' + chatView.esc(ev.data.message) + "</p>");
          break;
      }
      ended = ended || ev.event === "done" || ev.event === "error";
    }
    return fetch(url, { method: "POST", body: body, headers: headers })
      .then(function (resp) {
        if (resp.status === 404 && onMissing) {
          ended = true;
          onMissing();
          return;
        }
        if (!resp.ok || !chatView.eventStream(resp.headers.get("Content-Type"))) {
          ended = true;
          return resp.text().then(function (text) {
            add(
              into,
              '<p class="chat-error">' +
                chatView.esc(text.trim() || "The console refused: " + resp.status) +
                "</p>",
            );
          });
        }
        if (!resp.body) throw new Error("the answer holds no stream");
        reader = resp.body.getReader();
        return read(reader, event);
      })
      .catch(function () {
        if (reader) reader.cancel().catch(function () {});
      })
      .then(function () {
        if (!ended) add(into, '<p class="chat-error">the chat lost the connection, send again</p>');
        if (stopped) cursor.outerHTML = chatView.stoppedMarkHTML;
        else cursor.remove();
        running[k]--;
        lock();
        if (k !== openRef()) return listThreads();
        if (!joined && (stale || !log.contains(into) || log.querySelector(".msg.you[data-joined]")))
          return load(n, owner, true);
        return seen(n, owner).then(listThreads);
      });
  }
  // foldCall puts tool call row last behind its run's earlier-calls line
  // once a newer call follows it
  /** @param {Element | null} last */
  function foldCall(last) {
    if (!last || !last.matches("details.tool, p.refused")) return;
    var calls = last.previousElementSibling;
    if (!calls || !calls.matches("details.calls")) {
      calls = document.createElement("details");
      calls.className = "calls";
      calls.appendChild(document.createElement("summary"));
      last.before(calls);
    }
    calls.appendChild(last);
    must("summary", calls).textContent = chatView.earlierCalls(calls.children.length - 1);
  }
  // seen moves thread n's seen marker to its newest row: the member read it
  /**
   * @param {number} n
   * @param {string} [owner]
   */
  function seen(n, owner) {
    return fetch(base + "/seen", {
      method: "POST",
      body: new URLSearchParams({ conversation: String(n), owner: owner || "" }).toString(),
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-CSRF-Token": csrf(),
      },
    }).catch(function () {});
  }
  // clearInput empties the box and takes its height back to its base: a
  // paste's growth must not outlive the message or the clear that ends it
  function clearInput() {
    input.value = "";
    sized = false;
    input.style.height = "";
  }
  // stopTurn ends the open thread's turn in flight: a press on the mark's
  // button or Escape in the panel posts the stop. The stream answers
  // stopped and ends; with none open — a page reloaded mid-turn, which
  // drew the button from the thread's working flag — the thread reloads
  // to show the rows the stop left; a stop that cannot post says so in
  // the thread
  function stopTurn() {
    var n = open,
      owner = openOwner,
      live = busy(openRef());
    fetch(base + "/stop", {
      method: "POST",
      body: new URLSearchParams({ conversation: String(n), owner: owner || "" }).toString(),
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-CSRF-Token": csrf(),
      },
    })
      .then(function () {
        if (!live && n === open && owner === openOwner) return load(n, owner, true);
      })
      .catch(function (err) {
        if (n === open && owner === openOwner) failed(err);
      });
  }
  function send() {
    var text = input.value.trim();
    if (!text || readOnly || inboxOpen) return;
    clearInput();
    var images = pendingImages,
      docs = pendingDocs;
    pendingImages = [];
    pendingDocs = [];
    drawImages();
    drawDocs();
    turn(text, images, docs);
  }
  // pageQuery is the view the page stands on (282): the board's query the
  // chat's POST carries, so the agent's view tools work the page the
  // member looks at, not a page of their own
  function pageQuery() {
    var b = document.getElementById("board");
    return (b && b.dataset.query) || "";
  }
  // turn sends text, with the images and documents riding it, on the open
  // thread, at once even while a turn runs there
  /**
   * @param {string} text
   * @param {typeof pendingImages} images
   * @param {typeof pendingDocs} docs
   */
  function turn(text, images, docs) {
    var n = open,
      owner = openOwner,
      k = openRef(),
      command = text === "/compact";
    pending = null;
    drawAnswer();
    var sent = command
      ? null
      : add(
          log,
          chatView.userHTML(
            login,
            chatView.expand(commands, text),
            new Date(),
            false,
            images,
            docs,
          ),
        );
    var into = add(log, chatView.agentHTML(new Date(), ""));
    scrollEnd(true);
    var body = new FormData();
    body.append("message", text);
    body.append("conversation", String(n));
    body.append("owner", owner);
    body.append("view", pageQuery());
    (images || []).forEach(function (im) {
      body.append("images", im.file, im.file.name);
    });
    (docs || []).forEach(function (d) {
      body.append("documents", d.file, d.file.name);
    });
    run(n, owner, base, body, into, null, sent)
      .then(function () {
        if (command && k === openRef()) return load(n, owner);
        if (sent && ((images || []).length || (docs || []).length))
          return refreshRow(k, sent, text);
      })
      .then(function () {
        if (document.activeElement === document.body) input.focus();
      });
  }
  // refreshRow swaps the attachments a sent row still shows as optimistic
  // object URLs for the stored ones: an object URL a failed turn leaves
  // behind never loads again, the serving route does. The turn's own error
  // line is a later row and stays; a stored row whose text differs from
  // what was sent — a queued duplicate raced ahead, a refused send stored
  // nothing — leaves the row as it is.
  /**
   * @param {string} k
   * @param {HTMLElement} row
   * @param {string} text
   */
  function refreshRow(k, row, text) {
    var at = k.indexOf("@"),
      n = k.slice(0, at),
      owner = k.slice(at + 1);
    return fetch(
      base +
        "?conversation=" +
        encodeURIComponent(n) +
        (owner ? "&owner=" + encodeURIComponent(owner) : ""),
      { headers: { Accept: "application/json" } },
    )
      .then(function (resp) {
        return resp.ok ? resp.json() : null;
      })
      .then(function (/** @type {ChatAnswer | null} */ data) {
        if (!data || !row.isConnected) return;
        /** @type {ChatMessage | null} */
        var m = null;
        for (const x of data.messages || []) {
          if (x.role === "user") m = x;
        }
        if (!m || m.content !== text) return;
        /** @type {ChatAttachment[]} */
        var ims = [];
        /** @type {ChatAttachment[]} */
        var docs = [];
        (m.attachments || []).forEach(function (a) {
          a.url = a.url || base + "/attachments/" + a.id;
          (/^image\//.test(a.content_type) ? ims : docs).push(a);
        });
        if (!ims.length && !docs.length) return;
        var fresh = elementOf(
          chatView.userHTML(login, m.content, m.at, !!row.dataset.joined, ims, docs, m.token),
        );
        if (row.dataset.joined) fresh.dataset.joined = row.dataset.joined;
        row.replaceWith(fresh);
        scrollEnd();
      })
      .catch(function () {});
  }
  /** @param {HTMLElement} el */
  function expired(el) {
    return function () {
      el.innerHTML = '<span class="expired">expired</span>';
    };
  }
  // pressAsk is the press of an ask's or a poke's choice: it answers
  // through /answer as a stream, the pressed choice drawn at once as the
  // human's own row (the store keeps it, every press an answer), a bound
  // ask's bound choice running the bound tool call in code and any other
  // press running the agent's turn, drawn where the choices were; a press
  // of an ask a press answered already says so in the server's words
  /**
   * @param {string | number} id
   * @param {string} choice
   * @param {Element} after
   */
  function pressAsk(id, choice, after) {
    var out = document.createElement("div");
    after.after(out);
    out.insertAdjacentHTML("beforebegin", chatView.userHTML(login, choice, new Date(), false));
    run(
      open,
      openOwner,
      base + "/answer",
      new URLSearchParams({
        conversation: String(open),
        owner: openOwner,
        message: String(id),
        choice: choice,
      }).toString(),
      out,
    );
  }

  // the level control under Send (C14, C32): its menu of the four states;
  // a pick shows the level at once and writes it through the project's
  // file behind the control, the writes one after another, and a refused
  // write puts the level the factory holds back; the inbox's poke tells
  // the other members. Escape and a click outside close the menu
  const levelBtn = document.getElementById("level-btn"),
    levelPop = document.getElementById("level-pop");
  if (levelBtn && levelPop) levelControl(levelBtn, levelPop);
  /**
   * @param {HTMLElement} btn
   * @param {HTMLElement} pop
   */
  function levelControl(btn, pop) {
    var levelsEl = document.getElementById("chat-levels");
    /** @type {ChatLevel[]} */
    var levels = levelsEl ? JSON.parse(levelsEl.textContent || "null") || [] : [];
    var levelKnown = btn.dataset.level,
      levelWant = levelKnown,
      levelWrite = Promise.resolve();
    /** @param {boolean} focus */
    function closeLevel(focus) {
      if (pop.hidden) return;
      pop.hidden = true;
      btn.setAttribute("aria-expanded", "false");
      if (focus) btn.focus();
    }
    /** @param {string | undefined} l */
    function showLevel(l) {
      btn.dataset.level = l;
      must(".lvl-name", btn).textContent = l ?? "";
      btn.setAttribute("aria-label", "The project's autonomy level: " + l);
    }
    function openLevel() {
      pop.innerHTML = chatView.levelMenuHTML(levels, btn.dataset.level);
      pop.hidden = false;
      btn.setAttribute("aria-expanded", "true");
      must("[aria-checked=true]", pop).focus();
    }
    btn.addEventListener("click", function () {
      if (pop.hidden) openLevel();
      else closeLevel(true);
    });
    pop.addEventListener("click", function (e) {
      // a click in the menu stays here: the pick closes the menu itself
      e.stopPropagation();
      var pick = targetOf(e)?.closest("[data-lvl]");
      if (!pick) return;
      var to = dataOf(pick, "lvl");
      closeLevel(true);
      if (to === levelWant) return;
      levelWant = to;
      showLevel(to);
      levelWrite = levelWrite
        .then(function () {
          return fetch(base.replace(/\/chat$/, "/autonomy"), {
            method: "POST",
            body: new URLSearchParams({ autonomy: to }).toString(),
            headers: {
              "Content-Type": "application/x-www-form-urlencoded",
              "X-CSRF-Token": csrf(),
            },
          });
        })
        .then(function (resp) {
          if (!resp.ok)
            return resp.text().then(function (why) {
              throw new Error(why);
            });
          levelKnown = to;
        })
        .catch(function (err) {
          // a later pick stands on its own write
          if (levelWant === to) {
            levelWant = levelKnown;
            showLevel(levelKnown);
          }
          failed(err);
        });
    });
    document.addEventListener("click", function (e) {
      if (!targetOf(e)?.closest(".lvlctl")) closeLevel(false);
    });
    document.addEventListener(
      "keydown",
      function (e) {
        if (e.key === "Escape" && !pop.hidden) {
          e.stopPropagation();
          closeLevel(true);
        }
      },
      true,
    );
  }
  // the intake switch in the chat's head (an approver's): a click flips
  // it — closed stops exactly the roadmap pull, open returns it, and
  // every ask and need still files — and the button and its setter line
  // answer in place
  const intakeBtn = document.getElementById("intake-btn");
  if (intakeBtn) {
    intakeBtn.addEventListener("click", function () {
      var to = intakeBtn.dataset.intake === "closed" ? "open" : "closed";
      fetch(base.replace(/\/chat$/, "/intake"), {
        method: "POST",
        body: new URLSearchParams({ intake: to }).toString(),
        headers: {
          "Content-Type": "application/x-www-form-urlencoded",
          "X-CSRF-Token": csrf(),
        },
      })
        .then(function (resp) {
          if (!resp.ok)
            return resp.text().then(function (why) {
              throw new Error(why);
            });
          intakeBtn.dataset.intake = to;
          intakeBtn.classList.toggle("closed", to === "closed");
          intakeBtn.setAttribute("aria-pressed", to === "closed" ? "true" : "false");
          var name = intakeBtn.querySelector(".intake-name");
          if (name) name.textContent = to;
          var bar = intakeBtn.parentElement,
            by = bar && bar.querySelector(".intake-by");
          if (!by) {
            by = document.createElement("span");
            by.className = "intake-by";
            intakeBtn.after(by);
          }
          by.textContent = "set by " + login + ", ";
          by.insertAdjacentHTML("beforeend", timeHTML(new Date(), "2006-01-02 15:04 MST"));
        })
        .catch(failed);
    });
  }
  // a drawer's "From your chat thread" opens that thread here
  document.addEventListener("click", function (e) {
    var b = targetOf(e)?.closest("[data-open-thread]");
    if (!b) return;
    var whose =
      b.dataset.threadOwner && b.dataset.threadOwner !== login ? b.dataset.threadOwner : "";
    var thread = Number(dataOf(b, "openThread"));
    if (thread !== open || whose !== openOwner) load(thread, whose);
  });
  // a drawer's "Talk about this card" opens the card's own thread, made
  // on its first open (the card door)
  document.addEventListener("click", function (e) {
    const b = targetOf(e)?.closest("[data-card-thread]");
    if (!(b instanceof HTMLButtonElement)) return;
    b.disabled = true;
    fetch("/cards/" + encodeURIComponent(dataOf(b, "cardThread")) + "/thread", {
      method: "POST",
      headers: { "X-CSRF-Token": csrf() },
    })
      .then(function (resp) {
        if (!resp.ok) throw new Error(String(resp.status));
        return resp.json();
      })
      .then(function (/** @type {{ conversation: number, owner?: string }} */ d) {
        b.disabled = false;
        load(Number(d.conversation), d.owner && d.owner !== login ? d.owner : "");
      })
      .catch(function () {
        b.disabled = false;
        failed();
      });
  });
  // openCard opens a card's drawer over the board and lights the card on
  // the board, so the eye finds it where the chat named it. The scroll to
  // the card can touch off a lane's Load more, whose board swap drops the
  // light, so every board swap lights it again inside its window
  /** @type {string | null} */
  var litCard = null;
  var litUntil = 0;
  /** @param {boolean} scroll */
  function lightBoard(scroll) {
    if (!litCard || Date.now() > litUntil) return;
    var lit = document.querySelectorAll('#board [data-card="' + CSS.escape(litCard) + '"]');
    for (let i = 0; i < lit.length; i++) {
      lit[i].classList.remove("lit");
      void lit[i].offsetWidth;
      lit[i].classList.add("lit");
      if (scroll)
        lit[i].scrollIntoView({ block: "nearest", inline: "nearest", behavior: "smooth" });
    }
  }
  /** @param {string} id */
  function openCard(id) {
    var face = document.querySelector('#board [data-card="' + CSS.escape(id) + '"][data-link]');
    location.hash = "#card=" + (face ? dataOf(face, "link") : encodeURIComponent(id));
    litCard = id;
    litUntil = Date.now() + 2600;
    lightBoard(true);
    setTimeout(function () {
      litCard = null;
      var lit = document.querySelectorAll("#board .lit");
      for (let i = 0; i < lit.length; i++) lit[i].classList.remove("lit");
    }, 2600);
  }
  document.addEventListener("htmx:afterSwap", function (e) {
    var t = targetOf(e);
    if (t && (t.id === "board" || t.closest("#board"))) lightBoard(false);
  });
  // #n in the model's text opens card n's drawer over the board
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var ref = t.closest("a.cardref");
    if (!ref) return;
    e.preventDefault();
    var issue = dataOf(ref, "issue");
    var refs = document.querySelectorAll("#board [data-card] .ref");
    for (let i = 0; i < refs.length; i++) {
      const card = refs[i].closest("[data-card]");
      if (card && refs[i].textContent?.trim() === "#" + issue) {
        openCard(dataOf(card, "card"));
        return;
      }
    }
    var flash = must("#flash");
    flash.textContent = "#" + issue + " is not on the board.";
    flash.hidden = false;
  });
  // a document link in the model's text opens the document view, the
  // same view event show_doc's open rides
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var a = t.closest("a.docref");
    if (!a) return;
    e.preventDefault();
    document.dispatchEvent(new CustomEvent("view", { detail: { doc: dataOf(a, "doc") } }));
  });
  // a factory row's body opens the card it is about; its buttons, links
  // and the fold keep their own acts
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    if (t.closest("a, button, input, select, textarea, label, summary, details, form, [data-fold]"))
      return;
    var row = t.closest(".msg.poke[data-card]");
    if (row) openCard(dataOf(row, "card"));
  });
  form.addEventListener("submit", function (e) {
    e.preventDefault();
    if (pal.list) command(pal.list[pal.sel].name);
    else send();
  });
  // the commands: "/" at the start of the box opens the palette, the
  // arrows choose, Enter runs, Escape closes; the chips run theirs
  function drawPalette() {
    pal.list = chatView.paletteOf(commands, input.value);
    if (pal.list && !pal.list.length) pal.list = null;
    palette.hidden = !pal.list;
    input.setAttribute("aria-expanded", String(!!pal.list));
    if (!pal.list) {
      input.removeAttribute("aria-activedescendant");
      return;
    }
    pal.sel = Math.min(pal.sel, pal.list.length - 1);
    palette.innerHTML = chatView.paletteHTML(pal.list, pal.sel);
    input.setAttribute("aria-activedescendant", "cmd-" + pal.list[pal.sel].name);
  }
  /** @param {string} name */
  function command(name) {
    clearInput();
    drawPalette();
    if (name === "new") {
      fresh.click();
      return;
    }
    input.value = "/" + name;
    send();
  }
  input.addEventListener("input", function () {
    pal.sel = 0;
    drawPalette();
  });
  form.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var b = t.closest("[data-cmd]");
    if (b) command(dataOf(b, "cmd"));
    if (t.closest("[data-new-thread]")) fresh.click();
  });
  input.addEventListener("keydown", function (e) {
    if (pal.list && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      e.preventDefault();
      pal.sel = (pal.sel + (e.key === "ArrowDown" ? 1 : pal.list.length - 1)) % pal.list.length;
      drawPalette();
    } else if (pal.list && e.key === "Escape") {
      e.stopPropagation();
      pal.list = null;
      palette.hidden = true;
      input.setAttribute("aria-expanded", "false");
    } else if (e.key === "Enter" && !e.shiftKey && !e.isComposing && pal.list) {
      e.preventDefault();
      command(pal.list[pal.sel].name);
    } else if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      send();
    } else if (e.key === "Escape") {
      e.stopPropagation();
      if (busy(openRef())) stopTurn();
      else input.blur();
    }
  });
  // Escape elsewhere in the chat panel stops the open thread's turn in
  // flight too; an image zoomed full size keeps the first claim on it
  panel.addEventListener("keydown", function (e) {
    if (e.key !== "Escape" || !busy(openRef()) || document.getElementById("img-zoom")) return;
    stopTurn();
  });
  // Ctrl+k reaches the threads: the first row, the inbox (C14)
  document.addEventListener("keydown", function (e) {
    if (!e.ctrlKey || e.metaKey || e.altKey || e.key !== "k") return;
    var row = rowsEl.querySelector("[data-thread]");
    if (!row) return;
    e.preventDefault();
    if (folded() && window.matchMedia("(max-width: 899px)").matches) fold(false);
    row.focus();
  });
  document.addEventListener("keydown", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var keys = document.getElementById("keys");
    if (
      e.key !== "/" ||
      e.ctrlKey ||
      e.metaKey ||
      e.altKey ||
      (keys && !keys.hidden) ||
      t.closest("input, textarea, select, [contenteditable]")
    )
      return;
    e.preventDefault();
    if (!inboxOpen) input.focus();
  });
  // the stop button in the log: a press ends the open thread's turn, so
  // it answers while the turn streams, ahead of the busy guard below
  log.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var b = t.closest("[data-stop]");
    if (b instanceof HTMLButtonElement && !b.disabled) stopTurn();
  });
  log.addEventListener("click", function (e) {
    var b = targetOf(e)?.closest("button");
    if (!b || busy(openRef())) return;
    if (b.hasAttribute("data-answer")) {
      let picked = closestOf(b, ".choices");
      pressAsk(dataOf(closestOf(b, ".msg"), "message"), dataOf(b, "answer"), picked);
      picked.remove();
    } else if (b.hasAttribute("data-skip")) {
      closestOf(b, ".proposal").remove();
    } else if (b.hasAttribute("data-doit")) {
      let card = closestOf(b, ".proposal");
      let foot = must(".pfoot", card);
      let edit = card.querySelector("form[data-pool]");
      let body = "",
        out = foot;
      if (edit instanceof HTMLFormElement) {
        // a pool proposal's press: the suggested amount as it stands, or
        // the one correction the row takes, the eur alone, as JSON. The
        // card keeps its buttons: a press the server refuses — a malformed
        // amount among them — leaves the proposal pending, the error line
        // beside it, and the member corrects and presses again. A blank or
        // malformed edit posts nothing at all — an empty body would
        // confirm the suggested amount the preview no longer shows
        let raw = inputOf(edit, "eur").value.trim(),
          eur = Number(raw);
        out = document.createElement("div");
        foot.after(out);
        if (raw === "" || !Number.isFinite(eur)) {
          add(
            out,
            '<p class="chat-error">Enter a valid EUR amount: nothing was sent, the proposal still stands.</p>',
          );
          return;
        }
        if (eur !== Number(edit.dataset.suggested)) {
          body = JSON.stringify({ correction: { eur: eur } });
        }
      } else {
        foot.textContent = "";
      }
      run(
        open,
        openOwner,
        base + "/proposals/" + encodeURIComponent(dataOf(card, "proposal")),
        body,
        out,
        expired(foot),
      );
    } else if (b.hasAttribute("data-undo")) {
      let holder = b.parentElement;
      if (!holder) return;
      let out = document.createElement("div");
      out.className = "undoing";
      holder.after(out);
      b.remove();
      run(
        open,
        openOwner,
        base + "/undo/" + encodeURIComponent(dataOf(b, "undo")),
        "",
        out,
        expired(out),
      );
    }
  });
  // a pool proposal's edited amount moves its ceiling preview at once,
  // before any confirmation asks the server for anything
  log.addEventListener("input", function (e) {
    var f = targetOf(e)?.closest("form[data-pool]");
    if (!(f instanceof HTMLFormElement)) return;
    var p = f.querySelector("[data-pool-preview]");
    if (p)
      p.textContent = chatView.poolPreview(
        {
          action: dataOf(f, "action"),
          from_eur: Number(f.dataset.from),
          eur: Number(f.dataset.suggested),
        },
        inputOf(f, "eur").value,
      );
  });
  // Fund and go on: the stopped chat's budget rises by the amount, and the
  // thread's own stopped turn goes on under it, streamed; the thread read
  // again settles the stop. Enter in a pool proposal's edit form carries
  // nothing: the edit stays for its Do it press, no native submission
  // navigates the page away
  log.addEventListener("submit", function (e) {
    var t = targetOf(e);
    if (!t) return;
    if (t.closest("form[data-pool]")) {
      e.preventDefault();
      return;
    }
    var f = t.closest("[data-fund]");
    if (!(f instanceof HTMLFormElement)) return;
    e.preventDefault();
    if (busy(openRef())) return;
    var n = open,
      owner = openOwner,
      eur = inputOf(f, "eur").value;
    f.remove();
    var into = add(log, chatView.agentHTML(new Date(), ""));
    run(
      n,
      owner,
      base + "/budget",
      new URLSearchParams({ eur: eur, conversation: String(n), owner: owner }).toString(),
      into,
    ).then(function () {
      if (n === open && owner === openOwner) return load(n, owner, true);
    });
  });
  // a settled row's or a wake row's fold line opens the row it stands for
  /** @param {Element} el */
  function toggleFold(el) {
    var on = closestOf(el, ".msg").classList.toggle("expanded");
    el.setAttribute("aria-expanded", String(on));
  }
  log.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var f = t.closest("[data-fold]");
    if (f) toggleFold(f);
  });
  log.addEventListener("keydown", function (e) {
    var t = targetOf(e);
    if (!t) return;
    if (e.key !== "Enter" && e.key !== " ") return;
    var f = t.closest("[data-fold]");
    if (f) {
      e.preventDefault();
      toggleFold(f);
    }
  });

  // load shows thread n, the current one for "": its head and its log,
  // read marks it seen; an archived thread is read-only, an inbox takes
  // presses and no words. keep holds the human's place: a refresh of the
  // thread they stand in moves the log only when they sit at its end;
  // opening lands on the newest rows
  var intro = log.innerHTML;
  /**
   * @param {number | ""} n
   * @param {string} [owner]
   * @param {boolean} [keep]
   */
  function load(n, owner, keep) {
    var url =
      base +
      (n === ""
        ? ""
        : "?conversation=" +
          encodeURIComponent(n) +
          (owner ? "&owner=" + encodeURIComponent(owner) : ""));
    return fetch(url, { headers: { Accept: "application/json" } })
      .then(function (resp) {
        if (!resp.ok) throw new Error("GET " + url + ": " + resp.status);
        return resp.json();
      })
      .then(function (/** @type {ChatAnswer} */ data) {
        open = data.conversation;
        openThread = data.thread || { number: open, title: "", state: "" };
        openOwner = threadOwner(openThread);
        readOnly = openThread.state === "archived";
        inboxOpen = !!openThread.inbox;
        // a stored image's src is its serving route, resolved here where the
        // panel's base lives; the optimistic ones carry their object URL
        data.messages.forEach(function (m) {
          (m.attachments || []).forEach(function (a) {
            a.url = a.url || base + "/attachments/" + a.id;
          });
        });
        var was = log.scrollTop,
          held = log.scrollHeight - log.scrollTop - log.clientHeight < 160;
        log.innerHTML =
          data.messages.length || (data.thread && data.thread.cleared)
            ? chatView.openQuestionHTML(data.open_question) +
              chatView.threadHTML(data.messages, login, data.proposals, data.thread, data.budget)
            : intro;
        // an archived thread's composer is one line with restore (C14);
        // another human's archived thread has no restore to offer; an
        // inbox's is its note with a way to a thread of the human's own
        form.classList.toggle("arch", readOnly);
        form.classList.toggle("inbox", inboxOpen);
        form.classList.toggle("theirs", !!openOwner);
        must(".arch-note", form).hidden = !readOnly;
        must(".inbox-note", form).hidden = !inboxOpen;
        if (openThread.working || busy(openRef()))
          add(log, chatView.agentHTML(new Date(), chatView.thinkingHTML));
        pending = readOnly ? null : chatView.pendingOf(data.messages);
        drawAnswer();
        drawHead();
        if (keep && !held) log.scrollTop = was;
        else scrollEnd(true);
        lock();
        return listThreads();
      })
      .catch(function () {
        add(log, '<p class="chat-error">The conversation could not be read; reload the page.</p>');
      });
  }
  // the answer row: the pending escalation's choices, once, between the
  // log and the box; a choice answers its card with no model turn, a
  // message below goes to the agent
  function drawAnswer() {
    answerRow.hidden = !pending;
    answerRow.innerHTML = pending ? chatView.answerHTML(pending, inboxOpen) : "";
  }
  function drawHead() {
    head.innerHTML = chatView.headHTML(openThread, login, new Date());
    head.className =
      "thead" +
      (openThread.inbox ? " inbox" : "") +
      (openThread.state === "archived" ? " arch" : "");
  }
  // listThreads reads the switcher's list and draws it, its fold's summary
  // and the tab title's count; the open thread, unread by a turn it did not
  // stream here, is read again
  function listThreads() {
    return fetch(base + "/conversations", { headers: { Accept: "application/json" } })
      .then(function (resp) {
        if (!resp.ok) throw new Error("GET " + base + "/conversations: " + resp.status);
        return resp.json();
      })
      .then(function (/** @type {ChatThread[]} */ list) {
        threads = list;
        var now = new Date();
        rowsEl.innerHTML = chatView.rowsHTML(list, open, openOwner, login, now);
        sum.innerHTML = chatView.sumHTML(list, login, folded());
        sum.hidden = false;
        var n = chatView.unreadOf(list, login);
        document.title = (n ? "(" + n + ") " : "") + baseTitle;
        var mine = list.filter(function (t) {
          return t.number === open && threadOwner(t) === openOwner;
        })[0];
        if (mine && mine.unread && !busy(openRef())) load(open, openOwner);
        else if (mine) {
          openThread = mine;
          drawHead();
        }
      })
      .catch(function () {});
  }
  // the fold: the table folds to its marks, on the phone to one summary row;
  // folded until the member unfolds it, kept per member in this browser
  function folded() {
    return panel.classList.contains("sw-collapsed");
  }
  /** @param {boolean} on */
  function fold(on) {
    panel.classList.toggle("sw-collapsed", on);
    try {
      localStorage.setItem(foldKey, on ? "1" : "0");
    } catch {}
    panel.querySelectorAll("[data-swtoggle]").forEach(function (b) {
      b.setAttribute("aria-expanded", String(!on));
      if (b.classList.contains("swtg")) {
        b.textContent = on ? "›" : "‹";
        b.setAttribute("aria-label", on ? "Unfold the threads" : "Fold the threads");
        b.title = on ? "Unfold the threads" : "Fold the threads";
      }
    });
    sum.innerHTML = chatView.sumHTML(threads, login, on);
  }
  try {
    fold(localStorage.getItem(foldKey) !== "0");
  } catch {}
  // postThread posts form to the chat's path, the open thread's number in it
  /**
   * @param {string} path
   * @param {Record<string, string>} form0
   */
  function postThread(path, form0) {
    return fetch(base + path, {
      method: "POST",
      body: new URLSearchParams(form0).toString(),
      headers: {
        "Content-Type": "application/x-www-form-urlencoded",
        "X-CSRF-Token": csrf(),
      },
    }).then(function (resp) {
      if (!resp.ok)
        return resp.text().then(function (why) {
          throw new Error(why);
        });
    });
  }
  /** @param {unknown} [err] */
  function failed(err) {
    var why = err instanceof Error ? err.message : err;
    add(
      log,
      '<p class="chat-error">' + chatView.esc(String(why || "the request failed").trim()) + "</p>",
    );
  }
  // the hard delete's warning: Delete the thread, or Keep it, Escape or a
  // click outside it; focus goes back to Delete…
  function closeDialog() {
    var d = document.getElementById("thread-dialog");
    if (d) d.remove();
    var b = head.querySelector("[data-delete]");
    if (b) b.focus();
  }
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var d = document.getElementById("thread-dialog");
    if (!d) return;
    var b = t.closest("[data-dlg]");
    if (b && b.dataset.dlg === "delete") {
      let n = open;
      d.remove();
      postThread("/delete", { conversation: String(n), owner: openOwner })
        .then(function () {
          return load("");
        })
        .catch(failed);
    } else if (b || t === d) closeDialog();
  });
  document.addEventListener(
    "keydown",
    function (e) {
      if (e.key === "Escape" && document.getElementById("thread-dialog")) {
        e.stopPropagation();
        closeDialog();
      }
    },
    true,
  );
  // a thumbnail's click opens its image full size over a dimmed page —
  // the serving route a plain link opens answers as a download — and a
  // click on the dim, the image, or Escape closes it. The link itself
  // stays, so opening in a new tab still works
  function closeZoom() {
    var z = document.getElementById("img-zoom");
    if (z) z.remove();
  }
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var a = t.closest("a.thumb");
    if (a instanceof HTMLAnchorElement && log.contains(a)) {
      let img = a.querySelector("img");
      e.preventDefault();
      e.stopPropagation();
      closeZoom();
      document.body.insertAdjacentHTML(
        "beforeend",
        chatView.zoomHTML(a.href, img instanceof HTMLImageElement ? img.alt : ""),
      );
      return;
    }
    var z = document.getElementById("img-zoom");
    if (z && z.contains(t)) closeZoom();
  });
  document.addEventListener(
    "keydown",
    function (e) {
      if (e.key === "Escape" && document.getElementById("img-zoom")) {
        e.stopPropagation();
        closeZoom();
      }
    },
    true,
  );
  form.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    if (!t.closest("[data-restore-open]")) return;
    var n = open;
    postThread("/archive", { conversation: String(n), restore: "1", owner: openOwner })
      .then(function () {
        return load(n, openOwner);
      })
      .catch(failed);
  });
  panel.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    const r0 = t.closest("[data-restore]");
    if (r0) {
      const restored = dataOf(r0, "restore");
      postThread("/archive", { conversation: restored, restore: "1" })
        .then(function () {
          return load(Number(restored));
        })
        .catch(failed);
      return;
    }
    var toggle = t.closest("[data-swtoggle]");
    if (toggle) {
      fold(!folded());
      toggle.focus();
      return;
    }
    var row = t.closest("[data-thread]");
    if (!row) return;
    var whose = row.dataset.owner && row.dataset.owner !== login ? row.dataset.owner : "";
    var thread = Number(dataOf(row, "thread"));
    if (thread !== open || whose !== openOwner) {
      load(thread, whose).then(function () {
        if (!readOnly && !inboxOpen) input.focus({ preventScroll: true });
      });
    }
  });
  /** @param {boolean} off */
  function disableAnswers(off) {
    for (const x of answerRow.querySelectorAll("button")) {
      if (x instanceof HTMLButtonElement) x.disabled = off;
    }
  }
  answerRow.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var b = t.closest("[data-answer]");
    if (!b || !pending || sending) return;
    if (pending.kind === "ask") {
      let ask = pending,
        pick = dataOf(b, "answer"),
        row = log.querySelector('.msg[data-message="' + ask.id + '"] .choices');
      if (row) row.remove();
      pending = null;
      drawAnswer();
      pressAsk(ask.id, pick, log.lastElementChild || answerRow);
      return;
    }
    var n = open,
      m = pending,
      choice = dataOf(b, "answer");
    var body = chatView.answerBody(m, choice, n, openOwner);
    sending = true;
    disableAnswers(true);
    // a canceled request lost no answer: send it again once, and only a
    // failure that stays names itself, with the buttons back
    /** @param {boolean} again */
    var send = function (again) {
      postThread("/answer", body)
        .then(function () {
          sending = false;
          return load(n, openOwner);
        })
        .catch(function (err) {
          if (!again && (err instanceof TypeError || err.name === "AbortError")) return send(true);
          sending = false;
          disableAnswers(false);
          failed(err);
        });
    };
    send(false);
  });
  head.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    if (t.closest("[data-clear]")) {
      postThread("/clear", { conversation: String(open), owner: openOwner })
        .then(function () {
          return load(open, openOwner);
        })
        .catch(failed);
      return;
    }
    if (t.closest("[data-archive]")) {
      postThread("/archive", { conversation: String(open), owner: openOwner })
        .then(function () {
          return load("");
        })
        .catch(failed);
      return;
    }
    if (t.closest("[data-delete]")) {
      document.body.insertAdjacentHTML("beforeend", chatView.deleteHTML(openThread));
      must("#thread-dialog [data-dlg=keep]").focus();
      return;
    }
    var b = t.closest("[data-rename]");
    if (!b) return;
    var field = document.createElement("input");
    field.type = "text";
    field.maxLength = 80;
    field.value = b.textContent ?? "";
    field.className = "rename-in";
    field.setAttribute("aria-label", "The thread's title");
    b.replaceWith(field);
    field.focus();
    field.select();
    var done = false;
    /** @param {boolean} save */
    function finish(save) {
      if (done) return;
      done = true;
      var title = field.value.trim();
      if (!save || !title || title === openThread.title) {
        drawHead();
        return;
      }
      fetch(base + "/rename", {
        method: "POST",
        body: new URLSearchParams({
          conversation: String(open),
          owner: openOwner,
          title: title,
        }).toString(),
        headers: {
          "Content-Type": "application/x-www-form-urlencoded",
          "X-CSRF-Token": csrf(),
        },
      }).then(function () {
        return listThreads();
      });
    }
    field.addEventListener("keydown", function (k) {
      if (k.key === "Enter") finish(true);
      else if (k.key === "Escape") {
        k.stopPropagation();
        finish(false);
      }
    });
    field.addEventListener("blur", function () {
      finish(true);
    });
  });
  fresh.addEventListener("click", function () {
    fetch(base + "/new", { method: "POST", headers: { "X-CSRF-Token": csrf() } })
      .then(function (resp) {
        if (!resp.ok) throw new Error("POST " + base + "/new: " + resp.status);
        return load("");
      })
      .then(function () {
        input.focus();
      })
      .catch(function () {
        add(log, '<p class="chat-error">A new thread could not be started; try again.</p>');
      });
  });
  // the list follows the factory: a turn ending elsewhere, a poke arriving,
  // and a settling event at once — the answer row and the badges follow
  // over the page's one stream (the settle concept)
  /** @type {Record<string, number>} */
  var settleEvents = {
    question_asked: 1,
    question_answered: 1,
    session_granted: 1,
    question_withdrawn: 1,
    merge_approved: 1,
    merge_denied: 1,
    plan_changes_requested: 1,
    card_closed: 1,
    task_ended: 1,
    approval_requested: 1,
  };
  // reread reads the open thread again, a hidden tab once it is back
  var behind = false;
  function reread() {
    behind = document.hidden;
    if (open && !behind && !busy(openRef()) && !readOnly) load(open, openOwner, true);
  }
  document.addEventListener("factoryevent", function (e) {
    if (!settleEvents[e.detail.kind]) return;
    listThreads();
    reread();
  });
  // a hidden tab still reads the list — the stream reaches it, the title's
  // count must too — and the tab coming back to the front reads it at
  // once, and the open thread a settling event passed while it was hidden
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) return;
    listThreads();
    if (behind) reread();
  });
  // a reopened stream replays no turn: the gap is read again
  document.addEventListener("streamopen", function () {
    listThreads();
    reread();
  });
  setInterval(listThreads, 10000);

  // #chat=<n> opens the viewer's thread n, where an open ask stands: the
  // board's need-you cell links it, and an ask's messenger link arrives on
  // it, which the page then takes off its address
  document.addEventListener("click", function (e) {
    var t = targetOf(e);
    if (!t) return;
    var a = t.closest('a[href^="#chat="]');
    if (!a) return;
    e.preventDefault();
    load(Number(attrOf(a, "href").slice(6)), "");
  });
  var arrived = /^#chat=(\d+)$/.exec(location.hash);
  if (arrived) history.replaceState(history.state, "", location.pathname + location.search);
  load(arrived ? Number(arrived[1]) : "");
})();
