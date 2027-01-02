package upkeep

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	pins "github.com/sebastianrueckerai/ai-software-factory-code"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/follow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// partList is the update list of project p, which has parts: a unit for each
// part behind the upstream lists of main, in the parts' order, and with why
// each one the factory does not move now. A part waits for the part it
// needs, and a move that can change stored data waits until a restore of
// that data was proven (policy.Part.Restore).
func (r *Jobs) partList(ctx context.Context, p kernel.Project) (tree mainTree, res UpdateResult, err error) {
	if tree, err = r.followBehind(ctx, p); err != nil {
		return tree, res, err
	}
	behind := map[string]bool{}
	for _, t := range tree.results {
		behind[t.Part.Name] = t.Behind() > 0
	}
	for _, t := range tree.results {
		if !behind[t.Part.Name] {
			continue
		}
		m := partVersions(t)
		switch {
		case behind[t.Part.Needs]:
			m.Why = "waits for the part " + t.Part.Needs + ", which moves first"
		case partData(t) && t.Part.Restore != policy.RestoreProven:
			m.Why = "waits for its restore proof"
		default:
			res.Units = append(res.Units, m)
			continue
		}
		res.Kept = append(res.Kept, m)
	}
	return tree, res, nil
}

// partVersions is the move of part t: the distinct versions of its
// references before and after and of their lines, each joined.
func partVersions(t follow.Result) Move {
	var from, to, lines []string
	add := func(list *[]string, v string) {
		if !slices.Contains(*list, v) {
			*list = append(*list, v)
		}
	}
	for _, m := range t.Moves {
		add(&from, m.Before)
		add(&to, m.After)
		add(&lines, m.Version)
	}
	return Move{Group: t.Part.Name, From: strings.Join(from, ", "), To: strings.Join(to, ", "), Version: strings.Join(lines, ", ")}
}

// partData reports whether part t's move can change its stored data.
func partData(t follow.Result) bool {
	return slices.ContainsFunc(t.Moves, func(m follow.Move) bool { return m.ChangesData(t.Part.Data) })
}

// mainTree is main's tree as the follow program reads it: its head, its
// files, the result of each part and the store the program read.
type mainTree struct {
	head    string
	files   map[string][]byte
	results []follow.Result
	store   storeReader
}

// storeReader is the store as the program reads it: a file image or a copy
// it lacks is answered as offline, so the program still answers for every
// part. storeLacks names what is missing.
type storeReader struct{ follow.HTTPStore }

func (s storeReader) FileImageDigest(archive, tag string) (string, error) {
	d, err := s.HTTPStore.FileImageDigest(archive, tag)
	if err != nil {
		return "", follow.ErrOffline
	}
	return d, nil
}

func (s storeReader) FileCopy(f pins.File) ([]byte, error) {
	b, err := s.HTTPStore.FileCopy(f)
	if err != nil {
		return nil, follow.ErrOffline
	}
	return b, nil
}

// followBehind runs the follow program over main's tree as the bot.
func (r *Jobs) followBehind(ctx context.Context, p kernel.Project) (mainTree, error) {
	repo := p.Repo()
	head, err := r.Forgejo.BranchHeadSHA(ctx, repo.Owner, repo.Name, kernel.MainBranch)
	if err != nil {
		return mainTree{}, fmt.Errorf("main's head: %w", err)
	}
	files, err := r.Forgejo.TreeFiles(ctx, repo, head)
	if err != nil {
		return mainTree{}, err
	}
	store := storeReader{r.followStore()}
	results, err := follow.Run(files, r.Policy().Projects[p.Name].Parts, store)
	if err != nil {
		return mainTree{}, activityio.TerminalError("the follow program refuses main at %s:\n%v", textutil.ShortSHA(head), err)
	}
	return mainTree{head, files, results, store}, nil
}

// followStoreTries is how often the store is asked for one object, with
// followStoreWait between the tries, before the run ends with the answer it got.
var (
	followStoreTries = 3
	followStoreWait  = 5 * time.Second
)

// storeLacks is "" when the store holds every reference part res moves to,
// else the line that names the first one it lacks: the update copies
// each new version into the store before its pull request, and a reference
// the copy did not reach has no pull request to move to.
func (r *Jobs) storeLacks(ctx context.Context, tree mainTree, res follow.Result) (string, error) {
	targets, err := follow.Targets(tree.files, res.Moves)
	if err != nil {
		return "", activityio.TerminalError("the follow program refuses main at %s: %v", textutil.ShortSHA(tree.head), err)
	}
	line := func(key, what string) string {
		return fmt.Sprintf("part %s: the store lacks %s, which %s moves to: the update's copy did not run for it, so no pull request opens", res.Part.Name, what, key)
	}
	for _, t := range targets {
		err, stop := r.storeHolds(ctx, tree.store.HTTPStore, t)
		switch {
		case stop != nil:
			return "", stop
		case errors.Is(err, follow.ErrMissing):
			return line(t.Key, t.Path), nil
		case err != nil:
			return fmt.Sprintf("part %s: the store did not answer for %s after %d tries, and the last answer was %v: no pull request opens", res.Part.Name, t.Path, followStoreTries, err), nil
		}
	}
	return "", nil
}

// storeHolds is the store's answer for t (follow.HTTPStore.Holds): it asks
// up to followStoreTries times while the answer is neither nil nor
// follow.ErrMissing. stop is the wait's error when the run ends meanwhile.
func (r *Jobs) storeHolds(ctx context.Context, s follow.HTTPStore, t follow.Target) (answer, stop error) {
	for try := 1; ; try++ {
		if answer = s.Holds(t); answer == nil || errors.Is(answer, follow.ErrMissing) || try == followStoreTries {
			return answer, nil
		}
		if err := factoryd.Pause(ctx, followStoreWait); err != nil {
			return answer, err
		}
	}
}

// followStore is the store of the outside files and images, which the bot
// reads as it reads the code.
func (r *Jobs) followStore() follow.HTTPStore {
	return follow.HTTPStore{Base: r.Forgejo.BaseURL, User: r.Forgejo.BotUser, Password: r.Forgejo.BotPassword, Client: r.Forgejo.HTTP}
}

// movesText is the moves as every text for a human lists them: each key with
// its before and after once, in the order of the first, with the count of
// places when the same move stands in more than one. Twelve references of
// three images read as three lines.
func movesText(moves []follow.Move) []string {
	var out []string
	count := map[string]int{}
	index := map[string]int{}
	for _, m := range moves {
		line := fmt.Sprintf("%s: %s to %s", m.Key, m.Before, m.After)
		if count[line]++; count[line] == 1 {
			index[line] = len(out)
			out = append(out, line)
		}
	}
	for line, n := range count {
		if n > 1 {
			out[index[line]] = fmt.Sprintf("%s (%d places)", line, n)
		}
	}
	return out
}
