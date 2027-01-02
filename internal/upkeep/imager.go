package upkeep

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/imagegen"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/registry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

const (
	// imageWorkflow is the trusted builder of project images.
	imageWorkflow = "project-image.yml"
	// dispatchWait is how long a dispatched build has before a pass asks
	// for it again.
	dispatchWait = 45 * time.Minute
	// pinBranchPrefix starts the branch of a project's pin pull request on
	// the bot's fork of the configuration repository; the project follows.
	pinBranchPrefix = "factory-pins/"
	pinRole         = "image-pin"
	// buildTries is how many dispatches of one key may leave no signed
	// image before the pass raises that the builder fails; then it asks
	// once a buildBackoff.
	buildTries   = 3
	buildBackoff = 24 * time.Hour
	// unusedFor is how long an image but default stays pinned with no card
	// on it before a card removes it; the check runs once a day.
	unusedFor   = 30 * 24 * time.Hour
	unusedCheck = 24 * time.Hour
	// unpinGrace is how long the store keeps the last build of a name no
	// longer pinned, so an unpin by mistake is undone by pinning it again.
	unpinGrace = 30 * 24 * time.Hour
	// verifiedFor is how long a verified digest stays verified, so a store
	// lost while factoryd runs is built again within it.
	verifiedFor = time.Hour
)

// Imager reconciles the sandbox images each project declares in
// factory/images.yaml, a pass a minute: a declared image whose pin is not
// at its desired key is built by the trusted builder, and once the store
// holds it signed by the images key it is pinned in the project's file of
// the configuration repository, through one pull request per project from
// the bot's fork, which the imager merges itself when it changes the
// images block and nothing else. Once a pin changes in force, the store
// keeps of that image only the pinned build, the one before and the build
// of the key the declaration desires, and of a name no longer pinned its
// last build for unpinGrace; once a day, an image but default no card
// named or ran on for unusedFor gets a card that removes it.
type Imager struct {
	// Forgejo is the bot: it reads every project repository, owns the fork
	// of Config's repository and merges the pin pull requests.
	Forgejo *forge.Forgejo
	// Config reads the configuration tree: main, and a pull request's base
	// and head.
	Config *forge.ConfigTree
	// Policy is the version in force.
	Policy func() policy.Version
	Store  ImageStore
	// Registry reads the store; Keys are the public halves of the images key,
	// which signs project images and nothing else.
	Registry *registry.Registry
	Keys     func(ctx context.Context) ([]*ecdsa.PublicKey, error)
	// Copy copies the outside files of an image into the store before its
	// build, which reads them there (UpstreamPod.Copy).
	Copy func(ctx context.Context, files map[string][]byte) (findings []string, err error)
	// Base is the sandbox base, ref@sha256:..., every project image builds
	// on.
	Base string
	// Builder holds the builder; BuildToken dispatches it: factory-ci's
	// registrar token, which runs the Actions and neither pushes nor merges
	// main.
	Builder    kernel.Repo
	BuildToken string
	// Ladder is the model ladder's aliases CheckTree holds a tree to.
	Ladder []string
	Now    func() time.Time
	// Workflows wakes the cards parked on an image and starts the removal
	// cards, whose events Timeline records.
	Workflows factoryd.Workflows
	Timeline  *factoryd.Timeline
	// OpenBao holds the Forgejo site admin's login at AdminSecret, which
	// deletes the store's builds no pin keeps.
	OpenBao forge.SecretReader

	mu       sync.Mutex
	verified map[string]time.Time // when repository@digest verified
	// refusals is the last pass's merge refusal of each project's pin pull
	// request, by "<project> <code>": one that repeats raises an alert.
	refusals map[string]string
	// approved is the head of each project's pin pull request that the gate
	// approved: a merge tried again needs no second approval.
	approved map[string]string
	// dispatchErrs is since when the copy of the files of each build, by
	// "<repository>:<key>", or its dispatch has failed.
	dispatchErrs map[string]time.Time
	// uncopied is why the files of a build, by "<repository>:<key>", are not
	// in the store: the build was not dispatched.
	uncopied map[string]string
}

// ImageStore keeps image_builds, image_pins, the imager's alerts, the cards
// parked on an image and the removal cards it files.
type ImageStore interface {
	CreateHumanCard(ctx context.Context, t kernel.Task, ask cases.HumanAsk) (kernel.Task, bool, error)
	// ImageDispatches is when the build of key of project's image was last
	// dispatched and how often it was; zero and 0 when never.
	ImageDispatches(ctx context.Context, project, image, key string) (time.Time, int, error)
	RecordImageDispatch(ctx context.Context, project, image, key string, at time.Time) error
	// ResetImageDispatches forgets the dispatches of a key whose signed
	// build the store holds.
	ResetImageDispatches(ctx context.Context, project, image, key string) error
	RecordImageRead(ctx context.Context, project, image, key string, at time.Time) error
	InsertAlert(ctx context.Context, a alerts.Alert) (int64, error)
	// ImageReadAt is when a pass last read key as the desired key of
	// project's image, zero when none did.
	ImageReadAt(ctx context.Context, project, image, key string) (time.Time, error)
	// OpenImageParks are the parks that wait; WakeImagePark wakes task's
	// park of created with refused, a later one left as it is.
	OpenImageParks(ctx context.Context) ([]activityio.ImagePark, error)
	WakeImagePark(ctx context.Context, task string, created time.Time, refused string, kind activityio.ParkRefusalKind) error
	Task(ctx context.Context, id string) (kernel.Task, bool, error)
	// ImagePins are the pins the imager last saw in force; SaveImagePin
	// replaces a row whole.
	ImagePins(ctx context.Context) ([]ImagePinRow, error)
	SaveImagePin(ctx context.Context, r ImagePinRow) error
	DeleteImagePin(ctx context.Context, project, image string) error
	// ImageUsed is whether a card of repository, unfinished or finished
	// since since, names image or ran on a build of it, which the store
	// keeps at store.
	ImageUsed(ctx context.Context, repository, image, store string, since time.Time) (bool, error)
	Project(ctx context.Context, name string) (kernel.Project, bool, error)
	CreateTask(ctx context.Context, t kernel.Task) error
}

