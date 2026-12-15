package upkeep_test

import (
	"context"
	"testing"
	"time"
)

func TestImagerstoreDispatchesCountUpAndKeepTheLastTimeAndTheRead(t *testing.T) {
	ctx := context.Background()
	s := newImagerstore(t)
	t0 := imagerstoreT0
	for _, at := range []time.Time{t0.Add(time.Minute), t0.Add(2 * time.Minute)} {
		if err := s.RecordImageDispatch(ctx, "demo", "default", "k-1", at); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordImageRead(ctx, "demo", "default", "k-1", t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	at, n, err := s.ImageDispatches(ctx, "demo", "default", "k-1")
	if err != nil || !at.Equal(t0.Add(2*time.Minute)) || n != 2 {
		t.Fatalf("got %v %d %v, want the second dispatch's time and 2", at, n, err)
	}
	var dispatched, read time.Time
	if err := s.DB().QueryRowContext(ctx, `SELECT dispatched_at, read_at FROM image_builds WHERE project = 'demo' AND image = 'default' AND key = 'k-1'`).Scan(&dispatched, &read); err != nil {
		t.Fatal(err)
	}
	if !dispatched.Equal(t0.Add(2*time.Minute)) || !read.Equal(t0.Add(3*time.Minute)) {
		t.Fatalf("row holds dispatched %v read %v, want t0+2m and t0+3m", dispatched, read)
	}
}

func TestImagerstoreAResetForgetsTheCountAndKeepsTheLastDispatchTime(t *testing.T) {
	ctx := context.Background()
	s := newImagerstore(t)
	t0 := imagerstoreT0
	for _, at := range []time.Time{t0, t0.Add(time.Minute)} {
		if err := s.RecordImageDispatch(ctx, "demo", "default", "k-1", at); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ResetImageDispatches(ctx, "demo", "default", "k-1"); err != nil {
		t.Fatal(err)
	}
	at, n, err := s.ImageDispatches(ctx, "demo", "default", "k-1")
	if err != nil || !at.Equal(t0.Add(time.Minute)) || n != 0 {
		t.Fatalf("got %v %d %v, want t0+1m and 0", at, n, err)
	}
	if err := s.RecordImageDispatch(ctx, "demo", "default", "k-1", t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, n, _ := s.ImageDispatches(ctx, "demo", "default", "k-1"); n != 1 {
		t.Fatalf("a dispatch after the reset counts %d, want 1", n)
	}
}
