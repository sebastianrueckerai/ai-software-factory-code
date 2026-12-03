What to try when the sandbox lacks a program, and how to request it.

Work down this list and stop at the first step that solves it.

1. Check that the binary is really missing. Run `command -v` with its name, and read the tools your brief lists. Try the usual other names: `python3` for python, `fdfind` for fd, `chromium` for chrome.
2. Ask whether you need the binary at all. A library the project already uses, or the language's standard library, often does the same job inside the code: Go's `image` packages read a picture's size without `identify`. A test that calls a binary also fails on every machine that lacks it.
3. If the sandbox has Go or Node and the tool is a program of theirs, get it yourself with `go run`, `go install`, `npx` or `npm`.
4. Do not try `apt-get`, or a download with `curl` or `wget`. The sandbox reaches no package mirror and no download host.
5. Ask for anything else with request_tool. Name the Debian package that ships the binary. The two names often differ: `convert` is in imagemagick, `pdftotext` in poppler-utils, `ps` in procps, `ss` in iproute2, `rg` in ripgrep, `psql` in postgresql-client.

At step 5, ask at once. The card restarts on an image with the tool, so a workaround built first is thrown away.
