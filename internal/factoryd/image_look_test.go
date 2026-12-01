package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	uuidA = "aaaaaaaa-1111-4111-8111-111111111111"
	uuidB = "bbbbbbbb-2222-4222-8222-222222222222"
	uuidC = "cccccccc-3333-4333-8333-333333333333"
	uuidD = "dddddddd-4444-4444-8444-444444444444"
)

// pngBytes is a PNG header and some pixel bytes, which the sniffer reads
// as image/png.
var pngBytes = append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), bytes.Repeat([]byte{7}, 64)...)

type fakeVision struct {
	mu    sync.Mutex
	calls []string
	image []byte
	err   error
	// empty answers no words
	empty bool
	// text answers in place of the login form's words
	text string
	// hold, when set, keeps each call until it is closed
	hold chan struct{}
}

func (f *fakeVision) Vision(_ context.Context, taskID, alias, thread, ask string, image []byte, contentType string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, taskID+"|"+alias+"|"+thread+"|"+ask+"|"+contentType)
	f.image = image
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.empty {
		return " ", f.err
	}
	return cmp.Or(f.text, "a login form, the button grey"), f.err
}

func (f *fakeVision) called() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type lookEnv struct {
	runner   *Runner
	store    *fakeStore
	vision   *fakeVision
	mu       sync.Mutex
	fetched  []string // the attachments Forgejo served, with their auth
	forgejo  int      // the requests Forgejo answered
	workerIn []string // the bodies the pod's worker read, with their bearer
	serve    map[string][]byte
}

// planText is the workspace's docs/plan.md.
const planText = "# Plan\n\nTwo cards: the store, then the page.\n"

