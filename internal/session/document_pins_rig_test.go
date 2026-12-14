package session_test

import "github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"

// editPolicy and projectCompanions let one test give the rig's pinned policy a
// document repository and its project companions; the test restores both.
var (
	editPolicy        func(*policy.Tree)
	projectCompanions []policy.Companion
)
