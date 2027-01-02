# The behaviours of the sorter that count

The sorter builds the cluster's objects from the infra repository before and after a change and
names what the change does to them. Its production files are `internal/render/`. The damage
column is the measure's: 1 what the factory does outside, 2 stored state, 3 no wake or no end,
4 a boundary, 5 replay, 6 what a human sees or must decide. A risky change that counts as
harmless is the costly failure here, so the list holds each harmless field with its nearest
risky neighbour.

| Entry point | Behaviour | Damage | Test |
|---|---|---|---|
| Sort | each harmless field gives no fact, and its neighbour does: an amount below the old one, above 4 times the old one, that goes or is 0, a time below the old one or above 60 seconds, a number of copies, a schedule, a stop time, a time limit, a label, an image, a command, a mount; a change of a comment gives none | 1 | sort_test.go |
| Sort | a harmless field of a base layer object is a fact, also after its file moved, and so is one of an object that a base layer release builds | 1 | sort_test.go |
| Sort | each type of fact has a change that gives it, with the object, the field and both values; the value of a Secret is never quoted | 1,4 | sort_test.go |
| Sort | a generated ConfigMap is one object whatever its content, and a changed file of it is a fact on that file | 1 | sort_test.go |
| Sort | a new, a changed and a removed alert is a fact | 1 | sort_test.go |
| Sort | an object that another Flux part applies from now on is a fact, and a fact of lost data when it holds some | 2 | sort_test.go |
| Sort | a variable and an argument of a program that is a human's give class policy | 4 | sort_test.go |
| Sort | more than 200 facts come as 200, those on a human's object and on the base layer first, and the last counts the rest | 6 | sort_test.go |
| Sort | a changed file that no build reads is a fact | 1 | sort_test.go |
| Sort | a chart's objects follow its values, its version and its postRenderers; a value or a patch whose two values stand in no changed object is a fact; a value that the chart makes at random is none, and so is a changed checksum annotation beside another difference of the release, but not alone | 1 | chart_test.go |
| Sort | a tree, a chart or a Flux field that does not build is an error; a store that does not answer is an error of its own kind | 1 | chart_test.go, sort_test.go |
| Sort | a build asks no other machine for a file or a directory and reads no file outside the tree, also not for the schema of a chart's values, and a chart comes from the store alone, as its digest names it | 4 | sort_test.go, chart_test.go |
| factoryd objects | the gate's child answers the facts, and a tree that does not build or that needs more memory or time than the child's bound is a refusal for the writer that names the cause and no warning of a library, never an answer without facts | 1 | child/child_test.go |
| Check | an entry that names no object, a program that a namespace may not run, a manifest that no build reads, an object of a base layer's file that is not in the base list, and a glob of such files that names none are refused | 1 | sort_test.go |
| the lists | named commits of the infra repository get their class and their facts (with its history and the store) | 1 | recount_test.go |