// newLookEnv is a runner whose coder class names vision_model vision,
// task t-1 on card sf/app#12 running a session in pod factory-agents-x/p1,
// and child t-2 (card #13, no images of its own) of parent t-1. Card #12
// carries img1.png on its issue and two image.png and a notes.txt on a
// comment; the workspace holds shots/home.png, docs/plan.md, docs/long.md,
// docs/wide.md and docs/big.md, which is 100 MB by its size and never read.
func newLookEnv(t *testing.T) *lookEnv {
	t.Helper()
	e := &lookEnv{store: newFakeStore(), vision: &fakeVision{}, serve: map[string][]byte{
		uuidA: pngBytes, uuidB: pngBytes, uuidC: append([]byte("GIF89a"), pngBytes...), uuidD: []byte("just words"),
	}}
	fj := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.forgejo++
		e.mu.Unlock()
		switch r.URL.Path {
		case "/api/v1/repos/sf/app/issues/12":
			io.WriteString(w, `{"number":12,"assets":[{"name":"img1.png","size":72,"uuid":"`+uuidA+`"}]}`)
		case "/api/v1/repos/sf/app/issues/12/comments":
			io.WriteString(w, `[{"id":5,"body":"see","assets":[{"name":"image.png","size":72,"uuid":"`+uuidB+`"},{"name":"image.png","size":78,"uuid":"`+uuidC+`"},{"name":"notes.txt","size":3,"uuid":"`+uuidD+`"}]}]`)
		case "/api/v1/repos/sf/app/issues/13":
			io.WriteString(w, `{"number":13,"assets":[]}`)
		case "/api/v1/repos/sf/app/issues/13/comments":
			io.WriteString(w, `[]`)
		case "/api/v1/repos/sf/app/issues/14":
			io.WriteString(w, `{"number":14,"assets":[]}`)
		case "/api/v1/repos/sf/app/issues/14/comments":
			io.WriteString(w, `[{"id":9,"body":"`+strings.Repeat("x", maxForgejoAnswer)+`"}]`)
		case "/api/v1/repos/sf/app/issues/15":
			http.Error(w, "boom", http.StatusInternalServerError)
		case "/api/v1/repos/sf/app/issues/16":
			var assets []string
			for i := range 12 {
				assets = append(assets, fmt.Sprintf(`{"name":"shot%d.png","size":72,"uuid":"%s"}`, i+1, uuidA[:len(uuidA)-2]+fmt.Sprintf("%02d", i)))
			}
			io.WriteString(w, `{"number":16,"assets":[`+strings.Join(assets, ",")+`]}`)
		default:
			uuid, ok := strings.CutPrefix(r.URL.Path, "/attachments/")
			if !ok {
				http.NotFound(w, r)
				return
			}
			user, pw, _ := r.BasicAuth()
			e.mu.Lock()
			e.fetched = append(e.fetched, uuid+" "+user+":"+pw)
			e.mu.Unlock()
			b, ok := e.serve[uuid]
			if !ok {
				b = pngBytes
			}
			w.Write(b)
		}
	}))
	t.Cleanup(fj.Close)
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		e.workerIn = append(e.workerIn, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		e.mu.Unlock()
		var in struct{ Path string }
		json.Unmarshal(b, &in)
		if r.URL.Path == "/size" {
			switch in.Path {
			case "docs/plan.md":
				io.WriteString(w, strconv.Itoa(len(planText)))
				return
			case "docs/long.md":
				io.WriteString(w, strconv.Itoa(len(longDigestFile())))
				return
			case "docs/wide.md":
				io.WriteString(w, strconv.Itoa(len(wideDigestFile())))
				return
			case "docs/big.md":
				io.WriteString(w, "100000000")
				return
			}
		}
		switch in.Path {
		case "shots/home.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pngBytes)
		case "docs/plan.md":
			io.WriteString(w, planText)
		case "docs/long.md":
			io.WriteString(w, longDigestFile())
		case "docs/wide.md":
			io.WriteString(w, wideDigestFile())
		case "/etc/hostname":
			http.Error(w, "/etc/hostname is outside the workspace", http.StatusForbidden)
		case "old.png":
			http.NotFound(w, r)
		default:
			http.Error(w, "no file "+in.Path+" in the workspace", http.StatusNotFound)
		}
	}))
	t.Cleanup(worker.Close)
	_, port, _ := net.SplitHostPort(worker.Listener.Addr().String())
	kube := newFakeKube()
	kube.pods["factory-agents-x/p1"] = &fakePod{ns: "factory-agents-x", name: "p1", phase: "Running"}
	ctx := context.Background()
	for _, task := range []Task{
		{ID: "t-1", Repository: "sf/app", IssueNumber: 12, Status: "running", RequiredCapabilities: []string{"coder"}, Track: "direct"},
		{ID: "t-2", Repository: "sf/app", IssueNumber: 13, Status: "running", RequiredCapabilities: []string{"coder"}, Parent: "t-1", Track: "direct"},
		{ID: "t-3", Repository: "sf/app", IssueNumber: 14, Status: "running", RequiredCapabilities: []string{"coder"}, Track: "direct"},
		{ID: "t-4", Repository: "sf/app", IssueNumber: 15, Status: "running", RequiredCapabilities: []string{"coder"}, Track: "direct"},
		{ID: "t-6", Repository: "sf/app", IssueNumber: 16, Status: "running", RequiredCapabilities: []string{"coder"}, Track: "direct"},
	} {
		if err := e.store.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.store.PutLiveSession(ctx, LiveSession{TaskID: "t-1", SessionID: "s1", Namespace: "factory-agents-x", Pod: "p1", MessageToken: "msg-tok"}); err != nil {
		t.Fatal(err)
	}
	cfg := testRunnerConfig()
	pv := testPolicyVersion()
	coder := pv.Document.Classes["coder"]
	coder.VisionModel = "vision"
	pv.Document.Classes["coder"] = coder
	cfg.Policy = func() policy.Version { return pv }
	e.runner = &Runner{cfg: cfg, store: e.store, kube: kube, forgejo: &Forgejo{BaseURL: fj.URL, BotUser: "factory-agent", BotPassword: "bot-pw"}}
	e.runner.workerPort, _ = strconv.Atoi(port)
	return e
}

