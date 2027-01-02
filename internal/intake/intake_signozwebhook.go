package intake

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/robfig/cron/v3"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sanitize"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/telemetry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// refileAfter is how long after its card ended an alert that still fires from
// the same start files again: the card did not end its cause.
const refileAfter = 30 * time.Minute

// eventLabel, "true" on a rule, marks its firing as an event that
// happened, a Job's failure, not a state that holds: SigNoz's resolve only
// says the rule's window moved on, so it neither comments on nor ends the
// card.
const eventLabel = "event"

// The rules whose alerts carry eventLabel and whose reason a later fact
// shows gone (CloseGoneEvents): a Kubernetes Job failed, a provisioner
// refused a volume claim, a Flux HelmRelease failed or went back.
const (
	jobFailedAlert   = "Job failed"
	claimAlert       = "Volume claim not provisioned"
	helmReleaseAlert = "HelmRelease failed or went back"
)

// restartWindowAlert is the only rule a roll of the factory's own
// Deployments holds: k8s/alerts/5xx-rate.json's "alert". The
// restarts and roll-not-live rules are what a broken roll trips, so they
// file at once.
const restartWindowAlert = "5xx rate above 5 %"

// fluxAlert is FluxPass's alert: an environment whose Flux Kustomization
// applied once stands not Ready (roadmap 259).
const fluxAlert = "Kustomization not Ready"

// fluxPrefix starts a fluxAlert's fingerprint, flux/<namespace>/<name>,
// rolloutPrefix a stuck rollout's, rollout/<kind>/<namespace>/<name>
// (RolloutPass), runnerPrefix the CI spawner's, ci/<cause> (RunnerPass), and
// copyPrefix the copy's into the store, copy/<cause> (CopyPass), accountPrefix the
// store accounts', account/<cause> (AccountPass), and projectPrefix
// a project's whose file is gone, project/<name> (ProjectPass); SigNoz's
// fingerprints are hexadecimal.
const (
	fluxPrefix    = "flux/"
	rolloutPrefix = "rollout/"
	runnerPrefix  = "ci/"
	copyPrefix    = "copy/"
	accountPrefix = "account/"
	projectPrefix = alerts.ProjectPrefix
)

// fromFlux reports whether fingerprint is of an alert factoryd raises
// from Flux's status, not SigNoz's.
func fromFlux(fingerprint string) bool {
	return strings.HasPrefix(fingerprint, fluxPrefix) || strings.HasPrefix(fingerprint, rolloutPrefix)
}

// fromHold reports whether fingerprint is of an alert factoryd raises from a
// cause that it saw itself (holdPass).
func fromHold(fingerprint string) bool {
	return strings.HasPrefix(fingerprint, runnerPrefix) || strings.HasPrefix(fingerprint, copyPrefix) ||
		strings.HasPrefix(fingerprint, accountPrefix) || strings.HasPrefix(fingerprint, projectPrefix)
}

// fluxGrace is how long a Kustomization that applied once reads not
// Ready before its alert fires: ten of its one-minute reconciles, so a
// failure Flux's own retry heals (an API server or Forgejo blip) files
// nothing, while a broken environment files within the grace and a poll.
const fluxGrace = 10 * time.Minute

// SigNozAlert is one alert of a SigNoz v0.143.0 webhook notification (the
// Alertmanager v4 message).
type SigNozAlert struct {
	Status       string            `json:"status"` // firing | resolved
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
	// swept is SweepSigNoz's resolve, found rather than delivered: only
	// the issue of a task still running hears of it
	swept bool
}

// NamespaceLabeler reads a label of a namespace.
type NamespaceLabeler interface {
	NamespaceLabel(ctx context.Context, name, key string) (string, error)
}

// DeployedCommitReader reads the commit a Deployment of the factory's own
// namespace runs (PGStore over RollWatcher's rolls rows): the tree that
// was live when an alert on it fired. An intake wired with one pins a
// signal card's reproduction base at filing (roadmap 194).
type DeployedCommitReader interface {
	DeployedCommit(ctx context.Context, deployment string) (string, bool, error)
}

// FluxReader reads Flux's Kustomizations and HelmReleases (InClusterKube).
type FluxReader interface {
	KustomizationState(ctx context.Context, namespace, name string) (kube.FluxState, error)
	// FluxRollouts are the newest rollouts of Flux's objects.
	FluxRollouts(ctx context.Context) ([]kube.Rollout, error)
}

// rolloutHolds reports whether r's window holds an alert in namespace ns that
// starts at at: ns in r's Scope, at from Applied until RolloutSettle after
// Settled, RolloutCap after Applied at the latest.
func rolloutHolds(r kube.Rollout, at time.Time, ns string) bool {
	end := r.Applied.Add(alerts.RolloutCap)
	if !r.Settled.IsZero() && r.Settled.Add(alerts.RolloutSettle).Before(end) {
		end = r.Settled.Add(alerts.RolloutSettle)
	}
	return !r.Applied.IsZero() && (r.Scope == "" || r.Scope == ns) && !at.Before(r.Applied) && at.Before(end)
}

// JobReader lists the Jobs of a namespace, and reads a CronJob's uid and the
// state that the machinery of a part's move keeps (jobStopped).
type JobReader interface {
	// ConfigMapData is ErrNotFound for a ConfigMap that is gone.
	ConfigMapData(ctx context.Context, namespace, name string) (map[string]string, error)
	Jobs(ctx context.Context, namespace string) ([]kube.JobState, error)
	// CronJobUID is ErrNotFound for a CronJob that is gone.
	CronJobUID(ctx context.Context, namespace, name string) (string, error)
	// CronJobs lists the CronJobs of a namespace with their schedules.
	CronJobs(ctx context.Context, namespace string) ([]kube.CronJobState, error)
}

// ClaimReader lists the volume claims of a namespace (InClusterKube).
type ClaimReader interface {
	VolumeClaims(ctx context.Context, namespace string) ([]kube.VolumeClaim, error)
}

// AlertBook is what the alert intake keeps: the task rows it files and one
// alerts row per issue, found again by the alert's fingerprint.
type AlertBook interface {
	factoryd.Store
	MergeAlertDetail(ctx context.Context, id int64, detail map[string]any) error
	// JoinAlert writes a's task, detail and verdict on its row.
	JoinAlert(ctx context.Context, a alerts.Alert) error
	NewestAlertRows(ctx context.Context, kind, namespace string) ([]alerts.Alert, error)
	// CountFiring counts one more firing, at at, on the newest human card
	// case of card taskID, whatever its status, and answers the firings
	// counted, its first included; 0 for a card with no such case.
	CountFiring(ctx context.Context, taskID, at string) (int, error)
	// StartFiring and EndFiring record each firing, one that files no card
	// too; FiringsSince, SetFiringAnalysis, RuleAnalysis and RuleCards are what
	// RepetitionPass weighs a rule by and keeps.
	StartFiring(ctx context.Context, f alerts.Firing) error
	EndFiring(ctx context.Context, fingerprint string, at time.Time) error
	FiringsSince(ctx context.Context, since time.Time) ([]alerts.Firing, error)
	SetFiringAnalysis(ctx context.Context, id int64, taskID string) error
	RuleAnalysis(ctx context.Context, repository, rule, cause string) (kernel.Task, error)
	RuleCards(ctx context.Context, repository, rule string, since time.Time) ([]string, error)
	// FiledAlert is the newest alert of rule in namespace that a card was filed
	// for, StartCards the cards of one firing, and OpenAlertCards the human cards
	// that wait with an open alert.
	FiledAlert(ctx context.Context, rule, namespace string) (alerts.Alert, kernel.Task, bool, error)
	StartCards(ctx context.Context, fingerprint, at string) ([]kernel.Task, error)
	OpenAlertCards(ctx context.Context) ([]kernel.Task, error)
	// MovingPart is the part's move whose window holds at, the zero value for
	// none.
	MovingPart(ctx context.Context, at time.Time) (factoryd.PartMoving, error)
	CloseClearedCard(ctx context.Context, taskID, note string) error
	// CloserOf is who ended the card with an answer, "" for none.
	CloserOf(ctx context.Context, taskID string) (string, error)
	// SetAskFace writes card t's objective and why line, merges facts into
	// its live case caseID and stores face on its ask row, in one
	// transaction.
	SetAskFace(ctx context.Context, t kernel.Task, caseID int64, facts, face map[string]any) error
}

// AlertIntake serves POST /webhooks/signoz, SigNoz's webhook channel
// factoryd (basic auth from secret signoz-webhook). An alert's namespace
// (namespaceOf) names the project through the namespace's factory/project
// label;
// the first firing of a fingerprint files a bug issue on the project's
// repository as the bot and starts its task, a later firing is a comment
// on it while the task runs and a new issue once it ended, and a resolve
// is a comment. An alert no project owns is logged and dropped. A firing
// that starts inside the window of a rollout or of a part's move is held,
// filed only if it still fires once no window holds (fileUnlessHeld), and so is
// each firing of a rule with a hold (alerts.CardHold). FluxPass takes factoryd's
// own alert of a broken environment the same way, RolloutPass a stuck
// rollout's and RunnerPass the CI runner pods', and SweepSigNoz resolves
// the rows SigNoz no longer lists, so the alerts rows are the one answer
// to whether an alert fires.
type AlertIntake struct {
	User, Password string
	Namespaces     NamespaceLabeler
	Projects       factoryd.ProjectReader
	Store          AlertBook
	Forgejo        *forge.Forgejo
	Workflows      factoryd.Workflows
	// Timeline records the events of the cards it files.
	Timeline *factoryd.Timeline
	Budget   func() policy.Budget
	// Kube reads a roll target's Deployment, to tell a restartWindowAlert
	// inside its roll's window from a real one (item 127). Namespace is
	// the factory's own namespace, the one those Deployments run in. An
	// intake serving that namespace must name Kube: take answers a plain
	// error on this rule rather than dereference a nil reader.
	Kube      factoryd.DeploymentReader
	Namespace string
	// Health reads the alerting service's Deployment into the card it
	// files; nil = the card carries no such section.
	Health factoryd.DeploymentHealthReader
	// Rolls reads the deployed build's commit of a Deployment of the
	// factory's own namespace (Namespace), from the rolls the same
	// factoryd records: a signal card's filing pins it as the task's
	// reproduction base (roadmap 194). nil = the base is main's head at
	// the filing.
	Rolls DeployedCommitReader
	// LinkHosts is the policy's link_hosts, besides the Forgejo host and a
	// project's own environment hosts, allowed unmangled in a posted alert.
	LinkHosts func() []string
	// Flux reads the Kustomizations FluxPass watches and the rollouts
	// whose windows hold alerts: the platform's every alert, a project
	// environment's its namespace's, and whose HelmReleases' readiness
	// closes their event cards; nil = no Flux rollout holds one.
	Flux FluxReader
	// Jobs reads the Jobs of a namespace and Claims its volume claims, for
	// CloseGoneEvents; nil = no such card closes.
	Jobs   JobReader
	Claims ClaimReader
	// SigNoz lists the alerts SigNoz holds firing, for SweepSigNoz.
	SigNoz AlertSource
	// Spans counts the error spans of an alert's service for its card;
	// nil lists none.
	Spans ErrorSpanReader
	// Metrics counts the cards a clear or a gone event closes; nil counts
	// none.
	Metrics *telemetry.Metrics

	// one notification at a time: two deliveries of a new fingerprint
	// file one issue
	mu        sync.Mutex
	projectOf map[string]string // namespace -> its factory/project label
	// a fluxAlert's fingerprint -> its first False read since the last Ready
	fluxSince map[string]time.Time
}

