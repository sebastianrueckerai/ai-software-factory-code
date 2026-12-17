package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// platformDeathsFile platform deaths within platformDeathsWindow, across
// every card, file the card; its face lists the platformDeathsShown newest
// since platformDeathsWindow before its filing.
const (
	platformDeathsFile   = 3
	platformDeathsWindow = 24 * time.Hour
	platformDeathsShown  = 10
)

// PlatformCardStore is the store the platform card reads and writes.
type PlatformCardStore interface {
	HumanCardStore
	PlatformDeaths(ctx context.Context, since time.Time) ([]kube.PodDeath, error)
	PlatformIncidents(ctx context.Context, from, to time.Time, limit int) ([]kube.PlatformIncident, error)
	// PlatformCards lists the platform cards, every repository's in any
	// status, newest first.
	PlatformCards(ctx context.Context) ([]kernel.Task, error)
	// FacePlatformCard writes objective on platform card id and info, with
	// the moments said of it, on its newest ask, in one transaction.
	FacePlatformCard(ctx context.Context, id, objective, info string, said kernel.Moments) error
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	// SessionsStartedSince counts the sessions of every card that started
	// after since.
	SessionsStartedSince(ctx context.Context, since time.Time) (int, error)
	IntakeEvents(ctx context.Context, taskID string) ([]kernel.IntakeEvent, error)
	InsertIntakeEvent(ctx context.Context, e kernel.IntakeEvent) (int64, error)
	ConfirmFactoryClose(ctx context.Context, taskID string, issue int64) error
	TransitionTask(ctx context.Context, id string, from []string, to string) error
}

// PlatformCard files one card in the human's lane when the platform ends
// platformDeathsFile sessions, CI jobs or gate pods within
// platformDeathsWindow, those a start of the whole cluster explains aside
// (withoutColdStarts), and keeps the open card's face on every death since
// platformDeathsWindow before its filing: while it is open no second card
// is filed, and a death at or before the end of the newest closed card
// counts no more. No agent works the card, since a fix of the nodes needs
// their admin key. The open card closes itself once no counted death fell
// in the platformDeathsWindow since the newest one and platformDeathsFile
// sessions started after it, unless the card before it closed the same
// way: a burst that came back after a quiet close stays with the human.
type PlatformCard struct {
	Store   PlatformCardStore
	Forgejo *forge.Forgejo
	// Repo is the configuration repository, where a card whose deaths hit
	// no card files.
	Repo kernel.Repo
	// Timeline records the card's card_created; nil records none.
	Timeline *Timeline
	// Kube lists the nodes the cluster has.
	Kube kube.Kube
	Now  func() time.Time
}

