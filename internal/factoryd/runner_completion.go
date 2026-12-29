package factoryd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// Completion is the task completion path: flip the task to closing (the
// gateway refuses model spend for anything but "running"), revoke the
// repo-scoped Forgejo token, block the task's LiteLLM virtual keys, and only
// then mark the task done. Tokens are found by name (task-<id>), so a
// completion retry after a crash — or the boot sweep — revokes exactly what
// the mint created even though the mint's ID is gone. Any failure leaves the
// task in closing: spend is already impossible, so a retry can finish the
// cleanup (Stage 4 gate item).
type Completion struct {
	Store   completionStore
	Forgejo *forge.Forgejo
	LiteLLM *LiteLLMAdmin
	// Metrics counts the completed task's outcome; nil counts none.
	Metrics *telemetry.Metrics
}

// completionStore is the store the completion path writes: the engine's,
// and the workflow part's keeping of deleted keys' spend.
type completionStore interface {
	Store
	RetireKeySpend(ctx context.Context, spend map[string]float64, del func() error) error
}

// Complete ends task taskID in state, the end its run decided being
// final for reason; the move to closing stores that end, so a run
// restarted at closing finishes with it. A merged card spends nothing
// already, its credentials gone at the merge: the re-check runs while it
// stays merged and one move ends it, so a failure leaves it merged for
// the next end to retry, never closing. A card that ends closed stores why
// (EndClosed).
func (c *Completion) Complete(ctx context.Context, taskID, state, final, reason string) error {
	t, _, err := c.Store.Task(ctx, taskID)
	if err != nil {
		return err
	}
	from := "merged"
	if t.Status != "merged" {
		from = "closing"
		if err := c.Store.CloseTask(ctx, taskID, closable, final, reason); err != nil {
			return err
		}
	}
	if err := c.reconcile(ctx, taskID); err != nil {
		return err
	}
	if state == "closed" {
		bot := ""
		if c.Forgejo != nil {
			bot = c.Forgejo.BotUser
		}
		err = EndClosed(ctx, c.Store, c.Forgejo, taskID, []string{from}, reason, "", bot)
	} else {
		err = c.Store.TransitionTask(ctx, taskID, []string{from}, state)
	}
	if err != nil {
		return err
	}
	c.finished(ctx, taskID, state)
	return nil
}

// finished counts a completed task's outcome — merged is none: the card
// counts at its done — and swaps its linked Forgejo issue onto exactly
// one state/* label, via the shared MirrorTaskState helper. Failures are
// logged, never returned: Complete's own result must never depend on
// Forgejo being reachable.
func (c *Completion) finished(ctx context.Context, taskID, state string) {
	t, ok, err := c.Store.Task(ctx, taskID)
	if err != nil {
		log.Printf("task %s: finished %s: %v", taskID, state, err)
		return
	}
	if !ok {
		return
	}
	if kernel.Final(state) {
		CountOutcome(ctx, c.Metrics, c.Store, t, state)
	}
	forge.MirrorTaskState(ctx, c.Forgejo, t, state)
}

// SettleSpend raises each task finished within SpendSettleWindow to at
// least the spend LiteLLM reports for its keys, so a call whose cost the
// gateway could not book (an abandoned stream) still counts; a task past
// the window is set to LiteLLM's figure once, down as well as up, since a
// call the gate cut was booked at its hold, and its blocked keys are
// retired (retire). It reads each task's keys alone and
// returns how many tasks' spend it changed.
func (c *Completion) SettleSpend(ctx context.Context) (int, error) {
	ids, err := c.Store.RecentlyFinishedTasks(ctx, SpendSettleWindow)
	if err != nil {
		return 0, err
	}
	final, err := c.Store.UnsettledTasks(ctx, SpendSettleWindow)
	if err != nil {
		return 0, err
	}
	changed, errs := 0, []error{}
	for _, id := range ids {
		spend, err := c.LiteLLM.TaskSpend(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", id, err))
			continue
		}
		if ok, err := c.Store.SettleSpend(ctx, id, spend); err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", id, err))
		} else if ok {
			changed++
		}
	}
	for _, id := range final {
		keys, err := c.LiteLLM.taskKeys(ctx, id)
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: final: %w", id, err))
			continue
		}
		ok, err := c.Store.SettleSpendFinal(ctx, id, spendOf(keys))
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: final: %w", id, err))
			continue
		}
		if ok {
			changed++
		}
		if err := c.retire(ctx, slices.DeleteFunc(keys, func(k liteKey) bool { return !k.Blocked })); err != nil {
			errs = append(errs, fmt.Errorf("task %s: delete its blocked keys: %w", id, err))
		}
	}
	return changed, errors.Join(errs...)
}