// ImagePinRow is image_pins' row: the pin of Project's Image the imager
// last saw in force, Key and Digest, and the one before it, "" for none
// seen; Since when the name has been pinned; UnpinnedAt when the imager
// first saw it no longer pinned, zero while it is; Retained once the store
// holds no build of the image but those it keeps; RemovalTask the last
// card filed to remove the image as unused, "" for none; CheckedAt when
// the check for an unused image last judged it, zero for never.
type ImagePinRow struct {
	Project, Image              string
	Key, Digest                 string
	PreviousKey, PreviousDigest string
	Since                       time.Time
	UnpinnedAt                  time.Time
	Retained                    bool
	RemovalTask                 string
	CheckedAt                   time.Time
}

// Run runs a pass every interval until ctx ends; a failed pass is logged
// when its error changes and tried again at the next.
func (i *Imager) Run(ctx context.Context, every time.Duration) {
	var last string
	for {
		if err := i.pass(ctx); err != nil && err.Error() != last {
			log.Printf("imager: %v", err)
			last = err.Error()
		} else if err == nil {
			last = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// pass reconciles every project in force whose agents run, but the
// configuration repository's, whose tree holds no images file, keeps the
// store's builds to the pins in force and the keys the reconcile desires
// (retain), wakes the cards parked on an image whose wait is over, and
// files the removal of unused images.
func (i *Imager) pass(ctx context.Context) error {
	_, baseDigest, ok := strings.Cut(i.Base, "@")
	if !ok {
		return fmt.Errorf("the sandbox base %q pins no digest", i.Base)
	}
	start := i.Now()
	v := i.Policy()
	var errs []error
	desired, failed := map[string]map[string]string{}, map[string]map[string]int{}
	for _, name := range slices.Sorted(maps.Keys(v.Projects)) {
		c := v.Projects[name]
		if c.Agents == policy.AgentsNone || c.Repository == i.Config.Repo.String() {
			continue
		}
		keys, broken, err := i.project(ctx, name, c, baseDigest, start)
		if keys != nil {
			desired[name], failed[name] = keys, broken
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("project %s: %w", name, err))
		}
	}
	if err := i.retain(ctx, v, desired, start); err != nil {
		errs = append(errs, fmt.Errorf("retention: %w", err))
	}
	if err := i.wake(ctx, v, desired, failed, start); err != nil {
		errs = append(errs, fmt.Errorf("wake: %w", err))
	}
	if err := i.unused(ctx, v, start); err != nil {
		errs = append(errs, fmt.Errorf("unused images: %w", err))
	}
	return errors.Join(errs...)
}

// retain records the pins in force against the rows of the last pass and
// keeps the store to them and to desired, the key each project's
// declaration this pass desires of each name. A pin first seen is recorded
// as it is: what was pinned before is unknown. A changed pin keeps the one
// before it, and the store keeps of the image only the two. A name no
// longer pinned keeps its last pin's build for unpinGrace from when the
// unpin was first seen, then loses every version and its row. A project
// absent from v is remove-project's, one whose declaration this pass did
// not read is not swept. A sweep that did not run, or failed, runs at a
// later pass.
func (i *Imager) retain(ctx context.Context, v policy.Version, desired map[string]map[string]string, now time.Time) error {
	rows, err := i.Store.ImagePins(ctx)
	if err != nil {
		return err
	}
	var a forge.AdminAuth
	// sweep keeps of r's image only kept's builds and the desired key's;
	// false when it did not
	sweep := func(r ImagePinRow, kept ...policy.ImagePin) (bool, error) {
		keys, read := desired[r.Project]
		if !read {
			return false, nil
		}
		if a.User == "" {
			var err error
			if a, err = forge.AdminLogin(ctx, i.OpenBao); err != nil {
				return false, err
			}
		}
		return i.sweep(ctx, a, v, r.Project, r.Image, keys[r.Image], kept...)
	}
	var errs []error
	note := func(r ImagePinRow, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("image %s of %s: %w", r.Image, r.Project, err))
		}
	}
	seen := map[string]ImagePinRow{}
	for _, r := range rows {
		seen[r.Project+"/"+r.Image] = r
		c, present := v.Projects[r.Project]
		if _, pinned := c.Images[r.Image]; pinned || !present {
			continue
		}
		switch {
		case r.UnpinnedAt.IsZero():
			r.UnpinnedAt, r.Retained = now, false
		case now.Sub(r.UnpinnedAt) >= unpinGrace:
			done, err := sweep(r)
			note(r, err)
			if done {
				note(r, i.Store.DeleteImagePin(ctx, r.Project, r.Image))
			}
			continue
		case r.Retained:
			continue
		}
		done, err := sweep(r, policy.ImagePin{Key: r.Key, Digest: r.Digest})
		note(r, err)
		r.Retained = done
		note(r, i.Store.SaveImagePin(ctx, r))
	}
	for _, project := range slices.Sorted(maps.Keys(v.Projects)) {
		pins := v.Projects[project].Images
		for _, image := range slices.Sorted(maps.Keys(pins)) {
			pin := pins[image]
			r, ok := seen[project+"/"+image]
			switch {
			case !ok:
				r = ImagePinRow{Project: project, Image: image, Key: pin.Key, Digest: pin.Digest, Since: now, Retained: true}
			case !r.UnpinnedAt.IsZero():
				r.UnpinnedAt, r.Since, r.RemovalTask, r.Retained = time.Time{}, now, "", false
			case r.Retained && r.Key == pin.Key && r.Digest == pin.Digest:
				continue
			}
			if r.Key != pin.Key || r.Digest != pin.Digest {
				r.PreviousKey, r.PreviousDigest, r.Key, r.Digest, r.Retained = r.Key, r.Digest, pin.Key, pin.Digest, false
			}
			if !r.Retained {
				done, err := sweep(r, pin, policy.ImagePin{Key: r.PreviousKey, Digest: r.PreviousDigest})
				note(r, err)
				r.Retained = done
			}
			note(r, i.Store.SaveImagePin(ctx, r))
		}
	}
	return errors.Join(errs...)
}

