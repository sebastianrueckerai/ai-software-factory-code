package chain

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// The logins of a run that signs images (ciJobKind.signs): a token of the
// store that writes the packages of the factory's organisation, and a token of
// OpenBao that asks for the images' signatures. factoryd makes both for the one
// pod.
const (
	// loginsSecret holds config.json, docker's configuration with the store's
	// login, and vault-token, the signing token; the pod reads both in
	// loginsDir.
	loginsSecret = "main-images" // #nosec G101 -- a secret's name
	loginsDir    = "/var/run/secrets/main-images"
	// packageUser writes the packages of the organisation sf and has no other
	// right (infra scripts/seed-secrets.sh). The store accepts a revoked token
	// for up to 24 hours more, so these rights are the bound.
	packageUser = "factory-package-push"
	// imagesTokenPrefix leads the name of each run's store token; the job's id
	// and the time follow.
	imagesTokenPrefix = "main-images-"
	imagesTokenSweep  = 10 * time.Minute
	// registrarUser is an owner of the organisation sf. Forgejo keeps a
	// repository's jobs and runners to an owner of the repository.
	registrarUser = "factory-ci"
	// readerPrefix leads the name of the token that reads one repository, and
	// writerPrefix the one that writes it for one call. The repository follows.
	readerPrefix = "ci-read "
	writerPrefix = "ci-write "
	// runLoginsDir is where a job of projectLogins finds its logins.
	runLoginsDir = "/var/run/secrets/run-logins"
)

// The jobs of a project's ci.yml that get logins in a run that a push to main
// started, in projectLogins; the template's ci.yml names them. projectImage
// gets config.json, docker's configuration with a store token of ci-<project>,
// which writes the packages of the project's organisation alone. projectSmoke
// gets staging-secrets and staging-masks of CIConfig.StagingSecrets. The others get
// factory-token, with which they ask factoryd (factoryd.RunLogin).
const (
	projectAppImage = "image"
	projectSmoke    = "smoke"
)

var projectLogins = []string{projectAppImage, factoryd.JobStaging, projectSmoke, factoryd.JobPromote, factoryd.JobRevert}

// loginOf is the job of projectLogins that job is, as Forgejo records its run,
// "" for any other job.
func loginOf(repo factoryd.CIRepo, job forge.CIJob, run forge.ActionRun) string {
	if repo.Staging == "" || !slices.Contains(projectLogins, job.Name) || run.WorkflowID != "ci.yml" ||
		run.TriggerEvent != "push" || run.PushedRef() != "refs/heads/main" {
		return ""
	}
	return job.Name
}

// giveProjectLogins writes the logins of job kind.login of repo's project into
// its namespace ns. The store's token goes with the sweep once ns is gone; the
// other two hold nothing outside ns.
func (s *CISpawner) giveProjectLogins(ctx context.Context, ns string, jobID int64, repo factoryd.CIRepo, kind ciJobKind) (err error) {
	var data map[string]string
	switch kind.login {
	case projectAppImage:
		defer func() {
			if err != nil {
				s.tokensDue = time.Time{}
			}
		}()
		config, err := s.storeLogin(ctx, kernel.Project{Name: repo.Project}.CIUser(), jobID)
		if err != nil {
			return err
		}
		data = map[string]string{"config.json": config}
	case projectSmoke:
		lines, masks, err := s.cfg.StagingSecrets(ctx, repo.Project)
		if err != nil {
			return fmt.Errorf("staging's secrets: %w", err)
		}
		data = map[string]string{"staging-secrets": lines, "staging-masks": masks}
	default:
		data = factoryd.RunLogin{Project: repo.Project, Job: kind.login, Commit: kind.commit}.Secret(jobID)
	}
	return kube.RetryForbidden(ctx, func() error {
		return s.kube.CreateSecret(ctx, ns, factoryd.RunLoginsSecret, "", data)
	})
}

// storeLogin is docker's configuration with a token of user for the store,
// named after job jobID.
func (s *CISpawner) storeLogin(ctx context.Context, user string, jobID int64) (string, error) {
	admin, err := forge.AdminLogin(ctx, s.cfg.OpenBao)
	if err != nil {
		return "", err
	}
	token, err := s.forgejo.AdminMintToken(ctx, admin, user, fmt.Sprintf("%s%d-%d", imagesTokenPrefix, jobID, s.now().Unix()), []string{"write:package"}, nil)
	if err != nil {
		return "", fmt.Errorf("mint the store's token: %w", err)
	}
	config, err := json.Marshal(map[string]any{"auths": map[string]any{
		s.cfg.RegistryHost: map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(user + ":" + token))}}})
	return string(config), err
}

// heldToken is a token that the spawner made, and what takes it out of the log
// scrubber.
type heldToken struct {
	value   string
	release func()
}

