package console

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// fakeMirrors are the mirror rows by project and direction and Forgejo's
// push mirrors by repository, recording every Forgejo call.
type fakeMirrors struct {
	mu    sync.Mutex
	rows  map[string]factoryd.Mirror
	push  map[string][]forge.PushMirror
	calls []string
	fail  error // AddPushMirror's answer
	put   error // PutMirror's answer
	setPR error // SetImportPR's answer
	// cleared are the repositories whose GitHub failures were cleared
	cleared []string
	// deletes are the DeleteMirror calls as "project direction"
	deletes []string
}

func (f *fakeMirrors) ClearGitHubFailures(_ context.Context, repository string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared = append(f.cleared, repository)
	return nil
}

func (f *fakeMirrors) Mirror(_ context.Context, project, direction string) (factoryd.Mirror, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.rows[project+" "+direction]
	m.Token = ""
	return m, ok, nil
}

func (f *fakeMirrors) MirrorToken(_ context.Context, project, direction string) (factoryd.Mirror, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.rows[project+" "+direction]
	return m, ok, nil
}

func (f *fakeMirrors) PutMirror(_ context.Context, m factoryd.Mirror) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.put != nil {
		return f.put
	}
	f.rows[m.Project+" "+m.Direction] = m
	return nil
}

func (f *fakeMirrors) SetImportPR(_ context.Context, project string, pr int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setPR != nil {
		return f.setPR
	}
	m, ok := f.rows[project+" import"]
	if !ok {
		return kernel.ErrNotFound
	}
	m.PR = pr
	f.rows[project+" import"] = m
	return nil
}

func (f *fakeMirrors) DeleteMirror(_ context.Context, project, direction string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletes = append(f.deletes, project+" "+direction)
	delete(f.rows, project+" "+direction)
	return nil
}

// call records one Forgejo call and changes repo's push mirrors by edit.
func (f *fakeMirrors) call(repo kernel.Repo, call string, edit func([]forge.PushMirror) []forge.PushMirror) []forge.PushMirror {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	f.push[repo.String()] = edit(f.push[repo.String()])
	return slices.Clone(f.push[repo.String()])
}

func same(ms []forge.PushMirror) []forge.PushMirror { return ms }

func (f *fakeMirrors) PushMirrors(_ context.Context, repo kernel.Repo) ([]forge.PushMirror, error) {
	return f.call(repo, "PushMirrors "+repo.String(), same), nil
}

func (f *fakeMirrors) AddPushMirror(_ context.Context, repo kernel.Repo, address, username, token string) error {
	f.call(repo, "AddPushMirror "+repo.String()+" "+address+" "+username+" "+token, func(ms []forge.PushMirror) []forge.PushMirror {
		if f.fail != nil {
			return ms
		}
		return append(ms, forge.PushMirror{RemoteName: fmt.Sprintf("remote_mirror_%d", len(f.calls)), RemoteAddress: address})
	})
	return f.fail
}

func (f *fakeMirrors) SyncPushMirrors(_ context.Context, repo kernel.Repo) error {
	f.call(repo, "SyncPushMirrors "+repo.String(), same)
	return nil
}

func (f *fakeMirrors) DeletePushMirror(_ context.Context, repo kernel.Repo, name string) error {
	f.call(repo, "DeletePushMirror "+repo.String()+" "+name, func(ms []forge.PushMirror) []forge.PushMirror {
		return slices.DeleteFunc(ms, func(m forge.PushMirror) bool { return m.RemoteName == name })
	})
	return nil
}

const ghToken = "ghp_5ecretV4lue"
