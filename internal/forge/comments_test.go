package forge_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
)

func commentBodies(f *forgetest.Forgejo, number int64) []string {
	var out []string
	for _, c := range f.Issue("sf/r", number).Comments {
		out = append(out, c.Body)
	}
	return out
}

func TestCommentTimesPostsTheTimesthEventAndNeverTwice(t *testing.T) {
	f, c := issueWithLabels(t)
	ctx := context.Background()
	// Each call is one event: the nth call posts when fewer than n are there.
	for call := 1; call <= 4; call++ {
		if err := c.CommentTimes(ctx, "sf", "r", 1, "retry", call); err != nil {
			t.Fatal(err)
		}
		if err := c.CommentTimes(ctx, "sf", "r", 1, "retry", call); err != nil {
			t.Fatal(err)
		}
		if got := len(commentBodies(f, 1)); got != call {
			t.Errorf("after event %d (called twice) %d comments, want %d", call, got, call)
		}
	}
	if err := c.CommentTimes(ctx, "sf", "r", 1, "retry", 0); err != nil || len(commentBodies(f, 1)) != 4 {
		t.Errorf("times 0 posted: %v, %d comments", err, len(commentBodies(f, 1)))
	}
}

func issueWithLabels(t *testing.T, labels ...string) (*forgetest.Forgejo, *forge.Forgejo) {
	t.Helper()
	f, c := newForge(t)
	newRepo(t, f, "sf/r", nil)
	f.AddIssue("sf/r", f.BotUser, "t", "b", labels...)
	return f, c
}