func (in *AlertIntake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	user, password, ok := r.BasicAuth()
	if !ok || in.Password == "" ||
		subtle.ConstantTimeCompare([]byte(user), []byte(in.User)) != 1 ||
		subtle.ConstantTimeCompare([]byte(password), []byte(in.Password)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="factoryd"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var msg struct {
		Alerts []SigNozAlert `json:"alerts"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&msg); err != nil {
		http.Error(w, "bad body: "+err.Error(), http.StatusBadRequest)
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	var errs []error
	for _, a := range msg.Alerts {
		if err := in.take(r.Context(), a, time.Now()); err != nil {
			if row, seen, rerr := in.Store.AlertByFingerprint(r.Context(), alerts.AlertSigNoz, a.Fingerprint); rerr == nil &&
				seen && in.replays(r.Context(), row, a) {
				// The failure sits after the alerts row, the dedupe key, was
				// written: whatever step of the delivery is left — the filing
				// under the row's task id, the fired-again comment on its
				// running task's issue, the resolve — a later delivery of the
				// firing walks again, and the sweep finishes a filing or a
				// resolve left behind. Answering 5xx here made SigNoz
				// redeliver the failure again and again, every retry another
				// 5xx request on factoryd, until the 5xx-rate rule fired on
				// factoryd itself (8 of 141 requests,
				// 2026-10-16T16:04:45Z). Accepted, not failed: the 5xx stays
				// for a failure before the row — the project read, the
				// insert — whose only repair is SigNoz's redelivery.
				log.Printf("signoz webhook: alert %s: %v: the row is written, a redelivery or the sweep finishes it", strconv.Quote(a.Fingerprint), err) // #nosec G706 -- strconv.Quote escapes the alert's text
				continue
			}
			errs = append(errs, fmt.Errorf("alert %s: %w", strconv.Quote(a.Fingerprint), err))
		}
	}
	if err := errors.Join(errs...); err != nil {
		// SigNoz sends the notification again on a 5xx, the repair for a
		// failure before the alerts row was written: after the row, a 5xx
		// only adds factoryd's own failed requests without adding repair
		log.Printf("signoz webhook: %v", err) // #nosec G706 -- strconv.Quote escapes the alert's text
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// replays reports whether alert a's failed delivery already wrote the
// durable state its remaining work replays against: its alerts row, the
// dedupe key, found as row. A resolve only finishes that row, whatever
// step of it failed, and a firing of the row's own start replays against
// it — an unfiled filing continued under the row's task id, a refile of a
// firing its task did not end tried again; the fired-again comment on the
// issue of the row's still-running task is posted by the next delivery of
// the firing. A delivery that files anew — no row, or a start of its own
// once the row's task ended — repairs only through SigNoz's redelivery,
// which the 5xx asks for; a task read that itself fails cannot tell the
// two apart, so the delivery fails for its redelivery.
func (in *AlertIntake) replays(ctx context.Context, row alerts.Alert, a SigNozAlert) bool {
	if a.Status == "resolved" || row.Detail["starts_at"] == alerts.Stamp(a.StartsAt) {
		return true
	}
	t, filed, err := in.Store.Task(ctx, row.TaskID)
	return err == nil && filed && row.Detail["issue"] != nil && !kernel.Final(t.Status)
}

// take judges alert a at now, the time of its delivery or of the pass that
// found it.
func (in *AlertIntake) take(ctx context.Context, a SigNozAlert, now time.Time) error {
	name, ns := a.Labels["alertname"], namespaceOf(a.Labels)
	p, ok, err := in.project(ctx, ns)
	if err != nil {
		return err
	}
	// a resolve still closes the row of a project gone since it fired
	if (!ok && a.Status != "resolved") || a.Fingerprint == "" {
		log.Printf("signoz webhook: alert %s in namespace %s: no project owns it, dropped", strconv.Quote(name), strconv.Quote(ns)) // #nosec G706 -- quoted
		return nil
	}
	// The roll targets' Deployments are only read to judge the
	// restart-window rule, and an intake that serves this rule's namespace
	// must name that reader: without one there is nothing to judge on, so
	// the delivery fails plainly instead of dereferencing the nil reader.
	// The panic raised there answered the empty 500 SigNoz could not read
	// and retried until this very rule fired on factoryd's own 5xx share.
	if in.Kube == nil && name == restartWindowAlert && ns == in.Namespace {
		return fmt.Errorf("alert %s in namespace %s: no Deployment reader wired, cannot tell a roll's restart window from a real firing",
			strconv.Quote(name), strconv.Quote(ns))
	}
	row, seen, err := in.Store.AlertByFingerprint(ctx, alerts.AlertSigNoz, a.Fingerprint)
	if err != nil {
		return err
	}
	t, filed, err := in.Store.Task(ctx, row.TaskID)
	if err != nil {
		return err
	}
	if a.Status == "resolved" {
		if err := in.Store.EndFiring(ctx, a.Fingerprint, a.EndsAt); err != nil {
			return err
		}
		// the row is resolved even when its filing failed, so it no longer
		// fires; its issue, if its project still owns one, hears of it,
		// unless a sweep found the resolve after the task ended, a human
		// card ended, which said the clear itself, or the alert is an event
		at := alerts.Stamp(a.EndsAt)
		if !seen || row.Detail["resolved_at"] == at {
			return nil
		}
		if !filed && row.Held() && row.Detail["job_hold"] != nil {
			// it ended before the CronJob's next run decided it: judged now
			if err := in.judgeHeldJob(ctx, row, p, ns, a.EndsAt, false); err != nil {
				return err
			}
			return in.Store.MergeAlertDetail(ctx, row.ID, map[string]any{"resolved_at": at})
		}
		if !filed && row.Held() {
			// it ended before its window or its rule's hold let it file
			return in.Store.ResolveAlert(ctx, row.ID, alerts.AlertSigNoz, alerts.VerdictNoise, "factoryd", map[string]any{"resolved_at": at})
		}
		var series []alerts.Alert
		if filed && !row.Joined() {
			if series, err = in.cardSeries(ctx, t.ID, row.Fingerprint, map[string]any{"resolved_at": at}); err != nil {
				return err
			}
		}
		// the card first: a failure here leaves the row unresolved, so the
		// next delivery or the sweep walks the whole resolve again
		closed := false
		if filed && t.Kind == "human" && !kernel.Final(t.Status) && !row.Event() && !row.Joined() {
			if closed, err = in.cleared(ctx, t, p, series, a.EndsAt); err != nil {
				return err
			}
		}
		if filed && ok && t.IssueNumber != 0 && !closed && !(kernel.Final(t.Status) && (a.swept || t.Kind == "human")) && row.Detail["event"] != true {
			msg := "Resolved at " + at
			switch {
			case row.Joined():
				msg = "The alert \u201c" + row.Source + "\u201d, which joined this card, resolved at " + at
			case len(series) > 1:
				msg += " for " + seriesName(row, seriesKeys(series))
			}
			if err := in.comment(ctx, t, msg, "resolved "+a.Fingerprint+" "+at); err != nil {
				return err
			}
		}
		return in.Store.MergeAlertDetail(ctx, row.ID, map[string]any{"resolved_at": at})
	}
	at := alerts.Stamp(a.StartsAt)
	if err := in.Store.StartFiring(ctx, firingOf(a, p)); err != nil {
		return err
	}
	if !seen {
		return in.fileUnlessHeld(ctx, a, p, ns, at, name, now)
	}
	if !filed {
		switch {
		case row.Detail["starts_at"] != at:
			// Alertmanager's fingerprint hashes the alert's label set, the
			// same across every firing of this rule in this namespace, so a
			// later, distinct start is not this row's redelivery: judged
			// again rather than trusted on the strength of the row's verdict
			// or filed under the task its failed filing never made. A held
			// row's firing ended unfiled.
			if row.Held() {
				if err := in.Store.ResolveAlert(ctx, row.ID, alerts.AlertSigNoz, alerts.VerdictNoise, "factoryd", map[string]any{}); err != nil {
					return err
				}
			}
			return in.fileUnlessHeld(ctx, a, p, ns, at, name, now)
		case row.Verdict != "":
			// the exact same firing redelivered: nothing
			return nil
		case row.Detail["job_hold"] != nil:
			// held for the CronJob's next run: filed once it does not complete
			return in.judgeHeldJob(ctx, row, p, ns, now, true)
		case row.Held():
			// filed once neither a window nor the rule's hold holds now
			until, _ := time.Parse(time.RFC3339, fmt.Sprint(row.Detail["card_hold"])) // no hold of its own: the zero time
			if _, open, err := in.windowAt(ctx, now, name, ns); err != nil || open || now.Before(until) {
				return err
			}
			return in.fileHeld(ctx, a, p, ns, row)
		}
		// an earlier delivery wrote the row and failed before its task
		// was filed: file it now, under the row's task id
		return in.fileTask(ctx, a, p, ns, row)
	}
	if row.Detail["starts_at"] == at {
		// the same firing again (Alertmanager resends a group's every
		// alert): nothing, unless its card ended a while ago and it still
		// fires. An event has no clear: it files again once, and not after a
		// human card of its own, which its later fact or a human ended
		if !kernel.Final(t.Status) || t.FinishedAt == nil || now.Sub(*t.FinishedAt) <= refileAfter ||
			row.Event() && (row.Detail["refiled"] == true || t.Kind == "human" && !row.Joined()) {
			return nil
		}
		if human, err := in.endedByHuman(ctx, row, t); err != nil || human {
			return err
		}
		return in.file(ctx, a, p, ns, at, true)
	}
	if !kernel.Final(t.Status) && !row.Joined() {
		// the card first, as a resolve's, whatever the row says: a resolve
		// whose comment failed wrote the card and not the row
		if err := in.repeat(ctx, a, p, ns, at, t, false); err != nil {
			return err
		}
		return in.Store.MergeAlertDetail(ctx, row.ID, map[string]any{"starts_at": at})
	}
	// the fingerprint's task already closed, or it stood on another rule's
	// card, which said nothing of this firing: a roll can retrigger this same
	// fingerprint (item 127, fix round 2), so it is judged again rather than
	// filed outright
	return in.fileUnlessHeld(ctx, a, p, ns, at, name, now)
}

// firingOf is the firing a of project p as the table of firings keeps it: an
// event's cause apart from the rule's others.
func firingOf(a SigNozAlert, p kernel.Project) alerts.Firing {
	f := alerts.Firing{Repository: p.Repository, Rule: textutil.OneLine(a.Labels["alertname"]), Fingerprint: a.Fingerprint, StartedAt: a.StartsAt, Event: a.Labels[eventLabel] == "true"}
	if f.Event {
		b, _ := json.Marshal(cause(f.Rule, a.Labels)) // a map of strings marshals, its keys sorted
		f.Cause = string(b)
	}
	return f
}

// endedByHuman reports whether a human ended card t of row with an answer, which
// decides its alert too: the alert files no card again while it fires. A bare
// close of the issue gives no reason, so it decides nothing. An alert that joined
// t as the same cause was no part of that decision, and a merged change is none.
func (in *AlertIntake) endedByHuman(ctx context.Context, row alerts.Alert, t kernel.Task) (bool, error) {
	if row.Joined() || t.Kind != "human" && t.Status != "closed" {
		return false, nil
	}
	return in.answeredByHuman(ctx, t)
}

// answeredByHuman reports whether a human's answer ended card t.
func (in *AlertIntake) answeredByHuman(ctx context.Context, t kernel.Task) (bool, error) {
	who, err := in.Store.CloserOf(ctx, t.ID)
	return who != "" && !slices.Contains([]string{kernel.FactoryDecider, kernel.ChatUser, kernel.CheckinDecider, in.Forgejo.BotUser}, who), err
}

// comment posts msg on card t's issue, once for mark.
func (in *AlertIntake) comment(ctx context.Context, t kernel.Task, msg, mark string) error {
	repo, err := kernel.SplitRepo(t.Repository)
	if err == nil {
		_, err = in.Forgejo.CommentMarked(ctx, repo.Owner, repo.Name, t.IssueNumber, msg, mark)
	}
	return err
}

// FluxPass raises fluxAlert, through take as a SigNoz alert would, on each
// environment of factory project p whose Kustomization applied once and
// has read False for fluxGrace, with Flux's message and the action, and
// resolves it once the Kustomization is Ready again (roadmap 259). A path
// no green build wrote never applied, so it raises none; Unknown, Flux
// mid-reconcile, changes nothing. A fired alert's start is its alerts
// row's, so a restart of factoryd neither fires it anew nor misses its
// resolve.
func (in *AlertIntake) FluxPass(ctx context.Context, p kernel.Project, now time.Time) {
	for _, e := range p.Environments {
		s, err := in.Flux.KustomizationState(ctx, e.Namespace, p.Name)
		if err == nil {
			err = in.flux(ctx, p.Name, e, s, now)
		}
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			log.Printf("project %s: %s flux alert: %v", p.Name, e.Namespace, err)
		}
	}
}

// flux is FluxPass on environment e, whose Kustomization name reads s.
func (in *AlertIntake) flux(ctx context.Context, name string, e kernel.Environment, s kube.FluxState, now time.Time) error {
	fp := fluxPrefix + e.Namespace + "/" + name
	in.mu.Lock()
	defer in.mu.Unlock()
	row, _, err := in.Store.AlertByFingerprint(ctx, alerts.AlertSigNoz, fp)
	if err != nil {
		return err
	}
	start, open := factoryd.FiringSince(row)
	a := SigNozAlert{Status: "firing", StartsAt: start, Fingerprint: fp,
		Labels: map[string]string{"alertname": fluxAlert, "namespace": e.Namespace, "path": e.Path, "kustomization": name},
		Annotations: map[string]string{"value": s.Message, "applied": s.Applied,
			"action": "fix on main what Flux's message names: main's green builds write " + e.Path + " to the deploy branch, " +
				"which Flux applies to " + e.Namespace + ". A cause outside the repository is a question for a human."}}
	switch {
	case s.Ready == "True":
		delete(in.fluxSince, fp)
		if !open {
			return nil
		}
		a.Status, a.EndsAt = "resolved", now
	case s.Ready != "False":
		return nil
	case s.Applied == "":
		delete(in.fluxSince, fp)
		return nil
	case !open:
		since, ok := in.fluxSince[fp]
		if !ok {
			if in.fluxSince == nil {
				in.fluxSince = map[string]time.Time{}
			}
			in.fluxSince[fp] = now
			return nil
		}
		if now.Sub(since) < fluxGrace {
			return nil
		}
		a.StartsAt = since
	}
	return in.take(ctx, a, now)
}

// SweepSigNoz resolves, through take as its lost resolve delivery would
// have, each SigNoz alerts row that still fires while SigNoz no longer
// lists its fingerprint as active, so a row stays true to SigNoz (the rows
// of the alerts factoryd raises are FluxPass's, RolloutPass's and
// holdPass's). The issue of a finished task hears
// nothing, so the stale rows a first sweep finds resolve quietly and only
// a running card's issue gets the comment. A held row SigNoz still lists
// goes to take as its redelivery would, which files it once no rollout's
// window holds now, and so does a row whose filing failed after it was
// written: the webhook accepts that delivery, this sweep is its repair. An alert
// that outlives its card goes there as well. A
// list whose active alerts carry no fingerprint cannot
// be matched and resolves nothing. The rows are read before the list, so a
// row filed meanwhile waits for the next sweep.
func (in *AlertIntake) SweepSigNoz(ctx context.Context, now time.Time) error {
	rows, err := in.Store.NewestAlertRows(ctx, alerts.AlertSigNoz, "")
	if err != nil {
		return err
	}
	live, err := in.SigNoz.FiringAlerts(ctx)
	if err != nil {
		return fmt.Errorf("signoz: %w", err)
	}
	active := map[string]FiringAlert{}
	for _, a := range live {
		if a.Status.State != "active" {
			continue
		}
		fp := cmp.Or(a.Fingerprint, a.Labels["fingerprint"])
		if fp == "" {
			return fmt.Errorf("signoz lists the active alert %s without a fingerprint: no row resolved", strconv.Quote(a.Labels["alertname"]))
		}
		active[fp] = a
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	var errs []error
	for _, row := range rows {
		f, listed := active[row.Fingerprint]
		var a SigNozAlert
		switch _, firing := factoryd.FiringSince(row); {
		case !firing || fromFlux(row.Fingerprint) || fromHold(row.Fingerprint):
			continue
		case !listed:
			ns, _ := row.Detail["namespace"].(string)
			a = SigNozAlert{Status: "resolved", EndsAt: now, Fingerprint: row.Fingerprint,
				Labels: map[string]string{"alertname": row.Source, "namespace": ns}, swept: true}
		case row.Held() || row.Detail["starts_at"] == alerts.Stamp(f.StartsAt):
			// held, a filing that failed after its row was written, or a card
			// that ended: taken as its redelivery would, which files it
			a = SigNozAlert{Status: "firing", Labels: f.Labels, Annotations: f.Annotations, StartsAt: f.StartsAt,
				GeneratorURL: f.GeneratorURL, Fingerprint: row.Fingerprint}
		default:
			continue
		}
		if err := in.take(ctx, a, now); err != nil {
			errs = append(errs, fmt.Errorf("alert %s: %w", strconv.Quote(row.Fingerprint), err))
		}
	}
	return errors.Join(errs...)
}

// cardSeries are the series of card taskID's alert (CardAlerts), the
// series of fingerprint read with detail, the delivery the caller takes
// before its row records it.
func (in *AlertIntake) cardSeries(ctx context.Context, taskID, fingerprint string, detail map[string]any) ([]alerts.Alert, error) {
	series, err := in.Store.CardAlerts(ctx, taskID)
	for i, s := range series {
		if s.Fingerprint == fingerprint {
			series[i].Detail = maps.Clone(s.Detail)
			maps.Copy(series[i].Detail, detail)
		}
	}
	return series, err
}

// ClearPass ends each open human card whose alerts are all resolved, at any
// rung, with when they fired and when they cleared: the clear of one may have
// come while Forgejo did not answer. An event has no clear (CloseGoneEvents).
func (in *AlertIntake) ClearPass(ctx context.Context) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	cards, err := in.Store.OpenAlertCards(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range cards {
		series, err := in.Store.CardAlerts(ctx, t.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var until time.Time
		for _, s := range series {
			if at, err := time.Parse(time.RFC3339, fmt.Sprint(s.Detail["resolved_at"])); err == nil && at.After(until) {
				until = at
			}
		}
		if until.IsZero() || factoryd.AlertFires(series) {
			continue
		}
		if _, err := in.cleared(ctx, t, kernel.Project{}, series, until); err != nil {
			errs = append(errs, fmt.Errorf("card %s: %w", cases.CardLogName(t), err))
		}
	}
	return errors.Join(errs...)
}

// cleared takes the resolve at until of row on live human card t of
// project p, whose alert's series are series, row's among them read as
// resolved. While another series fires, the card's story says which. Once
// none does, the card closes itself wherever it waits, with when its alert
// fired and when it cleared. It reports whether the card closed.
func (in *AlertIntake) cleared(ctx context.Context, t kernel.Task, p kernel.Project, series []alerts.Alert, until time.Time) (bool, error) {
	if len(series) == 0 {
		return false, nil
	}
	ns, _ := series[0].Detail["namespace"].(string)
	if factoryd.AlertFires(series) {
		a := ruleAlert(series)
		q := AlertQuestion(a, p.Name, ns, AlertHumanWhy(p, a), "")
		q.Happened = seriesLine(series, &q.Moments)
		return false, in.alertOnCard(ctx, t, p, q)
	}
	from := ruleAlert(series).StartsAt
	on := ""
	if len(series) > 1 {
		on = fmt.Sprintf(" on %d series", len(series))
	}
	var said kernel.Moments
	now := time.Now()
	sentence := fmt.Sprintf("The alert fired%s from %s until %s.", on, said.Say(from, carddigest.ResetLayout(from, now)), said.Say(until, carddigest.ResetLayout(until, now)))
	span := fmt.Sprintf("fired%s from %s until %s", on, alerts.Stamp(from), alerts.Stamp(until))
	return true, in.closeQuiet(ctx, t, sentence, said, "the alert "+span, "The alert "+span+". The card closes.")
}

// ruleAlert is the alert the series of one card's rule have in common:
// the labels every series carries alike, the first series' fingerprint
// and the earliest start.
func ruleAlert(series []alerts.Alert) SigNozAlert {
	a := SigNozAlert{Labels: rowLabels(series[0]), Fingerprint: series[0].Fingerprint}
	for _, s := range series {
		l := rowLabels(s)
		maps.DeleteFunc(a.Labels, func(k, v string) bool { return l[k] != v })
		if start, err := time.Parse(time.RFC3339, fmt.Sprint(s.Detail["starts_at"])); err == nil && (a.StartsAt.IsZero() || start.Before(a.StartsAt)) {
			a.StartsAt = start
		}
	}
	return a
}

// seriesKeys are the labels that tell series apart: those whose values
// differ between them, sorted.
func seriesKeys(series []alerts.Alert) []string {
	var keys []string
	common := ruleAlert(series).Labels
	for _, s := range series {
		for k := range rowLabels(s) {
			if _, same := common[k]; !same && !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

// seriesName is series s by its labels of keys, "k=v" each; its
// fingerprint when it has none of them.
func seriesName(s alerts.Alert, keys []string) string {
	var parts []string
	l := rowLabels(s)
	for _, k := range keys {
		if v, ok := l[k]; ok {
			parts = append(parts, textutil.OneLine(k)+"="+textutil.OneLine(v))
		}
	}
	if len(parts) == 0 {
		return textutil.OneLine(s.Fingerprint)
	}
	return strings.Join(parts, " ")
}

// seriesLine is the story line of a card whose rule fires on several
// series: since when it fires, on how many series, which, and when each
// cleared that no longer fires; the moments it says kept in said.
func seriesLine(series []alerts.Alert, said *kernel.Moments) string {
	keys := seriesKeys(series)
	var since time.Time
	var firing, cleared []string
	for _, s := range series {
		if start, ok := factoryd.FiringSince(s); ok {
			firing = append(firing, seriesName(s, keys))
			if since.IsZero() || start.Before(since) {
				since = start
			}
			continue
		}
		at, _ := time.Parse(time.RFC3339, fmt.Sprint(s.Detail["resolved_at"]))
		cleared = append(cleared, seriesName(s, keys)+" cleared at "+said.Say(at, kernel.LayoutWords))
	}
	of := fmt.Sprintf("%d series", len(series))
	if len(cleared) > 0 {
		of = fmt.Sprintf("%d of %d series", len(firing), len(series))
	}
	line := "It has fired since " + said.Say(since, kernel.LayoutWords) + " on " + of + ": " + strings.Join(firing, ", ")
	return strings.Join(append([]string{line}, cleared...), "; ") + "."
}

// closeQuiet closes human card t: its live ask is withdrawn for sentence,
// which names the moments said, and its end records reason and note (endCard).
func (in *AlertIntake) closeQuiet(ctx context.Context, t kernel.Task, sentence string, said kernel.Moments, reason, note string) error {
	if err := in.Timeline.WithdrawAsk(ctx, t, sentence, said); err != nil {
		return err
	}
	return in.endCard(ctx, t, reason, note)
}

// endCard judges the open rows of human card t unjudged by factoryd and
// closes the card, recording why as the end's reason and the note as the
// issue's last comment, the card storing the note's first sentence as why
// it closed. A card that left its wait meanwhile stays as it is. The store
// keeps the close that the issue is owed in the same write, so the heal pass
// finishes one that Forgejo did not take (HealFactoryCloses).
func (in *AlertIntake) endCard(ctx context.Context, t kernel.Task, reason, note string) error {
	if err := in.Store.CloseClearedCard(ctx, t.ID, note); err != nil {
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		return err
	}
	factoryd.CountOutcome(ctx, in.Metrics, in.Store, t, "closed")
	forge.MirrorTaskState(ctx, in.Forgejo, t, "closed")
	factoryd.TaskEnded(ctx, in.Timeline, in.Store, in.Forgejo, in.Workflows, t, "closed", reason)
	return factoryd.CloseIssueAsFactory(ctx, in.Store, in.Forgejo, t, note)
}

// CloseGoneEvents closes the human card of each event alert (eventLabel)
// whose reason a later fact shows gone. A Job failed card closes when the
// failed Job's CronJob has completed a later run: a Job owned by the same
// CronJob (kind, name and uid) as the failed Job, started after it started,
// and completed. The next success is the proof that the job works again,
// and the note on the card names the earliest such run. When the failed Job
// is gone from the cluster, the CronJob its name says (read now) and the
// alert's start stand for it. A Volume claim not provisioned card closes
// once its claim is bound or gone, a HelmRelease failed or went back card
// once Flux reads the HelmRelease Ready for its generation or it is gone,
// whoever acted on it meanwhile. A card a person closed, a
// reason that still holds and an event of any other rule are left as they
// are: Premium served by another model has no fact factoryd could read
// without naming the model behind premium. Each namespace's Jobs and
// claims, and Flux's rollouts, are read once per pass.
func (in *AlertIntake) CloseGoneEvents(ctx context.Context) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	rows, err := in.Store.NewestAlertRows(ctx, alerts.AlertSigNoz, "")
	if err != nil {
		return err
	}
	jobsOf := readOnce("Jobs", func(ns string) ([]kube.JobState, error) { return in.Jobs.Jobs(ctx, ns) })
	claimsOf := readOnce("volume claims", func(ns string) ([]kube.VolumeClaim, error) { return in.Claims.VolumeClaims(ctx, ns) })
	rollouts := readOnce("Flux rollouts", func(string) ([]kube.Rollout, error) { return in.fluxRollouts(ctx) })
	claimGone := func(name, ns string) (string, error) {
		claims, err := claimsOf(ns)
		switch i := slices.IndexFunc(claims, func(c kube.VolumeClaim) bool { return c.Name == name }); {
		case err != nil:
			return "", err
		case i < 0:
			return fmt.Sprintf("The volume claim %s in %s is gone.", name, ns), nil
		case claims[i].Phase == "Bound":
			return fmt.Sprintf("The volume claim %s in %s is bound.", name, ns), nil
		}
		return "", nil
	}
	releaseGone := func(name, ns string) (string, error) {
		rs, err := rollouts("")
		switch i := slices.IndexFunc(rs, func(r kube.Rollout) bool { return r.Kind == "HelmRelease" && r.Namespace == ns && r.Name == name }); {
		case err != nil:
			return "", err
		case i < 0:
			return fmt.Sprintf("The HelmRelease %s in %s is gone.", name, ns), nil
		case rs[i].Ready:
			return fmt.Sprintf("Flux reads the HelmRelease %s in %s Ready since %s.", name, ns, alerts.Stamp(rs[i].Settled)), nil
		}
		return "", nil
	}
	var errs []error
	for _, row := range rows {
		if row.Verdict != "" || !row.Event() {
			continue
		}
		var err error
		switch {
		case row.Source == jobFailedAlert && in.Jobs != nil:
			err = in.closeCompletedJob(ctx, row, jobsOf)
		case row.Source == claimAlert && in.Claims != nil:
			err = in.closeWhenGone(ctx, row, claimGone)
		case row.Source == helmReleaseAlert && in.Flux != nil:
			err = in.closeWhenGone(ctx, row, releaseGone)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("alert %s: %w", strconv.Quote(row.Fingerprint), err))
		}
	}
	return errors.Join(errs...)
}

// readOnce is read of each namespace, read once and kept for the pass;
// what names it in an error.
func readOnce[T any](what string, read func(ns string) ([]T, error)) func(ns string) ([]T, error) {
	listed := map[string][]T{}
	return func(ns string) ([]T, error) {
		if v, ok := listed[ns]; ok {
			return v, nil
		}
		v, err := read(ns)
		if err != nil {
			return nil, fmt.Errorf("the %s of %s: %w", what, cmp.Or(ns, "the cluster"), err)
		}
		listed[ns] = v
		return v, nil
	}
}

// closeWhenGone closes the human card of event row once gone, given the
// object its k8s.object.name label names and the row's namespace, says in
// a sentence that its reason is gone; "" leaves the card.
func (in *AlertIntake) closeWhenGone(ctx context.Context, row alerts.Alert, gone func(name, ns string) (string, error)) error {
	t, ok, err := in.Store.Task(ctx, row.TaskID)
	if err != nil || !ok || t.Kind != "human" || !slices.Contains(cases.HumanCardWaits, t.Status) {
		return err
	}
	name := rowLabel(row, "k8s.object.name")
	ns, _ := row.Detail["namespace"].(string)
	if name == "" || ns == "" {
		return nil
	}
	why, err := gone(name, ns)
	if err != nil || why == "" {
		return err
	}
	return in.closeQuiet(ctx, t, why, nil, factoryd.Clause(why), why+" The card closes.")
}

// closeCompletedJob closes the human card of row, a failed Job, once its CronJob
// completed a later run.
func (in *AlertIntake) closeCompletedJob(ctx context.Context, row alerts.Alert, jobsOf func(string) ([]kube.JobState, error)) error {
	t, ok, err := in.Store.Task(ctx, row.TaskID)
	if err != nil || !ok || t.Kind != "human" || !slices.Contains(cases.HumanCardWaits, t.Status) {
		return err
	}
	name := rowLabel(row, "k8s.object.name")
	ns, _ := row.Detail["namespace"].(string)
	if name == "" || ns == "" {
		return nil
	}
	startsAt, _ := time.Parse(time.RFC3339, fmt.Sprint(row.Detail["starts_at"]))
	owner, failedAt, err := in.failedRun(ctx, ns, name, startsAt, jobsOf)
	if err != nil || owner.UID == "" || failedAt.IsZero() {
		return err
	}
	jobs, err := jobsOf(ns)
	if err != nil {
		return err
	}
	next := laterCompleted(jobs, owner, failedAt)
	if stopped, err := in.jobStopped(ctx, ns); err != nil || stopped || next.Name == "" {
		return err
	}
	note := fmt.Sprintf("The CronJob %s ran again after the failed Job %s: Job %s completed at %s. The card closes.",
		owner.Name, name, next.Name, alerts.Stamp(next.Completed))
	return in.endCard(ctx, t, "the CronJob "+owner.Name+" completed Job "+next.Name, note)
}

// failedRun is the CronJob that owns the failed Job name of namespace ns
// and when the Job started, the zero owner for a Job no CronJob owns. When
// the CronJob's history limit deleted the Job, the CronJob the name says
// (its uid read now) and the alert's start, startsAt, stand for them.
func (in *AlertIntake) failedRun(ctx context.Context, ns, name string, startsAt time.Time, jobsOf func(string) ([]kube.JobState, error)) (kube.JobOwner, time.Time, error) {
	jobs, err := jobsOf(ns)
	if err != nil {
		return kube.JobOwner{}, time.Time{}, err
	}
	if i := slices.IndexFunc(jobs, func(j kube.JobState) bool { return j.Name == name }); i >= 0 {
		return jobs[i].Owner, jobs[i].Started, nil
	}
	cron := cronJobOf(name)
	if cron == "" {
		return kube.JobOwner{}, time.Time{}, nil
	}
	uid, err := in.Jobs.CronJobUID(ctx, ns, cron)
	if errors.Is(err, kernel.ErrNotFound) {
		return kube.JobOwner{}, time.Time{}, nil
	}
	if err != nil {
		return kube.JobOwner{}, time.Time{}, fmt.Errorf("the CronJob %s in %s: %w", cron, ns, err)
	}
	return kube.JobOwner{Name: cron, UID: uid}, startsAt, nil
}

// laterCompleted is the earliest Job of owner that started after failedAt
// and completed, the zero Job for none: the proof that the CronJob works
// again, the one judgement of both the hold on a failed Job's card
// (judgeJobFailure) and the close of a card already open.
func laterCompleted(jobs []kube.JobState, owner kube.JobOwner, failedAt time.Time) kube.JobState {
	var next kube.JobState
	for _, j := range jobs {
		if j.Owner == owner && j.Started.After(failedAt) && !j.Completed.IsZero() && (next.Name == "" || j.Completed.Before(next.Completed)) {
			next = j
		}
	}
	return next
}

type jobVerdict int

const (
	// jobStands: the failure stands, its card opens
	jobStands jobVerdict = iota
	// jobWaits: the CronJob's next run has not had its time
	jobWaits
	// jobGone: a later run completed, no card
	jobGone
)

// judgeJobFailure asks whether the failed Job of firing a stands: a Job no
// CronJob owns and a stop that its state keeps (jobStopped) do at once; one whose CronJob completed a later run is
// gone; otherwise it waits for the CronJob's next run until the CronJob's
// period and a fifth of it after the firing's start, and stands once that
// time passed with no completed run, so a later run that failed too opens
// the card. With wait false the time is taken as passed. until is the end
// of the wait.
func (in *AlertIntake) judgeJobFailure(ctx context.Context, a SigNozAlert, ns string, now time.Time, wait bool) (jobVerdict, time.Time, error) {
	if stopped, err := in.jobStopped(ctx, ns); err != nil || stopped {
		return jobStands, time.Time{}, err
	}
	jobsOf := readOnce("Jobs", func(ns string) ([]kube.JobState, error) { return in.Jobs.Jobs(ctx, ns) })
	owner, failedAt, err := in.failedRun(ctx, ns, a.Labels["k8s.object.name"], a.StartsAt, jobsOf)
	if err != nil || owner.UID == "" || failedAt.IsZero() {
		return jobStands, time.Time{}, err
	}
	jobs, err := jobsOf(ns)
	if err != nil {
		return jobStands, time.Time{}, err
	}
	if laterCompleted(jobs, owner, failedAt).Name != "" {
		return jobGone, time.Time{}, nil
	}
	crons, err := in.Jobs.CronJobs(ctx, ns)
	if err != nil {
		return jobStands, time.Time{}, fmt.Errorf("the CronJobs of %s: %w", ns, err)
	}
	i := slices.IndexFunc(crons, func(c kube.CronJobState) bool { return c.Name == owner.Name })
	if i < 0 || crons[i].Suspended {
		return jobStands, time.Time{}, nil
	}
	sched, err := cronSchedule.Parse(crons[i].Schedule)
	if err != nil {
		return jobStands, time.Time{}, nil
	}
	first := sched.Next(a.StartsAt)
	period := sched.Next(first).Sub(first)
	until := a.StartsAt.Add(period + period/5)
	if until.Sub(a.StartsAt) > alerts.JobHoldCap || !wait || !now.Before(until) {
		return jobStands, until, nil
	}
	return jobWaits, until, nil
}

var cronSchedule = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// judgeHeldJob judges a firing row held for its CronJob's next run again:
// a later completed run drops it with no card, a wait that is over (or, with
// wait false, a firing that ended) files its card, else it keeps waiting.
func (in *AlertIntake) judgeHeldJob(ctx context.Context, row alerts.Alert, p kernel.Project, ns string, now time.Time, wait bool) error {
	startsAt, _ := time.Parse(time.RFC3339, fmt.Sprint(row.Detail["starts_at"]))
	summary, _ := row.Detail["summary"].(string)
	a := SigNozAlert{Status: "firing", Labels: rowLabels(row), Annotations: map[string]string{"summary": summary}, StartsAt: startsAt, Fingerprint: row.Fingerprint}
	verdict, _, err := in.judgeJobFailure(ctx, a, ns, now, wait)
	switch {
	case err != nil:
		return err
	case verdict == jobWaits:
		return nil
	case verdict == jobGone:
		return in.Store.ResolveAlert(ctx, row.ID, alerts.AlertSigNoz, alerts.VerdictNoise, "factoryd", map[string]any{})
	}
	return in.fileHeld(ctx, a, p, ns, row)
}

// cronJobOf is the CronJob a Job's name says made it: the CronJob
// controller names a Job <cronjob>-<scheduled minute>. "" for a name that
// has no such suffix.
func cronJobOf(job string) string {
	i := strings.LastIndex(job, "-")
	if i <= 0 || i == len(job)-1 || strings.Trim(job[i+1:], "0123456789") != "" {
		return ""
	}
	return job[:i]
}

// rowLabels are row's labels as the firing carried them.
func rowLabels(row alerts.Alert) map[string]string {
	l, _ := row.Detail["labels"].(map[string]any)
	out := make(map[string]string, len(l))
	for k, v := range l {
		out[k], _ = v.(string)
	}
	return out
}

// rowLabel is the alert label key on row: the labels ride the row's detail
// as the firing carried them, read back from its JSON.
func rowLabel(row alerts.Alert, key string) string {
	l, _ := row.Detail["labels"].(map[string]any)
	s, _ := l[key].(string)
	return s
}

// fluxRollouts are Flux's rollouts but the factory's own Kustomization's,
// the one applying a roll target's Deployment in in.Namespace, whose rolls
// those Deployments' own window judges.
func (in *AlertIntake) fluxRollouts(ctx context.Context) ([]kube.Rollout, error) {
	rollouts, err := in.Flux.FluxRollouts(ctx)
	return slices.DeleteFunc(rollouts, func(r kube.Rollout) bool {
		// a target outside the factory's namespace never stands in this namespace's lists
		return slices.ContainsFunc(factoryd.RollTargets, func(t factoryd.RollTarget) bool {
			return t.Namespace == "" && slices.Contains(r.Deployments, in.Namespace+"/"+t.Deployment)
		})
	}), err
}

// RolloutPass raises an alert, through take as a SigNoz alert would, on
// each Flux object whose rollout has not settled RolloutCap after Flux
// applied it: its window no longer holds any alert, so a stuck rollout
// silences none, and the alert names the object, Flux's message and the
// action. It resolves once the rollout settled or the object is gone. The
// factory's own Deployments' rolls have SigNoz's roll-not-live rules.
func (in *AlertIntake) RolloutPass(ctx context.Context, now time.Time) error {
	if in.Flux == nil {
		return nil
	}
	rollouts, err := in.fluxRollouts(ctx)
	if err != nil {
		return fmt.Errorf("flux rollouts: %w", err)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	rows, err := in.Store.NewestAlertRows(ctx, alerts.AlertSigNoz, "")
	if err != nil {
		return err
	}
	var errs []error
	stuck := map[string]bool{}
	for _, r := range rollouts {
		capped := r.Applied.Add(alerts.RolloutCap)
		if r.Applied.IsZero() || !r.Settled.IsZero() || now.Before(capped) {
			continue
		}
		fp := rolloutPrefix + r.Kind + "/" + r.Namespace + "/" + r.Name
		stuck[fp] = true
		a := SigNozAlert{Status: "firing", StartsAt: capped, Fingerprint: fp,
			Labels: map[string]string{"alertname": r.Kind + " " + r.Name + " not settled", "namespace": r.Namespace, "kind": r.Kind, "name": r.Name},
			Annotations: map[string]string{"value": r.Message, "applied": alerts.Stamp(r.Applied),
				"action": "find why Flux has not settled " + r.Object() + " " + alerts.RolloutCap.String() + " after applying it, from its status and events; " +
					"its window holds no alert any more. A cause outside the repository is a question for a human."}}
		if err := in.take(ctx, a, now); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", r.Object(), err))
		}
	}
	for _, row := range rows {
		if _, firing := factoryd.FiringSince(row); !firing || !strings.HasPrefix(row.Fingerprint, rolloutPrefix) || stuck[row.Fingerprint] {
			continue
		}
		ns, _ := row.Detail["namespace"].(string)
		a := SigNozAlert{Status: "resolved", EndsAt: now, Fingerprint: row.Fingerprint,
			Labels: map[string]string{"alertname": row.Source, "namespace": ns}}
		if err := in.take(ctx, a, now); err != nil {
			errs = append(errs, fmt.Errorf("alert %s: %w", strconv.Quote(row.Fingerprint), err))
		}
	}
	return errors.Join(errs...)
}

// RunnerPass raises an alert, through take as a SigNoz alert would, on each
// cause that keeps CI runner pods from starting, as a poll of the CI
// spawner saw them (holds), in the factory's own namespace: its name says
// the cause, its value what the first pod or job waits on and how many
// more do. A fired alert's start is its row's. An alert whose cause the
// poll no longer saw resolves once started, a runner pod running or no job
// waiting: a pull the spawner gave up on lives in its memory, so after a
// restart it is not seen until the spawner gives up again, which alone
// says nothing of the cause.
func (in *AlertIntake) RunnerPass(ctx context.Context, holds []chain.RunnerHold, started bool, now time.Time) error {
	return in.holdPass(ctx, runnerPrefix, holds, started, now)
}

// CopyPass is RunnerPass for the copy of main's build inputs into the store
// (upkeep.Jobs.CopyMain).
func (in *AlertIntake) CopyPass(ctx context.Context, holds []chain.RunnerHold, started bool, now time.Time) error {
	return in.holdPass(ctx, copyPrefix, holds, started, now)
}

// AccountPass is RunnerPass for the store accounts (chain.RunAccounts.Raise):
// only a sweep that left no account ends their alert.
func (in *AlertIntake) AccountPass(ctx context.Context, holds []chain.RunnerHold, clean bool, now time.Time) error {
	return in.holdPass(ctx, accountPrefix, holds, clean, now)
}

// removalTime is how long a project may stand without its file before its
// alert: a removal takes the file away first and runs its job after.
const removalTime = time.Hour

// ProjectPass is RunnerPass for the projects gone, whose rows stay since their
// files left the configuration at the times given: one alert each after
// removalTime, which resolves once the project's row is gone or its file is
// back.
func (in *AlertIntake) ProjectPass(ctx context.Context, gone map[string]time.Time, now time.Time) error {
	var holds []chain.RunnerHold
	for _, name := range slices.Sorted(maps.Keys(gone)) {
		if now.Sub(gone[name]) < removalTime {
			continue
		}
		file := policy.ProjectFile(name)
		holds = append(holds, chain.RunnerHold{Key: name, Alert: "Project " + name + " left the configuration and was not removed", At: gone[name], NoChange: true,
			Lines: []string{"the configuration has no file " + file + ", but the factory still keeps the project's row, so the project's logins and secrets stay valid"},
			Action: "Decide first whether the project goes or stays. When it goes, run its removal job, `factoryd remove-project " + name + "`. " +
				"The section on this command in docs/manual/console.md gives the lines to run. They start with a dry run, which deletes nothing. The job itself deletes the project's repository, logins and secrets. " +
				"When the project stays, put " + file + " back into the configuration. The factory checks each hour and ends the alert once the job is done or the file is back."})
	}
	return in.holdPass(ctx, projectPrefix, holds, true, now)
}

func (in *AlertIntake) holdPass(ctx context.Context, prefix string, holds []chain.RunnerHold, started bool, now time.Time) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	rows, err := in.Store.NewestAlertRows(ctx, alerts.AlertSigNoz, in.Namespace)
	if err != nil {
		return err
	}
	firing := map[string]alerts.Alert{}
	for _, row := range rows {
		if _, ok := factoryd.FiringSince(row); ok && strings.HasPrefix(row.Fingerprint, prefix) {
			firing[row.Fingerprint] = row
		}
	}
	var errs []error
	for _, h := range holds {
		fp := prefix + h.Key
		start, ok := factoryd.FiringSince(firing[fp])
		if !ok {
			start = h.At
		}
		delete(firing, fp)
		value := h.Lines[0]
		if n := len(h.Lines) - 1; n > 0 {
			value += fmt.Sprintf("; and %d more", n)
		}
		a := SigNozAlert{Status: "firing", StartsAt: start, Fingerprint: fp,
			Labels: map[string]string{"alertname": cmp.Or(h.Alert, alerts.RunnerRule+h.Words), "namespace": in.Namespace},
			Annotations: map[string]string{"value": value,
				"action": cmp.Or(h.Action, "fix what the runner pods wait on, in the cluster or its configuration. The alert clears once runner pods start again and none waits on its cause.")}}
		if h.NoChange {
			a.Labels[alerts.NoChangeLabel] = "true"
		}
		if err := in.take(ctx, a, now); err != nil {
			errs = append(errs, fmt.Errorf("alert %s: %w", fp, err))
		}
	}
	if !started {
		return errors.Join(errs...)
	}
	for fp, row := range firing {
		a := SigNozAlert{Status: "resolved", EndsAt: now, Fingerprint: fp, Labels: map[string]string{"alertname": row.Source, "namespace": in.Namespace}}
		if err := in.take(ctx, a, now); err != nil {
			errs = append(errs, fmt.Errorf("alert %s: %w", fp, err))
		}
	}
	return errors.Join(errs...)
}

// fileUnlessHeld files a as a fresh issue and task, unless a window holds its
// start (windowAt) or its rule's hold is not over (alerts.CardHold): then a's
// row is written with the task id it would file under but no task, and the
// firing waits. Take, reached by every redelivery and by the sweep while SigNoz
// lists it, files it once nothing holds it; a resolve before that judges it
// noise, and its firing still counts. An event (eventLabel) files at once: a Job that
// failed in a window still failed. A failed Job of the machinery that the move
// uses is the business of the move's card (ownJob).
func (in *AlertIntake) fileUnlessHeld(ctx context.Context, a SigNozAlert, p kernel.Project, ns, at, name string, now time.Time) error {
	event := a.Labels[eventLabel] == "true"
	if event && name == jobFailedAlert {
		move, err := in.Store.MovingPart(ctx, a.StartsAt)
		if err != nil {
			return err
		}
		if ownJob(move, ns, a.Labels["k8s.object.name"]) {
			row := alertRow(a, p, ns, at, false)
			row.Detail["part_move"] = move.Issue
			id, err := in.Store.InsertAlert(ctx, row)
			if err != nil {
				return err
			}
			return in.Store.ResolveAlert(ctx, id, alerts.AlertSigNoz, alerts.VerdictNoise, "factoryd", map[string]any{})
		}
	}
	if event {
		if name != jobFailedAlert || in.Jobs == nil {
			return in.file(ctx, a, p, ns, at, false)
		}
		verdict, until, err := in.judgeJobFailure(ctx, a, ns, now, true)
		if err != nil || verdict == jobStands {
			if err != nil {
				return err
			}
			return in.file(ctx, a, p, ns, at, false)
		}
		row := alertRow(a, p, ns, at, false)
		if verdict == jobWaits {
			row.Detail["job_hold"] = alerts.Stamp(until)
		}
		id, err := in.Store.InsertAlert(ctx, row)
		if err != nil {
			return err
		}
		if verdict == jobGone {
			return in.Store.ResolveAlert(ctx, id, alerts.AlertSigNoz, alerts.VerdictNoise, "factoryd", map[string]any{})
		}
		log.Printf("signoz webhook: alert %s in %s: the CronJob's next run decides it, held until %s", strconv.Quote(name), ns, alerts.Stamp(until)) // #nosec G706 -- quoted, ns is a checked DNS label
		return nil
	}
	w, hold, err := in.windowAt(ctx, a.StartsAt, name, ns)
	if err != nil {
		return err
	}
	row := alertRow(a, p, ns, at, false)
	if !hold {
		until, err := in.holdUntil(ctx, a, name, ns)
		if err != nil {
			return err
		}
		if !now.Before(until) {
			return in.file(ctx, a, p, ns, at, false)
		}
		row.Detail["card_hold"] = alerts.Stamp(until)
		_, err = in.Store.InsertAlert(ctx, row)
		return err
	}
	maps.Copy(row.Detail, w)
	if _, err := in.Store.InsertAlert(ctx, row); err != nil {
		return err
	}
	log.Printf("signoz webhook: alert %s in %s fired in the window of %s: held", strconv.Quote(name), ns, w["roll_window"]) // #nosec G706 -- quoted, ns is a checked DNS label
	return nil
}

// flapHold is how long a firing soon after the clear of its rule's last card
// waits for its own clear.
const flapHold = 15 * time.Minute

// holdUntil is when firing a of rule name in namespace ns may file a card: after
// its rule's hold, and after flapHold where a clear ended the rule's last card
// less than alerts.EpisodeGap before. So a rule that flaps files one card in an
// episode, and each firing counts to the bound of RepetitionPass.
func (in *AlertIntake) holdUntil(ctx context.Context, a SigNozAlert, name, ns string) (time.Time, error) {
	hold := alerts.CardHold(name)
	last, t, ok, err := in.Store.FiledAlert(ctx, textutil.OneLine(name), ns)
	if err != nil {
		return time.Time{}, err
	}
	cleared, err := time.Parse(time.RFC3339, fmt.Sprint(last.Detail["resolved_at"]))
	if ok && err == nil && t.Status == "closed" && !a.StartsAt.Before(cleared) && a.StartsAt.Sub(cleared) < alerts.EpisodeGap {
		human, err := in.answeredByHuman(ctx, t)
		if err != nil {
			return time.Time{}, err
		}
		if !human {
			hold = max(hold, flapHold)
		}
	}
	return a.StartsAt.Add(hold), nil
}

// ownJob reports whether the Job name of namespace ns is of the machinery that
// carries out move m: node-update for the nodes, and part-guard for stored data,
// whose Jobs also run where that data lies.
func ownJob(m factoryd.PartMoving, ns, name string) bool {
	return m.Nodes && ns == factoryd.NodeUpdateNamespace || m.Data && (ns == factoryd.GuardNamespace || strings.HasPrefix(name, factoryd.GuardNamespace+"-"))
}

// jobStopped reports whether the Jobs of namespace ns keep a stop of the
// machinery that moves the parts, whose runs after it succeed and do nothing.
func (in *AlertIntake) jobStopped(ctx context.Context, ns string) (bool, error) {
	if ns != factoryd.GuardNamespace && ns != factoryd.NodeUpdateNamespace {
		return false, nil
	}
	state, err := in.Jobs.ConfigMapData(ctx, ns, factoryd.JobStateMap)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		return false, fmt.Errorf("the state of the jobs of %s: %w", ns, err)
	}
	return state["stopped"] != "", nil
}

// windowAt is what the row of an alert keeps of the window that holds at for
// the rule name in namespace ns; false when none does. The move of a part holds
// every alert: the cluster that it changes is every namespace's, and it outlasts
// the rollouts that Flux reads.
func (in *AlertIntake) windowAt(ctx context.Context, at time.Time, name, ns string) (map[string]any, bool, error) {
	move, err := in.Store.MovingPart(ctx, at)
	if err != nil {
		return nil, false, fmt.Errorf("the move of a part: %w", err)
	}
	if move.Issue != 0 {
		return map[string]any{"roll_window": fmt.Sprintf("the move of card #%d", move.Issue), "part_move": move.Issue}, true, nil
	}
	r, hold, err := in.rolloutAt(ctx, at, name, ns)
	if err != nil || !hold {
		return nil, false, err
	}
	w := map[string]any{"roll_window": r.Object(), "applied": alerts.Stamp(r.Applied)}
	if !r.Settled.IsZero() {
		w["settled"] = alerts.Stamp(r.Settled)
	}
	return w, true, nil
}

// rolloutAt is a rollout whose window holds at for the alert name in
// namespace ns; false when none does. A platform rollout Flux applies
// holds every alert, a project environment's the alerts of its namespace,
// and a roll of the factory's own Deployments only the restart-window
// rule in their namespace.
func (in *AlertIntake) rolloutAt(ctx context.Context, at time.Time, name, ns string) (kube.Rollout, bool, error) {
	var rollouts []kube.Rollout
	if name == restartWindowAlert && ns == in.Namespace {
		checked := map[string]bool{}
		for _, target := range factoryd.RollTargets {
			// a Deployment outside the factory's namespace holds no window for its alerts
			if checked[target.Deployment] || target.Namespace != "" {
				continue
			}
			checked[target.Deployment] = true
			d, err := in.Kube.Deployment(ctx, in.Namespace, target.Deployment)
			if errors.Is(err, kernel.ErrNotFound) {
				continue
			}
			if err != nil {
				return kube.Rollout{}, false, err
			}
			applied, _ := d.Applied()
			live, _ := d.Live()
			rollouts = append(rollouts, kube.Rollout{Kind: "Deployment", Namespace: in.Namespace, Name: target.Deployment, Scope: in.Namespace,
				Applied: applied, Settled: live})
		}
	}
	if in.Flux != nil {
		flux, err := in.fluxRollouts(ctx)
		if err != nil {
			return kube.Rollout{}, false, fmt.Errorf("flux rollouts: %w", err)
		}
		rollouts = append(rollouts, flux...)
	}
	for _, r := range rollouts {
		if rolloutHolds(r, at, ns) {
			return r, true, nil
		}
	}
	return kube.Rollout{}, false, nil
}

// file writes the alert's row, the dedupe key, with the id of the task it
// files, then files that task; refiled when the same firing outlived the
// task of the last one. A firing of a rule that has its card already
// (standing) joins that card instead, as a new series or a repeat of one:
// its row names the card, and no new card, so no new judgment, follows. A
// delivery that fails after the row is written is accepted (ServeHTTP) and
// finished by the sweep, or a redelivery, under the same task id (take).
func (in *AlertIntake) file(ctx context.Context, a SigNozAlert, p kernel.Project, ns, at string, refiled bool) error {
	row := alertRow(a, p, ns, at, refiled)
	if joined, err := in.join(ctx, a, p, ns, at, row); err != nil || joined {
		return err
	}
	var err error
	if row.ID, err = in.Store.InsertAlert(ctx, row); err != nil {
		return err
	}
	return in.fileTask(ctx, a, p, ns, row)
}

// fileHeld is file for the firing a that a hold kept in row. A firing that
// outlived a rollout's window files a card of its own, which names the rollout.
func (in *AlertIntake) fileHeld(ctx context.Context, a SigNozAlert, p kernel.Project, ns string, row alerts.Alert) error {
	if row.Detail["roll_window"] == nil || row.Detail["part_move"] != nil {
		if joined, err := in.join(ctx, a, p, ns, alerts.Stamp(a.StartsAt), row); err != nil || joined {
			return err
		}
	}
	return in.fileTask(ctx, a, p, ns, row)
}

// join puts the firing a of row on the card that a's rule has already
// (standing), and reports whether there is one. A row not written yet is.
func (in *AlertIntake) join(ctx context.Context, a SigNozAlert, p kernel.Project, ns, at string, row alerts.Alert) (bool, error) {
	t, ok, err := in.standing(ctx, a, ns)
	if err != nil || !ok {
		return false, err
	}
	series, err := in.Store.CardAlerts(ctx, t.ID)
	if err != nil {
		return false, err
	}
	joins := !holdsCause(series, a)
	row.TaskID = t.ID
	row.Detail["issue"] = t.IssueNumber
	if row.ID == 0 {
		_, err = in.Store.InsertAlert(ctx, row)
	} else {
		err = in.Store.JoinAlert(ctx, row)
	}
	if err != nil {
		return false, err
	}
	return true, in.repeat(ctx, a, p, ns, at, t, joins)
}

// cause is alert name's labels as one cause: a failed Job's name read as
// its CronJob's, so the runs of one CronJob fail as one cause.
func cause(name string, labels map[string]string) map[string]string {
	out := maps.Clone(labels)
	if cron := cronJobOf(labels["k8s.object.name"]); name == jobFailedAlert && cron != "" {
		out["k8s.object.name"] = cron
	}
	return out
}

// holdsCause reports whether one of series fired from alert a's cause.
func holdsCause(series []alerts.Alert, a SigNozAlert) bool {
	name := textutil.OneLine(a.Labels["alertname"])
	return slices.ContainsFunc(series, func(s alerts.Alert) bool { return maps.Equal(cause(name, rowLabels(s)), cause(name, a.Labels)) })
}

// standing is the live card of the newest alerts row of alert a's rule in
// namespace ns, which a's firing joins: every series of a rule that clears is
// one card, and an event's firing joins the card of its cause only (the same
// rule and the same labels, cause), since each failure closes on its own later
// fact. An ended card takes none, for nothing would look at the firing. A row
// that joined another rule's card stands for no card of its own rule.
func (in *AlertIntake) standing(ctx context.Context, a SigNozAlert, ns string) (kernel.Task, bool, error) {
	name := textutil.OneLine(a.Labels["alertname"])
	rows, err := in.Store.NewestAlertRows(ctx, alerts.AlertSigNoz, ns)
	if err != nil {
		return kernel.Task{}, false, err
	}
	want, event := cause(name, a.Labels), a.Labels[eventLabel] == "true"
	var newest alerts.Alert
	for _, row := range rows {
		if row.Source == name && !row.Held() && !row.Joined() && row.ID > newest.ID && (!event || maps.Equal(cause(name, rowLabels(row)), want)) {
			newest = row
		}
	}
	if newest.ID == 0 {
		return kernel.Task{}, false, nil
	}
	t, filed, err := in.Store.Task(ctx, newest.TaskID)
	return t, err == nil && filed && !kernel.Final(t.Status), err
}

// repeat records alert a's firing at at on card t, which an earlier firing
// of its rule filed: a new series of the rule when joins, else one more
// firing of its series, whose count and time go on its human card's case.
// Its face, which names each series of a card that has several, and a comment
// on its issue say it fired.
func (in *AlertIntake) repeat(ctx context.Context, a SigNozAlert, p kernel.Project, ns, at string, t kernel.Task, joins bool) error {
	n := 0
	if !joins {
		var err error
		if n, err = in.Store.CountFiring(ctx, t.ID, at); err != nil {
			return err
		}
	}
	series, err := in.cardSeries(ctx, t.ID, a.Fingerprint, map[string]any{"starts_at": at})
	if err != nil {
		return err
	}
	if t.Kind == "human" {
		q := AlertQuestion(a, p.Name, ns, AlertHumanWhy(p, a), "")
		if len(series) > 1 {
			rule := ruleAlert(series)
			q = AlertQuestion(rule, p.Name, ns, AlertHumanWhy(p, rule), "")
			q.Happened = seriesLine(series, &q.Moments)
		}
		if n > 1 {
			q.Happened = strings.TrimSpace(q.Happened + fmt.Sprintf(" It fired %d times, the last at %s.", n, at))
		}
		if err := in.alertOnCard(ctx, t, p, q); err != nil {
			return err
		}
	}
	if t.IssueNumber == 0 {
		return nil
	}
	msg := "The alert fired again at " + at + "."
	if joins {
		msg = "The alert fires on one more series since " + at + ": " + seriesName(series[len(series)-1], seriesKeys(series)) + "."
	}
	msg += "\n\n" + gateresults.Fenced(sanitize.Outbound("value="+textutil.OneLine(a.Annotations["value"]), in.hostsFor(p)))
	return in.comment(ctx, t, msg, "fired "+a.Fingerprint+" "+at)
}

// AlertHumanWhy is why alert a on project p goes to a human card, "" when
// an agent card takes it. A capacity alert goes to a human card even on a
// project with agents: a coding agent can only raise a limit, the decision
// needs evidence.
func AlertHumanWhy(p kernel.Project, a SigNozAlert) string {
	switch {
	case p.Agents == policy.AgentsNone:
		return "the project runs no agents"
	case a.Labels["capacity"] != "":
		return "a capacity alert needs a human's evidence: a coding agent can only raise a limit"
	case strings.HasPrefix(a.Fingerprint, projectPrefix):
		return "the removal deletes the project's repository, so no agent starts it"
	case fromHold(a.Fingerprint):
		return "the cause lies in the cluster, which no agent works on"
	}
	return ""
}

// alertRow is the alerts row of a on project p, with the id of the task
// it files.
func alertRow(a SigNozAlert, p kernel.Project, ns, at string, refiled bool) alerts.Alert {
	link := ""
	if safeLink(a.GeneratorURL) {
		link = a.GeneratorURL
	}
	return alerts.Alert{Kind: alerts.AlertSigNoz, Source: textutil.OneLine(a.Labels["alertname"]), TaskID: kernel.NewTaskID(), Fingerprint: a.Fingerprint,
		Detail: map[string]any{"project": p.Name, "namespace": ns, "repository": p.Repo().String(),
			"starts_at": at, "link": link, "labels": a.Labels, "refiled": refiled, "event": a.Labels[eventLabel] == "true",
			"summary": textutil.OneLine(cmp.Or(a.Annotations["summary"], a.Annotations["description"], a.Annotations["value"]))}}
}

// refilesToAgents is how many agent cards of one firing end before a human
// gets the next: the alert fires on, so no third agent's try ends it.
const refilesToAgents = 2

// endedLine is the line of ended card k in the text of a card on repository:
// its number, how it ended and why.
func endedLine(k kernel.Task, repository string) string {
	ref := fmt.Sprintf("#%d", k.IssueNumber)
	switch {
	case k.IssueNumber == 0:
		ref = k.ID
	case k.Repository != repository:
		ref = k.Repository + ref
	}
	line := "- Card " + ref + " ended " + k.Status
	if k.FinishedAt != nil {
		line += " at " + alerts.Stamp(*k.FinishedAt)
	}
	if k.ClosingReason != "" {
		line += ": " + textutil.OneLine(k.ClosingReason)
	}
	return line + "\n"
}

// fileTask files the issue and task of the alert a on project p whose row,
// written first, names the task's id: a delivery that fails here leaves the
// row, so the sweep or a redelivery files the same one task (take).
func (in *AlertIntake) fileTask(ctx context.Context, a SigNozAlert, p kernel.Project, ns string, row alerts.Alert) error {
	repo := p.Repo()
	sha, err := in.Forgejo.DefaultBranchHeadSHA(ctx, repo.Owner, repo.Name, "")
	if err != nil {
		return fmt.Errorf("base sha: %w", err)
	}
	base, err := in.reproBase(ctx, a, ns, sha)
	if err != nil {
		return err
	}
	b := AlertIssue(a, p.Name, ns, in.hostsFor(p))
	body := b.Body + in.healthSection(ctx, a, p, ns) + in.spansSection(ctx, a)
	why := AlertHumanWhy(p, a)
	if row.Detail["refiled"] == true {
		earlier, err := in.Store.StartCards(ctx, a.Fingerprint, fmt.Sprint(row.Detail["starts_at"]))
		if err != nil {
			return err
		}
		lines, agents := "", 0
		for _, k := range earlier {
			if k.ID == row.TaskID || !kernel.Final(k.Status) {
				continue
			}
			if k.Kind != "human" {
				agents++
			}
			lines += endedLine(k, p.Repository)
		}
		body = "The alert still fires from the same start, so the cards before this one did not remove its cause:\n" + lines + "\n" + body
		if why == "" && agents >= refilesToAgents {
			why = fmt.Sprintf("%d agent cards ended and did not stop it", agents)
		}
	}
	if a.Labels[eventLabel] == "true" {
		move, err := in.Store.MovingPart(ctx, a.StartsAt)
		if err != nil {
			return fmt.Errorf("the move of a part: %w", err)
		}
		if move.Issue != 0 {
			body = fmt.Sprintf("The alert fired during the move of card #%d, which changed a part of the cluster, or less than %d minutes after it. That card says whether the factory took the move back.\n\n", move.Issue, int(alerts.RolloutSettle.Minutes())) + body
		}
	} else if row.Detail["part_move"] != nil {
		body = fmt.Sprintf("The alert fired during %v, which changed a part of the cluster. The move ended more than %d minutes ago, and the cause still stands.\n\n", row.Detail["roll_window"], int(alerts.RolloutSettle.Minutes())) + body
	} else if w, ok := row.Detail["roll_window"].(string); ok {
		body = "The alert fired while " + w + " rolled out and still fires " + alerts.RolloutSettle.String() + " after the rollouts settled.\n\n" + body
	}
	b.Body = body
	t := kernel.Task{ID: row.TaskID, RiskClass: "standard", BudgetEUR: policy.CardBudget(in.Budget(), p.Budget, policy.TrackDirect, 0),
		Objective: alerts.IssueObjective(b.Title, body), SHA: sha, Source: kernel.SourceAlert,
		// the reproduction runs against the tree that was live when the
		// alert fired, even though main has moved on (roadmap 194)
		ReproBase: base,
		// the card's pre-check finds its alert by fingerprint before its
		// first model call (roadmap 181, Stage 18 item 3.12)
		AlertFingerprint: a.Fingerprint,
		// factoryd files as the bot; the brief marks the text as telemetry
		Author: in.Forgejo.BotUser, Moments: kernel.Moments{AlertStart(a)}}
	if why != "" {
		q := AlertQuestion(a, p.Name, ns, why, body)
		q.Ask, q.Why = sanitize.Outbound(q.Ask, in.hostsFor(p)), sanitize.Outbound(q.Why, in.hostsFor(p))
		facts := map[string]any{}
		if when := endsWhen(a); when != "" {
			facts[factoryd.EndsWhenFact] = when
		}
		t, err = factoryd.EscalateToHumanWith(ctx, in.Store, in.Forgejo, repo, q, "factoryd", t, facts, "bug")
	} else {
		t, _, err = factoryd.FileAgentTask(ctx, in.Store, in.Forgejo, in.Workflows, in.Timeline, p, b, []string{"bug"}, t)
	}
	if err != nil {
		return err
	}
	if err := in.Store.MergeAlertDetail(ctx, row.ID, map[string]any{"issue": t.IssueNumber, "repro_base": t.ReproBase}); err != nil {
		log.Printf("signoz webhook: alert row %d: record card %s: %v", row.ID, cases.CardLogName(t), err)
	}
	log.Printf("signoz webhook: alert %s in %s: card %s on %s", strconv.Quote(a.Labels["alertname"]), ns, cases.CardLogName(t), repo) // #nosec G706 -- quoted, ns is a checked DNS label
	return nil
}

// endsWhen is the later fact that closes event a's card (CloseGoneEvents), ""
// for an alert that clears and for an event that only a human closes.
func endsWhen(a SigNozAlert) string {
	object := a.Labels["k8s.object.name"]
	if a.Labels[eventLabel] != "true" || object == "" {
		return ""
	}
	switch textutil.OneLine(a.Labels["alertname"]) {
	case jobFailedAlert:
		if cronJobOf(object) != "" {
			return "a later run of the job completes"
		}
	case claimAlert:
		return "the volume claim is bound or gone"
	case helmReleaseAlert:
		return "Flux reads the Helm release ready again or the release is gone"
	}
	return ""
}

// reproBase is the reproduction base a signal card pins at its filing
// (roadmap 194): the commit that was live when the alert fired — the
// deployed build's, when the intake can read the roll of the Deployment
// the alert names in the factory's own namespace — else main's head at
// the filing. GateReproduction runs the base against this tree even
// though main has moved on; SetTaskSHA's session-start stamping of the
// branch base never touches it.
func (in *AlertIntake) reproBase(ctx context.Context, a SigNozAlert, ns, mainHead string) (string, error) {
	if in.Rolls == nil || ns != in.Namespace {
		return mainHead, nil
	}
	deployment := alertService(a.Labels)
	if deployment == "" {
		return mainHead, nil
	}
	sha, ok, err := in.Rolls.DeployedCommit(ctx, deployment)
	if err != nil {
		return "", fmt.Errorf("deployed commit of %s: %w", deployment, err)
	}
	if !ok {
		return mainHead, nil
	}
	return sha, nil
}

// hostsFor is Outbound's hosts argument for an alert on project p: the
// policy's link_hosts, the Forgejo host and p's own environment hosts
// (the same hosts (*runnerBase).untrusted allows an agent's posted text).
func (in *AlertIntake) hostsFor(p kernel.Project) []string {
	var hosts []string
	if in.LinkHosts != nil {
		hosts = append(hosts, in.LinkHosts()...)
	}
	if u, err := url.Parse(in.Forgejo.PublicURL); err == nil && u.Hostname() != "" {
		hosts = append(hosts, u.Hostname())
	}
	for _, e := range p.Environments {
		if e.Hostname != "" {
			hosts = append(hosts, e.Hostname)
		}
	}
	return hosts
}

// project is the project owning namespace ns: its factory/project label,
// read once, naming an active project that lists ns.
func (in *AlertIntake) project(ctx context.Context, ns string) (kernel.Project, bool, error) {
	if !factoryd.DnsLabel.MatchString(ns) {
		return kernel.Project{}, false, nil
	}
	name, ok := in.projectOf[ns]
	if !ok {
		label, err := in.Namespaces.NamespaceLabel(ctx, ns, kube.ProjectLabel)
		if errors.Is(err, kernel.ErrNotFound) {
			return kernel.Project{}, false, nil
		}
		if err != nil {
			return kernel.Project{}, false, fmt.Errorf("namespace %s: %w", ns, err)
		}
		if label == "" {
			return kernel.Project{}, false, nil
		}
		if in.projectOf == nil {
			in.projectOf = map[string]string{}
		}
		in.projectOf[ns], name = label, label
	}
	p, ok, err := in.Projects.Project(ctx, name)
	if err != nil || !ok {
		return kernel.Project{}, false, err
	}
	return p, p.Active() && slices.Contains(p.Namespaces, ns), nil
}

// healthSection is the Deployment of the alert's service as factoryd reads
// it, for the filed card: "" without a reader, a service or a namespace of
// the project.
func (in *AlertIntake) healthSection(ctx context.Context, a SigNozAlert, p kernel.Project, ns string) string {
	dep := alertService(a.Labels)
	if in.Health == nil || dep == "" || !slices.Contains(p.Namespaces, ns) {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	text, err := factoryd.DeploymentHealthText(ctx, in.Health, p, dep, ns, time.Now())
	if err != nil {
		text = fmt.Sprintf("The factory could not read the Deployment `%s` in `%s`: %s", dep, ns, textutil.OneLine(err.Error()))
	} else {
		text = fmt.Sprintf("The Deployment `%s` in `%s` as the factory read it when it filed this card:\n\n%s", dep, ns, gateresults.Fenced(text))
	}
	return "\n\n" + sanitize.Outbound(text, in.hostsFor(p))
}

// ErrorSpanReader counts a service's error spans of a window by operation
// and status (SigNoz.ErrorSpans).
type ErrorSpanReader interface {
	ErrorSpans(ctx context.Context, service string, from, to time.Time) ([]ErrorSpans, error)
}

// ErrorSpanLead is how long before an alert fired its card's error spans
// start: the alert's rule judged the minutes before it fired.
const ErrorSpanLead = 15 * time.Minute

// spansSection is the error spans of the alert's service from
// ErrorSpanLead before it fired to now, at most ten lines, the most first,
// or the one line that says the read failed or found none; empty with no
// service or no reader.
func (in *AlertIntake) spansSection(ctx context.Context, a SigNozAlert) string {
	service := alertService(a.Labels)
	if in.Spans == nil || service == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	from := a.StartsAt.Add(-ErrorSpanLead)
	spans, err := in.Spans.ErrorSpans(ctx, service, from, time.Now())
	window := "from " + from.UTC().Format("2006-01-02 15:04") + " UTC until the factory filed this card"
	switch {
	case err != nil:
		return fmt.Sprintf("\n\nThe factory could not read the error spans of service `%s`: %s", service, textutil.OneLine(err.Error()))
	case len(spans) == 0:
		return fmt.Sprintf("\n\nSigNoz holds no error span of service `%s` %s.", service, window)
	}
	var lines []string
	for _, sp := range spans[:min(len(spans), 10)] {
		line := fmt.Sprintf("%d %s", sp.Count, textutil.OneLine(sp.Name))
		if st := textutil.OneLine(sp.Status); st != "" {
			line += ": " + textutil.Truncate(st, 200)
		}
		lines = append(lines, line)
	}
	return fmt.Sprintf("\n\nThe error spans of service `%s` %s, as SigNoz counted them by operation and status:\n\n%s", service, window, gateresults.Fenced(strings.Join(lines, "\n")))
}

// alertService is the alert's service label: the first of service,
// service.name, k8s.deployment.name and deployment, one line.
func alertService(labels map[string]string) string {
	return textutil.OneLine(cmp.Or(labels["service"], labels["service.name"], labels["k8s.deployment.name"], labels["deployment"]))
}

// alertParts is what alert a is called: its name, " on service <s>" (empty
// without a service) and its source, SigNoz, Flux or factoryd.
func alertParts(a SigNozAlert) (name, on, source string) {
	name, source = textutil.OneLine(a.Labels["alertname"]), "SigNoz"
	switch {
	case fromFlux(a.Fingerprint):
		source = "Flux"
	case fromHold(a.Fingerprint):
		source = "factoryd"
	}
	if s := alertService(a.Labels); s != "" {
		on = " on service " + s
	}
	return name, on, source
}

// AlertStart is when alert a started firing, as its issue's body names it.
func AlertStart(a SigNozAlert) kernel.Moment {
	return kernel.Moment{At: a.StartsAt.UTC(), Layout: kernel.LayoutRFC3339}
}

// AlertIssue is the brief of the bug issue of alert a in namespace ns of
// project: the alert's brief (alertBrief) and a body with the firing time,
// the SigNoz link, the value and annotations and the labels, the values
// one line each inside fences. The text goes to Forgejo, so it is
// sanitised Outbound: hosts is the links left unmangled.
func AlertIssue(a SigNozAlert, project, ns string, hosts []string) brief.Text {
	name, on, source := alertParts(a)
	var b strings.Builder
	fmt.Fprintf(&b, "%s fires the alert %s%s in namespace %s of project %s.\n\nFiring since %s.", source, name, on, ns, project, AlertStart(a).Words())
	if safeLink(a.GeneratorURL) {
		b.WriteString(" SigNoz: " + a.GeneratorURL)
	}
	notes := []string{"value=" + textutil.OneLine(cmp.Or(a.Annotations["value"], "not reported"))}
	for _, k := range slices.Sorted(maps.Keys(a.Annotations)) {
		if k != "value" {
			notes = append(notes, k+"="+textutil.OneLine(a.Annotations[k]))
		}
	}
	var labels []string
	for _, k := range slices.Sorted(maps.Keys(a.Labels)) {
		if k != "ruleSource" {
			labels = append(labels, textutil.OneLine(k)+"="+textutil.OneLine(a.Labels[k]))
		}
	}
	fmt.Fprintf(&b, "\n\nValue and annotations:\n\n%s\n\nLabels:\n\n%s\n\nFiled by the factory from the %s alert %s.",
		gateresults.Fenced(strings.Join(notes, "\n")), gateresults.Fenced(strings.Join(labels, "\n")), source, textutil.OneLine(a.Fingerprint))
	ab := alertBrief(a, ns)
	return brief.Text{Title: sanitize.Outbound(ab.Title, hosts), Why: sanitize.Outbound(ab.Why, hosts), Summary: ab.Summary,
		Body: sanitize.Outbound(b.String(), hosts)}
}

// alertBrief is the brief of alert a in namespace ns: its name on its
// service, else on the namespace.
func alertBrief(a SigNozAlert, ns string) brief.Text {
	return cases.SourceBriefs[kernel.SourceAlert](cases.BriefFacts{Name: textutil.OneLine(a.Labels["alertname"]), Of: cmp.Or(alertService(a.Labels), ns)})
}

// namespaceLabels are the labels an alert's namespace arrives under, the
// first set winning: the label the signoz-objects job sets on a project's
// rule, then the OTel resource attribute and its Prometheus form a rule's
// query groups by. No app forges these: SigNoz's collector drops what an
// app's own telemetry names and sets the sending pod's namespace (the
// infra repository's signoz HelmRelease).
var namespaceLabels = []string{"namespace", "k8s.namespace.name", "k8s_namespace_name"}

// namespaceOf is the namespace an alert's labels name (namespaceLabels).
func namespaceOf(labels map[string]string) string {
	for _, l := range namespaceLabels {
		if v := labels[l]; v != "" {
			return v
		}
	}
	return ""
}

// alertOnCard writes how its alert stands on human card t of project p
// and its live ask (AlertOnCard): q's words, cleaned as the filing cleans
// them, go on the card and the case, and the ask's face stored again on them goes on its row,
// in one write, so the card says whether its alert still fires. A card
// with no live ask keeps its face.
func (in *AlertIntake) alertOnCard(ctx context.Context, t kernel.Task, p kernel.Project, q cases.HumanQuestion) error {
	c, err := in.Store.NewestAskCase(ctx, t.ID)
	if err != nil || c.ID == 0 {
		return err
	}
	q.Ask, q.Why = sanitize.Outbound(q.Ask, in.hostsFor(p)), sanitize.Outbound(q.Why, in.hostsFor(p))
	ask, _ := factoryd.CaseAskIn(ctx, in.Store, c)
	card, set, face := AlertOnCard(t, c, q, ask.Detail)
	if err := in.Store.SetAskFace(ctx, card, c.ID, set, face); !errors.Is(err, kernel.ErrNotFound) {
		return err
	}
	return nil // the case ended since the read
}

// AlertOnCard is human card t with live ask c once q says how its alert
// stands: the card (Refaced), the facts its
// case takes, and the face its ask row, asked, stores again on them, the
// factory's own pick on the old facts dropped.
func AlertOnCard(t kernel.Task, c cases.Case, q cases.HumanQuestion, asked map[string]any) (kernel.Task, map[string]any, map[string]any) {
	card, set := Refaced(t, q)
	c.Facts = maps.Clone(c.Facts)
	if c.Facts == nil {
		c.Facts = map[string]any{}
	}
	maps.Copy(c.Facts, set)
	rec := cardfaces.RecommendationOf(asked)
	if rec.By == "the factory" {
		rec = cases.Recommendation{} // the face's own pick, which the new facts write again
	}
	return card, set, cardfaces.FaceKeys(factoryd.FaceOf(c, cases.Facts{CaseFacts: cases.FactsOf(c), Card: card, Recommend: rec}))
}

func safeLink(u string) bool {
	return (strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")) && !strings.ContainsAny(u, " \n\t()<>[]")
}

// Refaced is human card t once its live ask says q, with the facts that
// ask's case takes: the card's title and why line are q's ask and why, as
// HumanCardText files them, and its text stays as it was filed, so the
// ask's moments are q's and the card's own, which that text names.
func Refaced(t kernel.Task, q cases.HumanQuestion) (kernel.Task, map[string]any) {
	_, body, _ := strings.Cut(t.Objective, "\n\n")
	t.Objective, t.Why = alerts.IssueObjective(factoryd.AskTitle(q), body), q.Why
	said := slices.Clone(q.Moments)
	for _, m := range t.Moments {
		said.Say(m.At, m.Layout)
	}
	return t, map[string]any{"ask": q.Ask, "question": cases.AskQuestion(q.Ask), "why": q.Why, "happened": q.Happened, "moments": said}
}

// firedLine is the story line of alert a that fires, its start kept in
// said; "" without its start.
func firedLine(a SigNozAlert, said *kernel.Moments) string {
	if a.StartsAt.IsZero() {
		return ""
	}
	line := "It has fired since " + said.Say(a.StartsAt, kernel.LayoutWords)
	if v := textutil.OneLine(a.Annotations["value"]); v != "" {
		line += ", at " + v
	}
	return line + "."
}

// AlertQuestion is the human card of alert a on project in namespace ns,
// which informs: what fires where, and why a human looks into it. why says
// why no agent takes it, body is the alert's write-up. An event's card
// (eventLabel) says that no resolve clears it and, by its rule, names the
// object its labels carry and the fact that closes it (CloseGoneEvents).
func AlertQuestion(a SigNozAlert, project, ns, why, body string) cases.HumanQuestion {
	name, of := textutil.OneLine(a.Labels["alertname"]), cmp.Or(alertService(a.Labels), ns)
	_, _, source := alertParts(a)
	if a.Labels[eventLabel] == "true" {
		const event = "The alert is an event, not a state: SigNoz's resolve only means the rule's window moved on, so this card "
		info := event + "stays open until a human closes it."
		if object := a.Labels["k8s.object.name"]; factoryd.DnsLabel.MatchString(object) {
			switch name {
			case jobFailedAlert:
				if cron := cronJobOf(object); cron != "" {
					info = event + fmt.Sprintf("closes when the CronJob `%s` completes a run, or when a human closes it.", cron)
				}
				info = fmt.Sprintf("The Job `%s` in namespace `%s` failed: read its pods' logs (`kubectl -n %s logs job/%s --all-containers`). ", object, ns, ns, object) + info
			case claimAlert:
				info = fmt.Sprintf("A provisioner refused the volume claim `%s` in namespace `%s`: read its events (`kubectl -n %s describe pvc %s`). ", object, ns, ns, object) +
					event + "closes when the claim is bound or gone."
			case helmReleaseAlert:
				info = fmt.Sprintf("The HelmRelease `%s` in namespace `%s` failed or went back: read its status (`kubectl -n %s describe helmrelease %s`). ", object, ns, ns, object) +
					event + "closes when Flux reads the HelmRelease Ready again or it is gone."
			}
		}
		body = info + "\n\n" + body
	}
	whyLine := "It may point at a fault on " + of
	if why != "" {
		whyLine += ", and " + why
	}
	q := cases.HumanQuestion{
		Ask:     source + " fires the alert \u201c" + name + "\u201d on " + of,
		Why:     whyLine + ".",
		Info:    body,
		Choices: factoryd.HumanDoneChoices,
		// the body's firing line names the start (AlertIssue)
		Moments: kernel.Moments{AlertStart(a)}.In(body),
	}
	q.Happened = firedLine(a, &q.Moments)
	if a.Labels[eventLabel] != "true" {
		q.Check = fmt.Sprintf("The card waits %d minutes for the alert to clear. If it still fires then, the card comes back to you.", int(alerts.DoneWait(name).Minutes()))
	}
	return q
}
