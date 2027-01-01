package main

import (
	"context"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
)

// The console's Config literal in main.go must wire every function field it
// declares, or its routes panic on a nil func at the first click (drill 2 of
// round 2: RetryPlanCard, a panic at lanes.go's retryCard).
var fieldRe = regexp.MustCompile(`^\t([A-Z][A-Za-z0-9]*)\s+func`)

func TestConsoleConfigWiresEveryFunctionField(t *testing.T) {
	mainGo, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	consoleGo, err := os.ReadFile("../../internal/console/console.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(consoleGo), "\n") {
		m := fieldRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if !strings.Contains(string(mainGo), m[1]+":") {
			t.Errorf("console.Config declares %s but main.go's literal wires no %s:", m[1], m[1])
		}
	}
}

// The chain poller as main builds it, over the real store and the work-bounded workflows,
// runs a tick on an empty fixture, so the compiler pins that every capability its
// post-merge path needs is a method of its types. Requires FACTORYD_TEST_DATABASE_URL.
func TestWiringBuildsThePollerAsMainDoes(t *testing.T) {
	ctx := context.Background()
	store := factorydtest.Store(t, "factoryd_wiring")
	end := func(context.Context, string, int64) error { // no card to end
		t.Fatal("the tick ended a card on an empty fixture")
		return nil
	}
	p := newChainPoller(&forge.Forgejo{}, store, func() policy.Version { return policy.Version{} }, factoryd.BoundedWorkflows{},
		nil, kernel.Repo{}, end, &roll.MainFix{Store: store})
	if err := p.Tick(ctx); err != nil {
		t.Fatalf("tick: %v", err)
	}
}

// The CI spawner hands what its runner pods wait on to the alert intake
// before it runs, and the store accounts what their sweeps left: without it,
// runner pods that never start and accounts that stay reach no human.
func TestMainWiresTheRunnerStartAlerts(t *testing.T) {
	mainGo, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	raise := regexp.MustCompile(`ciSpawner\.RaiseStarts\(alertIntake\.RunnerPass\)`).FindIndex(mainGo)
	accounts := regexp.MustCompile(`storeAccounts\.Raise = alertIntake\.AccountPass`).FindIndex(mainGo)
	run := regexp.MustCompile(`ciSpawner\.Run\(`).FindIndex(mainGo)
	if raise == nil || run == nil || raise[0] > run[0] {
		t.Errorf("main.go does not hand the runner pods' starts to alertIntake.RunnerPass before ciSpawner.Run")
	}
	if accounts == nil || run == nil || accounts[0] > run[0] {
		t.Errorf("main.go does not hand the store accounts' sweeps to alertIntake.AccountPass before ciSpawner.Run")
	}
}

// The alert intake in main.go gets the in-cluster client as its Jobs, claims and Flux
// reader and runs the close of gone events every minute. Without them an event's card
// never closes when its reason is gone.
func TestMainWiresTheCloseOfGoneEvents(t *testing.T) {
	mainGo, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for name, re := range map[string]string{
		"the Jobs reader":   `(?s)&intake\.AlertIntake\{.*?\bJobs:\s+kubeClient\b.*?\}\n`,
		"the claims reader": `(?s)&intake\.AlertIntake\{.*?\bClaims:\s+kubeClient\b.*?\}\n`,
		"the Flux reader":   `(?s)&intake\.AlertIntake\{.*?\bFlux:\s+kubeClient\b.*?\}\n`,
		"the pass":          `passes\.Run\(ctx, "event_alerts", time\.Minute, [^,]+, alertIntake\.CloseGoneEvents\)`,
	} {
		if !regexp.MustCompile(re).Match(mainGo) {
			t.Errorf("main.go does not wire %s of the close of gone events", name)
		}
	}
}

// The pass that turns repeated alerts into work runs every minute: without it a
// rule that fires each day files a card each day and nobody looks for its cause.
func TestMainWiresTheAlertRepetitionPass(t *testing.T) {
	mainGo, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?s)passes\.Run\(ctx, "alert_repetition", time\.Minute, [^,]+, func\(ctx context\.Context\) error \{\s+return alertIntake\.RepetitionPass\(`).Match(mainGo) {
		t.Error("main.go does not run alertIntake.RepetitionPass every minute")
	}
	if !regexp.MustCompile(`passes\.Run\(ctx, "alert_clears", time\.Minute, [^,]+, alertIntake\.ClearPass\)`).Match(mainGo) {
		t.Error("main.go does not run alertIntake.ClearPass every minute: a card whose clear came while Forgejo did not answer stays open")
	}
}

// main.go hands the registrar the store for the cards it files outside any
// card's workflow (Tasks), as it does for the template pass (Cards).
// Without it a Sync from GitHub opens its pull request and files no card.
func TestMainWiresTheRegistrarsTasks(t *testing.T) {
	mainGo, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`\bregistrar\.Tasks\s*=`).Match(mainGo) {
		t.Errorf("main.go does not wire registrar.Tasks, so a Sync from GitHub files no card")
	}
}

// main.go hands the placer the two sides of the one line, the cards and
// the CI jobs that wait for room, hands the bounded workflows the placer,
// and has a runner pod that ended wake the cards that wait for room.
// Without them the line holds one kind alone, an admission promises no
// room, and a card freed room waits for the next heal pass.
func TestMainWiresTheLineOfCardsAndJobs(t *testing.T) {
	mainGo, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for name, re := range map[string]string{
		"the cards that wait for room": `(?s)&factoryd\.Placer\{[^}]*\bCards:\s+store\.RoomWaiters\b`,
		"the jobs that wait for room":  `(?s)&factoryd\.Placer\{[^}]*\bJobs:\s+ciQueue\.RoomWaits\b`,
		"the placer of the admissions": `\bworkflows\.Placer\s*=\s*placer\b`,
		"the pull of a runner's end":   `(?s)chain\.CIConfig\{.*?\bFreed:\s+func\(ctx context\.Context\) \{ factoryd\.PullRoom\(ctx, store, workflows, store\.RoomWaiters\) \}`,
	} {
		if !regexp.MustCompile(re).Match(mainGo) {
			t.Errorf("main.go does not wire %s", name)
		}
	}
}
