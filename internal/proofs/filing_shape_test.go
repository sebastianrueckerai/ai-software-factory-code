package proofs_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

type shapeCase struct {
	change func([]factoryd.FiledProof) []factoryd.FiledProof
	want   []string
}

func refuse(change func([]factoryd.FiledProof) []factoryd.FiledProof, want ...string) shapeCase {
	return shapeCase{change, want}
}

// A filing is refused for its shape before any test runs, and no session
// is needed for that: a filing of the right shape meets the missing
// session instead. Every refusal counts a filing, so each case files as
// a prover of its own.
func TestAFilingIsRefusedForItsShapeBeforeAnyTestRuns(t *testing.T) {
	const path = `file_proofs: size_bound: path `
	const pagesOK = "a human criterion names the file its test writes under CHECK_ARTIFACTS: pages_ok or pages_ok.<ext>"
	const calmOK = "file_proofs: reads_calm: a judgement criterion names the file its test writes under CHECK_ARTIFACTS: reads_calm or reads_calm.<ext>"
	calm := func(artifact string) func([]factoryd.FiledProof) []factoryd.FiledProof {
		return func(f []factoryd.FiledProof) []factoryd.FiledProof { f[2].Artifact = artifact; return f }
	}
	cases := map[string]shapeCase{
		"left out": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { return slices.Delete(f, 3, 4) }, "file_proofs: no proof for pages_ok"),
		"an empty filing": refuse(func([]factoryd.FiledProof) []factoryd.FiledProof { return nil },
			"file_proofs: no proof for size_bound", "file_proofs: no proof for door", "file_proofs: no proof for reads_calm", "file_proofs: no proof for pages_ok", "file_proofs: no proof for key_log"),
		"a ghost": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			return append(f, filingEntry("ghost", "TestGhost"))
		},
			"file_proofs: ghost is no criterion or hold-out of this plan"),
		"twice":    refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { return append(f, f[0]) }, "file_proofs: size_bound is filed twice"),
		"outside":  refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Path = "../x_test.go"; return f }, path+`"../x_test.go": a relative path inside the repository`),
		"absolute": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Path = "/abs/x_test.go"; return f }, path+`"/abs/x_test.go": a relative path inside the repository`),
		"a workflow": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Path = ".forgejo/workflows/x_test.go"
			return f
		},
			path+`".forgejo/workflows/x_test.go": closed to agents, the template owns it`),
		"a workflow in capitals": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Path = ".GitHub/x_test.go"; return f },
			path+`".GitHub/x_test.go": closed to agents, the template owns it`),
		"no test file": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Path = "proofs/size_bound/notes.go"
			return f
		},
			path+`"proofs/size_bound/notes.go": a test file the project's tools run, its name ending in _test.go, .test.ts or .spec.ts`),
		"a typescript test file": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[0].Path = "proofs/size_bound/a.spec.ts"
			return f
		}),
		"a shared path": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[4].Path = f[0].Path; return f },
			`file_proofs: key_log: path "proofs/size_bound/size_bound_test.go" is size_bound's too`),
		"a shared path once cleaned": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof {
			f[4].Path = "proofs/x/../size_bound/size_bound_test.go"
			return f
		},
			`file_proofs: key_log: path "proofs/x/../size_bound/size_bound_test.go" is size_bound's too`),
		"a flag for a suite": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Suite = "-race"; return f },
			`file_proofs: size_bound: suite "-race": a package path such as ./proofs/size_bound`),
		"a suite outside": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Suite = "proofs/../.."; return f },
			`file_proofs: size_bound: suite "proofs/../..": a package path such as ./proofs/size_bound`),
		"no name": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Name = ""; return f }, "file_proofs: size_bound: name is empty"),
		"a pattern for a name": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Name = "Test.*|TestOther"; return f },
			`file_proofs: size_bound: name "Test.*|TestOther": a test's name of letters, digits, _ and the / of a subtest, such as TestSizeBound or TestSizeBound/over`),
		"no code":       refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Code = " \n"; return f }, "file_proofs: size_bound: code is empty"),
		"too much code": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Code = strings.Repeat("x", 16385); return f }, "file_proofs: size_bound: code is 16385 bytes, at most 16384"),
		"a test's artifact": refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[0].Artifact = "size_bound"; return f },
			"file_proofs: size_bound: a test of kind test writes no artifact"),
		"a human's artifact elsewhere":                           refuse(func(f []factoryd.FiledProof) []factoryd.FiledProof { f[3].Artifact = "out/pages_ok"; return f }, "file_proofs: pages_ok: "+pagesOK),
		"a judgement's artifact in a directory":                  refuse(calm("out/reads_calm.html"), calmOK),
		"a judgement's artifact of another name":                 refuse(calm("page.html"), calmOK),
		"a judgement's artifact with no extension after the dot": refuse(calm("reads_calm."), calmOK),
		"a judgement's artifact with a dash in its extension":    refuse(calm("reads_calm.h-t"), calmOK),
		"a judgement's artifact left out":                        refuse(calm(""), calmOK),
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, false)
			r.filingSeed()
			got, err := r.runner.FileProofs(context.Background(), r.prover(), tc.change(filingValid()))
			want := factoryd.ProofsFiled{Filing: 1, Left: 2, Findings: tc.want}
			if len(tc.want) == 0 {
				want = factoryd.ProofsFiled{Findings: []string{noSession}}
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("filed = %+v, %v, want %+v", got, err, want)
			}
		})
	}
	r := newRig(t, false)
	if got, err := r.runner.FileProofs(context.Background(), "never", filingValid()); err == nil || got.Findings != nil {
		t.Errorf("a task the store does not hold = %+v, %v, want an error", got, err)
	}
}