// ownerOf is the owner of repo whose tokens the spawner makes.
func (s *CISpawner) ownerOf(repo factoryd.CIRepo) string {
	if repo.Project != "" {
		return s.cfg.ProjectsUser
	}
	return registrarUser
}

// withReaders gives each of repos its token that reads the repository. The
// spawner makes one for each repository, keeps it in memory and revokes it when
// Run ends (endTokens). A repository without one is left out and marked in
// unread.
func (s *CISpawner) withReaders(ctx context.Context, repos []factoryd.CIRepo, unread map[string]error) []factoryd.CIRepo {
	out := make([]factoryd.CIRepo, 0, len(repos))
	for _, r := range repos {
		name := r.Repo.String()
		t, ok := s.readers[name]
		if !ok {
			var err error
			if t.value, err = s.mint(ctx, r, readerPrefix+name, "read:repository"); err != nil {
				log.Printf("ci spawner: the jobs of %s are not served: %v", name, err)
				unread[name] = err
				continue
			}
			t.release = s.cfg.Scrub.Hold(t.value)
			s.readers[name] = t
		}
		r.Token = t.value
		out = append(out, r)
	}
	return out
}

// unreadable notes that repo's jobs could not be read. A token that Forgejo
// refuses is dropped, so the next poll makes a new one: a restore of Forgejo's
// database loses it, and another factoryd revokes it.
func (s *CISpawner) unreadable(repo kernel.Repo, err error, unread map[string]error) {
	unread[repo.String()] = err
	if t, ok := s.readers[repo.String()]; ok && errors.Is(err, kube.ErrRefused) {
		t.release()
		delete(s.readers, repo.String())
	}
}

// asWriter calls do with a token that writes repo, made for this call and
// revoked after it.
func (s *CISpawner) asWriter(ctx context.Context, repo factoryd.CIRepo, do func(token string) error) error {
	name := writerPrefix + repo.Repo.String()
	token, err := s.mint(ctx, repo, name, "write:repository")
	if err != nil {
		return err
	}
	defer s.cfg.Scrub.Hold(token)()
	defer func() {
		ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenEndBound)
		defer cancel()
		admin, err := forge.AdminLogin(ectx, s.cfg.OpenBao)
		if err == nil {
			_, err = s.forgejo.AdminDeleteTokens(ectx, admin, s.ownerOf(repo), name)
		}
		if err != nil {
			log.Printf("ci spawner: revoke the token %q, which the next sweep does: %v", name, err)
			s.tokensDue = time.Time{}
		}
	}()
	return do(token)
}

// tokenEndBound bounds the revocation of the spawner's tokens, which goes on
// when the spawner stops.
const tokenEndBound = 10 * time.Second

func (s *CISpawner) mint(ctx context.Context, repo factoryd.CIRepo, name, scope string) (string, error) {
	admin, err := forge.AdminLogin(ctx, s.cfg.OpenBao)
	if err != nil {
		return "", err
	}
	token, err := s.forgejo.AdminMintToken(ctx, admin, s.ownerOf(repo), name, []string{scope}, []kernel.Repo{repo.Repo})
	if err != nil {
		return "", fmt.Errorf("the token %q of %s: %w", name, s.ownerOf(repo), err)
	}
	return token, nil
}

// endTokens revokes every token of the spawner's own when Run ends, so none
// outlives this factoryd.
func (s *CISpawner) endTokens(ctx context.Context) {
	for _, t := range s.readers {
		t.release()
	}
	clear(s.readers)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenEndBound)
	defer cancel()
	if err := s.revokeOwnTokens(ctx); err != nil {
		log.Printf("ci spawner: revoke its tokens, which the next factoryd does: %v", err)
	}
}

// revokeOwnTokens revokes the tokens that asWriter and withReaders made and that
// the spawner does not hold now. One goroutine runs the spawner, so no write
// token is in use here.
func (s *CISpawner) revokeOwnTokens(ctx context.Context) error {
	admin, err := forge.AdminLogin(ctx, s.cfg.OpenBao)
	if err != nil {
		return err
	}
	var errs []error
	for _, user := range []string{registrarUser, s.cfg.ProjectsUser} {
		names, err := s.forgejo.AdminTokenNames(ctx, admin, user)
		if errors.Is(err, kernel.ErrNotFound) {
			continue // no such user yet, before the seed
		}
		errs = append(errs, err,
			RevokeRunTokens(ctx, s.forgejo, admin, user, writerPrefix, names, func(string) bool { return false }),
			RevokeRunTokens(ctx, s.forgejo, admin, user, readerPrefix, names, func(repo string) bool { _, held := s.readers[repo]; return held }))
	}
	return errors.Join(errs...)
}

