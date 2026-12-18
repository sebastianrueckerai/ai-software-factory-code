// What the lab scripts run in the browser beside the console's own scripts
// (internal/console/browser-globals.d.ts), for tsc.

// the marks that a check leaves on the page to prove that a swap kept it
interface Window {
  labPage?: boolean;
  labBox?: HTMLElement | null;
  labRead?: string;
  labStay?: boolean;
}

// labEl takes an element of the page (or of root) that the page must hold, and fails with the selector named
// where it is missing or of another type. check.js installs it in every context it opens
// (labHelpers), so every page that its evaluate callbacks run in has it.
declare function labPng(width: number, height: number, color?: string): Promise<Blob>;
declare function labEl(selector: string): HTMLElement;
declare function labEl<T extends HTMLElement>(selector: string, type: { new (): T }, root?: ParentNode): T;

declare const chatView: {
  userHTML(login: string, text: string, at: Date, queued: boolean, images: unknown[], docs: unknown[], token?: string): string;
};

// Playwright's own types are not in the sandbox image, which holds no Playwright: the lab
// runs where Playwright and a browser are installed. This declares the part of its interface
// that the lab scripts use, as Playwright documents it.
declare module "playwright" {
  type Selector = string;
  type Url = string | RegExp | ((url: URL) => boolean);

  export interface Cookie {
    name: string;
    value: string;
    domain: string;
    path: string;
    secure?: boolean;
    httpOnly?: boolean;
    sameSite?: "Strict" | "Lax" | "None";
  }

  export interface Request {
    url(): string;
    method(): string;
    postData(): string | null;
    headers(): Record<string, string>;
    failure(): { errorText: string } | null;
  }

  export interface Response {
    url(): string;
    status(): number;
    text(): Promise<string>;
    headers(): Record<string, string>;
    request(): Request;
  }

  export interface Route {
    request(): Request;
    continue(): Promise<void>;
    fulfill(response: { status?: number; contentType?: string; headers?: Record<string, string>; body?: string }): Promise<void>;
    abort(): Promise<void>;
  }

  export interface Dialog {
    message(): string;
    accept(): Promise<void>;
    dismiss(): Promise<void>;
  }

  export interface ConsoleMessage {
    type(): string;
    text(): string;
  }

  export interface PageEvents {
    pageerror: Error;
    console: ConsoleMessage;
    request: Request;
    requestfinished: Request;
    requestfailed: Request;
    response: Response;
    dialog: Dialog;
  }

  export interface LocatorOptions {
    has?: Locator;
    hasText?: string | RegExp;
  }

  export interface Locator {
    locator(selector: Selector, options?: LocatorOptions): Locator;
    filter(options: LocatorOptions): Locator;
    scrollIntoViewIfNeeded(): Promise<void>;
    first(): Locator;
    last(): Locator;
    nth(index: number): Locator;
    count(): Promise<number>;
    click(options?: { timeout?: number; force?: boolean; position?: { x: number; y: number } }): Promise<void>;
    hover(options?: { timeout?: number }): Promise<void>;
    dblclick(): Promise<void>;
    fill(value: string, options?: { timeout?: number }): Promise<void>;
    press(key: string): Promise<void>;
    focus(): Promise<void>;
    blur(): Promise<void>;
    check(): Promise<void>;
    selectOption(value: string): Promise<string[]>;
    isVisible(): Promise<boolean>;
    isHidden(): Promise<boolean>;
    isChecked(): Promise<boolean>;
    isDisabled(): Promise<boolean>;
    isEnabled(): Promise<boolean>;
    innerText(): Promise<string>;
    textContent(): Promise<string | null>;
    inputValue(): Promise<string>;
    getAttribute(name: string): Promise<string | null>;
    boundingBox(): Promise<{ x: number; y: number; width: number; height: number } | null>;
    screenshot(options?: { path?: string }): Promise<Buffer>;
    waitFor(options?: { state?: "attached" | "detached" | "visible" | "hidden"; timeout?: number }): Promise<void>;
    allInnerTexts(): Promise<string[]>;
    getByRole(role: string, options?: { name?: string | RegExp; exact?: boolean }): Locator;
    evaluate<R, A = void, E extends HTMLElement | SVGElement = HTMLElement | SVGElement>(fn: (element: E, arg: A) => R, arg?: A): Promise<Awaited<R>>;
    evaluateAll<R, A = void, E extends HTMLElement | SVGElement = HTMLElement | SVGElement>(fn: (elements: E[], arg: A) => R, arg?: A): Promise<Awaited<R>>;
  }

