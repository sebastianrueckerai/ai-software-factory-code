package projects_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func registerHookEvents(r *registerRig) []string {
	return slices.Sorted(slices.Values(r.forge.Repo(registerRepo).Hooks[0].Events))
}

// registerHookCalls are the requests that changed the repository's hooks.
func registerHookCalls(r *registerRig) []string {
	var out []string
	for _, c := range r.forge.Calls("DELETE", "POST") {
		if strings.Contains(c, "/repos/demo-app/demo-app/hooks") {
			out = append(out, strings.Fields(c)[0])
		}
	}
	return out
}

// A Forgejo 15 hook subscribes to project events; Forgejo 17's also to run
// events, and its hook is made again as a hook edit ignores them; a read
// error of the version leaves the subscription as it is, logged once.
func TestTheHookSubscribesToRunEventsOnlyOnForgejo17(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.forge.Version = "15.0.0+gitea-1.22.0"
	r.register(t)
	if want := slices.Sorted(slices.Values(factoryd.ProjectHookEvents)); !slices.Equal(registerHookEvents(r), want) {
		t.Fatalf("15 server: events %v, want %v", registerHookEvents(r), want)
	}

	r.forge.Version = "17.0.1+gitea-1.22.0"
	r.forge.Reset()
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	r.wantLines(t, "webhook: updated")
	want := slices.Sorted(slices.Values(slices.Concat(factoryd.ProjectHookEvents, factoryd.RunHookEvents)))
	if hooks := r.forge.Repo(registerRepo).Hooks; len(hooks) != 1 || !slices.Equal(registerHookEvents(r), want) || !slices.Equal(registerHookCalls(r), []string{"DELETE", "POST"}) {
		t.Fatalf("17 server: hooks %+v, calls %v; want one hook deleted and made again with %v", hooks, registerHookCalls(r), want)
	}

	r.forge.Reset()
	repo := r.forge.Repo(registerRepo)
	r.forge.Edit(func() { repo.Hooks[0].Events = slices.Clone(want) })
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	r.wantLines(t, "webhook: no change")
	if got := registerHookCalls(r); len(got) != 0 {
		t.Fatalf("17 server, subscribed, in Forgejo's own order: %v", got)
	}

	r.forge.Fail("GET /api/v1/version", 500, "no version today")
	r.forge.Edit(func() { repo.Hooks[0].Events = slices.Clone(factoryd.ProjectHookEvents) })
	r.forge.Reset()
	r.log.Reset()
	for range 2 {
		if err := r.reconcile(t); err != nil {
			t.Fatalf("%v\n%s", err, r.log)
		}
	}
	r.wantLines(t, "webhook: no change")
	if n := strings.Count(r.log.String(), "forgejo version"); n != 1 {
		t.Fatalf("version error logged %d times, want once:\n%s", n, r.log)
	}
	if got := registerHookCalls(r); len(got) != 0 {
		t.Fatalf("version error: hook calls %v, want the hook left on 15's list", got)
	}
}

// A hook whose secret differs is deleted and made again with the wanted
// events and the new secret, for Forgejo's hook edit ignores the secret; a
// hook that matches is left alone.
func TestAHookThatDiffersIsMadeAgain(t *testing.T) {
	r := newRegisterRig(t, "register", registerDemoFile(""))
	r.register(t)
	old := r.forge.Repo(registerRepo).Hooks[0]
	r.forge.Reset()
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	r.wantLines(t, "webhook: no change")
	if got := registerHookCalls(r); len(got) != 0 {
		t.Fatalf("matching hook: %v, want it untouched", got)
	}

	r.reg.WebhookSecret = "re-seeded"
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatal(err)
	}
	r.wantLines(t, "webhook: updated")
	hooks := r.forge.Repo(registerRepo).Hooks
	if !slices.Equal(registerHookCalls(r), []string{"DELETE", "POST"}) || len(hooks) != 1 || hooks[0].ID == old.ID ||
		!slices.Equal(slices.Sorted(slices.Values(hooks[0].Events)), slices.Sorted(slices.Values(old.Events))) || hooks[0].Config["url"] != r.reg.WebhookURL {
		t.Fatalf("new secret: calls %v, hooks %+v, was %+v; want hook %d deleted and made again", registerHookCalls(r), hooks, old, old.ID)
	}
	if r.row(t).HookSecretHash != kernel.HashToken("re-seeded") {
		t.Error("the new hook secret's hash was not stored")
	}
}