// deleteRunner ends the registration id of repo. An ephemeral runner that took
// its job is gone already, which the list says without a token that writes.
func (s *CISpawner) deleteRunner(ctx context.Context, repo factoryd.CIRepo, id int64) error {
	runners, err := s.forgejo.ListCIRunners(ctx, repo.Repo, repo.Token)
	if err == nil && !slices.ContainsFunc(runners, func(r forge.CIRunnerRef) bool { return r.ID == id }) {
		return nil
	}
	return s.asWriter(ctx, repo, func(token string) error { return s.forgejo.DeleteCIRunner(ctx, repo.Repo, token, id) })
}

// signingRoles are OpenBao's token roles by the job of mainJobs that signs:
// each makes tokens that sign with the one key of that job's images.
var signingRoles = map[string]string{mainImages: "main-images", projectImage: "project-images"}

// giveLogins makes the logins of job jobID, main's job of mainJobs, and writes
// them into its namespace ns. A failure ends the signing token, and the next
// sweep takes the store's token once ns is gone.
func (s *CISpawner) giveLogins(ctx context.Context, ns string, jobID int64, main string) (err error) {
	sign, err := s.cfg.Signer.SigningToken(ctx, signingRoles[main])
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, s.cfg.Signer.EndToken(ctx, sign))
			s.tokensDue = time.Time{}
		}
	}()
	config, err := s.storeLogin(ctx, packageUser, jobID)
	if err != nil {
		return err
	}
	return kube.RetryForbidden(ctx, func() error {
		return s.kube.CreateSecret(ctx, ns, loginsSecret, "", map[string]string{"config.json": config, "vault-token": sign})
	})
}

// endLogins ends the logins of ns, if it has any: the signing token now, the
// store's token in the next sweep, which finds ns gone.
func (s *CISpawner) endLogins(ctx context.Context, ns string) {
	for _, secret := range []string{loginsSecret, factoryd.RunLoginsSecret} {
		logins, err := s.kube.GetSecretData(ctx, ns, secret)
		if errors.Is(err, kernel.ErrNotFound) {
			continue
		}
		if sign := logins["vault-token"]; err == nil && sign != "" {
			err = s.cfg.Signer.EndToken(ctx, sign)
		}
		if err != nil {
			log.Printf("ci spawner: %s: end its signing token, which ends by itself: %v", ns, err)
		}
		if err != nil || logins["config.json"] != "" {
			s.tokensDue = time.Time{}
		}
	}
}

// sweepTokens revokes each store token of a run that pushes images whose
// namespace is gone or going, and the spawner's own tokens that it does not hold:
// after a teardown at once, else every imagesTokenSweep, for what a crash left.
func (s *CISpawner) sweepTokens(ctx context.Context) {
	if s.now().Before(s.tokensDue) {
		return
	}
	s.tokensDue = s.now().Add(imagesTokenSweep)
	if err := errors.Join(s.revokeImageTokens(ctx), s.revokeOwnTokens(ctx)); err != nil {
		log.Printf("ci spawner: revoke the tokens of ended jobs: %v", err)
		s.tokensDue = s.now().Add(time.Minute)
	}
}

func (s *CISpawner) revokeImageTokens(ctx context.Context) error {
	admin, err := forge.AdminLogin(ctx, s.cfg.OpenBao)
	if err != nil {
		return err
	}
	users, err := s.cfg.CIUsers(ctx)
	if err != nil {
		return err
	}
	users = append(users, packageUser)
	names := map[string][]string{}
	for _, user := range users {
		names[user], err = s.forgejo.AdminTokenNames(ctx, admin, user)
		if err != nil && !errors.Is(err, kernel.ErrNotFound) { // no such user yet, before the seed or the registration
			return err
		}
	}
	live, err := s.kube.ListNamespacesByLabel(ctx, "factory.ai/ci", "true")
	if err != nil {
		return err
	}
	var errs []error
	for _, user := range users {
		errs = append(errs, RevokeRunTokens(ctx, s.forgejo, admin, user, imagesTokenPrefix, names[user], func(suffix string) bool {
			job, _, _ := strings.Cut(suffix, "-")
			return slices.ContainsFunc(live, func(ns kube.NamespaceInfo) bool { return ns.Name == s.cfg.NamespacePrefix+job && !ns.Terminating })
		}))
	}
	return errors.Join(errs...)
}

// RevokeRunTokens revokes the tokens of user among names that a run made and
// that outlived it: each begins with prefix, and lives says by the rest of the
// name whether its run still has a namespace. A run's namespace exists before
// its token does, so names is read before the namespaces.
func RevokeRunTokens(ctx context.Context, f *forge.Forgejo, admin forge.AdminAuth, user, prefix string, names []string, lives func(suffix string) bool) error {
	var errs []error
	for _, name := range names {
		suffix, ok := strings.CutPrefix(name, prefix)
		if !ok || lives(suffix) {
			continue
		}
		if _, err := f.AdminDeleteTokens(ctx, admin, user, name); err != nil {
			errs = append(errs, fmt.Errorf("the token %s of %s: %w", name, user, err))
		}
	}
	return errors.Join(errs...)
}
