package factoryd

import (
	"fmt"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// otherClass is the class of a command no class of the project takes.
const otherClass = "other"

// SessionTimeFact is where one session's time went, by what its harness
// reported ran: its bash calls by the project's command classes, its other
// tools by name, with their time and their calls.
type SessionTimeFact struct {
	Session   string // with Attempt: the identity
	Attempt   int
	Started   time.Time
	Commands  time.Duration
	Classes   map[string]*ClassTime
	ToolTime  map[string]time.Duration
	ToolCalls map[string]int
	Longest   *LongestCommand
}

// ClassTime is one class's commands: their time, their count and, for a
// named class, each run's time in order, so a median is a query.
type ClassTime struct {
	Total time.Duration
	Count int
	Runs  []time.Duration
}

// LongestCommand is a session's longest command: its class, its time and
// its text's first 120 bytes.
type LongestCommand struct {
	Class   string
	Took    time.Duration
	Command string
}

// SessionTimeOf sums a session's transcript: classOf names a command's
// class, "" for other. A call's start holds no time, its end does, and a
// call that wrote many files counts once.
func SessionTimeOf(events []harness.Event, classOf func(command string) string) SessionTimeFact {
	f := SessionTimeFact{Classes: map[string]*ClassTime{}, ToolTime: map[string]time.Duration{}, ToolCalls: map[string]int{}}
	seen := map[string]bool{}
	for _, ev := range events {
		took := commandDuration(ev)
		command, isCommand := "", false
		switch {
		case ev.Kind == harness.EventCommand:
			command, isCommand = detailString(ev, "command"), true
		case ev.Kind == harness.EventToolCall && detailString(ev, "tool") == "bash":
			// a bash call that failed arrives as a tool call, its command in
			// its arguments
			args, _ := ev.Detail["args"].(map[string]any)
			command, _ = args["command"].(string)
			isCommand = true
		case ev.Kind == harness.EventToolCall, ev.Kind == harness.EventFileChange:
			if call := detailString(ev, "call_id"); call == "" || !seen[call] {
				seen[call] = true
				f.ToolTime[detailString(ev, "tool")] += took
				f.ToolCalls[detailString(ev, "tool")]++
			}
			continue
		}
		if !isCommand {
			continue
		}
		class := classOf(command)
		if class == "" {
			class = otherClass
		}
		c := f.Classes[class]
		if c == nil {
			c = &ClassTime{}
			f.Classes[class] = c
		}
		c.Total += took
		c.Count++
		if class != otherClass {
			c.Runs = append(c.Runs, took)
		}
		f.Commands += took
		if f.Longest == nil || took > f.Longest.Took {
			f.Longest = &LongestCommand{Class: class, Took: took,
				Command: textutil.Truncate(strings.Join(strings.Fields(command), " "), 120)}
		}
	}
	return f
}

// Event is the session's time row on task's card in repository's issue,
// the session ended at ended.
func (f SessionTimeFact) Event(task, repository string, issue int64, ended time.Time) kernel.Event {
	classes := map[string]any{}
	for name, c := range f.Classes {
		row := map[string]any{"ms": c.Total.Milliseconds(), "count": c.Count}
		if name != otherClass {
			runs := make([]int64, len(c.Runs))
			for i, r := range c.Runs {
				runs[i] = r.Milliseconds()
			}
			row["runs"] = runs
		}
		classes[name] = row
	}
	tools, calls := map[string]any{}, map[string]any{}
	for name, took := range f.ToolTime {
		tools[name] = took.Milliseconds()
	}
	for name, n := range f.ToolCalls {
		calls[name] = n
	}
	detail := map[string]any{"session": f.Session, "attempt": f.Attempt, "wall_ms": ended.Sub(f.Started).Milliseconds(),
		"commands_ms": f.Commands.Milliseconds(), "classes": classes, "tool_ms": tools, "tool_calls": calls}
	if f.Longest != nil {
		detail["longest"] = map[string]any{"class": f.Longest.Class, "ms": f.Longest.Took.Milliseconds(), "command": f.Longest.Command}
	}
	return kernel.Event{Repository: repository, TaskID: task, IssueNumber: issue, Kind: kernel.EventSessionTime,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, At: ended, Detail: detail,
		IdentityKey: kernel.IdentityKey(kernel.EventSessionTime, f.Session, fmt.Sprintf("%d", f.Attempt))}
}