// A refusal on the plan's timeline names a hold-out by its entry id alone,
// with none of its test's path, suite or name, and an entry that shares one
// of these with a hold-out is logged as masked as the hold-out is. The
// prover reads the full text.
func TestAFilingsRefusalsOnTheTimelineNameAHoldoutByItsEntryAlone(t *testing.T) {
	r := newRig(t, false)
	r.filingSeed()
	v := filingValid()
	hold, mine := v[4], v[0]
	hold.Name = ""
	mine.Path, mine.Suite = hold.Path, "-race"
	f := []factoryd.FiledProof{hold, mine, v[1], v[2], v[3], filingEntry("ghost", "TestGhost")}
	got, err := r.runner.FileProofs(context.Background(), r.prover(), f)
	want := factoryd.ProofsFiled{Filing: 1, Left: 2, Findings: []string{
		"file_proofs: key_log: name is empty",
		`file_proofs: size_bound: path "proofs/key_log/key_log_test.go" is key_log's too`,
		`file_proofs: size_bound: suite "-race": a package path such as ./proofs/size_bound`,
		"file_proofs: ghost is no criterion or hold-out of this plan"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("filed = %+v, %v, want %+v", got, err, want)
	}
	events := r.filings()
	if len(events) != 1 {
		t.Fatalf("proofs_filed events = %d, want 1", len(events))
	}
	if got, want := filingJSON(t, events[0].Detail["refusals"]), `["file_proofs: holdout-4: name is empty","file_proofs: size_bound: path is holdout-4's too",`+
		`"file_proofs: size_bound: suite: a package path inside the repository","file_proofs: an entry names no criterion or hold-out of this plan"]`; got != want {
		t.Errorf("the refusals logged = %s, want %s", got, want)
	}
	var entries []map[string]any
	if err := json.Unmarshal([]byte(filingJSON(t, events[0].Detail["proofs"])), &entries); err != nil || len(entries) != 6 {
		t.Fatalf("the entries logged = %v, %v, want six", entries, err)
	}
	logged := []map[string]any{{"criterion": "holdout-4"}, {"criterion": "size_bound"},
		{"criterion": "door", "name": "TestDoor", "path": "proofs/door/door_test.go", "suite": "./proofs/door"}}
	if !reflect.DeepEqual(entries[:3], logged) || !reflect.DeepEqual(entries[5], map[string]any{}) {
		t.Errorf("the entries logged = %v, want the hold-out and its sharer by criterion alone, the ghost bare", entries)
	}
	if log := filingJSON(t, events[0].Detail); strings.Contains(log, "key_log") || strings.Contains(log, "TestKeyLog") {
		t.Errorf("the timeline names the hold-out's test: %s", log)
	}
}

// Only a running prover files, and only while its plan takes proofs.
func TestAFilingOfATaskThatIsNoRunningProverIsRefused(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, false)
	r.filingSeed()
	if got, err := r.runner.FileProofs(ctx, r.task, filingValid()); err != nil || !reflect.DeepEqual(got, factoryd.ProofsFiled{Findings: []string{"file_proofs: the task is no plan's prover"}}) {
		t.Errorf("a card filed = %+v, %v", got, err)
	}
	if err := r.pg.TransitionTask(ctx, r.prover(), []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	if got, err := r.runner.FileProofs(ctx, r.prover(), filingValid()); err != nil || !reflect.DeepEqual(got, factoryd.ProofsFiled{Findings: []string{"file_proofs: the task is done, not running"}}) {
		t.Errorf("a finished prover filed = %+v, %v", got, err)
	}

	r = newRig(t, false)
	r.filingSeed()
	if err := r.pg.EndClosed(ctx, r.plan(), []string{"running"}, "closed by sebastian"); err != nil {
		t.Fatal(err)
	}
	want := factoryd.ProofsFiled{Findings: []string{"file_proofs: plan " + r.plan() + " is closed, so no proof of it is filed: end the session"}}
	if got, err := r.runner.FileProofs(ctx, r.prover(), filingValid()); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a closed plan's prover filed = %+v, %v, want %+v", got, err, want)
	}
	if n := len(r.filings()); n != 0 {
		t.Errorf("proofs_filed events = %d, want none", n)
	}
}