// sweep deletes, with the site admin's login a, every version of project's
// image in the store but the builds of the kept pins and of the desired
// key ("" none): each one's key, its digest, the tag sha256-<hex> of
// cosign's signature, and the manifests the two indexes name, which
// Forgejo lists as versions named by their digests. A version pushed
// within dispatchWait may belong to a build in flight and stays. It reads
// infra's main first and again right before the deletes, as a head past
// v's commit may hold a pin not in force yet, and before each delete the
// version in force: either moved, it stops, false.
func (i *Imager) sweep(ctx context.Context, a forge.AdminAuth, v policy.Version, project, image, desired string, kept ...policy.ImagePin) (bool, error) {
	if head, err := i.Config.Head(ctx); err != nil || head != v.Commit {
		return false, err
	}
	repo := factoryd.ImageRepository(project, image)
	keep := map[string]bool{}
	var keys []string
	var tok string
	// hold keeps the build of key at digest, the digest the registry
	// answers for key when ""
	hold := func(key, digest string) error {
		var err error
		if tok == "" {
			if tok, err = i.Registry.Token(ctx); err != nil {
				return err
			}
		}
		ref := cmp.Or(digest, key)
		digest, entries, err := i.Registry.IndexEntries(ctx, tok, repo, ref)
		if errors.Is(err, kernel.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		sig := "sha256-" + strings.TrimPrefix(digest, "sha256:")
		_, sigEntries, err := i.Registry.IndexEntries(ctx, tok, repo, sig)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) {
			return err
		}
		keep[digest], keep[sig] = true, true
		for _, e := range slices.Concat(entries, sigEntries) {
			keep[e] = true
		}
		return nil
	}
	for _, pin := range kept {
		if pin.Key == "" {
			continue
		}
		keep[pin.Key], keep[pin.Digest], keep["sha256-"+strings.TrimPrefix(pin.Digest, "sha256:")] = true, true, true
		keys = append(keys, pin.Key)
		if err := hold(pin.Key, pin.Digest); err != nil {
			return false, err
		}
	}
	if desired != "" && !keep[desired] {
		keep[desired] = true
		keys = append(keys, desired)
		if err := hold(desired, ""); err != nil {
			return false, err
		}
	}
	owner, name, _ := strings.Cut(repo, "/")
	versions, err := i.Forgejo.AdminPackages(ctx, a, owner, name)
	if err != nil {
		return false, err
	}
	versions = slices.DeleteFunc(versions, func(p forge.PackageVersion) bool {
		return p.Type != "container" || p.Name != name || keep[p.Version] || i.Now().Sub(p.CreatedAt) < dispatchWait
	})
	if len(versions) > 0 {
		head, err := i.Config.Head(ctx)
		if err != nil {
			return false, err
		}
		if head != v.Commit {
			return false, nil
		}
	}
	for n, p := range versions {
		if i.Policy().ID != v.ID {
			log.Printf("imager: the version in force moved past %d while %s was swept, %d versions deleted: a later pass sweeps it", v.ID, repo, n)
			return false, nil
		}
		if err := i.Forgejo.AdminDeletePackage(ctx, a, owner, p); err != nil {
			return false, err
		}
	}
	log.Printf("imager: deleted %d versions of %s, kept %s", len(versions), repo, cmp.Or(strings.Join(keys, " and "), "none"))
	return true, nil
}

// unused files, once a day per image, the removal card of each image but
// default of a project whose agents run, pinned since unusedFor ago at
// least, unless a card named it or ran on it since then. The day counts
// from the image's last check, failed or not, which its row keeps.
func (i *Imager) unused(ctx context.Context, v policy.Version, now time.Time) error {
	rows, err := i.Store.ImagePins(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		c := v.Projects[r.Project]
		if _, pinned := c.Images[r.Image]; !pinned || r.Image == "default" || c.Agents == policy.AgentsNone || now.Sub(r.Since) < unusedFor ||
			now.Sub(r.CheckedAt) < unusedCheck {
			continue
		}
		r.CheckedAt = now
		if err := i.Store.SaveImagePin(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("image %s of %s: %w", r.Image, r.Project, err))
			continue
		}
		if err := i.removal(ctx, v, c.Repository, r, now); err != nil {
			errs = append(errs, fmt.Errorf("image %s of %s: %w", r.Image, r.Project, err))
		}
	}
	return errors.Join(errs...)
}

// removal files the card that removes r's image on its project's
// repository, unless a card of it named the image or ran on it within
// unusedFor of now, or r's removal card is open or finished within
// unusedFor: a merged one's unpin lands meanwhile, a declined one's 30 days
// start again. The row names the card before it is filed, so a retry files
// it once, under that id.
func (i *Imager) removal(ctx context.Context, v policy.Version, repository string, r ImagePinRow, now time.Time) error {
	id := r.RemovalTask
	if id != "" {
		card, ok, err := i.Store.Task(ctx, id)
		if err != nil || ok && (card.FinishedAt == nil || now.Sub(*card.FinishedAt) < unusedFor) {
			return err
		}
		if ok {
			id = ""
		}
	}
	used, err := i.Store.ImageUsed(ctx, repository, r.Image, factoryd.ImageRepository(r.Project, r.Image), now.Add(-unusedFor))
	if err != nil || used {
		return err
	}
	p, ok, err := i.Store.Project(ctx, r.Project)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("project %s has no row", r.Project)
	}
	if id == "" {
		r.RemovalTask = kernel.NewTaskID()
		if err := i.Store.SaveImagePin(ctx, r); err != nil {
			return err
		}
	}
	b := ImageRemovalCard(r.Image, r.Project)
	card, ref, err := factoryd.FileAgentTask(ctx, i.Store, i.Forgejo, i.Workflows, i.Timeline, p, b, nil, kernel.Task{
		ID: r.RemovalTask, RiskClass: "standard", BudgetEUR: policy.CardBudget(v.Document.Budget, p.Budget, policy.TrackDirect, 0),
		Objective: alerts.IssueObjective(b.Title, b.Body), Source: kernel.SourceImageRemoval, Rung: alerts.RungCheap,
	})
	if err != nil {
		return err
	}
	log.Printf("imager: image %s of %s unused for %s: removal card %s, issue #%d", r.Image, r.Project, unusedFor, card.ID, ref.Number)
	return nil
}

