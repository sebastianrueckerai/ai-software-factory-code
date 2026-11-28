package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Visioner is one look at an image on a task's account, purpose vision:
// OperatorModel.Vision, the chat's look.
type Visioner interface {
	Vision(ctx context.Context, taskID, alias, thread, ask string, image []byte, contentType string) (string, error)
}

// fileReadTimeout bounds the read of the file a look or a digest names,
// from Forgejo or the session's pod; the model call has its own.
const fileReadTimeout = 20 * time.Second

// imageExts are the file name extensions of a card's images.
var imageExts = []string{".png", ".jpg", ".jpeg", ".webp", ".gif"}

// attachmentUUID finds an attachment's uuid in a card_image, its
// /attachments/ link or the uuid alone.
var attachmentUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// lookRefusal is a look factoryd refuses: status, and the one sentence
// the agent corrects its call by.
type lookRefusal struct {
	status   int
	sentence string
}

func (e *lookRefusal) Error() string { return e.sentence }

// ImageLookHandler is POST /internal/image-look, the gateway's hand-over
// of a session's analyze_image: {task_id, path or card_image, ask} answers
// {"text"}, the image's name and what the task's vision model saw. A card
// image is one attached to the card's issue, its comments, or its parent
// card's; a path is read from the task's running session's workspace.
// Every refusal is one sentence.
func (r *Runner) ImageLookHandler(v Visioner) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		var in struct {
			TaskID    string `json:"task_id"`
			Path      string `json:"path"`
			CardImage string `json:"card_image"`
			Ask       string `json:"ask"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10)).Decode(&in); err != nil {
			http.Error(w, "body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if in.TaskID == "" || (in.Path == "") == (in.CardImage == "") {
			http.Error(w, "task_id and exactly one of path and card_image are required", http.StatusBadRequest)
			return
		}
		ctx := req.Context()
		t, ok, err := r.store.Task(ctx, in.TaskID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if !ok {
			http.Error(w, "no task "+in.TaskID, http.StatusNotFound)
			return
		}
		if Final(t.Status) {
			http.Error(w, "task "+in.TaskID+" is "+t.Status, http.StatusConflict)
			return
		}
		alias := r.cfg.Policy().Document.FactoryModel(t.RequiredCapabilities, policy.PurposeVision)
		if alias == "" {
			http.Error(w, fmt.Sprintf("the classes %q of task %s name no vision_model, which a look calls", t.RequiredCapabilities, t.ID), http.StatusConflict)
			return
		}
		rctx, cancel := context.WithTimeout(ctx, fileReadTimeout)
		var name, from string
		var data []byte
		if in.Path != "" {
			from, name = "the session's sandbox", in.Path
			data, err = r.workspaceFile(rctx, t, "/image", in.Path, policy.MaxLookBytes, in.Path+" is larger than 8 MiB")
		} else {
			from = "Forgejo"
			name, data, err = r.cardImage(rctx, t, in.CardImage)
		}
		cancel()
		var no *lookRefusal
		if errors.As(err, &no) {
			http.Error(w, no.sentence, no.status)
			return
		}
		if err != nil {
			log.Printf("image look of task %s at %s: %v", t.ID, name, err)
			http.Error(w, fmt.Sprintf("%s did not answer the read of %s: try again shortly", from, name), http.StatusBadGateway)
			return
		}
		ct := http.DetectContentType(data)
		if !slices.Contains(policy.LookTypes, ct) {
			http.Error(w, fmt.Sprintf("%s is %s, not a PNG, JPEG, WebP or GIF image", name, ct), http.StatusUnsupportedMediaType)
			return
		}
		text, err := v.Vision(ctx, t.ID, alias, "", in.Ask, data, ct)
		var refused *policy.Refusal
		switch {
		case errors.As(err, &refused):
			http.Error(w, refusedSentence("the look at "+name, refused), http.StatusConflict)
			return
		case err != nil:
			log.Printf("image look of task %s at %s: %v", t.ID, name, err)
			http.Error(w, fmt.Sprintf("the vision model did not answer on %s: try again shortly", name), http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"text": name + ": " + text}) // #nosec G104 -- best-effort response write
	}
}

// cardImage is the image ref names among those attached to task t's issue
// and its comments, then its parent card's: by uuid when ref holds one,
// else by name, with or without its extension.
func (r *Runner) cardImage(ctx context.Context, t Task, ref string) (string, []byte, error) {
	repo, err := SplitRepo(t.Repository)
	if err != nil {
		return ref, nil, err
	}
	var issues []int64
	if t.IssueNumber != 0 {
		issues = append(issues, t.IssueNumber)
	}
	if t.Parent != "" {
		p, ok, err := r.store.Task(ctx, t.Parent)
		if err != nil {
			return ref, nil, err
		}
		if ok && p.IssueNumber != 0 && p.Repository == t.Repository && p.IssueNumber != t.IssueNumber {
			issues = append(issues, p.IssueNumber)
		}
	}
	if len(issues) == 0 {
		return ref, nil, &lookRefusal{http.StatusConflict, fmt.Sprintf("task %s has no issue, so no card image: look at a workspace file with path", t.ID)}
	}
	var images []IssueAsset
	for _, n := range issues {
		assets, err := r.forgejo.IssueAssets(ctx, repo.Owner, repo.Name, n)
		if err != nil {
			return ref, nil, err
		}
		comments, err := r.forgejo.ListIssueComments(ctx, repo.Owner, repo.Name, n)
		if errors.Is(err, ErrAnswerTooLong) {
			return ref, nil, &lookRefusal{http.StatusConflict, fmt.Sprintf("the comments of card %s#%d are over 1 MiB, so their images are not read: look at an image of the issue itself or a workspace file", t.Repository, n)}
		}
		if err != nil {
			return ref, nil, err
		}
		for _, c := range comments {
			assets = append(assets, c.Assets...)
		}
		for _, a := range assets {
			if slices.Contains(imageExts, strings.ToLower(path.Ext(a.Name))) {
				images = append(images, a)
			}
		}
	}
	card := fmt.Sprintf("card %s#%d", t.Repository, issues[0])
	if len(images) == 0 {
		return ref, nil, &lookRefusal{http.StatusNotFound, fmt.Sprintf("%s carries no image: a workspace file is looked at with path", card)}
	}
	uuid := attachmentUUID.FindString(ref)
	var found []IssueAsset
	for _, a := range images {
		if uuid != "" && a.UUID == uuid || uuid == "" && (a.Name == ref || strings.TrimSuffix(a.Name, path.Ext(a.Name)) == ref) {
			found = append(found, a)
		}
	}
	switch {
	case len(found) == 0:
		return ref, nil, &lookRefusal{http.StatusNotFound, fmt.Sprintf("no image %s on %s: its images are %s", ref, card, imageNames(images))}
	case len(found) > 1:
		links := make([]string, len(found))
		for i, a := range found {
			links[i] = "/attachments/" + a.UUID
		}
		return ref, nil, &lookRefusal{http.StatusConflict, fmt.Sprintf("%d images on %s are named %s: name one by its link, %s", len(found), card, ref, strings.Join(links, ", "))}
	}
	a := found[0]
	if a.Size > policy.MaxLookBytes {
		return a.Name, nil, &lookRefusal{http.StatusRequestEntityTooLarge, fmt.Sprintf("%s on %s is larger than 8 MiB", a.Name, card)}
	}
	data, err := r.forgejo.Attachment(ctx, a.UUID, policy.MaxLookBytes)
	if errors.Is(err, ErrAnswerTooLong) {
		return a.Name, nil, &lookRefusal{http.StatusRequestEntityTooLarge, fmt.Sprintf("%s on %s is larger than 8 MiB", a.Name, card)}
	}
	return a.Name, data, err
}

// imageNames lists a card's images by name, a name several share with
// each one's link.
func imageNames(images []IssueAsset) string {
	n := map[string]int{}
	for _, a := range images {
		n[a.Name]++
	}
	out := make([]string, len(images))
	for i, a := range images {
		out[i] = a.Name
		if n[a.Name] > 1 {
			out[i] += " (/attachments/" + a.UUID + ")"
		}
	}
	return strings.Join(out, ", ")
}

// workspaceFile is file p of task t's running session's workspace, which
// the pod's worker reads at route (POST /image, POST /file), refused with
// tooLarge past max bytes: the worker's refusal is its sentence with its
// status.
func (r *Runner) workspaceFile(ctx context.Context, t Task, route, p string, max int, tooLarge string) ([]byte, error) {
	live, ok, err := r.store.LiveSession(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, &lookRefusal{http.StatusConflict, fmt.Sprintf("task %s runs no session now: a workspace file is read from the running session's sandbox", t.ID)}
	}
	ip, err := r.kube.PodIP(ctx, live.Namespace, live.Pod)
	if err != nil {
		return nil, fmt.Errorf("pod address: %w", err)
	}
	body, err := json.Marshal(map[string]string{"path": p})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+net.JoinHostPort(ip, strconv.Itoa(r.messagePort()))+route, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+live.MessageToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := workerReads.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(max)+1))
	switch {
	case err != nil:
		return nil, err
	case resp.StatusCode == http.StatusOK && len(data) > max:
		return nil, &lookRefusal{http.StatusRequestEntityTooLarge, tooLarge}
	case resp.StatusCode == http.StatusOK:
		return data, nil
	case resp.StatusCode == http.StatusNotFound && strings.TrimSpace(string(data)) == "404 page not found":
		return nil, &lookRefusal{http.StatusConflict, fmt.Sprintf("task %s's session runs a worker without the workspace read: its next session has it", t.ID)}
	case resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusUnauthorized:
		return nil, &lookRefusal{resp.StatusCode, strings.TrimSpace(string(data))}
	}
	return nil, fmt.Errorf("worker answered %d: %s", resp.StatusCode, textutil.Truncate(string(bytes.TrimSpace(data)), 300))
}

// issueImageAsk is the ask of the look at an image of a card's issue,
// whose answer its sessions' briefs carry.
const issueImageAsk = "Describe this image from an issue for a coding agent that cannot see it, and copy every text and error message in it word for word."

// StepImageDescribed is the timeline step of an image of a card's issue
// the vision model looked at for its sessions' briefs: the attachment's
// name and uuid, and the text, or why there is none (missing).
const StepImageDescribed = "image_described"

// lookAgainAfter is how long a look that gave no description stands
// before a session's brief asks for it again.
const lookAgainAfter = time.Hour

// issueImages are the images of card t for the session's brief, each as
// the vision model described it: those attached to its issue, to its
// parent's issue (a plan's card, a report task) and to the comments that
// answer its requests for information, the ones its brief quotes. Each is
// looked at once per uuid, by the class's vision_model of doc on the card's
// account, as a session's analyze_image looks, and kept on the card's
// timeline, which its parent's descriptions stand beside; a look that gave
// no description stands for lookAgainAfter. A class without a vision
// model describes none, and an issue Forgejo does not list adds none.
func (r *Runner) issueImages(ctx context.Context, t Task, doc policy.Document) []harness.IssueImage {
	alias := doc.FactoryModel(t.RequiredCapabilities, policy.PurposeVision)
	if alias == "" || r.Vision == nil {
		return nil
	}
	repo, err := SplitRepo(t.Repository)
	if err != nil {
		return nil
	}
	var parent Task
	if t.Parent != "" {
		if p, ok, err := r.store.Task(ctx, t.Parent); err == nil && ok && p.Repository == t.Repository && p.IssueNumber != t.IssueNumber {
			parent = p
		}
	}
	rctx, cancel := context.WithTimeout(ctx, fileReadTimeout)
	defer cancel()
	var assets []IssueAsset
	for _, n := range []int64{t.IssueNumber, parent.IssueNumber} {
		if n == 0 {
			continue
		}
		a, err := r.forgejo.IssueAssets(rctx, repo.Owner, repo.Name, n)
		if err != nil {
			log.Printf("task %s: the images of issue #%d for the brief: %v", t.ID, n, err)
			continue
		}
		assets = append(assets, a...)
	}
	if answers, err := r.storedAnswers(ctx, t.ID); err != nil {
		log.Printf("task %s: the answers, for their images: %v", t.ID, err)
	} else if len(answers) > 0 && t.IssueNumber != 0 {
		comments, err := r.forgejo.ListIssueComments(rctx, repo.Owner, repo.Name, t.IssueNumber)
		if err != nil {
			log.Printf("task %s: the answers' comments, for their images: %v", t.ID, err)
		}
		for _, c := range comments {
			if slices.ContainsFunc(answers, func(e IntakeEvent) bool { return e.CommentID == c.ID }) {
				assets = append(assets, c.Assets...)
			}
		}
	}
	looks := r.imageLooks(ctx, t.ID)
	if parent.ID != "" {
		for uuid, l := range r.imageLooks(ctx, parent.ID) {
			if _, ok := looks[uuid]; !ok && l.Text != "" {
				looks[uuid] = l
			}
		}
	}
	var out []harness.IssueImage
	seen := map[string]bool{}
	for _, a := range assets {
		if seen[a.UUID] || !slices.Contains(imageExts, strings.ToLower(path.Ext(a.Name))) {
			continue
		}
		seen[a.UUID] = true
		l, ok := looks[a.UUID]
		if !ok || l.Text == "" && time.Since(l.Time) >= lookAgainAfter {
			l.Text, l.Missing = r.describeImage(ctx, t, alias, a)
			step := map[string]any{"image": a.Name, "uuid": a.UUID}
			if l.Text != "" {
				step["text"] = l.Text
			} else {
				step["missing"] = l.Missing
			}
			r.record(ctx, t.ID, StepImageDescribed, step)
		}
		out = append(out, harness.IssueImage{Name: a.Name, Text: l.Text, Missing: l.Missing})
	}
	return out
}

// imageLook is one look of a card's timeline at an image: its text, or
// why there is none, and when.
type imageLook struct {
	Time          time.Time
	Text, Missing string
}

// imageLooks are task taskID's latest looks at images by uuid, as its
// timeline keeps them.
func (r *Runner) imageLooks(ctx context.Context, taskID string) map[string]imageLook {
	looks := map[string]imageLook{}
	tl, err := r.objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		log.Printf("task %s: the timeline, for the images described: %v", taskID, err)
		return looks
	}
	for _, line := range bytes.Split(tl, []byte("\n")) {
		var s struct {
			Step, UUID, Text, Missing string
			Time                      time.Time
		}
		if json.Unmarshal(line, &s) == nil && s.Step == StepImageDescribed {
			looks[s.UUID] = imageLook{Time: s.Time, Text: s.Text, Missing: s.Missing}
		}
	}
	return looks
}

// describeImage is the vision model's description of card t's image a by
// alias, the look a session's analyze_image takes with issueImageAsk, or
// why there is none.
func (r *Runner) describeImage(ctx context.Context, t Task, alias string, a IssueAsset) (text, missing string) {
	const tooLarge = "it is larger than 8 MiB"
	if a.Size > policy.MaxLookBytes {
		return "", tooLarge
	}
	rctx, cancel := context.WithTimeout(ctx, fileReadTimeout)
	data, err := r.forgejo.Attachment(rctx, a.UUID, policy.MaxLookBytes)
	cancel()
	switch {
	case errors.Is(err, ErrAnswerTooLong):
		return "", tooLarge
	case err != nil:
		log.Printf("task %s: read image %s for the brief: %v", t.ID, a.Name, err)
		return "", "Forgejo did not answer its read"
	}
	ct := http.DetectContentType(data)
	if !slices.Contains(policy.LookTypes, ct) {
		return "", "it is " + ct + ", not a PNG, JPEG, WebP or GIF image"
	}
	text, err = r.Vision.Vision(ctx, t.ID, alias, "", issueImageAsk, data, ct)
	var refused *policy.Refusal
	switch {
	case errors.As(err, &refused):
		return "", refusedSentence("the look", refused)
	case err != nil:
		log.Printf("task %s: describe image %s for the brief: %s", t.ID, a.Name, r.scrub(err.Error()))
		return "", "the vision model's call failed"
	case strings.TrimSpace(text) == "":
		return "", "the vision model gave no description"
	}
	return text, ""
}