func (e *lookEnv) look(t *testing.T, body string) (int, string) {
	t.Helper()
	rr := httptest.NewRecorder()
	e.runner.ImageLookHandler(e.vision)(rr, httptest.NewRequest(http.MethodPost, "/internal/image-look", strings.NewReader(body)))
	return rr.Code, strings.TrimSpace(rr.Body.String())
}

// A card image named as the card's text names it: Forgejo's attachment,
// read with the bot's login, looked at by the coder's vision alias on the
// card's own task, the ask passed on.
func TestImageLookAtACardImage(t *testing.T) {
	e := newLookEnv(t)
	code, body := e.look(t, `{"task_id":"t-1","card_image":"img1","ask":"is the button blue?"}`)
	if code != http.StatusOK || body != `{"text":"img1.png: a login form, the button grey"}` {
		t.Fatalf("look = %d %s", code, body)
	}
	if len(e.vision.calls) != 1 || e.vision.calls[0] != "t-1|vision||is the button blue?|image/png" || !bytes.Equal(e.vision.image, pngBytes) {
		t.Fatalf("vision calls = %v, image %d bytes", e.vision.calls, len(e.vision.image))
	}
	if len(e.fetched) != 1 || e.fetched[0] != uuidA+" factory-agent:bot-pw" {
		t.Fatalf("fetched = %v", e.fetched)
	}
}

// A comment's image by its link; a name two images share refuses naming
// their links; a name no image has refuses naming the card's images, the
// text file among the attachments left out.
func TestImageLookResolvesCommentImagesAndRefusesAmbiguity(t *testing.T) {
	e := newLookEnv(t)
	code, body := e.look(t, `{"task_id":"t-1","card_image":"![image](/attachments/`+uuidC+`)"}`)
	if code != http.StatusOK || body != `{"text":"image.png: a login form, the button grey"}` || e.vision.calls[0] != "t-1|vision|||image/gif" {
		t.Fatalf("by link = %d %s, vision %v", code, body, e.vision.calls)
	}
	code, body = e.look(t, `{"task_id":"t-1","card_image":"image.png"}`)
	if want := "2 images on card sf/app#12 are named image.png: name one by its link, /attachments/" + uuidB + ", /attachments/" + uuidC; code != http.StatusConflict || body != want {
		t.Fatalf("shared name = %d %q, want 409 %q", code, body, want)
	}
	code, body = e.look(t, `{"task_id":"t-1","card_image":"img9"}`)
	if want := "no image img9 on card sf/app#12: its images are img1.png, image.png (/attachments/" + uuidB + "), image.png (/attachments/" + uuidC + ")"; code != http.StatusNotFound || body != want {
		t.Fatalf("unknown = %d %q, want 404 %q", code, body, want)
	}
	code, body = e.look(t, `{"task_id":"t-1","card_image":"notes.txt"}`)
	if code != http.StatusNotFound || !strings.HasPrefix(body, "no image notes.txt on card sf/app#12") {
		t.Fatalf("a text attachment = %d %q", code, body)
	}
	if len(e.vision.calls) != 1 {
		t.Fatalf("vision calls = %v, want only the one by link", e.vision.calls)
	}
}

// A plan's card finds the screenshot its plan was filed with on the
// parent's issue.
func TestImageLookReadsTheParentCardsImages(t *testing.T) {
	e := newLookEnv(t)
	code, body := e.look(t, `{"task_id":"t-2","card_image":"img1.png"}`)
	if code != http.StatusOK || body != `{"text":"img1.png: a login form, the button grey"}` || e.vision.calls[0] != "t-2|vision|||image/png" {
		t.Fatalf("look = %d %s, vision %v", code, body, e.vision.calls)
	}
}