// project reconciles the images name declares: a pin at its desired key
// whose build the store holds signed stays, an image ready at it is
// pinned, one not built is dispatched, and a pinned name no longer
// declared leaves. An invalid file changes nothing. It returns the desired
// key of each name the file declares, nil when it did not read, and how
// many builds failed of each name whose builds failed (dispatch).
func (i *Imager) project(ctx context.Context, name string, c policy.ProjectConfig, baseDigest string, start time.Time) (map[string]string, map[string]int, error) {
	file, raw, ok, err := i.declared(ctx, name, c.Repository)
	if err != nil || !ok {
		return nil, nil, err
	}
	keys := map[string]string{}
	for n, spec := range file.Images {
		keys[n] = imagegen.BuildKey(spec, baseDigest)
	}
	pins := map[string]policy.ImagePin{}
	for n, p := range c.Images {
		if _, ok := file.Images[n]; ok {
			pins[n] = p
		}
	}
	failed := map[string]int{}
	for _, n := range slices.Sorted(maps.Keys(file.Images)) {
		spec, key := file.Images[n], keys[n]
		if err := i.Store.RecordImageRead(ctx, name, n, key, start); err != nil {
			return keys, failed, err
		}
		if pins[n].Key == key {
			// a re-seed or a lost store leaves the pin on a digest it lacks
			err := i.verify(ctx, factoryd.ImageRepository(name, n), pins[n].Digest)
			var unsigned registry.ErrUnsigned
			if err == nil {
				continue
			}
			if !errors.Is(err, kernel.ErrNotFound) && !errors.As(err, &unsigned) {
				return keys, failed, fmt.Errorf("image %s: %w", n, err)
			}
			log.Printf("imager: the pinned build %s@%s is not in the store signed (%v): it builds again", factoryd.ImageRepository(name, n), pins[n].Digest, err)
		}
		pin, ready, tries, err := i.build(ctx, name, n, spec, key, raw)
		if err != nil {
			return keys, failed, fmt.Errorf("image %s: %w", n, err)
		}
		if ready {
			pins[n] = pin
		}
		if tries > 0 {
			failed[n] = tries
		}
	}
	return keys, failed, i.pin(ctx, name, c.Repository, pins, c.Images)
}

// wake signals image_ready to each card parked on an image whose wait is
// over, at the end of the pass begun at start under v, whose reads found
// desired, the desired key of each project's declared names (none where
// its file did not read), and failed, the names whose builds failed, and
// wakes its park.
func (i *Imager) wake(ctx context.Context, v policy.Version, desired map[string]map[string]string, failed map[string]map[string]int, start time.Time) error {
	parks, err := i.Store.OpenImageParks(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range parks {
		refusal, kind, ready, err := i.woken(ctx, v, desired, failed, start, p)
		if err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", p.Task, err))
			continue
		}
		if !ready {
			continue
		}
		if err := i.Workflows.Signal(ctx, p.Task, stepnames.SignalImageReady, activityio.TaskSignal{Author: kernel.FactoryDecider, Image: p.Target, Refusal: refusal, At: p.CreatedAt}); err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", p.Task, err))
			continue
		}
		if err := i.Store.WakeImagePark(ctx, p.Task, p.CreatedAt, refusal, kind); err != nil {
			errs = append(errs, fmt.Errorf("task %s: %w", p.Task, err))
			continue
		}
		log.Printf("imager: woke task %s on image %s of %s %s", p.Task, p.Target, p.Project, cmp.Or(refusal, "ready"))
	}
	return errors.Join(errs...)
}

// woken is whether park p's wait is over at the end of the pass begun at
// start under v, which read desired and failed, and the refusal it ends
// with and its kind. A park with a tool card is over once the card merged and the pin
// in force carries the desired key a pass begun after the merge read; with
// a refusal once it closed unmerged, or once a pass begun after its merge
// read a file that does not declare the image or found the image's builds
// failed. One without a tool card is over once its image is pinned.
func (i *Imager) woken(ctx context.Context, v policy.Version, desired map[string]map[string]string, failed map[string]map[string]int, start time.Time, p activityio.ImagePark) (refusal string, kind activityio.ParkRefusalKind, over bool, err error) {
	pin, pinned := v.Projects[p.Project].Images[p.Target]
	if p.ToolTask == "" {
		return "", "", pinned, nil
	}
	card, ok, err := i.Store.Task(ctx, p.ToolTask)
	if err != nil || !ok {
		return "", "", false, err
	}
	switch card.Status {
	case "failed", "closed":
		return fmt.Sprintf("#%d closed without a merge", card.IssueNumber), factoryd.RefusedClosed, true, nil
	case "merged", "done":
	default:
		return "", "", false, nil
	}
	names, read := desired[p.Project]
	if card.FinishedAt == nil || !start.After(*card.FinishedAt) || !read {
		return "", "", false, nil
	}
	if _, ok := names[p.Target]; !ok {
		return fmt.Sprintf("#%d merged without declaring image %s", card.IssueNumber, p.Target), factoryd.RefusedUndeclared, true, nil
	}
	if n := failed[p.Project][p.Target]; n > 0 {
		return fmt.Sprintf("#%d merged, but image %s's build failed %d times. The factory's alert on the image says why", card.IssueNumber, p.Target, n), factoryd.RefusedBuildFailed, true, nil
	}
	if !pinned {
		return "", "", false, nil
	}
	at, err := i.Store.ImageReadAt(ctx, p.Project, p.Target, pin.Key)
	return "", "", err == nil && at.After(*card.FinishedAt), err
}

// declared reads factory/images.yaml at the head of repository's default
// branch; a repository without one declares none. An invalid file raises
// one alert per blob and is not ok.
func (i *Imager) declared(ctx context.Context, project, repository string) (policy.ImagesFile, []byte, bool, error) {
	repo, err := kernel.SplitRepo(repository)
	if err != nil {
		return policy.ImagesFile{}, nil, false, err
	}
	branch, err := i.Forgejo.RepoDefaultBranch(ctx, repo.Owner, repo.Name)
	if err != nil {
		return policy.ImagesFile{}, nil, false, err
	}
	raw, blob, err := i.Forgejo.FileContent(ctx, repo.Owner, repo.Name, branch, sessionfacts.ImagesPath)
	if errors.Is(err, kernel.ErrNotFound) {
		return policy.ImagesFile{}, nil, true, nil
	}
	if err != nil {
		return policy.ImagesFile{}, nil, false, err
	}
	f, findings := policy.ParseImagesFile(raw)
	if len(findings) > 0 {
		i.alert(ctx, alerts.Alert{Kind: alerts.AlertImage, Source: "file", Fingerprint: project + " " + sessionfacts.ImagesPath + " " + blob,
			Detail: map[string]any{"project": project, "repository": repository, "blob": blob, "findings": findings}})
		return policy.ImagesFile{}, nil, false, nil
	}
	return f, raw, true, nil
}