// NameKeys walks LiteLLM's keys once for the keys with a task and no alias,
// which a gateway of the release before minted: one of a task not yet
// settled gets the alias the gateway mints with, so its spend counts at
// settlement; a blocked one of a settled task, or of a task the store does
// not hold, is retired. The last walk, once no such gateway mints any
// more, leaves every key with its alias (AliasesOnly). It returns how many
// keys it named and deleted.
func (c *Completion) NameKeys(ctx context.Context, last bool) (named, deleted int, err error) {
	byTask := map[string][]liteKey{}
	if err := c.LiteLLM.walkKeys(ctx, url.Values{}, func(k liteKey) {
		if id, _ := k.Metadata["task_id"].(string); id != "" && k.Alias == "" {
			byTask[id] = append(byTask[id], k)
		}
	}); err != nil {
		return 0, 0, err
	}
	defer func() {
		if last && err == nil {
			c.LiteLLM.AliasesOnly.Store(true)
		}
	}()
	if len(byTask) == 0 {
		return 0, 0, nil
	}
	open, err := c.Store.UnsettledOf(ctx, slices.Sorted(maps.Keys(byTask)))
	if err != nil {
		return 0, 0, err
	}
	var gone []liteKey
	for _, id := range slices.Sorted(maps.Keys(byTask)) {
		for _, k := range byTask[id] {
			switch {
			case slices.Contains(open, id):
				if err := c.LiteLLM.nameKey(ctx, id, k); err != nil {
					return named, deleted, err
				}
				named++
			case k.Blocked:
				gone = append(gone, k)
			}
		}
	}
	for batch := range slices.Chunk(gone, 100) {
		if err := c.retire(ctx, batch); err != nil {
			return named, deleted, err
		}
		deleted += len(batch)
	}
	return named, deleted, nil
}

// retire deletes keys from LiteLLM and keeps their spend with their tasks
// (workflowStore.RetireKeySpend), so a task reopened after its settlement
// still counts what they spent.
func (c *Completion) retire(ctx context.Context, keys []liteKey) error {
	if len(keys) == 0 {
		return nil
	}
	spend := map[string]float64{}
	hashes := make([]string, len(keys))
	for i, k := range keys {
		id, _ := k.Metadata["task_id"].(string)
		spend[id] += k.Spend
		hashes[i] = k.Token
	}
	return c.Store.RetireKeySpend(ctx, spend, func() error { return c.LiteLLM.deleteKeys(ctx, hashes) })
}

// keyWalkAgain is when the last NameKeys walk runs after factoryd's
// start, and again after a walk that failed: past a roll's overlap, in
// which the gateway of the release before mints keys until its pod ends,
// within its grace period of a loop call's drain (cmd/factory-gateway).
var keyWalkAgain = 2 * worker.LoopCallTime

// SettleLoop runs a SettleSpend pass every interval until ctx ends, and a
// NameKeys walk at its start and its last one keyWalkAgain after. It has
// its own goroutine, so a slow LiteLLM never delays task claims.
func (c *Completion) SettleLoop(ctx context.Context, every time.Duration) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	c.nameKeys(ctx, false)
	walk := time.NewTimer(keyWalkAgain)
	defer walk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-walk.C:
			if !c.nameKeys(ctx, true) {
				walk.Reset(keyWalkAgain)
			}
		case <-tick.C:
			n, err := c.SettleSpend(ctx)
			if err != nil {
				log.Printf("settle spend: %v", err)
			}
			if n > 0 {
				log.Printf("settle spend: pass changed the spend of %d tasks", n)
			}
		}
	}
}

// nameKeys runs NameKeys, logs what it changed and reports whether it ran
// through.
func (c *Completion) nameKeys(ctx context.Context, last bool) bool {
	named, deleted, err := c.NameKeys(ctx, last)
	if err != nil {
		log.Printf("name keys: %v", err)
	}
	if named+deleted > 0 {
		log.Printf("name keys: named %d keys of unsettled tasks, deleted %d blocked keys of settled ones", named, deleted)
	}
	return err == nil
}

// reconcile revokes every token named for the task and blocks its keys.
// Calling it on an already-clean task is a no-op, which is what makes
// completion idempotent.
func (c *Completion) reconcile(ctx context.Context, taskID string) error {
	refs, err := c.Forgejo.ListTokens(ctx)
	if err != nil {
		return fmt.Errorf("list tokens: %w", err)
	}
	errs := []error{}
	for _, ref := range refs {
		if !isTaskToken(ref.Name, taskID) {
			continue
		}
		if err := c.Forgejo.RevokeToken(ctx, ref.ID); err != nil {
			errs = append(errs, err)
		}
	}
	if _, err := c.LiteLLM.BlockTaskKeys(ctx, taskID); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