// A workspace file is read from the running session's pod with the
// session's message bearer; the worker's refusal is passed on with its
// status; a task without a live session refuses.
func TestImageLookAtAWorkspaceFile(t *testing.T) {
	e := newLookEnv(t)
	code, body := e.look(t, `{"task_id":"t-1","path":"shots/home.png","ask":"the header's colour"}`)
	if code != http.StatusOK || body != `{"text":"shots/home.png: a login form, the button grey"}` {
		t.Fatalf("look = %d %s", code, body)
	}
	if e.vision.calls[0] != "t-1|vision||the header's colour|image/png" || !bytes.Equal(e.vision.image, pngBytes) {
		t.Fatalf("vision = %v", e.vision.calls)
	}
	if len(e.workerIn) != 1 || e.workerIn[0] != `/image Bearer msg-tok {"path":"shots/home.png"}` {
		t.Fatalf("worker = %v", e.workerIn)
	}
	if e.forgejo != 0 {
		t.Fatalf("a workspace look asked Forgejo %d times", e.forgejo)
	}
	if code, body := e.look(t, `{"task_id":"t-1","path":"old.png"}`); code != http.StatusConflict ||
		body != "task t-1's session runs a worker without the workspace read: its next session has it" {
		t.Fatalf("an old worker = %d %q", code, body)
	}
	if code, body := e.look(t, `{"task_id":"t-1","path":"shots/none.png"}`); code != http.StatusNotFound || body != "no file shots/none.png in the workspace" {
		t.Fatalf("missing = %d %q", code, body)
	}
	if code, body := e.look(t, `{"task_id":"t-1","path":"/etc/hostname"}`); code != http.StatusForbidden || body != "/etc/hostname is outside the workspace" {
		t.Fatalf("outside = %d %q", code, body)
	}
	if code, body := e.look(t, `{"task_id":"t-2","path":"shots/home.png"}`); code != http.StatusConflict ||
		body != "task t-2 runs no session now: a workspace file is read from the running session's sandbox" {
		t.Fatalf("no session = %d %q", code, body)
	}
	if len(e.vision.calls) != 1 {
		t.Fatalf("vision calls = %v", e.vision.calls)
	}
}

func TestImageLookRefusals(t *testing.T) {
	e := newLookEnv(t)
	e.serve[uuidA] = []byte("<html>not a picture</html>")
	if code, body := e.look(t, `{"task_id":"t-1","card_image":"img1"}`); code != http.StatusUnsupportedMediaType ||
		body != "analyze_image: img1.png is text/html; charset=utf-8, not PNG, JPEG, WebP or GIF: name an image file of one of those types" {
		t.Fatalf("not an image = %d %q", code, body)
	}
	e.serve[uuidA] = bytes.Repeat([]byte{1}, policy.MaxLookBytes+1)
	if code, body := e.look(t, `{"task_id":"t-1","card_image":"img1"}`); code != http.StatusRequestEntityTooLarge || body != "analyze_image: img1.png on card sf/app#12 is larger than 8 MiB: look at a smaller image" {
		t.Fatalf("too large = %d %q", code, body)
	}
	e.serve[uuidA] = pngBytes
	e.vision.err = &policy.Refusal{Decision: "refused_budget", Reason: "task t-1 has 0.000100 EUR left"}
	if code, body := e.look(t, `{"task_id":"t-1","card_image":"img1"}`); code != http.StatusConflict ||
		body != "the look at img1.png was refused (refused_budget): task t-1 has 0.000100 EUR left" {
		t.Fatalf("refused = %d %q", code, body)
	}
	e.vision.err = errors.New("stream ended before [DONE]")
	if code, body := e.look(t, `{"task_id":"t-1","card_image":"img1"}`); code != http.StatusBadGateway ||
		body != "the vision model did not answer on img1.png: try again shortly" {
		t.Fatalf("vision error = %d %q", code, body)
	}
	for in, want := range map[string]string{
		`{"task_id":"t-1"}`: "task_id and exactly one of path and card_image are required",
		`{"task_id":"t-1","path":"a.png","card_image":"img1"}`: "task_id and exactly one of path and card_image are required",
		`{"task_id":"t-9","card_image":"img1"}`:                "no task t-9",
	} {
		if _, body := e.look(t, in); body != want {
			t.Errorf("%s = %q, want %q", in, body, want)
		}
	}

	if code, body := e.look(t, `{"task_id":"t-3","card_image":"img1"}`); code != http.StatusConflict ||
		body != "the comments of card sf/app#14 are over 1 MiB, so their images are not read: look at an image of the issue itself or a workspace file" {
		t.Fatalf("long comments = %d %q", code, body)
	}
	if code, body := e.look(t, `{"task_id":"t-4","card_image":"img1"}`); code != http.StatusBadGateway ||
		body != "Forgejo did not answer the read of img1: try again shortly" {
		t.Fatalf("Forgejo failing = %d %q", code, body)
	}

	pv := testPolicyVersion()
	e.runner.cfg.Policy = func() policy.Version { return pv }
	if code, body := e.look(t, `{"task_id":"t-1","card_image":"img1"}`); code != http.StatusConflict ||
		body != `the classes ["coder"] of task t-1 name no vision_model, which a look calls` {
		t.Fatalf("no vision model = %d %q", code, body)
	}
}

