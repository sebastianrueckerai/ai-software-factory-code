package projects

import (
	"context"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// MirrorStore is what the registrar reads and writes of the mirror rows
// (PGStore).
type MirrorStore interface {
	MirrorToken(ctx context.Context, project, direction string) (factoryd.Mirror, bool, error)
	SetMirrorState(ctx context.Context, project, direction, state, lastError string, lastUpdate time.Time) error
	SetMirrorToken(ctx context.Context, project, direction, token string) error
	WaitingImports(ctx context.Context, files []string) ([]factoryd.Mirror, error)
	DeleteImport(ctx context.Context, project string, pr int64) error
	SetMirrorSynced(ctx context.Context, project, sha, result string) error
	GitHubCards(ctx context.Context, repository string, since time.Time) ([]kernel.Task, error)
	SetGitHubPR(ctx context.Context, id string, number int64, url, state string) error
}

// onlyMain keeps of project p's push mirrors to its export's remote pms one that
// pushes main alone, made first where none does: Forgejo cannot change the
// branches that a mirror pushes.
func (r *Registrar) onlyMain(ctx context.Context, p kernel.Project, m factoryd.Mirror, pms []forge.PushMirror) error {
	filtered := func(pm forge.PushMirror) bool { return pm.BranchFilter == kernel.MainBranch }
	if !slices.ContainsFunc(pms, filtered) {
		if err := r.Forgejo.AddPushMirror(ctx, p.Repo(), factoryd.GitHubAddress(m.Remote), m.Username, m.Token); err != nil {
			return err
		}
	}
	for _, pm := range pms {
		if !filtered(pm) {
			if err := r.Forgejo.DeletePushMirror(ctx, p.Repo(), pm.RemoteName); err != nil {
				return err
			}
		}
	}
	return nil
}

// mirrorStates records the state of every project's export: "synced
// <ago>" after a clean sync, "failed: <the error's first line>" after a
// failed one or with no push mirror on Forgejo, the row's own before the
// first sync. The token is taken out of Forgejo's error.
func (r *Registrar) mirrorStates(ctx context.Context) {
	if r.Mirrors == nil {
		return
	}
	ps, err := r.Store.Projects(ctx)
	if err != nil {
		log.Printf("projects: mirrors: %v", err)
		return
	}
	for _, p := range ps {
		m, ok, err := r.Mirrors.MirrorToken(ctx, p.Name, factoryd.MirrorExport)
		ok = ok && m.Mode != factoryd.ModePullRequests
		var pms []forge.PushMirror
		if ok && err == nil {
			pms, err = r.Forgejo.PushMirrors(ctx, p.Repo())
		}
		if !ok || err != nil {
			if err != nil {
				log.Printf("project %s: github export: %v", p.Name, err)
			}
			continue
		}
		state, lastErr, last := "failed: Forgejo holds no push mirror to "+m.Remote, "", time.Time{}
		pms = slices.DeleteFunc(pms, func(pm forge.PushMirror) bool {
			return !strings.EqualFold(pm.RemoteAddress, factoryd.GitHubAddress(m.Remote))
		})
		if slices.ContainsFunc(pms, func(pm forge.PushMirror) bool { return pm.BranchFilter != kernel.MainBranch }) {
			if err := r.onlyMain(ctx, p, m, pms); err != nil {
				log.Printf("project %s: github export: a push mirror of main alone: %s", p.Name, strings.ReplaceAll(err.Error(), m.Token, "[token]"))
			}
			continue // the next poll reads the mirror that stands
		}
		if len(pms) > 0 {
			lastErr, last, state = strings.ReplaceAll(pms[0].LastError, m.Token, "[token]"), pms[0].LastUpdate, m.State
			first, _, _ := strings.Cut(lastErr, "\n")
			switch {
			case lastErr != "":
				state = "failed: " + textutil.Truncate(first, 120)
			case !last.IsZero():
				state = "synced " + textutil.Ago(time.Since(last))
			}
		}
		if err := r.Mirrors.SetMirrorState(ctx, p.Name, factoryd.MirrorExport, state, lastErr, last); err != nil {
			log.Printf("project %s: github export: %v", p.Name, err)
		}
	}
}
