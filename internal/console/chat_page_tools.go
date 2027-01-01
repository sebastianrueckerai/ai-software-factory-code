package console

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/cloudres"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// The console's pages as the project agent's tools (roadmap 158):
// every read a page makes is a read tool, never behind an OK, and
// each shows exactly what its page shows to the same human, down to the
// refusal. The writes call the same functions the pages' POST handlers
// call.

// chatTimeLayout is the minute-precision UTC stamp every page read uses.
const chatTimeLayout = "2006-01-02 15:04"

// alertSeverity is an alert's class of problem: what it is, then what
// raised it; the /alerts page's Kind and Source columns in one word.
func alertSeverity(al alerts.Alert) string {
	s := strings.ReplaceAll(al.Kind, "_", " ")
	if al.Source != "" {
		s += " " + al.Source
	}
	return s
}

// alertTitle is an alert's one-line subject: the task it names, else its
// fingerprint.
func alertTitle(al alerts.Alert) string {
	if al.TaskID != "" {
		return al.TaskID
	}
	if al.Fingerprint != "" {
		return al.Fingerprint
	}
	return "no task"
}

// alertsText is the /alerts page as the agent reads it: open alerts, or
// all with state all, each with id, severity, title, since and the verdict
// if any, newest first, over the same rows the page lists.
func (c *Console) alertsText(ctx context.Context, a actor, state string) (string, error) {
	switch state {
	case "open", "all":
	default:
		return "", refuse(http.StatusBadRequest, "state must be open or all")
	}
	rows, err := c.cfg.Alerts.Alerts(ctx, alertsLimit)
	if err != nil {
		log.Printf("console: alerts: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the alerts")
	}
	var b strings.Builder
	n := 0
	for _, al := range rows {
		if state != "all" && al.Verdict != "" {
			continue
		}
		n++
		fmt.Fprintf(&b, "%d %s %q since %s UTC", al.ID, alertSeverity(al), alertTitle(al), al.RaisedAt.UTC().Format(chatTimeLayout))
		if al.Verdict != "" {
			b.WriteString(", verdict " + al.Verdict)
			if al.ResolvedBy != "" {
				b.WriteString(" by " + al.ResolvedBy)
			}
			if first, _ := al.Detail["same_as"].(string); first != "" {
				b.WriteString(", same cause as " + issueRef(first, c.issueOf(ctx, first)))
			}
			if s := alertSupervisor(al); s.Action != "" {
				b.WriteString(", " + s.Action + ": " + s.Diagnosis)
			}
		} else {
			cleared, _ := al.Detail["resolved_at"].(string)
			if at, err := time.Parse(time.RFC3339, cleared); err == nil {
				b.WriteString(", cleared at " + at.UTC().Format(chatTimeLayout) + " UTC, verdict pending")
			} else {
				b.WriteString(", open")
			}
		}
		b.WriteString("\n")
	}
	head, none := "Open alerts:", "No open alerts."
	if state == "all" {
		head, none = "Alerts:", "No alerts."
	}
	if n == 0 {
		return none, nil
	}
	return head + "\n" + strings.TrimSuffix(b.String(), "\n"), nil
}

// resourcesText is the /resources page as the agent reads it: the
// commissions, then the cluster's jobs.
func (c *Console) resourcesText(ctx context.Context, a actor) (string, error) {
	s, err := c.commissionsText(ctx, a)
	if err != nil {
		return "", err
	}
	return s + c.jobsText(ctx), nil
}

// jobsText is the cluster's jobs as the Resources page lists them, a
// block after the commissions; "" without the port.
func (c *Console) jobsText(ctx context.Context) string {
	if c.cfg.Jobs == nil {
		return ""
	}
	jobs, err := c.cfg.Jobs.CronJobs(ctx)
	if err != nil {
		log.Printf("console: the cluster's jobs: %v", err)
		return "\nJobs of the cluster: the cluster did not answer."
	}
	if len(jobs) == 0 {
		return "\nJobs of the cluster: none."
	}
	var b strings.Builder
	b.WriteString("\nJobs of the cluster:")
	for _, j := range jobs {
		last := "not reported"
		if j.RecordsSuccess() {
			last = jobAge(j.LastSuccessful)
		}
		fmt.Fprintf(&b, "\n  %s · %s · %s · last successful %s", j.Name, j.Namespace, jobSchedule(j.Schedule), last)
		if j.Suspended {
			b.WriteString(" · suspended")
		}
	}
	return b.String()
}