// briefLooks is newLookEnv with a timeline and the vision model wired for
// the briefs' images, and card t-1's request for information answered by
// comment 5, which holds two images and a text file, as its intake events
// keep the answer.
func briefLooks(t *testing.T) *lookEnv {
	t.Helper()
	e := newLookEnv(t)
	objects := &fakeObjectStore{}
	e.runner.objects, e.runner.timeline, e.runner.Vision = objects, &Timeline{Objects: objects}, e.vision
	e.store.intakeEvents = []IntakeEvent{{TaskID: "t-1", Kind: IntakeInfoRequest, Author: "factoryd", CommentID: 4},
		{TaskID: "t-1", Kind: IntakePosterComment, Author: "visitor", Body: "see", CommentID: 5}}
	return e
}

// A card's brief carries the images of its issue and of the answers'
// comments it is given, each looked at once: given only comment 6, which
// holds none, comment 5 adds none, though the intake events hold it as an
// answer. Its plan's card takes its parent's issue's images, as the
// parent's looks described them.
func TestIssueImagesTakeTheAnswersAndTheParentsImages(t *testing.T) {
	e := briefLooks(t)
	ctx := context.Background()
	doc := e.runner.cfg.Policy().Document
	card, _, _ := e.store.Task(ctx, "t-1")
	grey := "a login form, the button grey"
	issue := []harness.IssueImage{{Name: "img1.png", Text: grey}}
	if got := e.runner.issueImages(ctx, card, doc, []int64{6}); !slices.Equal(got, issue) {
		t.Fatalf("t-1's images without comment 5 passed %+v, want its issue's alone", got)
	}
	want := append(issue, harness.IssueImage{Name: "image.png", Text: grey}, harness.IssueImage{Name: "image.png", Text: grey})
	for range 2 {
		if got := e.runner.issueImages(ctx, card, doc, []int64{5}); !slices.Equal(got, want) {
			t.Fatalf("t-1's images %+v, want %+v", got, want)
		}
	}
	if len(e.vision.calls) != 3 {
		t.Fatalf("vision calls %q, want one per image", e.vision.calls)
	}
	child, _, _ := e.store.Task(ctx, "t-2")
	if got := e.runner.issueImages(ctx, child, doc, nil); !slices.Equal(got, issue) || len(e.vision.calls) != 3 {
		t.Fatalf("t-2's images %+v after %d looks, want its parent's img1.png as described", got, len(e.vision.calls))
	}
}

