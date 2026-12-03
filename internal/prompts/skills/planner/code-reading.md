How to read only the part of a code file you need. Read before you read a code file whole, or to find who calls a function.

With outline: outline the file or its directory first. Each declaration comes with its line range, so read only the range you need, with offset and limit. uses on a path:line from the outline names the callers and what it calls.

Without outline, before a whole-file read:
- Size: wc -l <file>. Over 300 lines, do not read it whole.
- Declarations: grep -n with the language's start words (Go: ^func |^type ; TypeScript: function |class |interface |const ; Python: def |class ).
- Callers: grep -rn "Name(" over the source directories.
- Body: read with offset and limit at the line grep gave.