// build is project's image name at key: ready when the store holds the tag
// key signed by the images key, at most policy.MaxImageBytes compressed
// (an alert and never ready above); else its build is dispatched, and how
// many builds failed is dispatch's.
func (i *Imager) build(ctx context.Context, project, name string, spec policy.ImageSpec, key string, file []byte) (policy.ImagePin, bool, int, error) {
	repo := factoryd.ImageRepository(project, name)
	tok, err := i.Registry.Token(ctx)
	if err != nil {
		return policy.ImagePin{}, false, 0, err
	}
	m, err := i.Registry.Resolve(ctx, tok, repo, key)
	if err == nil {
		err = i.verify(ctx, repo, m.Digest)
	}
	var unsigned registry.ErrUnsigned
	switch {
	case errors.Is(err, kernel.ErrNotFound) || errors.As(err, &unsigned):
		failed, err := i.dispatch(ctx, project, name, key, spec, file)
		return policy.ImagePin{}, false, failed, err
	case err != nil:
		return policy.ImagePin{}, false, 0, err
	}
	size, err := i.Registry.LayerBytes(ctx, tok, repo, m.Platform)
	if err != nil {
		return policy.ImagePin{}, false, 0, err
	}
	if size > policy.MaxImageBytes {
		i.alert(ctx, alerts.Alert{Kind: alerts.AlertImage, Source: "size", Fingerprint: repo + "@" + m.Digest, Detail: map[string]any{
			"project": project, "image": name, "digest": m.Digest, "bytes": size, "max": int64(policy.MaxImageBytes)}})
		return policy.ImagePin{}, false, 0, nil
	}
	_, _, manifest, err := imagegen.Render(spec, i.Base)
	if err != nil {
		return policy.ImagePin{}, false, 0, err
	}
	// a later loss of the store builds the key afresh, no failure counted
	if err := i.Store.ResetImageDispatches(ctx, project, name, key); err != nil {
		return policy.ImagePin{}, false, 0, err
	}
	return policy.ImagePin{Digest: m.Digest, Key: key, Tools: manifest.Tools, Egress: manifest.Egress}, true, 0, nil
}

// dispatch asks the builder for project's image name at key, built from spec,
// its entry in file, unless it was asked within dispatchWait. The outside files
// that spec names go into the store first; when one does not, the build is not
// dispatched and counts as failed. Once buildTries builds,
// the last dispatchWait ago, left no signed image, the key's builds failed:
// dispatch raises one alert, answers how many failed, and asks once a
// buildBackoff. A copy or a dispatch that fails for dispatchWait raises one
// alert, which names the step that failed.
func (i *Imager) dispatch(ctx context.Context, project, name, key string, spec policy.ImageSpec, file []byte) (int, error) {
	now := i.Now()
	at, n, err := i.Store.ImageDispatches(ctx, project, name, key)
	if err != nil {
		return 0, err
	}
	repo, failed, wait := factoryd.ImageRepository(project, name), 0, dispatchWait
	ref := repo + ":" + key
	if n >= buildTries {
		wait = buildBackoff
		if now.Sub(at) >= dispatchWait {
			failed = n
			why := fmt.Sprintf("the builder %s of %s failed, its runs say why", imageWorkflow, i.Builder)
			if u := i.uncopied[ref]; u != "" {
				why = "the store lacks a file it reads: " + u
			}
			i.alert(ctx, alerts.Alert{Kind: alerts.AlertImage, Source: "build", Fingerprint: "build " + repo + ":" + key, Detail: map[string]any{
				"project": project, "image": name, "key": key, "dispatches": n,
				"reason": fmt.Sprintf("%d tries to build %s left no image signed by the images key: %s", n, ref, why)}})
		}
	}
	if !at.IsZero() && now.Sub(at) < wait {
		return failed, nil
	}
	step := "the copy of its outside files into the store"
	uncopied, err := i.copyFiles(ctx, spec)
	if errors.As(err, new(errPaused)) {
		return failed, err
	}
	if err == nil && uncopied == "" {
		step = fmt.Sprintf("the dispatch of %s of %s", imageWorkflow, i.Builder)
		err = i.Forgejo.DispatchWorkflow(ctx, i.BuildToken, i.Builder, imageWorkflow, "main", map[string]string{
			"project": project, "image": name, "file": base64.StdEncoding.EncodeToString(file), "base": i.Base, "key": key})
	}
	if err != nil {
		if i.dispatchErrs == nil {
			i.dispatchErrs = map[string]time.Time{}
		}
		since, ok := i.dispatchErrs[ref]
		if !ok {
			since, i.dispatchErrs[ref] = now, now
		}
		if now.Sub(since) >= dispatchWait {
			i.alert(ctx, alerts.Alert{Kind: alerts.AlertImage, Source: "dispatch", Fingerprint: "dispatch " + ref, Detail: map[string]any{
				"project": project, "image": name, "key": key,
				"reason": fmt.Sprintf("the build of %s has waited to start since %s: %s failed: %v", ref, since.Format(time.RFC3339), step, err)}})
		}
		return failed, err
	}
	delete(i.dispatchErrs, ref)
	delete(i.uncopied, ref)
	if uncopied != "" {
		if i.uncopied == nil {
			i.uncopied = map[string]string{}
		}
		i.uncopied[ref] = uncopied
		log.Printf("imager: no build of %s: the store lacks a file it reads: %s", ref, uncopied)
	} else {
		log.Printf("imager: dispatched the build of %s", ref)
	}
	return failed, i.Store.RecordImageDispatch(ctx, project, name, key, now)
}

// copyFiles copies the outside files that spec names into the store, by the
// scripts and beside the other inputs of the builder's main, and answers each
// file that it could not copy, "" for none.
func (i *Imager) copyFiles(ctx context.Context, spec policy.ImageSpec) (string, error) {
	_, list, _, err := imagegen.Render(spec, i.Base)
	if err != nil || len(list) == 0 {
		return "", err
	}
	files, err := upstreamInputs(ctx, i.Forgejo, i.Builder)
	if err != nil {
		return "", err
	}
	files[upstreamImagesPath], files[upstreamFilesPath] = nil, list
	findings, err := i.Copy(ctx, files)
	return strings.Join(findings, "; "), err
}

