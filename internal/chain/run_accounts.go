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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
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
	// Raise takes what the sweeps left in each poll. clean says that the last
	// sweep left no account, which alone ends the alert; nil raises nothing.
	Raise func(ctx context.Context, holds []RunnerHold, clean bool, now time.Time) error
	Scrub *redact.Scrubber // of the alert's value

	mu  sync.Mutex
	due time.Time // of the next sweep

	// What the last sweeps left, which the spawner's poll alone writes and
	// reads (Sweep): failing is when they began to fail and why the last one did; kept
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
// runAccountSweep. Each call raises what the last sweep left.
func (r *RunAccounts) Sweep(ctx context.Context) {
	now := time.Now()
	defer func() { r.raise(ctx, now) }()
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
			log.Printf("store accounts: %s, number %d, made for %q: deleted", u.Name, u.ID, u.Namespace)
		}
	}
	return errors.Join(errs...)
}

// raise hands Raise what the sweeps left: an account that a check protects at
// once, a failure after runAccountGrace. A factoryd that starts anew with a
// failure has no cause to name yet, and it ends nothing.
func (r *RunAccounts) raise(ctx context.Context, now time.Time) {
	clean := r.failing.IsZero() && len(r.kept) == 0
	h := RunnerHold{Key: "left", Alert: "factoryd cannot delete a store account", Action: accountAction, At: now, NoChange: true}
	lines := slices.Clone(r.kept)
	if !r.failing.IsZero() && now.Sub(r.failing) >= runAccountGrace {
		h.At, h.NoChange = r.failing.Add(runAccountGrace), false
		lines = append(lines, r.why)
	}
	var holds []RunnerHold
	if len(lines) > 0 {
		h.Lines = []string{r.Scrub.String(strings.Join(lines, "; "))}
		holds = append(holds, h)
	}
	if r.Raise == nil || !clean && len(holds) == 0 {
		return
	}
	if err := r.Raise(ctx, holds, clean, now); err != nil {
		log.Printf("store accounts: their alert: %v", err)
	}
}

const accountAction = "The store is the registry for images and packages inside Forgejo. A store account is a Forgejo account named run-<time>-<8 characters>. " +
	"factoryd makes one for each run that writes the store, and deletes it after the run. While the account exists, its login can still write the store. " +
	"The value of this alert names one of two causes, or both. " +
	"The first cause is an error of Forgejo, of the cluster or of OpenBao, which keeps factoryd's login for Forgejo. Once that part answers again, factoryd deletes the accounts within a minute. " +
	"The second cause reads \"factoryd does not delete this account\". Somebody else made or changed that account. Only a human with Forgejo's site administration can end this cause. " +
	"If somebody uses the account, the human renames it. If nobody does, the human takes it out of its organisation and deletes it without the option to purge. A purge also deletes all that the account owns. Without it Forgejo refuses while the account still owns something. " +
	"The alert ends once no account with such a name is left without its run."