// commissionsText is each commissioned cloud resource with id, kind,
// state and cost per month by project, its commission's promote and
// release on the row the page puts them, promote only for an approver.
func (c *Console) commissionsText(ctx context.Context, a actor) (string, error) {
	rows, err := c.cfg.Resources.Commissions(ctx, time.Now().Add(-closedSince))
	if err != nil {
		log.Printf("console: resources: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the resource registry")
	}
	if len(rows) == 0 {
		return "No commissioned resources.", nil
	}
	actions, approver, now := actionRows(rows), c.isApprover(ctx, a.s.user, c.writersOwn()), time.Now()
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(x, y cloudres.Resource) int { return cmp.Compare(x.Repo, y.Repo) })
	var b strings.Builder
	for i, res := range rows {
		if i == 0 || rows[i-1].Repo != res.Repo {
			b.WriteString(res.Repo + ":\n")
		}
		fmt.Fprintf(&b, "  %d %s %s %s EUR a month", res.ID, res.Kind, res.State, textutil.EUR(res.MonthlyEUR))
		if actions[res.HoldID] == res.ID {
			if approver && promotable(res, now) {
				b.WriteString(", promotable")
			}
			b.WriteString(", releasable")
		}
		b.WriteString("\n")
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// mirrorWords is a project's GitHub export as the projects page's export
// row says it.
func mirrorWords(m *factoryd.Mirror) string {
	if m == nil {
		return "none"
	}
	mode := "mirror"
	if m.Mode == factoryd.ModePullRequests {
		mode = "pull requests"
	}
	return m.Remote + " (" + mode + ", " + m.State + ")"
}

// projectsText is the /settings page as the agent reads it: every
// project with its name, objects, process, merge rule, state, GitHub
// export state and a factory project's environments with their deploy
// state.
func (c *Console) projectsText(ctx context.Context, a actor) (string, error) {
	ps, err := c.cfg.Projects.Projects(ctx)
	if err != nil {
		log.Printf("console: projects: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the projects")
	}
	v, ok, err := c.cfg.Policies.CurrentPolicy(ctx)
	switch {
	case err != nil:
		log.Printf("console: current policy: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the policy")
	case !ok:
		return "", refuse(http.StatusServiceUnavailable, "no policy version loaded")
	}
	var b strings.Builder
	envs := c.envRows(ctx, ps)
	for i, x := range ps {
		state := "not registered"
		switch {
		case !x.File:
			state = "no file: kept for its tokens"
		case x.Objects == policy.ObjectsSeed:
			state = "made by the infra repository and the seed"
		case !x.ReadyAt.IsZero():
			state = "ready since " + x.ReadyAt.UTC().Format(chatTimeLayout) + " UTC"
		case x.Minted():
			state = "registered, not ready yet"
		}
		export := "none"
		if c.cfg.Mirrors != nil && x.Objects == policy.ObjectsFactory {
			m, ok, err := c.cfg.Mirrors.Mirror(ctx, x.Name, factoryd.MirrorExport)
			if err != nil {
				log.Printf("console: the export of %s: %v", x.Name, err)
				return "", refuse(http.StatusInternalServerError, "cannot read the projects' exports")
			}
			if ok {
				export = mirrorWords(&m)
			}
		}
		fmt.Fprintf(&b, "%s (%s): objects %s; process %s; merge rule %s; %s; GitHub export %s",
			x.Name, x.Repository, x.Objects, cmp.Or(x.Process, "none"), x.MergeRule, state, export)
		if len(envs[i]) > 0 {
			var words []string
			for _, e := range envs[i] {
				words = append(words, e.Words())
			}
			b.WriteString("; environments " + strings.Join(words, ", "))
		}
		if x.File {
			b.WriteString("; " + c.poolChat(ctx, v, x))
		}
		b.WriteString("\n")
	}
	if len(ps) == 0 {
		return "No projects.", nil
	}
	return "Projects (" + strconv.Itoa(len(ps)) + "):\n" + strings.TrimSuffix(b.String(), "\n"), nil
}

// policyText is the /policy page as the agent reads it: the limits and
// the budgets with each project's month cap, the risk classes with their
// paths, and the approvers.
func (c *Console) policyText(ctx context.Context, a actor) (string, error) {
	v, ok, err := c.cfg.Policies.CurrentPolicy(ctx)
	switch {
	case err != nil:
		log.Printf("console: current policy: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the policy")
	case !ok:
		return "", refuse(http.StatusServiceUnavailable, "no policy version loaded")
	}
	d := v.Tree.Document
	var b strings.Builder
	fmt.Fprintf(&b, "Policy version %d (commit %s).\nLimits and budgets:\n%s", v.ID, v.Commit, limitLines(d))
	fmt.Fprintf(&b, "  day cap: %s EUR\n  month cap: %s EUR\n", textutil.EUR(d.Budget.DayEUR), textutil.EUR(d.Budget.MonthEUR))
	if d.Budget.PremiumMonthEUR > 0 {
		fmt.Fprintf(&b, "  premium month cap: %s EUR (past it, premium calls run on big)\n", textutil.EUR(d.Budget.PremiumMonthEUR))
	}
	names := slices.Sorted(maps.Keys(v.Projects))
	for _, name := range names {
		if p := v.Projects[name]; p.Budget != nil {
			fmt.Fprintf(&b, "  project %s month cap: %s EUR\n", name, textutil.EUR(p.Budget.MonthEUR))
		}
	}
	for _, name := range names {
		if p := v.Projects[name]; p.Repository != "" {
			fmt.Fprintf(&b, "  project %s %s\n", name, c.poolChat(ctx, v, kernel.Project{Name: name, Repository: p.Repository}))
		}
	}
	r := d.Risk
	fmt.Fprintf(&b, "Risk classes (most severe first, default %s):\n", r.Default)
	for _, cl := range r.Classes {
		line := "  " + cl.Name + ": " + cl.Outcome
		if cl.Migration {
			line += ", migration"
		}
		if cl.SecondAudit {
			line += ", second audit"
		}
		b.WriteString(line + "\n")
	}
	for _, rule := range r.Rules {
		fmt.Fprintf(&b, "  %s -> %s\n", strings.Join(rule.Paths, ", "), rule.Class)
	}
	if r.Objects != nil {
		fmt.Fprintf(&b, "Risk classes of %s, whose built objects can raise them:\n", r.Objects.Repository)
		for _, rule := range r.Objects.Rules {
			fmt.Fprintf(&b, "  %s -> %s\n", strings.Join(rule.Paths, ", "), rule.Class)
		}
	}
	fmt.Fprintf(&b, "Approvers:\n  factory: %s\n", strings.Join(d.Approvers, ", "))
	for _, name := range names {
		if p := v.Projects[name]; len(p.Approvers) > 0 {
			fmt.Fprintf(&b, "  %s: %s\n", name, strings.Join(p.Approvers, ", "))
		}
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// costsWindow is the ledger's span a page read covers: from the first day
// of the current UTC month to today, which holds the last 14 days too.
func costsWindow(now time.Time) (from, to time.Time) {
	to = now.UTC()
	return time.Date(to.Year(), to.Month(), 1, 0, 0, 0, 0, time.UTC), to
}

// parseCostsDay is one costs date param, YYYY-MM-DD, in UTC; empty answers
// ok false, which means the window's default.
func parseCostsDay(v string) (time.Time, bool, bool) {
	if v == "" {
		return time.Time{}, false, true
	}
	d, err := time.Parse(policy.DateLayout, v)
	if err != nil {
		return time.Time{}, false, false
	}
	return d.UTC(), true, true
}

// costsDaysRefuse is a malformed or reversed costs date window's refusal.
func costsDaysRefuse() (string, error) {
	return "", refuse(http.StatusBadRequest, "from and to must be dates YYYY-MM-DD, from not after to")
}

// costsByText breaks the ledger down by day, card (task) or tier over
// that window, in EUR, with the totals line, and lists the window's cap
// resets as the costs page does, or says they could not be read. A tier is a model alias, the ref of a
// model row after its purpose/ prefix; the other kinds stand as their
// kind. from and to are YYYY-MM-DD dates, both included; when either is
// empty the window is costsWindow's current month.
func (c *Console) costsByText(ctx context.Context, a actor, by, from, to string) (string, error) {
	switch by {
	case "day", "card", "tier":
	default:
		return "", refuse(http.StatusBadRequest, "by must be day, card or tier")
	}
	f, fok, ok := parseCostsDay(from)
	t, tok, ok2 := parseCostsDay(to)
	if !ok || !ok2 {
		return costsDaysRefuse()
	}
	if fok && tok && f.After(t) {
		return costsDaysRefuse()
	}
	var winFrom, winTo time.Time
	switch {
	case fok && tok:
		winFrom, winTo = f, t
	case fok:
		_, winTo = costsWindow(c.clock())
		winFrom = f
	case tok:
		winFrom, _ = costsWindow(c.clock())
		winTo = t
	default:
		winFrom, winTo = costsWindow(c.clock())
	}
	ledger, err := c.cfg.Costs.Costs(ctx, winFrom, winTo)
	if err != nil {
		log.Printf("console: costs: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the ledger")
	}
	var lines []string
	var grand float64
	switch by {
	case "day":
		for i := len(ledger.Days) - 1; i >= 0; i-- {
			d := ledger.Days[i]
			parts := make([]string, 0, len(d.ByKind))
			for _, k := range slices.Sorted(maps.Keys(d.ByKind)) {
				parts = append(parts, k+" "+textutil.EUR(d.ByKind[k]))
			}
			lines = append(lines, fmt.Sprintf("  %s %s%s", d.Day, textutil.EUR(d.Total), tailWords(parts)))
			grand += d.Total
		}
	case "card":
		for _, t := range ledger.Tasks {
			line := fmt.Sprintf("  %s %s", t.TaskID, textutil.EUR(t.EUR))
			if factoryd.IsChatTask(t.TaskID) {
				line += " (" + sharesText(chatShares(t.Lines)) + ")"
			}
			lines = append(lines, line)
			grand += t.EUR
		}
	case "tier":
		tiers := map[string]float64{}
		for _, t := range ledger.Tasks {
			for _, l := range t.Lines {
				tier := l.Kind
				if l.Kind == policy.KindModel {
					tier = l.Ref[strings.LastIndexByte(l.Ref, '/')+1:]
				}
				tiers[tier] += l.EUR
			}
		}
		for _, k := range slices.Sorted(maps.Keys(tiers)) {
			lines = append(lines, fmt.Sprintf("  %s %s", k, textutil.EUR(tiers[k])))
			grand += tiers[k]
		}
	}
	v, _ := c.inForce(ctx)
	var after string
	resets, err := c.capResets(ctx, v, winFrom, winTo)
	if err != nil {
		log.Printf("console: cap resets: %v", err)
		after = "\n" + resetsUnread
	}
	for _, x := range resets {
		after += fmt.Sprintf("\n  %s UTC %s by %s, %s EUR before", x.At.UTC().Format("2006-01-02 15:04"), strings.TrimSpace(x.Cap+" "+x.Project), x.By, textutil.EUR(x.Before))
	}
	if len(resets) > 0 {
		after = "\nResets of the caps' counts:" + after
	}
	if len(lines) == 0 {
		return "No spend recorded." + after, nil
	}
	head := map[string]string{"day": "By day", "card": "By card", "tier": "By tier"}[by]
	return head + " " + ledger.From + " to " + ledger.To + ", EUR:\n" +
		strings.Join(lines, "\n") + fmt.Sprintf("\ntotal: %s EUR", textutil.EUR(grand)) + after, nil
}

// tailWords is a breakdown's parts behind their total, " (model 1.00, ci 0.10)" style.
func tailWords(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

// doPromoteResource is the resources page's Promote button: make the
// commission standing (project-owned, no lease, no end with its task),
// which must fit the standing block of the project's file in force.
func (c *Console) doPromoteResource(ctx context.Context, a actor, id int64) (string, error) {
	if err := c.resourceChange(ctx, a, "promote", id, func(ctx context.Context, id int64, by string) error {
		v, ok, err := c.cfg.Policies.CurrentPolicy(ctx)
		if err != nil || !ok {
			return fmt.Errorf("current policy: loaded %v, %v", ok, err)
		}
		return c.cfg.Resources.Promote(ctx, id, by, func(repo string) policy.Standing { return v.EnvelopeOf(repo).Standing })
	}); err != nil {
		return "", err
	}
	return fmt.Sprintf("Resource %d is standing now.", id), nil
}

// doReleaseResource is the resources page's Release button: end the
// commission's lease now; the gateway's collector deletes it on its next
// pass.
func (c *Console) doReleaseResource(ctx context.Context, a actor, id int64) (string, error) {
	if err := c.resourceChange(ctx, a, "release", id, c.cfg.Resources.EndLease); err != nil {
		return "", err
	}
	return fmt.Sprintf("Resource %d is released; the collector deletes it.", id), nil
}

// resourceChange runs the change on commission id, with its log line and
// its event row; the access table has judged who may.
func (c *Console) resourceChange(ctx context.Context, a actor, what string, id int64, change func(ctx context.Context, id int64, by string) error) error {
	if err := change(ctx, id, a.approver()); err != nil {
		log.Printf("console: %s %s resource %d: %v", a.who(), what, id, err)
		switch {
		case errors.Is(err, cloudres.ErrLeaseEnded):
			return refuse(http.StatusConflict, "cannot "+what+": its lease has ended or it was released, and the collector deletes it")
		case errors.Is(err, cloudres.ErrBeyondStanding):
			_, why, _ := strings.Cut(err.Error(), cloudres.ErrBeyondStanding.Error()+": ")
			return refuse(http.StatusConflict, "cannot "+what+": "+why+". Raise the standing block in the project's file first.")
		case errors.Is(err, cloudres.ErrNotOpen):
			return refuse(http.StatusConflict, "cannot "+what+": the resource is no longer open")
		default:
			if what == "promote" {
				return refuse(http.StatusInternalServerError, "The resource could not be promoted: "+errText(err)+
					". Press Promote again, or release it and commission it anew.")
			}
			return refuse(http.StatusInternalServerError, "The resource could not be released: "+errText(err)+
				". Press Release again, or open an issue on the project when it keeps failing.")
		}
	}
	log.Printf("console: %s %sd the commission of resource %d via %s", a.who(), what, id, a.via)
	kind := kernel.EventResourcePromoted
	if what == "release" {
		kind = kernel.EventResourceReleased
	}
	c.resourceRecord(ctx, a, id, kind)
	return nil
}

// resourceRecord writes what a did to commission id under its own
// project.
func (c *Console) resourceRecord(ctx context.Context, a actor, id int64, kind string) {
	res, ok, err := c.cfg.Resources.Commission(ctx, id)
	switch {
	case err != nil:
		log.Printf("console: resource %d: %v", id, err)
		return
	case !ok, res.Repo == "":
		log.Printf("console: resource %d: no project to record %s under", id, kind)
		return
	}
	c.record(ctx, a, res.Repo, res.OwnerRef, 0, kind, map[string]any{"resource": id, "kind": res.Kind})
}

// deploymentHealthText is the Deployment of project p as factoryd reads it;
// a refusal keeps its status and sentence.
func (c *Console) deploymentHealthText(ctx context.Context, p kernel.Project, deployment, namespace string) (string, error) {
	text, err := c.cfg.DeploymentHealth(ctx, p, strings.TrimSpace(deployment), strings.TrimSpace(namespace))
	var no *factoryd.HealthRefusal
	if errors.As(err, &no) {
		return "", refuse(no.Status, no.Msg)
	}
	if err != nil {
		log.Printf("console: deployment health: %v", err)
		return "", refuse(http.StatusInternalServerError, "cannot read the Deployment")
	}
	return text, nil
}

// clusterFactsText is what the cluster did to a session of the card in, by
// the session's number, or the platform's incidents of a window; a refusal
// keeps its sentence.
func (t *turn) clusterFactsText(in toolInput) (string, error) {
	text, err := t.clusterFacts(in)
	if err != nil {
		return "", factsRefusal(err)
	}
	return text, nil
}

// factsRefusal is err as the refusal the chat shows: factoryd's with its
// status, a card read's as it is, anything else a logged 500.
func factsRefusal(err error) error {
	var no *factoryd.FactsRefusal
	switch {
	case errors.As(err, &no):
		return refuse(no.Status, no.Msg)
	case errors.As(err, new(*refusal)):
		return err
	}
	log.Printf("console: cluster facts: %v", err)
	return refuse(http.StatusInternalServerError, "cannot read what the cluster did")
}

func (t *turn) clusterFacts(in toolInput) (string, error) {
	if in.TaskID == "" {
		// the window reads the whole platform's incident log: the factory's
		// access, as alerts takes
		if err := t.c.admit(t.r.Context(), accessTable["alerts"], t.a, t.c.writersOwn(), ""); err != nil {
			var no *refusal
			if errors.As(err, &no) && no.status == http.StatusForbidden {
				return "", refuse(http.StatusForbidden, "Only the writers of the factory's own code read the platform's incident log: ask about a session of one of this project's cards instead.")
			}
			return "", err
		}
	}
	since, until, err := factoryd.ParseFactsTimes(strings.TrimSpace(in.Since), strings.TrimSpace(in.Until))
	if err != nil {
		return "", err
	}
	var taskID, session string
	var prover bool // a prover's last command can name its blind proofs, which its transcript read refuses
	if in.TaskID != "" {
		k, _, all, err := t.sessions(in)
		if err != nil {
			return "", err
		}
		taskID, session, prover = k.ID, sessionAt(all, in.N).ID, k.Source == kernel.SourceProver
	}
	return t.c.cfg.ClusterFacts(t.r.Context(), taskID, session, since, until, prover)
}
