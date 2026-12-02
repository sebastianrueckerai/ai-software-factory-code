import { fmtName } from "./util"

// App holds the page state.
export class App {
  name = ""
  title(): string {
    if (!this.name) return "none"
    return fmtName(this.clean())
  }
  clean(): string { return this.name.trim() }
}

export const start = (a: App): string => a.title()