func (w *PlatformCard) Check(ctx context.Context) error {
	cards, err := w.Store.PlatformCards(ctx)
	if err != nil {
		return err
	}
	var open *kernel.Task
	var endedCard *kernel.Task
	var ended time.Time
	for i, c := range cards {
		switch {
		case slices.Contains(cases.HumanCardWaits, c.Status):
			open = cmp.Or(open, &cards[i])
		case c.FinishedAt != nil && c.FinishedAt.After(ended):
			ended, endedCard = *c.FinishedAt, &cards[i]
		}
	}
	since := w.Now().Add(-platformDeathsWindow)
	if open != nil && open.CreatedAt.Add(-platformDeathsWindow).Before(since) {
		since = open.CreatedAt.Add(-platformDeathsWindow)
	}
	deaths, err := w.Store.PlatformDeaths(ctx, since)
	if err != nil {
		return err
	}
	deaths = slices.DeleteFunc(deaths, func(d kube.PodDeath) bool { return !d.Record.At.After(ended) })
	if deaths, err = w.withoutColdStarts(ctx, deaths); err != nil {
		return err
	}
	if open == nil && len(deaths) < platformDeathsFile {
		return nil
	}
	if open != nil {
		if closed, err := w.closeWhenQuiet(ctx, *open, endedCard, deaths); closed || err != nil {
			return err
		}
	}
	// an open card names the cards of the deaths it shows; a filing
	// searches every repository its deaths hit for its stranded issue
	shown := deaths
	if open != nil {
		shown = deaths[:min(len(deaths), platformDeathsShown)]
	}
	hit := map[string]kernel.Task{}
	for _, d := range shown {
		if _, read := hit[d.TaskID]; d.TaskID == "" || read {
			continue
		}
		if hit[d.TaskID], _, err = w.Store.Task(ctx, d.TaskID); err != nil {
			return err
		}
	}
	if open != nil {
		var said kernel.Moments
		info := platformDeathsInfo(deaths, hit, open.Repository, &said)
		if face := alerts.IssueObjective(platformCardTitle, info); face != open.Objective {
			return w.Store.FacePlatformCard(ctx, open.ID, face, info, said)
		}
		return nil
	}
	repo, err := w.fileRepo(ctx, deaths, hit)
	if err != nil {
		return err
	}
	q := PlatformDeathsQuestion(deaths, hit, repo.String())
	t := kernel.Task{ID: kernel.NewTaskID(), RiskClass: "standard", Source: kernel.SourcePlatformDeaths, Author: w.Forgejo.BotUser, CreatedAt: w.Now()}
	got, _, err := FileHumanCard(ctx, w.Store, w.Forgejo, repo, brief.Text{Title: q.Ask, Why: q.Why, Body: q.Info}, []string{"human"}, t,
		cases.HumanAsk{Q: q, By: "factoryd", Asker: kernel.SourcePlatformDeaths, Via: kernel.ViaFactoryd})
	if err != nil {
		return err
	}
	w.Timeline.RecordEvent(ctx, got.ID, kernel.EventCardCreated, map[string]any{"by": cmp.Or(got.Author, w.Forgejo.BotUser), "issue": got.IssueNumber})
	log.Printf("platform card: %s filed #%d for %d platform deaths", repo, got.IssueNumber, len(deaths))
	return nil
}

// platformQuietLead opens the comment of a card that closed itself.
const platformQuietLead = "No platform death since "

// closeWhenQuiet closes the open card when its newest counted death, else
// its filing, lies at least platformDeathsWindow back and
// platformDeathsFile sessions started after it, unless the newest ended
// card closed the same way. It reports whether it closed the card.
func (w *PlatformCard) closeWhenQuiet(ctx context.Context, card kernel.Task, endedCard *kernel.Task, deaths []kube.PodDeath) (bool, error) {
	last := card.CreatedAt
	if len(deaths) > 0 {
		last = deaths[0].Record.At
	}
	if last.After(w.Now().Add(-platformDeathsWindow)) {
		return false, nil
	}
	n, err := w.Store.SessionsStartedSince(ctx, last)
	if err != nil || n < platformDeathsFile {
		return false, err
	}
	if endedCard != nil {
		events, err := w.Store.IntakeEvents(ctx, endedCard.ID)
		if err != nil {
			return false, err
		}
		for _, e := range slices.Backward(events) {
			if e.Kind == cases.IntakeFactoryClosed {
				if strings.HasPrefix(e.Body, platformQuietLead) {
					return false, nil
				}
				break
			}
		}
	}
	var said kernel.Moments
	sentence := fmt.Sprintf("%s%s, while %s started, so the card closes.", platformQuietLead, said.Say(last, kernel.LayoutWords), textutil.Plural(n, "session", "sessions"))
	if err := w.Timeline.WithdrawAsk(ctx, card, sentence, said); err != nil {
		return false, err
	}
	if err := CloseIssueAsFactory(ctx, w.Store, w.Forgejo, card, sentence); err != nil {
		return false, err
	}
	if err := w.Store.TransitionTask(ctx, card.ID, cases.HumanCardWaits, "done"); err != nil {
		return false, err
	}
	log.Printf("platform card: %s closed issue #%d of task %s", sentence, card.IssueNumber, card.ID)
	return true, nil
}

// coldStartSpread is how close together the boots of every node lie when
// the whole cluster starts, as after the human's factory-off and
// factory-on.
const coldStartSpread = 10 * time.Minute

