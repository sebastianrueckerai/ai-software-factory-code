The factory's lookup (`upstream-bump`) opened this card's pull request. It moved every pinned outside input to the newest release of its line and kept the places that name a pin in step: `upstream-images.txt`, `upstream-files.txt`, the three Dockerfiles, `go.mod` and `go.sum`, and the plugin's package files. A group of lines moves whole: every line of the group moves to one version that each line has, or no line moves. Its text lists what moved, the lines a rule holds, the groups that wait for a line, the newer lines its rules leave, and each line or group it could not move. Before the pull request the factory copied into the store every line the lookup adds, and then asked the store for each one. A group did not move when the store lacked one of its new lines after the copy. The pull request's text names that group and the copy's findings.

You work on this card only because a check of the pull request failed. Fix what the check names, in the smallest change:

- A test or a build that a new version breaks: adapt the code to the new version. Do not move a pin back to make a check pass.
- A finding of govulncheck with the new database: fix the code, or move the module it names with `go get <module>@<fixed version>`.
- A failure of `go test ./internal/reproducible` names two places that disagree on one pin: bring them in step.
- A line or a group that the lookup could not move stays as it was. Leave it, unless a check fails on it.
- Your sandbox reaches no registry and no release page, so you cannot look up a version, a digest or a sha256. When a fix needs one, say so in your summary and do not guess.

A line of `upstream-images.txt` may carry words after its kind, and a line of `upstream-files.txt` after its sha256. `patch` keeps the line in its minor. `hold` never moves the line, and a held line holds its whole group. `group <name>` puts the line in a group. Each line of a group stands at the same version, and each line of a group that does not carry `hold` carries the same rule. Change a word only when a check shows the rule is wrong for that line, and say why in your summary.

The infra repository's references move to the new lines after the merge, as their own work; that is not this card's.
