// What the console's browser scripts share, for tsc: htmx, the events that htmx and the
// scripts themselves dispatch, and the names one script takes from another.

// htmx hands each event a detail; a handler reads only the fields that htmx lists for its event
// (htmx.org/events: beforeRequest, configRequest, beforeSwap, afterSwap, afterSettle, afterRequest,
// responseError, sendError, beforeOnLoad, onLoadError, oobBeforeSwap, load).
interface HtmxRequestConfig {
  elt: HTMLElement;
  verb: string;
  triggeringEvent?: Event;
  path?: string;
}

interface HtmxDetail {
  elt: HTMLElement;
  target: HTMLElement | null;
  xhr: XMLHttpRequest;
  verb: string;
  parameters: Record<string, string | string[]>;
  pathInfo: { finalRequestPath: string };
  requestConfig: HtmxRequestConfig;
  shouldSwap: boolean;
  successful: boolean;
}

// one row of the project's event stream, as feedRow (events.go) writes it
interface FactoryEvent {
  id: number;
  at: string;
  repository: string;
  task_id: string;
  issue_number: number;
  kind: string;
  actor: string;
  via: string;
  detail: {
    path?: string;
    commit?: string;
    text?: string;
    session?: string;
    kind?: string;
    now?: string;
    tokens?: number;
  };
}

// the words of a text that a screen shows as times (moment.go's screenTime)
interface TimedWords {
  words: string;
  at: string;
  layout: string;
}

// what the chat panel reads: GET /projects/{name}/chat answers a thread's rows (chatGetAnswer in
// chat.go, ChatMessage in messenger/chat.go) and its list of threads (ChatConversation)
interface ChatToolCall {
  id: string;
  name: string;
  arguments: string;
  result: string;
  trail?: string;
  proposal?: string;
}

interface ChatAttachment {
  id: number;
  name: string;
  file_name: string;
  content_type: string;
  bytes: number;
  url?: string;
}

interface ChatMessage {
  id: number;
  role: string;
  content: string;
  at: string;
  tool_calls?: ChatToolCall[];
  kind?: string;
  queued?: boolean;
  choices?: string[];
  decider?: string;
  task_id?: string;
  repeats?: number;
  birth_kind?: string;
  cut?: boolean;
  settled?: boolean;
  reason?: string;
  settled_at?: string;
  line?: string;
  short?: string;
  proposal?: string;
  thread?: number;
  thread_owner?: string;
  attachments?: ChatAttachment[];
  token?: string;
  times?: TimedWords[];
  reason_times?: TimedWords[];
}

// a row factoryd writes itself, or the summary row the panel makes of a thread's summary
type ChatRow = Partial<ChatMessage> & { content: string; at: string };

interface ChatThread {
  login?: string;
  number: number;
  title: string;
  state: string;
  inbox?: boolean;
  last_at?: string;
  messages?: number;
  unread?: number;
  working?: boolean;
  needs_you?: number;
  new_rows?: number;
  waits_you?: number;
  cleared?: number;
  unswept?: number;
  summary?: string;
  summary_upto?: number;
}

interface PoolPreview {
  action: string;
  eur: number;
  from_eur: number;
  to_eur: number;
  reason: string;
}

interface ChatBudget {
  budget_eur: number;
  spent_eur: number;
  suggest_eur: number;
  can_fund: boolean;
}

interface ChatProposalState {
  token: string;
  state: string;
  pool?: PoolPreview;
}

interface ChatAnswer {
  conversation: number;
  thread: ChatThread;
  messages: ChatMessage[];
  proposals?: ChatProposalState[];
  budget?: ChatBudget;
  open_question?: string;
}

interface ChatCommand {
  name: string;
  words: string;
  message?: string;
}

interface ChatLevel {
  name: string;
  words: string;
}

// a proposed write, as the stream's proposal event carries it
interface ChatProposal {
  id: string;
  tool: string;
  arguments: unknown;
  description: string;
  pool?: PoolPreview;
}

// a file riding a message: an image or a document, the object URL until the read carries the stored one
interface ChatFile {
  name: string;
  url?: string;
  fileName?: string;
  file_name?: string;
  bytes?: number;
}