// withoutColdStarts leaves out the deaths a start of the whole cluster
// explains: a node that restarted, or a pod gone after factoryd's restart,
// in a life that spans one. Each node the cluster has boots within
// coldStartSpread of the others there, by the incident log's first sight
// of each boot, which a death read on factoryd's own start may precede by
// as much. The records stay platform deaths; they file no card.
func (w *PlatformCard) withoutColdStarts(ctx context.Context, deaths []kube.PodDeath) ([]kube.PodDeath, error) {
	explained := func(d kube.PodDeath) bool {
		return d.Record.Rule == kube.RuleNodeRebooted || d.Record.Rule == kube.RuleGoneAfterRestart
	}
	began := func(r kube.DeathRecord) time.Time {
		if r.Started.IsZero() {
			return r.At
		}
		return r.Started
	}
	if !slices.ContainsFunc(deaths, explained) {
		return deaths, nil
	}
	from := w.Now()
	for _, d := range deaths {
		if explained(d) {
			from = activityio.Earliest(from, began(d.Record))
		}
	}
	nodes, err := w.Kube.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	incidents, err := w.Store.PlatformIncidents(ctx, from.Add(-coldStartSpread), w.Now(), 0)
	if err != nil {
		return nil, err
	}
	boots := map[string][]time.Time{}
	for _, p := range incidents {
		if p.Kind == kube.IncidentNodeBoot {
			boots[p.Subject] = append(boots[p.Subject], p.At)
		}
	}
	// a start of the whole cluster runs from a boot to the last boot of
	// every node within coldStartSpread after it
	type span struct{ first, last time.Time }
	var starts []span
	for _, ats := range boots {
		for _, at := range ats {
			c, all := span{at, at}, len(nodes) > 0
			for _, n := range nodes {
				i := slices.IndexFunc(boots[n.Name], func(b time.Time) bool { return !b.Before(at) && !b.After(at.Add(coldStartSpread)) })
				if i < 0 {
					all = false
					break
				}
				if b := boots[n.Name][i]; b.After(c.last) {
					c.last = b
				}
			}
			if all {
				starts = append(starts, c)
			}
		}
	}
	return slices.DeleteFunc(deaths, func(d kube.PodDeath) bool {
		return explained(d) && slices.ContainsFunc(starts, func(c span) bool {
			return !began(d.Record).After(c.last) && !c.first.After(d.Record.At.Add(coldStartSpread))
		})
	}), nil
}

// platformCardTitle is the platform card's title and ask, the same at
// every filing, so a filing whose row failed finds its issue by it.
var platformCardTitle = cases.SourceBriefs[kernel.SourcePlatformDeaths](cases.BriefFacts{}).Title

// fileRepo is the repository a new card files on: the first of the
// repositories the deaths' cards stand on, newest first, then the
// configuration repository, that holds the bot's open issue of the card's
// title with no card, which a filing whose row failed left; else the
// first of them whose search answered. A repository whose search fails is
// passed over, and only when every search fails is the filing refused.
func (w *PlatformCard) fileRepo(ctx context.Context, deaths []kube.PodDeath, hit map[string]kernel.Task) (kernel.Repo, error) {
	var repos []kernel.Repo
	for _, d := range deaths {
		name := hit[d.TaskID].Repository
		if name == "" || slices.ContainsFunc(repos, func(r kernel.Repo) bool { return r.String() == name }) {
			continue
		}
		r, err := kernel.SplitRepo(name)
		if err != nil {
			return kernel.Repo{}, err
		}
		repos = append(repos, r)
	}
	if !slices.Contains(repos, w.Repo) {
		repos = append(repos, w.Repo)
	}
	var readable []kernel.Repo
	var errs []error
	for _, r := range repos {
		n, err := strandedIssue(ctx, w.Store, w.Forgejo, r, platformCardTitle)
		switch {
		case err != nil:
			log.Printf("platform card: %s is passed over for the filing: %s", r, MaskedErr(err))
			errs = append(errs, err)
		case n != 0:
			return r, nil
		default:
			readable = append(readable, r)
		}
	}
	if len(readable) == 0 {
		return kernel.Repo{}, errors.Join(errs...)
	}
	return readable[0], nil
}