// verify is nil when repository@digest carries a signature by the images
// key; a verified digest is remembered for verifiedFor.
func (i *Imager) verify(ctx context.Context, repository, digest string) error {
	ref := repository + "@" + digest
	i.mu.Lock()
	at, ok := i.verified[ref]
	i.mu.Unlock()
	if ok && i.Now().Sub(at) < verifiedFor {
		return nil
	}
	tok, err := i.Registry.Token(ctx)
	if err != nil {
		return err
	}
	keys, err := i.Keys(ctx)
	if err != nil {
		return err
	}
	if err := i.Registry.Verify(ctx, tok, repository, digest, keys...); err != nil {
		return err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.verified == nil {
		i.verified = map[string]time.Time{}
	}
	i.verified[ref] = i.Now()
	return nil
}

// VerifyPin is nil when project's image at digest carries a signature by
// the images key: a pod runs a project image only then. A pin the key did
// not sign is ErrUnsigned and raises one alert per digest.
func (i *Imager) VerifyPin(ctx context.Context, project, image, digest string) error {
	err := i.verify(ctx, factoryd.ImageRepository(project, image), digest)
	var unsigned registry.ErrUnsigned
	if errors.As(err, &unsigned) {
		i.alert(ctx, alerts.Alert{Kind: alerts.AlertImage, Source: "unsigned", Fingerprint: "unsigned " + factoryd.ImageRepository(project, image) + "@" + digest,
			Detail: map[string]any{"project": project, "image": image, "digest": digest}})
	}
	return err
}

// ReportPins writes to out whether the images key signed each project image that
// the policy in force pins under its own name, by the check of VerifyPin. It is
// nil when it signed all of them; it raises no alert.
func (i *Imager) ReportPins(ctx context.Context, out io.Writer) error {
	pinned, left := 0, 0
	v := i.Policy()
	for _, project := range slices.Sorted(maps.Keys(v.Projects)) {
		pins := v.Projects[project].Images
		for _, image := range slices.Sorted(maps.Keys(pins)) {
			pinned++
			repository := factoryd.ImageRepository(project, image)
			err := i.verify(ctx, repository, pins[image].Digest)
			var unsigned registry.ErrUnsigned
			if errors.As(err, &unsigned) {
				left++
				fmt.Fprintf(out, "NOT YET %s: %s\n", repository, unsigned)
			} else if err != nil {
				return fmt.Errorf("the signature of %s cannot be read: %w", repository, err)
			}
		}
	}
	switch {
	case pinned == 0:
		return errors.New("no project image is pinned")
	case left > 0:
		return fmt.Errorf("%d of %d pinned project images are not signed by project-images", left, pinned)
	}
	fmt.Fprintf(out, "%d pinned project images, each signed by project-images\n", pinned)
	return nil
}

// alert raises a; the alerts table keeps one row per fingerprint.
func (i *Imager) alert(ctx context.Context, a alerts.Alert) {
	id, err := i.Store.InsertAlert(ctx, a)
	switch {
	case err != nil:
		log.Printf("imager: raise %q: %v", a.Fingerprint, err)
	case id != 0:
		log.Printf("imager: alert %q: %v", a.Fingerprint, a.Detail)
	}
}

func pinTitle(project string) string { return "Image pins for " + project }

// pin brings the images block of project's file on the configuration
// repository's main to pins through the project's one pull request from
// the bot's fork: opened from main, else its branch written in place, else,
// once the branch holds the block, merged. Its pull request closes once
// main is what it would make it.
func (i *Imager) pin(ctx context.Context, project, repository string, pins, inForce map[string]policy.ImagePin) error {
	infra, rel := i.Config.Repo, policy.ProjectFile(project)
	fork, branch, path := i.Forgejo.Fork(infra), pinBranchPrefix+project, i.Config.Dir+"/"+rel
	own, err := i.ownPullRequest(ctx, fork, branch)
	if err != nil {
		return err
	}
	if own == nil && len(pins) == len(inForce) && (len(pins) == 0 || reflect.DeepEqual(pins, inForce)) {
		return nil
	}
	block, err := imagesBlock(pins)
	if err != nil {
		return err
	}
	head, err := i.Config.Head(ctx)
	if err != nil {
		return err
	}
	main, err := i.Config.File(ctx, head, rel)
	if err != nil {
		return err
	}
	if bytes.Equal(withImages(main, block), main) {
		if own == nil {
			return nil
		}
		return i.closePin(ctx, *own, "main's "+path+" is already what it would make it")
	}
	if own == nil {
		return i.open(ctx, project, repository, fork, branch, path, block)
	}
	have, blob, err := i.Forgejo.FileContent(ctx, fork.Owner, fork.Name, own.HeadSHA, path)
	if err != nil {
		return err
	}
	if want := withImages(have, block); !bytes.Equal(want, have) {
		if _, err := i.Forgejo.CommitFiles(ctx, fork.Owner, fork.Name, branch, "", forge.Attribution{Role: pinRole}, pinTitle(project),
			[]forge.FileChange{{Path: path, Content: want, Blob: blob}}); err != nil {
			return err
		}
		log.Printf("imager: wrote the images block of %s on pull request #%d", project, own.Number)
		return nil
	}
	return i.merge(ctx, project, *own, head)
}

// ownPullRequest is the open pull request from branch on fork into main, or
// nil.
func (i *Imager) ownPullRequest(ctx context.Context, fork kernel.Repo, branch string) (*forge.PullRequestRef, error) {
	infra := i.Config.Repo
	open, err := i.Forgejo.OpenPullRequests(ctx, infra.Owner, infra.Name)
	if err != nil {
		return nil, err
	}
	for _, pr := range open {
		if pr.HeadRepo == fork.String() && pr.Head == branch && pr.Base == "main" {
			return &pr, nil
		}
	}
	return nil, nil
}

// closePin closes pr, saying why on it: the next pass cuts the branch
// afresh from main, should main still lack the block.
func (i *Imager) closePin(ctx context.Context, pr forge.PullRequestRef, why string) error {
	infra := i.Config.Repo
	if err := i.Forgejo.ClosePullRequest(ctx, infra.Owner, infra.Name, pr.Number); err != nil {
		return err
	}
	if _, err := i.Forgejo.CreateIssueComment(ctx, infra.Owner, infra.Name, pr.Number, "Closed by the factory: "+why+"."); err != nil {
		return err
	}
	log.Printf("imager: closed pull request #%d: %s", pr.Number, why)
	return nil
}

// open cuts branch afresh from main with the images block, as a branch a
// closed pull request left may hold anything, and opens the pull request.
func (i *Imager) open(ctx context.Context, project, repository string, fork kernel.Repo, branch, path, block string) error {
	infra := i.Config.Repo
	if err := i.Forgejo.DeleteBranch(ctx, fork.Owner, fork.Name, branch); err != nil {
		return err
	}
	if err := i.Forgejo.EnsureFork(ctx, infra); err != nil {
		return err
	}
	if err := i.Forgejo.SyncFork(ctx, fork); err != nil {
		return err
	}
	have, blob, err := i.Forgejo.FileContent(ctx, fork.Owner, fork.Name, "main", path)
	if err != nil {
		return err
	}
	want := withImages(have, block)
	if bytes.Equal(want, have) {
		return nil
	}
	title := pinTitle(project)
	if _, err := i.Forgejo.CommitFiles(ctx, fork.Owner, fork.Name, "main", branch, forge.Attribution{Role: pinRole}, title,
		[]forge.FileChange{{Path: path, Content: want, Blob: blob}}); err != nil {
		return err
	}
	body := fmt.Sprintf("The factory pins the sandbox images that %s of %s declares. This pull request changes only the images block of %s.\n\n"+
		"The factory merges it itself once it has checked that, and once the tree at its head passes the factory's config check. Otherwise it stays open, and the factory raises an alert that names why.\n",
		sessionfacts.ImagesPath, repository, path)
	ref, err := i.Forgejo.CreatePullRequest(ctx, infra.Owner, infra.Name, fork.Owner+":"+branch, "main", title, body)
	if err != nil {
		return err
	}
	log.Printf("imager: opened pull request #%d with the images block of %s", ref.Number, project)
	return nil
}

// merge approves and merges pr (forge.ApproveOwn, MergeOwn) unless judge
// finds against it; a finding
// leaves it open with one alert per project and code naming why, and so
// does a refusal by Forgejo that repeats on a later pass, whichever pull
// request it refuses; a 405 while the head's checks are pending waits. A
// failed check or refusal on a branch cut before main's head closes it
// instead, so the next pass cuts it from main: once per change of main.
func (i *Imager) merge(ctx context.Context, project string, pr forge.PullRequestRef, head string) error {
	code, why, err := i.judge(ctx, project, pr)
	if err != nil {
		return err
	}
	if code == "" {
		infra := i.Config.Repo
		err := i.approve(ctx, project, pr)
		if err == nil {
			err = i.Forgejo.MergeOwn(ctx, infra, pr.Number, pr.HeadSHA, forge.Attribution{Role: pinRole}, pinTitle(project))
		}
		if !errors.Is(err, kube.ErrRefused) {
			if err == nil {
				delete(i.refusals, project+" merge")
				log.Printf("imager: merged pull request #%d, the images block of %s", pr.Number, project)
			}
			return err
		}
		// Forgejo answers 405 while main's required checks run on the head
		if strings.Contains(err.Error(), ": status 405: ") {
			if s, serr := i.Forgejo.CombinedStatus(ctx, infra.Owner, infra.Name, pr.HeadSHA); serr == nil && s.State == "pending" {
				log.Printf("imager: pull request #%d waits for its checks", pr.Number)
				return nil
			}
		}
		code, why = "merge", fmt.Sprintf("the merge of pull request #%d was refused: %v", pr.Number, err)
	}
	if (code == "check" || code == "merge") && pr.MergeBase != head {
		return i.closePin(ctx, pr, fmt.Sprintf("its branch was cut from %s, main is at %s now, and %s; the next pass cuts it afresh from main", pr.MergeBase, head, why))
	}
	key := project + " " + code
	if code == "merge" && i.refusals[key] != why {
		if i.refusals == nil {
			i.refusals = map[string]string{}
		}
		i.refusals[key] = why
		log.Printf("imager: %s; the next pass tries again", why)
		return nil
	}
	i.alert(ctx, alerts.Alert{Kind: alerts.AlertImage, Source: "pin", Fingerprint: key,
		Detail: map[string]any{"project": project, "pull_request": pr.Number, "reason": why}})
	return nil
}

// approve is the gate's approval of pr at its head, given once.
func (i *Imager) approve(ctx context.Context, project string, pr forge.PullRequestRef) error {
	if i.approved[project] == pr.HeadSHA {
		return nil
	}
	if err := i.Forgejo.ApproveOwn(ctx, i.Config.Repo, pr.Number, pr.HeadSHA, "The factory's own change: "+pinTitle(project)); err != nil {
		return err
	}
	if i.approved == nil {
		i.approved = map[string]string{}
	}
	i.approved[project] = pr.HeadSHA
	return nil
}

// judge names what keeps pr from merging unattended, a code and why, or
// nothing: a file it changes besides project's file, a field of that file
// besides images between pr's merge base and head, or a tree at its head
// CheckTree refuses.
func (i *Imager) judge(ctx context.Context, project string, pr forge.PullRequestRef) (code, why string, err error) {
	infra, rel := i.Config.Repo, policy.ProjectFile(project)
	path := i.Config.Dir + "/" + rel
	files, err := i.Forgejo.PullRequestFiles(ctx, infra.Owner, infra.Name, pr.Number)
	if err != nil {
		return "", "", err
	}
	var names []string
	for _, f := range files {
		names = append(names, f.Filename)
		if f.PreviousFilename != "" && f.PreviousFilename != f.Filename {
			names = append(names, f.PreviousFilename)
		}
	}
	if !slices.Equal(names, []string{path}) {
		slices.Sort(names)
		return "files", fmt.Sprintf("pull request #%d changes %s; an image pin changes %s only", pr.Number, cmp.Or(strings.Join(names, ", "), "no file"), path), nil
	}
	if pr.MergeBase == "" || pr.HeadSHA == "" {
		return "", "", fmt.Errorf("pull request #%d: Forgejo names no merge base or head yet", pr.Number)
	}
	var cfgs [2]policy.ProjectConfig
	for n, commit := range []string{pr.MergeBase, pr.HeadSHA} {
		b, err := i.Config.File(ctx, commit, rel)
		if err != nil {
			return "", "", err
		}
		if cfgs[n], err = policy.DecodeProject(b); err != nil {
			return "fields", fmt.Sprintf("%s at %s does not decode: %v", path, commit, err), nil
		}
		cfgs[n].Images = nil
	}
	if !reflect.DeepEqual(cfgs[0], cfgs[1]) {
		return "fields", fmt.Sprintf("pull request #%d changes %s beyond its images block", pr.Number, path), nil
	}
	tree, err := i.Config.Files(ctx, pr.HeadSHA)
	if err != nil {
		return "", "", err
	}
	if _, err := factoryd.CheckTree(tree, i.Ladder); err != nil {
		return "check", fmt.Sprintf("the tree at the head of pull request #%d fails the factory's config check: %v", pr.Number, err), nil
	}
	return "", "", nil
}

// imagesBlock is a project file's top-level images block of pins, names
// sorted and each pin's fields in ImagePin's order; "" for none.
func imagesBlock(pins map[string]policy.ImagePin) (string, error) {
	if len(pins) == 0 {
		return "", nil
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(map[string]map[string]policy.ImagePin{"images": pins}); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

var imagesKeyRE = regexp.MustCompile(`^images:(\s|$)`)

// withImages is file with its top-level images block, from the key through
// the last indented line before the next top-level key, replaced by block,
// every other byte kept; a file without one gets block at its end.
func withImages(file []byte, block string) []byte {
	lines := strings.SplitAfter(string(file), "\n")
	start := slices.IndexFunc(lines, imagesKeyRE.MatchString)
	if start < 0 {
		s := string(file)
		if block != "" && s != "" && !strings.HasSuffix(s, "\n") {
			s += "\n"
		}
		return []byte(s + block)
	}
	end := start + 1
	for n := start + 1; n < len(lines); n++ {
		l := lines[n]
		if strings.TrimSpace(l) == "" || l[0] == '#' {
			continue
		}
		if l[0] != ' ' && l[0] != '\t' {
			break
		}
		end = n + 1
	}
	return []byte(strings.Join(lines[:start], "") + block + strings.Join(lines[end:], ""))
}

// ImageDispatches is when factoryd last dispatched the build of key of
// project's image and how often it did, zero and 0 when never.
func (s *Store) ImageDispatches(ctx context.Context, project, image, key string) (time.Time, int, error) {
	var at sql.NullTime
	var n int
	err := s.DB().QueryRowContext(ctx, `SELECT dispatched_at, dispatches FROM image_builds WHERE project = $1 AND image = $2 AND key = $3`,
		project, image, key).Scan(&at, &n)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, 0, nil
	}
	return at.Time, n, err
}

// RecordImageDispatch records a dispatch of the build of key at at.
func (s *Store) RecordImageDispatch(ctx context.Context, project, image, key string, at time.Time) error {
	_, err := s.DB().ExecContext(ctx, `INSERT INTO image_builds (project, image, key, dispatched_at, dispatches) VALUES ($1, $2, $3, $4, 1)
		ON CONFLICT (project, image, key) DO UPDATE SET dispatched_at = EXCLUDED.dispatched_at, dispatches = image_builds.dispatches + 1`,
		project, image, key, at)
	return err
}

// ResetImageDispatches sets the dispatches of key to none.
func (s *Store) ResetImageDispatches(ctx context.Context, project, image, key string) error {
	_, err := s.DB().ExecContext(ctx, `UPDATE image_builds SET dispatches = 0 WHERE project = $1 AND image = $2 AND key = $3 AND dispatches <> 0`,
		project, image, key)
	return err
}

// RecordImageRead records that the pass started at at read key as the
// desired key of project's image.
func (s *Store) RecordImageRead(ctx context.Context, project, image, key string, at time.Time) error {
	_, err := s.DB().ExecContext(ctx, `INSERT INTO image_builds (project, image, key, read_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (project, image, key) DO UPDATE SET read_at = EXCLUDED.read_at`, project, image, key, at)
	return err
}

// ImagePins are image_pins' rows, by project and image.
func (s *Store) ImagePins(ctx context.Context) ([]ImagePinRow, error) {
	rows, err := s.DB().QueryContext(ctx, `SELECT project, image, key, digest, previous_key, previous_digest, since, unpinned_at, retained, removal_task, checked_at
		FROM image_pins ORDER BY project, image`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ImagePinRow
	for rows.Next() {
		var r ImagePinRow
		var unpinned, checked sql.NullTime
		if err := rows.Scan(&r.Project, &r.Image, &r.Key, &r.Digest, &r.PreviousKey, &r.PreviousDigest, &r.Since, &unpinned, &r.Retained, &r.RemovalTask, &checked); err != nil {
			return nil, err
		}
		r.UnpinnedAt, r.CheckedAt = unpinned.Time, checked.Time
		out = append(out, r)
	}
	return out, rows.Err()
}

// SaveImagePin writes r over the row of its project and image.
func (s *Store) SaveImagePin(ctx context.Context, r ImagePinRow) error {
	unpinned := sql.NullTime{Time: r.UnpinnedAt, Valid: !r.UnpinnedAt.IsZero()}
	checked := sql.NullTime{Time: r.CheckedAt, Valid: !r.CheckedAt.IsZero()}
	_, err := s.DB().ExecContext(ctx, `INSERT INTO image_pins (project, image, key, digest, previous_key, previous_digest, since, unpinned_at, retained, removal_task, checked_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		ON CONFLICT (project, image) DO UPDATE SET key = EXCLUDED.key, digest = EXCLUDED.digest, previous_key = EXCLUDED.previous_key,
			previous_digest = EXCLUDED.previous_digest, since = EXCLUDED.since, unpinned_at = EXCLUDED.unpinned_at, retained = EXCLUDED.retained,
			removal_task = EXCLUDED.removal_task, checked_at = EXCLUDED.checked_at`,
		r.Project, r.Image, r.Key, r.Digest, r.PreviousKey, r.PreviousDigest, r.Since, unpinned, r.Retained, r.RemovalTask, checked)
	return err
}

// DeleteImagePin deletes the row of project's image.
func (s *Store) DeleteImagePin(ctx context.Context, project, image string) error {
	_, err := s.DB().ExecContext(ctx, `DELETE FROM image_pins WHERE project = $1 AND image = $2`, project, image)
	return err
}

// ImageUsed is whether a card of repository, unfinished or finished since
// since, names image, or ran on a build of it: its image_digest is
// <host>/<store>@<digest>. A card created since since is one of them.
func (s *Store) ImageUsed(ctx context.Context, repository, image, store string, since time.Time) (bool, error) {
	var used bool
	err := s.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tasks WHERE repository = $1 AND (image = $2 OR strpos(image_digest, $3) > 0)
		AND (finished_at IS NULL OR finished_at >= $4))`, repository, image, "/"+store+"@", since).Scan(&used)
	return used, err
}

// ImageRemovalCard is the brief of the card that removes image of
// project, pinned for 30 days with no card run on it.
func ImageRemovalCard(image, project string) brief.Text {
	b := cases.SourceBriefs[kernel.SourceImageRemoval](cases.BriefFacts{Name: image})
	b.Body = alerts.CardText(fmt.Sprintf("Image %s of project %s has been pinned for 30 days, and no card ran on it in that time.\n\n"+
		"Delete the %s entry from %s and change nothing else; where it is the file's only entry, delete the file, as an images file declares one image at least. "+
		"After this card merges, the factory unpins the image, keeps its last build in the store for 30 days, then deletes it.\n\n"+
		"Acceptance:\n- %s no longer declares image %s.\n- %s passes the factory's check, which the policy gate runs on this pull request.",
		image, project, image, sessionfacts.ImagesPath, sessionfacts.ImagesPath, image, sessionfacts.ImagesPath), alerts.CardFields{Rung: alerts.RungCheap, RungReason: "one entry deleted"})
	return b
}
