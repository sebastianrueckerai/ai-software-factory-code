// What the console's browser scripts share, for tsc: htmx, the events that htmx and the
// scripts themselves dispatch, and the names one script takes from another.

interface HtmxRequestConfig {
  elt: HTMLElement;
  verb: string;
  triggeringEvent?: Event;
}

interface HtmxDetail {
  elt: HTMLElement;
  target: HTMLElement;
  xhr: XMLHttpRequest;
  verb: string;
  parameters: Record<string, string | string[]>;
  pathInfo: { finalRequestPath: string };
  requestConfig: HtmxRequestConfig;
  shouldSwap: boolean;
  successful: boolean;
}

interface FactoryEvent {
  kind: string;
  task_id?: string;
  actor?: string;
  at?: string;
  detail?: { path?: string; commit?: string };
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
