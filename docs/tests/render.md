# The behaviours of the sorter that count

The sorter builds the cluster's objects from the infra repository before and after a change and
names what the change does to them. Its production files are `internal/render/`. The damage
column is the measure's: 1 what the factory does outside, 2 stored state, 3 no wake or no end,
4 a boundary, 5 replay, 6 what a human sees or must decide. A risky change that counts as
harmless is the costly failure here, so the list holds each harmless field with its nearest
risky neighbour.

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| Sort | each harmless field gives no fact, and its neighbour does: an amount that goes or is 0, copies to 0, copies of a program with a disk, a schedule that runs too seldom, a time limit, a label, an image, a command, a mount; a change of a comment gives none | 1 | sort_test.go |
| Sort | a harmless field of a base layer object is a fact, also after its file moved, and so is one of an object that a base layer release builds | 1 | sort_test.go |
| Sort | each type of fact has a change that gives it, with the object, the field and both values; the value of a Secret is never quoted | 1,4 | sort_test.go |
| Sort | a generated ConfigMap is one object whatever its content, and a changed file of it is a fact on that file | 1 | sort_test.go |
| Sort | a new alert is harmless, a changed and a removed one is not | 1 | sort_test.go |
| Sort | a changed file that no build reads is a fact | 1 | sort_test.go |
| Sort | a chart's objects follow its values, its version and its postRenderers; a value that changes no object is a fact; a value that the chart makes at random is none | 1 | chart_test.go |
| Sort | a tree, a chart or a Flux field that does not build is an error; a store that does not answer is an error of its own kind | 1 | chart_test.go, sort_test.go |
| Sort | a build asks no other machine for a file or a directory and reads no file outside the tree, and a chart comes from the store alone, as its digest names it | 4 | sort_test.go, chart_test.go |
| factoryd objects | the gate's child answers the facts, and a tree that does not build or that needs more memory than the child's bound is a refusal for the writer, never an answer without facts | 1 | cmd/factoryd/objects_test.go |
| Check | an entry that names no object and a program that a namespace may not run are refused | 1 | sort_test.go |
| the lists | each object that the base layer's files build is in the base list, and each tracked file has its class (with the infra repository beside) | 1 | infra_test.go |
| the lists | named commits of the infra repository get their class and their facts (with its history and the store) | 1 | recount_test.go |
