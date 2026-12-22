package factoryd

import (
	"context"
	"testing"
)

// A line the pod sent while a check-in judged its stall is a sign of life when it is an envelope,
// and it stays the stream's next line, the rest after it; with no line waiting the stream is as it
// was.
func TestALineThatWaitsIsTakenAndPutBackAtTheStreamsHead(t *testing.T) {
	ctx := context.Background()
	quiet := make(chan []byte)
	if lines := quiet; delivered(ctx, &lines) || lines != quiet {
		t.Fatal("an empty stream delivered, or was replaced")
	}
	for _, c := range []struct {
		first string
		want  bool
	}{
		{`{"type":"event","event":{"kind":"model_call"}}`, true},
		{`{"type":"result","result":{"success":true,"summary":"done"}}`, true},
		{`worker: opencode serve started`, false},
	} {
		src := make(chan []byte)
		go func() {
			defer close(src)
			src <- []byte(c.first)
			src <- []byte("second")
		}()
		lines, life := src, false
		for lines == src {
			life = delivered(ctx, &lines)
		}
		if life != c.want {
			t.Fatalf("%s: delivered = %v, want %v", c.first, life, c.want)
		}
		var got []string
		for l := range lines {
			got = append(got, string(l))
		}
		if len(got) != 2 || got[0] != c.first || got[1] != "second" {
			t.Fatalf("%s: the stream reads %q, want the line, then the rest", c.first, got)
		}
	}
}