  export interface JSHandle<R> {
    jsonValue(): Promise<R>;
  }

  export interface Keyboard {
    press(key: string): Promise<void>;
    type(text: string, options?: { delay?: number }): Promise<void>;
    down(key: string): Promise<void>;
    up(key: string): Promise<void>;
  }

  export interface Mouse {
    move(x: number, y: number, options?: { steps?: number }): Promise<void>;
    click(x: number, y: number): Promise<void>;
    down(): Promise<void>;
    up(): Promise<void>;
  }

  export interface Page {
    on<K extends keyof PageEvents>(event: K, listener: (payload: PageEvents[K]) => void): Page;
    once<K extends keyof PageEvents>(event: K, listener: (payload: PageEvents[K]) => void): Page;
    request: { get(url: string, options?: { headers?: Record<string, string> }): Promise<Response> };
    keyboard: Keyboard;
    mouse: Mouse;
    goto(url: string, options?: { waitUntil?: "load" | "domcontentloaded" | "networkidle" | "commit"; timeout?: number }): Promise<Response | null>;
    reload(options?: { waitUntil?: "load" | "domcontentloaded" | "networkidle" | "commit" }): Promise<Response | null>;
    goBack(options?: { waitUntil?: "load" | "domcontentloaded" | "networkidle" | "commit" }): Promise<Response | null>;
    goForward(options?: { waitUntil?: "load" | "domcontentloaded" | "networkidle" | "commit" }): Promise<Response | null>;
    url(): string;
    title(): Promise<string>;
    close(): Promise<void>;
    locator(selector: Selector, options?: LocatorOptions): Locator;
    getByRole(role: string, options?: { name?: string | RegExp; exact?: boolean }): Locator;
    hover(selector: Selector): Promise<void>;
    click(selector: Selector): Promise<void>;
    fill(selector: Selector, value: string): Promise<void>;
    setViewportSize(size: { width: number; height: number }): Promise<void>;
    waitForTimeout(ms: number): Promise<void>;
    waitForSelector(selector: Selector, options?: { timeout?: number; state?: "attached" | "detached" | "visible" | "hidden" }): Promise<Locator | null>;
    waitForLoadState(state?: "load" | "domcontentloaded" | "networkidle"): Promise<void>;
    waitForNavigation(): Promise<Response | null>;
    waitForURL(url: Url, options?: { timeout?: number }): Promise<void>;
    waitForFunction<R, A = void>(fn: (arg: A) => R, arg?: A, options?: { timeout?: number; polling?: number | "raf" }): Promise<JSHandle<Awaited<R>>>;
    evaluate<R, A = void>(fn: (arg: A) => R, arg?: A): Promise<Awaited<R>>;
    screenshot(options?: { path?: string; fullPage?: boolean; clip?: { x: number; y: number; width: number; height: number } }): Promise<Buffer>;
    route(url: Url, handler: (route: Route) => unknown): Promise<void>;
    unroute(url: Url, handler?: (route: Route) => unknown): Promise<void>;
    addInitScript<A = void>(script: (arg: A) => void, arg?: A): Promise<void>;
  }

  export interface BrowserContextOptions {
    viewport?: { width: number; height: number };
    deviceScaleFactor?: number;
    timezoneId?: string;
    locale?: string;
    colorScheme?: "light" | "dark";
    permissions?: string[];
    javaScriptEnabled?: boolean;
  }

  export interface BrowserContext {
    newPage(): Promise<Page>;
    addCookies(cookies: Cookie[]): Promise<void>;
    addInitScript<A = void>(script: (arg: A) => void, arg?: A): Promise<void>;
    grantPermissions(permissions: string[], options?: { origin?: string }): Promise<void>;
    close(): Promise<void>;
  }

  export interface Browser {
    newContext(options?: BrowserContextOptions): Promise<BrowserContext>;
    newPage(options?: BrowserContextOptions): Promise<Page>;
    close(): Promise<void>;
  }

  export const chromium: {
    launch(options?: { ignoreDefaultArgs?: string[] }): Promise<Browser>;
  };
}