// The screening of a card looks at the card's issue images first; the
// look is the card's, so the card's own brief looks no more.
func TestIssueImagesOfAScreeningAreTheCards(t *testing.T) {
	e := briefLooks(t)
	ctx := context.Background()
	doc := e.runner.cfg.Policy().Document
	screening := Task{ID: "t-5", Repository: "sf/app", Status: "running", RequiredCapabilities: []string{"coder"}, Parent: "t-1", Source: SourceScreening, Track: "direct"}
	if err := e.store.CreateTask(ctx, screening); err != nil {
		t.Fatal(err)
	}
	want := []harness.IssueImage{{Name: "img1.png", Text: "a login form, the button grey"}}
	if got := e.runner.issueImages(ctx, screening, doc, nil); !slices.Equal(got, want) {
		t.Fatalf("the screening's images %+v, want %+v", got, want)
	}
	card, _, _ := e.store.Task(ctx, "t-1")
	if got := e.runner.issueImages(ctx, card, doc, nil); !slices.Equal(got, want) || len(e.vision.calls) != 1 {
		t.Fatalf("the card's images %+v after %d looks, want the screening's one look", got, len(e.vision.calls))
	}
}

// A look that gives no description names why: a refusal by its decision
// and reason, a frozen class's with the reset and no answer for an
// approver, a failed call, an empty answer. It is booked, so the next
// brief within the hour looks no more.
func TestIssueImagesBookALookWithoutADescription(t *testing.T) {
	for name, tc := range map[string]struct {
		err     error
		empty   bool
		missing string
	}{
		"refused": {&policy.Refusal{Decision: policy.RefusedBudget, Reason: "task headroom 0.000000 EUR"}, false,
			"the look was refused (refused_budget): task headroom 0.000000 EUR"},
		"frozen": {&policy.Refusal{Decision: "refused_provider_limit", Reason: "zai's limit holds until 10:00 UTC.", Until: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)}, false,
			"the look was refused (refused_provider_limit): zai's limit holds until 10:00 UTC. The class is frozen until 2026-11-28T10:00:00Z"},
		"failed": {errors.New("stream ended before [DONE]"), false, "the vision model's call failed"},
		"empty":  {nil, true, "the vision model gave no description"},
	} {
		e := briefLooks(t)
		e.store.intakeEvents = nil
		e.vision.err, e.vision.empty = tc.err, tc.empty
		ctx := context.Background()
		card, _, _ := e.store.Task(ctx, "t-1")
		for range 2 {
			if got := e.runner.issueImages(ctx, card, e.runner.cfg.Policy().Document, nil); !slices.Equal(got, []harness.IssueImage{{Name: "img1.png", Missing: tc.missing}}) {
				t.Fatalf("%s: images %+v, want img1.png missing %q", name, got, tc.missing)
			}
		}
		if len(e.vision.calls) != 1 {
			t.Fatalf("%s: vision calls %q, want the one look booked", name, e.vision.calls)
		}
	}
}

// screenedCard is briefLooks with card t-1's issue screening run as the
// workflow runs it: its report task t-5 looks at img1.png, and the
// screening step follows on t-1's timeline.
func screenedCard(t *testing.T) *lookEnv {
	t.Helper()
	e := briefLooks(t)
	ctx := context.Background()
	screening := Task{ID: "t-5", Repository: "sf/app", Status: "running", RequiredCapabilities: []string{"coder"}, Parent: "t-1", Source: SourceScreening, Track: "direct"}
	if err := e.store.CreateTask(ctx, screening); err != nil {
		t.Fatal(err)
	}
	e.runner.issueImages(ctx, screening, e.runner.cfg.Policy().Document, nil)
	e.runner.record(ctx, "t-1", "screening", map[string]any{"verdict": ScreenClear})
	return e
}

// unscreened is the line of an image no screening saw.
const unscreened = "no screening saw it: ask the issue's author what it shows if the work needs it"