// PlatformDeathsQuestion is the platform card's ask at its filing over
// deaths, newest first, on repository repo; hit holds the cards they hit by
// id. Its story names the deaths' span, which later deaths leave true.
func PlatformDeathsQuestion(deaths []kube.PodDeath, hit map[string]kernel.Task, repo string) cases.HumanQuestion {
	b := cases.SourceBriefs[kernel.SourcePlatformDeaths](cases.BriefFacts{})
	q := cases.HumanQuestion{Ask: b.Title, Why: b.Why, Choices: cases.Choices(cases.ActClose+"/"+cases.VariantNoted, cases.KeyPark)}
	q.Info = platformDeathsInfo(deaths, hit, repo, &q.Moments)
	if len(deaths) > 0 {
		newest, oldest := deaths[0].Record.At, deaths[len(deaths)-1].Record.At
		span := "at " + q.Moments.Say(newest, kernel.LayoutDay)
		if (kernel.Moment{At: oldest, Layout: kernel.LayoutDay}).Words() != (kernel.Moment{At: newest, Layout: kernel.LayoutDay}).Words() {
			span = "between " + q.Moments.Say(oldest, kernel.LayoutDay) + " and " + q.Moments.Say(newest, kernel.LayoutDay)
		}
		q.Happened = "The platform ended the factory's work " + textutil.Plural(len(deaths), "time", "times") + " " + span + "."
	}
	return q
}

// platformDeathsInfo is the platform card's face on repository repo: the
// count of deaths and the newest platformDeathsShown, one a line, the
// instants it names kept in said.
func platformDeathsInfo(deaths []kube.PodDeath, hit map[string]kernel.Task, repo string, said *kernel.Moments) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The platform ended the factory's work %s, newest first:\n\n", textutil.Plural(len(deaths), "time", "times"))
	for _, d := range deaths[:min(len(deaths), platformDeathsShown)] {
		b.WriteString("- " + platformDeathLine(d, hit[d.TaskID], repo, said) + "\n")
	}
	if more := len(deaths) - platformDeathsShown; more > 0 {
		fmt.Fprintf(&b, "- and %d more\n", more)
	}
	b.WriteString("\nWhile this card is open, its list in the console grows with each session, CI job or gate pod the platform ends, " +
		"and no second card is filed. No agent works it.")
	return b.String()
}

// platformDeathLine is death d as the card on repository repo lists it,
// its time kept in said; card is the card it hit, a card of another
// repository named with its repository.
func platformDeathLine(d kube.PodDeath, card kernel.Task, repo string, said *kernel.Moments) string {
	who := "a CI job"
	if d.Kind != "ci" {
		switch {
		case card.IssueNumber == 0:
			who = "a card"
		case card.Repository != repo:
			who = fmt.Sprintf("card %s#%d", card.Repository, card.IssueNumber)
		default:
			who = fmt.Sprintf("card #%d", card.IssueNumber)
		}
		if d.Kind == "gate" {
			who = "a gate of " + who
		}
	}
	return said.Say(d.Record.At, kernel.LayoutDay) + ", " + who + ": " + platformCause(d.Record)
}

// platformCause is what ended the pod, on its node when the record names
// one.
func platformCause(r kube.DeathRecord) string {
	if r.Node == "" {
		return r.Short()
	}
	return r.Short() + " on " + r.Node
}

// PlatformCards lists the platform cards, every repository's in any
// status, newest first.
func (s *ladderStore) PlatformCards(ctx context.Context) ([]kernel.Task, error) {
	return s.QueryTasks(ctx, `SELECT `+kernel.TaskColumns+` FROM tasks WHERE source = $1 ORDER BY created_at DESC, id DESC`, kernel.SourcePlatformDeaths)
}

// FacePlatformCard writes objective on platform card id and info on the
// card's newest ask of its own, with the moments said of info, in one
// transaction. A card that is no platform card is ErrNotFound.
func (s *ladderStore) FacePlatformCard(ctx context.Context, id, objective, info string, said kernel.Moments) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, SourceFaceSQL, id, objective, kernel.SourcePlatformDeaths, MomentsJSON(said.In(objective)))
	if err := OneRow(res, err, "platform card "+id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, AskInfoSQL, id, info, kernel.EventQuestionAsked, kernel.SourcePlatformDeaths, MomentsJSON(said)); err != nil {
		return err
	}
	return tx.Commit()
}
