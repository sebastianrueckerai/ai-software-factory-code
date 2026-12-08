package factoryd

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// cardFence opens the one block of an issue body that carries a card's
// typed fields. The block holds lines "key: value", ends at a line of
// three backticks, and is the only place the factory reads a field from.
const cardFence = "```card"

// cardKeys are the block's keys, in the order the block writes them. The
// console's tool arguments carry the same names.
var cardKeys = []string{"size", "budget_eur", "rung", "rung_reason", "image", "carry_pr", "roadmap_item", "refile_of", "ships", "ships_clauses", "directories"}

// CardFields are the typed fields of a card's issue: zero for a field
// the block does not set.
type CardFields struct {
	Size         string
	BudgetEUR    float64
	Rung         string
	RungReason   string
	Image        string // a name the project pins
	CarryPR      int64  // the pull request whose head the clone supplies as branch pull/<n>
	RoadmapItem  int    // the docs/roadmap.md item the card builds
	RefileOf     int64  // the closed or failed card's issue whose roadmap item this card takes over
	ShipsRuling  string // a design ruling's C-entry id
	ShipsClauses []int  // the clauses of the ruling's screen the card ships, 1-based
	Directories  []string
}

// CardError is a card block the factory refuses: the state it found and
// the action that fixes it. The reader adds where the fix is made.
type CardError struct{ State, Action string }

func (e *CardError) Error() string { return e.State + " " + e.Action }

func cardErr(action string, f string, a ...any) *CardError {
	return &CardError{State: fmt.Sprintf(f, a...), Action: action}
}

const cardKeyList = "size, budget_eur, rung, rung_reason, image, carry_pr, roadmap_item, refile_of, ships, ships_clauses and directories"

// ParseCard reads the card block of text, a card's issue body or
// objective, and returns its fields and text without the block. Text with
// no block has no fields. A block that cannot be read is refused: an
// unknown or repeated key, a line that is no "key: value", an empty or
// malformed value, a second block, a block that never closes.
func ParseCard(text string) (CardFields, string, error) {
	var f CardFields
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	open := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == cardFence })
	if open < 0 {
		return f, text, nil
	}
	shut := slices.IndexFunc(lines[open+1:], func(l string) bool { return strings.TrimSpace(l) == "```" })
	if shut < 0 {
		return f, text, cardErr("Close the block with a line of three backticks.", "The card block of this text never closes.")
	}
	shut += open + 1
	if slices.ContainsFunc(lines[shut+1:], func(l string) bool { return strings.TrimSpace(l) == cardFence }) {
		return f, text, cardErr("Keep one block and move its lines into it.", "The text holds two card blocks.")
	}
	seen := map[string]bool{}
	for _, l := range lines[open+1 : shut] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		key, v, ok := strings.Cut(l, ":")
		key, v = strings.TrimSpace(key), strings.TrimSpace(v)
		switch {
		case !ok:
			return f, text, cardErr("Write each line as `key: value`.", "The card block has the line %q, which is no `key: value`.", strings.TrimSpace(l))
		case !slices.Contains(cardKeys, key):
			return f, text, cardErr("Correct the key or delete the line; the keys are "+cardKeyList+".", "The card block has the key `%s`, and no field has that name.", key)
		case seen[key]:
			return f, text, cardErr("Keep one line for it.", "The card block sets `%s` twice.", key)
		case v == "":
			return f, text, cardErr("Give it a value or delete the line.", "The card block's `%s` has no value.", key)
		}
		seen[key] = true
		if err := f.set(key, v); err != nil {
			return f, text, err
		}
	}
	before, after := strings.TrimSpace(strings.Join(lines[:open], "\n")), strings.TrimSpace(strings.Join(lines[shut+1:], "\n"))
	return f, strings.TrimSpace(before + "\n\n" + after), nil
}

func (f *CardFields) set(key, v string) error {
	switch key {
	case "size":
		f.Size = v
	case "rung":
		f.Rung = v
	case "rung_reason":
		f.RungReason = v
	case "image":
		if v != "default" {
			f.Image = v
		}
	case "ships":
		f.ShipsRuling = v
	case "budget_eur":
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n <= 0 {
			return cardErr("Write an amount above 0 in euros, such as `3.50`.", "The card block's `budget_eur` is %q, which is no such amount.", v)
		}
		f.BudgetEUR = n
	case "carry_pr", "refile_of":
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return cardErr("Write the number alone, such as `9`.", "The card block's `%s` is %q, which is no issue or pull request number.", key, v)
		}
		if key == "carry_pr" {
			f.CarryPR = n
		} else {
			f.RefileOf = n
		}
	case "roadmap_item":
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return cardErr("Write the item's number alone, such as `276`.", "The card block's `roadmap_item` is %q, which is no item number.", v)
		}
		f.RoadmapItem = n
	case "ships_clauses":
		for c := range strings.SplitSeq(v, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(c))
			if err != nil || n <= 0 {
				return cardErr("Write the clause numbers, 1-based, as `1, 3`.", "The card block's `ships_clauses` is %q, which is no list of clause numbers.", v)
			}
			f.ShipsClauses = append(f.ShipsClauses, n)
		}
		slices.Sort(f.ShipsClauses)
		f.ShipsClauses = slices.Compact(f.ShipsClauses)
	case "directories":
		for d := range strings.SplitSeq(v, ",") {
			if d = strings.TrimSpace(d); d == "" {
				return cardErr("Write the directories as `dir, dir`.", "The card block's `directories` is %q, which holds an empty entry.", v)
			}
			f.Directories = append(f.Directories, d)
		}
	}
	return nil
}