// An image the card's screening did not see is not looked at: one
// attached after the screening, or on an answer no screening judged. The
// screened issue image keeps its look.
func TestIssueImagesLeaveOutAnImageNoScreeningSaw(t *testing.T) {
	e := screenedCard(t)
	ctx := context.Background()
	card, _, _ := e.store.Task(ctx, "t-1")
	want := []harness.IssueImage{{Name: "img1.png", Text: "a login form, the button grey"},
		{Name: "image.png", Missing: unscreened}, {Name: "image.png", Missing: unscreened}}
	if got := e.runner.issueImages(ctx, card, e.runner.cfg.Policy().Document, []int64{5}); !slices.Equal(got, want) || e.vision.called() != 1 {
		t.Fatalf("images %+v after %d looks, want %+v after the screening's one", got, e.vision.called(), want)
	}
}

// An answer's images are described before its screening, inside the
// screened answer, so the screening judges them; the brief then carries
// them from those looks.
func TestScreenAnswerJudgesTheAnswersImages(t *testing.T) {
	e := screenedCard(t)
	ll := &fakeLiteLLM{labels: []string{`{"choice":"true","p":0.97}`}}
	e.runner.supervisor = testSupervisorModel(ll.srv(t).URL)
	v := e.runner.cfg.Policy()
	v.Document.Labels = map[string]policy.LabelStep{policy.PurposeAnswerScreener: {}}
	e.runner.cfg.Policy = func() policy.Version { return v }
	val, err := execActivity(t, e.runner, ActivityScreenAnswer, "t-1", "see", "What does it show?", int64(0), int64(5))
	if res := getInto[ScreenResult](t, val, err); res.Verdict != ScreenClear {
		t.Fatalf("verdict %+v, want clear", res)
	}
	var in struct{ Answer string }
	if len(ll.labelCalls) != 1 || json.Unmarshal(ll.labelCalls[0].Input, &in) != nil {
		t.Fatalf("label calls %+v, want one", ll.labelCalls)
	}
	lines := strings.Split(in.Answer, "\n")
	want := "see\n\nImage \"image.png\":\na login form, the button grey\n\nImage \"image.png\":\na login form, the button grey"
	if len(lines) < 3 || strings.Join(lines[1:len(lines)-1], "\n") != want {
		t.Fatalf("screened answer %q, want the text and both images between the markers", in.Answer)
	}
	if res := getInto[ScreenResult](t, val, err); res.Answer != want {
		t.Fatalf("the result's answer %q, want the text the screening judged %q", res.Answer, want)
	}
	card, _, _ := e.store.Task(context.Background(), "t-1")
	images := []harness.IssueImage{{Name: "img1.png", Text: "a login form, the button grey"},
		{Name: "image.png", Text: "a login form, the button grey"}, {Name: "image.png", Text: "a login form, the button grey"}}
	if got := e.runner.issueImages(context.Background(), card, v.Document, []int64{5}); !slices.Equal(got, images) || e.vision.called() != 3 {
		t.Fatalf("brief images %+v after %d looks, want %+v after three", got, e.vision.called(), images)
	}
}

// A brief describes ten images at most and names how many it leaves out;
// a description is cut at 4000 characters.
func TestIssueImagesAreBounded(t *testing.T) {
	e := briefLooks(t)
	e.vision.text = strings.Repeat("a", 4100)
	ctx := context.Background()
	card, _, _ := e.store.Task(ctx, "t-6")
	got := e.runner.issueImages(ctx, card, e.runner.cfg.Policy().Document, nil)
	if len(got) != 11 || e.vision.called() != 10 {
		t.Fatalf("%d images after %d looks, want 10 described and one line for the rest", len(got), e.vision.called())
	}
	if want := strings.Repeat("a", 3999) + "…"; got[0].Text != want {
		t.Fatalf("description of %d characters, want it cut at 4000", len([]rune(got[0].Text)))
	}
	if want := (harness.IssueImage{Name: "shot11.png", Missing: "the brief describes 10 images at most: this one and 1 more are left out"}); got[10] != want {
		t.Fatalf("the rest %+v, want %+v", got[10], want)
	}
}

// heldReads is an object store whose reads wait until hold closes, each
// telling entered first.
type heldReads struct {
	ObjectStore
	entered chan struct{}
	hold    chan struct{}
}

