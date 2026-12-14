package ladder_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A retry on a card a provider freeze holds presses the retry switch on the
// freeze card of the card's class, for the human or the project agent who
// asked and through the way they asked; the factory's own rung presses
// nothing, a card no freeze holds names why and presses nothing, and the
// switch's refusal comes back as the answer's with the case still open.
func TestARetryOnAFrozenCardPressesItsClassesFreezeCard(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		c := tree.Document.Classes[policy.ClassCoder]
		c.Provider = "zai"
		tree.Document.Classes[policy.ClassCoder] = c
		tree.Document.ProviderLimits = map[string]policy.ProviderLimit{"zai": {TZ: "Asia/Singapore"}}
	})
	w.repo()
	ctx := t.Context()
	var pressed []string
	var refusal error
	w.r.RetryFreeze = func(_ context.Context, cardID, by, via string) error {
		pressed = append(pressed, cardID+" by "+by+" via "+via)
		return refusal
	}
	frozen := func(id string) {
		w.task(id, "running")
		if err := w.pg.SetGate(ctx, id, factoryd.GateProvider, time.Now()); err != nil {
			t.Fatal(err)
		}
		line := `{"step":"provider_refused","time":"` + w.r.Clock().Add(-time.Hour).UTC().Format(time.RFC3339) + `","backoff_s":18000}` + "\n"
		if err := w.obj.Put(ctx, "sessions/"+id+"/timeline.jsonl", []byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	frozen("t-z")
	w.task("t-fz", "waiting-human", func(task *kernel.Task) {
		task.Kind, task.Source, task.IssueNumber = "human", factoryd.SourceFreezeCard, 8
		task.Objective = "Model calls of the coder class froze at the provider's limit\n\nClass: coder\n"
	})
	retry := func(task string, by string, rung int) error {
		_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: task, By: by, Via: factoryd.ViaConsole, Rung: rung, Res: factoryd.Resolution{Action: factoryd.ActRetry}})
		return err
	}

	if err := retry("t-z", "sebastian", 3); err != nil {
		t.Fatalf("the human's retry on the frozen card = %v", err)
	}
	if err := retry("t-fz", factoryd.ChatUser, 2); err != nil {
		t.Fatalf("the project agent's retry on the freeze card = %v", err)
	}
	if !slices.Equal(pressed, []string{"t-fz by sebastian via console", "t-fz by " + factoryd.ChatUser + " via console"}) {
		t.Fatalf("pressed %q, want the freeze card pressed for the human, then for the project agent", pressed)
	}
	var refused factoryd.ErrActRefused
	if err := retry("t-z", factoryd.FactoryDecider, 0); !errors.As(err, &refused) || len(pressed) != 2 {
		t.Fatalf("the factory's own retry = %v, pressed %q; want a refusal and no press", err, pressed)
	}
	refusal = factoryd.ErrNoFreeze("the freeze of #8 ended, the card is done")
	if err := retry("t-z", "sebastian", 3); !errors.As(err, &refused) || !strings.Contains(err.Error(), "the freeze of #8 ended") {
		t.Fatalf("a press the switch refuses = %v, want its refusal as the answer's", err)
	}
}