// Validate refuses a field whose value no card takes: a size, rung or
// ruling the factory has none of, an image the project does not pin
// (pins), a reason without its rung or a refile without its item.
func (f CardFields) Validate(pins map[string]policy.ImagePin) error {
	switch {
	case f.Size != "" && !slices.Contains(policy.CardSizes, f.Size):
		return cardErr("Use small, medium or large.", "The card's `size` is %q.", f.Size)
	case f.Rung != "" && f.Rung != RungCheap && f.Rung != RungFrontier:
		return cardErr("Use `cheap` or `frontier`.", "The card's `rung` is %q.", f.Rung)
	case f.Rung != "" && f.RungReason == "":
		return cardErr("Add `rung_reason`, one line on why the card starts on that rung.", "The card sets `rung` and gives no reason.")
	case f.Rung == "" && f.RungReason != "":
		return cardErr("Add `rung`, or delete `rung_reason`.", "The card gives a `rung_reason` and no rung.")
	case f.RefileOf > 0 && f.RoadmapItem == 0:
		return cardErr("Add `roadmap_item`, or delete `refile_of`.", "The card's `refile_of` frees a roadmap item, and the card names none.")
	case f.ShipsRuling != "" && (!isRulingID(f.ShipsRuling) || f.ShipsRuling != strings.ToUpper(f.ShipsRuling)):
		return cardErr("Write a design decision's id, such as `C20`.", "The card's `ships` is %q, which is no design decision's id.", f.ShipsRuling)
	case f.ShipsRuling == "" && len(f.ShipsClauses) > 0:
		return cardErr("Add `ships`, or delete `ships_clauses`.", "The card names clauses and no design decision.")
	case f.Image != "" && len(pins) == 0:
		return cardErr("Delete the `image` line for the default image, or add the image with `request_image`.", "This project pins no sandbox images, and the card names image %q.", f.Image)
	case f.Image != "" && !hasKey(pins, f.Image):
		return cardErr("Name one of them, delete the `image` line for the default image, or add the image with `request_image`.",
			"This project pins no image %q: its images are %s.", f.Image, strings.Join(slices.Sorted(maps.Keys(pins)), ", "))
	}
	return nil
}

func hasKey(pins map[string]policy.ImagePin, k string) bool { _, ok := pins[k]; return ok }

// Block is the fields as the card block: "" when none is set.
func (f CardFields) Block() string {
	var l []string
	add := func(key, v string) { l = append(l, key+": "+v) }
	if f.Size != "" {
		add("size", f.Size)
	}
	if f.BudgetEUR > 0 {
		add("budget_eur", strconv.FormatFloat(f.BudgetEUR, 'f', -1, 64))
	}
	if f.Rung != "" {
		add("rung", f.Rung)
	}
	if f.RungReason != "" {
		add("rung_reason", strings.Join(strings.Fields(f.RungReason), " "))
	}
	if f.Image != "" {
		add("image", f.Image)
	}
	if f.CarryPR > 0 {
		add("carry_pr", strconv.FormatInt(f.CarryPR, 10))
	}
	if f.RoadmapItem > 0 {
		add("roadmap_item", strconv.Itoa(f.RoadmapItem))
	}
	if f.RefileOf > 0 {
		add("refile_of", strconv.FormatInt(f.RefileOf, 10))
	}
	if f.ShipsRuling != "" {
		add("ships", f.ShipsRuling)
	}
	if len(f.ShipsClauses) > 0 {
		c := make([]string, len(f.ShipsClauses))
		for i, n := range f.ShipsClauses {
			c[i] = strconv.Itoa(n)
		}
		add("ships_clauses", strings.Join(c, ", "))
	}
	if len(f.Directories) > 0 {
		add("directories", strings.Join(f.Directories, ", "))
	}
	if len(l) == 0 {
		return ""
	}
	return cardFence + "\n" + strings.Join(l, "\n") + "\n```"
}

// CardText is body followed by f's block, after a blank line.
func CardText(body string, f CardFields) string {
	b := f.Block()
	if b == "" {
		return body
	}
	if body == "" {
		return b
	}
	return body + "\n\n" + b
}

// CardOf is the fields of a stored text the intake or the console already
// accepted; a text that does not parse has none.
func CardOf(text string) CardFields {
	f, _, err := ParseCard(text)
	if err != nil {
		return CardFields{}
	}
	return f
}
