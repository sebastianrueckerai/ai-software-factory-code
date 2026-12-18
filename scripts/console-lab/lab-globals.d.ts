// What the lab scripts run in the browser beside the console's own scripts
// (internal/console/browser-globals.d.ts), for tsc.

// the marks that a check leaves on the page to prove that a swap kept it
interface Window {
  labPage?: boolean;
  labBox?: HTMLElement | null;
  labRead?: string;
  labStay?: boolean;
}

declare const chatView: {
  userHTML(login: string, text: string, at: Date, queued: boolean, images: unknown[], docs: unknown[], token?: string): string;
};

// Playwright's own types are not in the sandbox image, which holds no Playwright: the lab
// runs where Playwright and a browser are installed, so the scripts see it untyped.
declare module "playwright" {
  export const chromium: any;
}
