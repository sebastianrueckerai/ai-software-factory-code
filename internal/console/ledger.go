package console

import (
	"cmp"
	"context"
	"encoding/json"
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// costDays is how far back /costs looks, today included.
const costDays = 14

var ledgerKinds = []string{policy.KindModel, policy.KindTool, policy.KindResource, policy.KindSettlement}

type costRow struct {
	Day   string
	Kinds []float64 // in ledgerKinds order
	Total float64
}

// costTask is a task's spend as the costs page lists it: its sum, and its
// lines in shares, one unnamed share for a card, the two chatShares for a
// project's chat task.
type costTask struct {
	TaskID string
	EUR    float64
	Shares []chatShare
}

// chatShare is one share of a task's spend: a name, its sum and its lines.
type chatShare struct {
	Name  string
	EUR   float64
	Lines []policy.CostLine
}

// chatShares splits a chat task's lines into the chat's own turns and the
// factory's judgment the chat task pays for (policy.JudgmentRef), each
// with its sum, in that order.
func chatShares(lines []policy.CostLine) []chatShare {
	out := []chatShare{{Name: "the chat's own turns"}, {Name: "the factory's judgment: check-ins and card briefs"}}
	for _, l := range lines {
		i := 0
		if l.Kind == policy.KindModel && policy.JudgmentRef(l.Ref) {
			i = 1
		}
		out[i].EUR += l.EUR
		out[i].Lines = append(out[i].Lines, l)
	}
	return out
}

// sharesText is shares on one line, each with its sum.
func sharesText(shares []chatShare) string {
	parts := make([]string, len(shares))
	for i, s := range shares {
		parts[i] = s.Name + " " + textutil.EUR(s.EUR) + " EUR"
	}
	return strings.Join(parts, "; ")
}

// resetRow is a cap reset as the costs page lists it: Project is the
// project's name for a project's cap (its repository once no file names
// it), "" for the factory's.
type resetRow struct {
	At               time.Time
	Cap, Project, By string
	Before           float64
}

// costs shows the ledger per day and per task over a window of UTC days,
// the last 14 by default, today included, the window's last day's total
// against the policy's day cap, and the cap resets of the window, or a
// line saying they could not be read. Query params from and to are
// YYYY-MM-DD dates, both included; each defaults as before.
func (c *Console) costs(w http.ResponseWriter, r *http.Request) {
	to := c.clock().UTC()
	from := to.AddDate(0, 0, -(costDays - 1))
	q := r.URL.Query()
	if v := q.Get("from"); v != "" {
		d, _, ok := parseCostsDay(v)
		if !ok {
			http.Error(w, "from: want YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		from = d
	}
	if v := q.Get("to"); v != "" {
		d, _, ok := parseCostsDay(v)
		if !ok {
			http.Error(w, "to: want YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		to = d
	}
	if from.After(to) {
		http.Error(w, "from is after to", http.StatusBadRequest)
		return
	}
	ledger, err := c.cfg.Costs.Costs(r.Context(), from, to)
	if err != nil {
		log.Printf("console: costs: %v", err)
		http.Error(w, "cannot read the ledger", http.StatusInternalServerError)
		return
	}
	v, ok, err := c.cfg.Policies.CurrentPolicy(r.Context())
	if err != nil || !ok {
		log.Printf("console: current policy: loaded %v, %v", ok, err)
		http.Error(w, "no current policy version", http.StatusServiceUnavailable)
		return
	}
	today := to.Format(policy.DateLayout)
	var rows []costRow
	var todayTotal float64
	for i := len(ledger.Days) - 1; i >= 0; i-- {
		d := ledger.Days[i]
		row := costRow{Day: d.Day, Total: d.Total}
		for _, k := range ledgerKinds {
			row.Kinds = append(row.Kinds, d.ByKind[k])
		}
		rows = append(rows, row)
		if d.Day == today {
			todayTotal = d.Total
		}
	}
	tasks := make([]costTask, len(ledger.Tasks))
	for i, t := range ledger.Tasks {
		tasks[i] = costTask{TaskID: t.TaskID, EUR: t.EUR, Shares: []chatShare{{EUR: t.EUR, Lines: t.Lines}}}
		if factoryd.IsChatTask(t.TaskID) {
			tasks[i].Shares = chatShares(t.Lines)
		}
	}
	var problem string
	resets, err := c.capResets(r.Context(), v, from, to)
	if err != nil {
		log.Printf("console: cap resets: %v", err)
		problem = resetsUnread
	}
	s := current(r)
	c.render(w, "costs.html", map[string]any{"User": s.user, "CSRF": s.csrf, "Factory": true,
		"From": ledger.From, "To": ledger.To, "Kinds": ledgerKinds, "Days": rows, "Tasks": tasks,
		"Today": todayTotal, "DayCap": v.Document.Budget.DayEUR, "PolicyID": v.ID, "Resets": resets, "Problem": problem})
}

// resetsUnread is the costs page's and the costs tool's line for a failed
// read of the cap resets.
const resetsUnread = "the resets could not be read"

// capResets are the cap resets of the UTC days from to to, both included,
// newest first, a project's named as policy v names it; none without a
// store.
func (c *Console) capResets(ctx context.Context, v policy.Version, from, to time.Time) ([]resetRow, error) {
	if c.cfg.Caps == nil {
		return nil, nil
	}
	day := 24 * time.Hour
	rs, err := c.cfg.Caps.CapResets(ctx, from.UTC().Truncate(day), to.UTC().Truncate(day).Add(day))
	var out []resetRow
	for _, x := range rs {
		project := ""
		if x.Repository != "" {
			name, _, _ := v.ProjectOf(x.Repository)
			project = cmp.Or(name, x.Repository)
		}
		out = append(out, resetRow{At: x.At, Cap: x.Cap, Project: project, By: x.Login, Before: x.BeforeEUR})
	}
	return out, err
}

// policy shows the enforced version; edits happen in Git.
func (c *Console) policy(w http.ResponseWriter, r *http.Request) {
	v, ok, err := c.cfg.Policies.CurrentPolicy(r.Context())
	if err != nil {
		log.Printf("console: current policy: %v", err)
		http.Error(w, "cannot read the policy", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "no policy version loaded", http.StatusServiceUnavailable)
		return
	}
	doc, err := json.MarshalIndent(v.Document, "", "  ")
	if err != nil {
		http.Error(w, "cannot render the policy", http.StatusInternalServerError)
		return
	}
	type project struct {
		Name string
		policy.ProjectConfig
		// Pool is the project's pool status (ProjectPool): the same line
		// the project's face and the settings page read.
		Pool poolLine
	}
	var projects []project
	now := time.Now()
	for _, name := range slices.Sorted(maps.Keys(v.Projects)) {
		pc := v.Projects[name]
		projects = append(projects, project{name, pc,
			c.ProjectPool(r.Context(), v, kernel.Project{Name: name, Repository: pc.Repository}, now)})
	}
	s := current(r)
	c.render(w, "policy.html", map[string]any{"User": s.user, "CSRF": s.csrf, "Factory": true, "Version": v, "Projects": projects,
		"LoadedAt":    moment(v.LoadedAt, momentStamp),
		"ActivatedAt": moment(v.ActivatedAt, momentStamp), "Document": string(doc), "Dir": c.cfg.ConfigDir,
		"At":   c.configTree(v.Commit),
		"Main": c.cfg.ConfigRepo + "/src/branch/main/" + c.cfg.ConfigDir})
}