// the data of the stream's events, by event name (chat.go)
interface ChatStreamData {
  joined: { id: number };
  heard: { ids: number[] };
  compacted: { messages: number };
  queued: { position: number };
  wait: { message: string };
  think: { text: string };
  text: { text: string };
  tool: { name: string; arguments: unknown; duration_ms: number; result: string; trail?: string };
  proposal: ChatProposal;
  applied: { tool: string; result: string; undo?: string };
  note: { text: string };
  view: ViewDetail;
  budget: { message: ChatMessage; budget?: ChatBudget | null };
  stopped: { message: ChatMessage };
  error: { message: string };
  done: Record<string, never>;
  ping: null;
}

type ChatStreamEvent = {
  [K in keyof ChatStreamData]: { event: K; data: ChatStreamData[K] };
}[keyof ChatStreamData];

// a document as GET /projects/{name}/docs/{path} answers it (docAnswer, docs_read.go)
interface DocAnswer {
  path: string;
  title: string;
  html: string;
  sha256: string;
  commit: string;
  at: string;
  forgejo: string;
}

// the version of a document the viewer holds: its last read or landed save
interface DocVersion {
  text: string | null;
  html: string | null;
  sha256: string;
  commit: string;
  at: string;
  forgejo?: string;
  title?: string;
}

// a save's landed answer (docs_write.go)
interface DocSaved {
  sha256: string;
  commit: string;
  at: string;
  merged?: string;
  text?: string;
}

// a refused save's answer (docs_write.go)
interface DocRefused {
  reason?: string;
  current?: string;
  who?: string;
  at?: string;
  lines?: [number, number][];
}

// the stream's counters event: the status line's HTML and the columns' counts
interface CountersMessage {
  status: string;
  counts: string[];
}

// what a view change names: the theme, the board's query, a card and its tab, a document
interface ViewDetail {
  theme?: string;
  query?: string;
  card?: string;
  tab?: string;
  doc?: string;
  heading?: string;
}

declare const htmx: {
  ajax(verb: string, path: string, context: { source?: string; target: string; swap: string }): Promise<void>;
  swap(target: Element, content: string, spec: { swapStyle: string }): void;
};

type HtmxEvent = CustomEvent<HtmxDetail>;

interface DocumentEventMap {
  "htmx:beforeRequest": HtmxEvent;
  "htmx:configRequest": HtmxEvent;
  "htmx:responseError": HtmxEvent;
  "htmx:sendError": HtmxEvent;
  "htmx:beforeSwap": HtmxEvent;
  "htmx:afterSwap": HtmxEvent;
  "htmx:afterRequest": HtmxEvent;
  "htmx:onLoadError": HtmxEvent;
  "htmx:beforeOnLoad": HtmxEvent;
  "htmx:afterSettle": HtmxEvent;
  "htmx:oobBeforeSwap": HtmxEvent;
  "htmx:load": HtmxEvent;
  view: CustomEvent<ViewDetail>;
  factoryevent: CustomEvent<FactoryEvent>;
  docwritten: CustomEvent<FactoryEvent>;
  drawerclosed: Event;
  streamopen: Event;
}

interface HTMLElementEventMap {
  "htmx:beforeSwap": HtmxEvent;
}

type Field = HTMLInputElement | HTMLSelectElement | HTMLTextAreaElement;

// A selector in the scripts names an HTMLElement, which dataset, hidden, focus and click need.
// That holds for every call site: the only SVG in the console's markup are the two theme icons
// (layout.html), the icon of the chat's Full button (chat.html) and the metrics sparkline
// (metrics.go), none with an id, a data attribute or a class that a script names, and no script
// selects by an element name that SVG shares (a, title, style, script, image, text) or by the
// name of an SVG element (svg, path, circle, g). closest only returns an ancestor that the
// selector matches, so a click on an icon still finds the HTML button around it.
interface ParentNode {
  querySelector(selectors: string): HTMLElement | null;
  querySelectorAll(selectors: string): NodeListOf<HTMLElement>;
}
interface Element {
  closest(selectors: string): HTMLElement | null;
}

// the Copy button keeps the timer that puts its label back
interface HTMLElement {
  copyBack?: ReturnType<typeof setTimeout>;
}
