# 0004. The structure rules are the architecture, and a plan that changes the architecture changes the rules

Date: 2026-12-19
Decided by: a human
Case: none

## Situation

The structure rules hold the architecture in a form that a program checks. A rule that no longer fits the code is worse than no rule: agents work around it, or it is switched off and forgotten.

## Decision

A planned change of the architecture is a plan that switches off the rules it breaks. The plan ends with the architect's audit, which sets the rules anew in architecture/layers.json: it changes, adds or removes rules so that they state the new architecture, and it writes the decision record. Each structure rule names the record that holds its reason, and the rule program refuses a rule file whose rule names no record. A card that breaks a rule its plan did not switch off is an accident, and the architect decides it.

## Rules

- `structure/decision-numbers`: the decision records have numbers from 0001 without a gap, and no number twice. Each rule names its record by number, so a number must lead to one record.