func (h *heldReads) Get(ctx context.Context, key string) ([]byte, error) {
	h.entered <- struct{}{}
	<-h.hold
	return h.ObjectStore.Get(ctx, key)
}

// A screening's look at an image does not join a brief's look at it in
// flight, which a judged card answers "no screening saw it": the
// screening describes the image.
func TestImageLookOfAScreeningJoinsNoOtherLook(t *testing.T) {
	e := screenedCard(t)
	ctx := context.Background()
	card, _, _ := e.store.Task(ctx, "t-1")
	assets := e.runner.commentAssets(ctx, card, Repo{Owner: "sf", Name: "app"}, []int64{5})
	held := &heldReads{ObjectStore: e.runner.objects, entered: make(chan struct{}, 4), hold: make(chan struct{})}
	e.runner.objects = held
	var wg sync.WaitGroup
	got := make([]imageLook, 2)
	wg.Go(func() { got[0] = e.runner.look(ctx, card, "vision", assets[0], false) })
	<-held.entered
	wg.Go(func() { got[1] = e.runner.look(ctx, card, "vision", assets[0], true) })
	time.Sleep(100 * time.Millisecond)
	close(held.hold)
	wg.Wait()
	if got[0].Missing != unscreened || got[1].Text != "a login form, the button grey" {
		t.Fatalf("looks %+v and %+v, want the brief's unscreened and the screening's described", got[0], got[1])
	}
}

// Sibling cards that brief at once share one look at their parent's image.
func TestIssueImagesOfSiblingsLookOnce(t *testing.T) {
	e := briefLooks(t)
	ctx := context.Background()
	sibling := Task{ID: "t-7", Repository: "sf/app", IssueNumber: 13, Status: "running", RequiredCapabilities: []string{"coder"}, Parent: "t-1", Track: "direct"}
	if err := e.store.CreateTask(ctx, sibling); err != nil {
		t.Fatal(err)
	}
	child, _, _ := e.store.Task(ctx, "t-2")
	doc := e.runner.cfg.Policy().Document
	e.vision.hold = make(chan struct{})
	var wg sync.WaitGroup
	got := make([][]harness.IssueImage, 2)
	wg.Go(func() { got[0] = e.runner.issueImages(ctx, child, doc, nil) })
	for e.vision.called() == 0 {
		time.Sleep(time.Millisecond)
	}
	wg.Go(func() { got[1] = e.runner.issueImages(ctx, sibling, doc, nil) })
	time.Sleep(100 * time.Millisecond)
	close(e.vision.hold)
	wg.Wait()
	want := []harness.IssueImage{{Name: "img1.png", Text: "a login form, the button grey"}}
	if !slices.Equal(got[0], want) || !slices.Equal(got[1], want) || e.vision.called() != 1 {
		t.Fatalf("images %+v and %+v after %d looks, want img1.png from one look", got[0], got[1], e.vision.called())
	}
}

// The thin-issue check reads the issue's images as described.
func TestThinIssueReadsTheIssuesImages(t *testing.T) {
	e := briefLooks(t)
	ll := &fakeLiteLLM{labels: []string{`{"choice":"false","p":0.9}`}}
	e.runner.supervisor = testSupervisorModel(ll.srv(t).URL)
	v := e.runner.cfg.Policy()
	v.Document.Labels = map[string]policy.LabelStep{policy.PurposeThinIssue: {}}
	e.runner.cfg.Policy = func() policy.Version { return v }
	val, err := execActivity(t, e.runner, ActivityThinIssue, "t-1")
	if got := getInto[string](t, val, err); got != "" {
		t.Fatalf("ask %q, want none", got)
	}
	want := `{"repository":"sf/app","issue":"","images":[{"name":"img1.png","text":"a login form, the button grey"}]}`
	if len(ll.labelCalls) != 1 || string(ll.labelCalls[0].Input) != want {
		t.Fatalf("label calls %+v, want the input %s", ll.labelCalls, want)
	}
}
