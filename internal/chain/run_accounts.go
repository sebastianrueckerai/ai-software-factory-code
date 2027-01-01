package chain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// StoreAccountLabel names, on a run's namespace, the run's store account: the
// Forgejo user of its own with which the run writes the store. The label alone
// says that the account is in use, so the namespace exists before the account.
const StoreAccountLabel = "factory.ai/store-account"

// RunAccounts makes the store accounts and deletes each one after its run. The
// store reads a login's account on every request, so every login made from an
// account ends with it.
type RunAccounts struct {
	Forgejo *forge.Forgejo
	OpenBao forge.SecretReader
	Kube    kube.Kube

	mu  sync.Mutex
	due time.Time // of the next sweep

	// What the last sweeps left, which the spawner's poll alone writes and
	// reads: failing is when they began to fail and why the last one did; kept
	// are the accounts that no run can have left.
	failing time.Time
	why     string
	kept    []string
}

const (
	runAccountSweep = 10 * time.Minute
	runAccountRetry = time.Minute
	// runAccountGrace is how long the sweep may fail before a human hears of it.
	runAccountGrace = 10 * time.Minute
)

// NewRunAccount is the name of a new store account.
func NewRunAccount() string { return "run-" + RunSuffix() }

// RunSuffix names a run: its start time leads, so a later sweep can tell a
// run left behind.
func RunSuffix() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%d-%s", time.Now().Unix(), hex.EncodeToString(b))
}

// Login makes the store account that namespace ns names, in team of org, which
// writes org's packages and nothing else, and returns its token.
func (r *RunAccounts) Login(ctx context.Context, admin forge.AdminAuth, ns, account, org, team string) (string, error) {
	u, err := r.Forgejo.AdminCreateRunAccount(ctx, admin, account, ns)
	if err != nil {
		return "", fmt.Errorf("make the store account %s: %w", account, err)
	}
	log.Printf("store accounts: %s, number %d, made for %s", account, u.ID, ns)
	if _, err := r.Forgejo.AdminEnsurePackageTeam(ctx, admin, org, team, account); err != nil {
		return "", fmt.Errorf("the package team %s of %s: %w", team, org, err)
	}
	token, err := r.Forgejo.AdminMintToken(ctx, admin, account, "store", []string{"write:package"}, nil)
	if err != nil {
		return "", fmt.Errorf("mint the token of the store account %s: %w", account, err)
	}
	return token, nil
}

// SweepSoon has the next poll sweep: a run ended.
func (r *RunAccounts) SweepSoon() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.due = time.Time{}
}

// Sweep deletes each store account that no live namespace names, when it is due:
// at the start, after a run's end, a minute after a failure, and every
// runAccountSweep.
func (r *RunAccounts) Sweep(ctx context.Context) {
	now := time.Now()
	r.mu.Lock()
	wait := now.Before(r.due)
	if !wait {
		r.due = now.Add(runAccountSweep)
	}
	r.mu.Unlock()
	if wait {
		return
	}
	err := r.endLeft(ctx)
	if err != nil {
		log.Printf("store accounts: %v", err)
		if r.failing.IsZero() {
			r.failing = now
		}
		r.why = strings.ReplaceAll(err.Error(), "\n", "; ")
	} else {
		r.failing = time.Time{}
	}
	if err != nil || len(r.kept) > 0 {
		r.mu.Lock()
		defer r.mu.Unlock()
		if retry := now.Add(runAccountRetry); r.due.After(retry) { // not when a run ended meanwhile
			r.due = retry
		}
	}
}

// endLeft lists the accounts before the namespaces: an account's namespace
// exists before it does, so the account of a run that starts now is never one
// without a namespace.
func (r *RunAccounts) endLeft(ctx context.Context) error {
	const unread = "factoryd cannot read which store accounts are left: %w"
	admin, err := forge.AdminLogin(ctx, r.OpenBao)
	if err != nil {
		return fmt.Errorf(unread, err)
	}
	accounts, err := r.Forgejo.AdminRunAccounts(ctx, admin)
	if err != nil {
		return fmt.Errorf(unread, err)
	}
	named, err := r.Kube.ListNamespacesByLabel(ctx, StoreAccountLabel, "")
	if err != nil {
		return fmt.Errorf(unread, err)
	}
	r.kept = nil
	var errs []error
	for _, u := range accounts {
		if slices.ContainsFunc(named, func(ns kube.NamespaceInfo) bool { return ns.Labels[StoreAccountLabel] == u.Name && !ns.Terminating }) {
			continue
		}
		switch err := r.Forgejo.AdminPurgeRunAccount(ctx, admin, u); {
		case errors.Is(err, forge.ErrNotRunAccount):
			r.kept = append(r.kept, fmt.Sprintf("%s: %v", u.Name, err))
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", u.Name, err))
		default:
			log.Printf("store accounts: %s, number %d, made for %s: deleted", u.Name, u.ID, u.Namespace)
		}
	}
	return errors.Join(errs...)
}

// hold is the alert on what the sweeps left, false when there is none: an
// account that no run can have left at once, a failure after runAccountGrace.
func (r *RunAccounts) hold(now time.Time) (RunnerHold, bool) {
	h := RunnerHold{Key: "store-account", Alert: "A run's store account outlives its run", At: now, NoChange: true,
		Action: "A store account is a Forgejo account named run-<time>-<8 characters>. factoryd makes one for each run that writes images or packages into the factory's store, and deletes it when the run ends. " +
			"While such an account exists, its login can still write the store. The value says what went wrong. " +
			"When it holds an error of Forgejo, of OpenBao or of the cluster, repair that. factoryd tries again each minute and deletes the accounts by itself. " +
			"When it says that factoryd does not delete an account, somebody else made or changed that account. Find out who, and delete the account in Forgejo's site administration. " +
			"The alert clears after factoryd finds no such account, once a runner pod runs or no job waits."}
	lines := slices.Clone(r.kept)
	if !r.failing.IsZero() && now.Sub(r.failing) >= runAccountGrace {
		h.At, h.NoChange = r.failing.Add(runAccountGrace), false
		lines = append(lines, r.why)
	}
	h.Lines = []string{strings.Join(lines, "; ")}
	return h, len(lines) > 0
}
