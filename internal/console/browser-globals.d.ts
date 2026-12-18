// What the console's browser scripts share, for tsc: htmx, the events that htmx and the
// scripts themselves dispatch, and the names one script takes from another.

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

// an event whose target is known to be an element of type T
type Targeted<E extends Event, T extends EventTarget = HTMLElement> = E & { target: T };

// The markup the console renders holds no SVG that a script selects, so a selector names an
// HTMLElement, which dataset, hidden, focus and click need.
interface ParentNode {
  querySelector(selectors: string): HTMLElement | null;
  querySelectorAll(selectors: string): NodeListOf<HTMLElement>;
}
interface Element {
  closest(selectors: string): HTMLElement | null;
}

// the chat panel's form holds the token of the console's CSRF check
type ChatForm = HTMLFormElement & { elements: HTMLFormControlsCollection & { csrf: HTMLInputElement } };
// a pool proposal's form holds the amount to pay in
type PoolForm = HTMLFormElement & { elements: HTMLFormControlsCollection & { eur: HTMLInputElement } };

// the controls of the routines' period form
type PeriodControls = HTMLFormControlsCollection & { within?: Element; unit?: Element; routines: RadioNodeList };

// the Copy button keeps the timer that puts its label back
interface HTMLElement {
  copyBack?: ReturnType<typeof setTimeout>;
}
