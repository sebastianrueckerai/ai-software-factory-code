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
	// registrarUser is an owner of the organisation sf, whom Forgejo's API of a
	// repository's runners asks for; infraTokenName is its token for the infra
	// repository alone.
	registrarUser  = "factory-ci"
	infraTokenName = "ci-infra-runners"
)

// infraRepo is the infra repository, which no agent works on, with a token
// that registers its runners. factoryd makes the token once and keeps it in its
// memory alone; the next factoryd's replaces it.
func (s *CISpawner) infraRepo(ctx context.Context) (factoryd.CIRepo, error) {
	repo := s.cfg.Infra.Repo
	if s.infraToken == "" {
		admin, err := forge.AdminLogin(ctx, s.cfg.OpenBao)
		if err != nil {
			return factoryd.CIRepo{}, err
		}
		if s.infraToken, err = s.forgejo.AdminMintToken(ctx, admin, registrarUser, infraTokenName, []string{"write:repository"}, []kernel.Repo{repo}); err != nil {
			return factoryd.CIRepo{}, fmt.Errorf("mint its token: %w", err)
		}
	}
	return factoryd.CIRepo{Repo: repo, Token: s.infraToken}, nil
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
	admin, err := forge.AdminLogin(ctx, s.cfg.OpenBao)
	if err != nil {
		return err
	}
	token, err := s.forgejo.AdminMintToken(ctx, admin, packageUser, fmt.Sprintf("%s%d-%d", imagesTokenPrefix, jobID, s.now().Unix()), []string{"write:package"}, nil)
	if err != nil {
		return fmt.Errorf("mint the store's token: %w", err)
	}
	config, err := json.Marshal(map[string]any{"auths": map[string]any{
		s.cfg.RegistryHost: map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(packageUser + ":" + token))}}})
	if err != nil {
		return err
	}
	return kube.RetryForbidden(ctx, func() error {
		return s.kube.CreateSecret(ctx, ns, loginsSecret, "", map[string]string{"config.json": string(config), "vault-token": sign})
	})
}

// endLogins ends the logins of ns, if it has any: the signing token now, the
// store's token in the next sweep, which finds ns gone.
func (s *CISpawner) endLogins(ctx context.Context, ns string) {
	logins, err := s.kube.GetSecretData(ctx, ns, loginsSecret)
	if errors.Is(err, kernel.ErrNotFound) {
		return
	}
	if err == nil {
		err = s.cfg.Signer.EndToken(ctx, logins["vault-token"])
	}
	if err != nil {
		log.Printf("ci spawner: %s: end its signing token, which ends by itself: %v", ns, err)
	}
	s.tokensDue = time.Time{}
}

// sweepImageTokens revokes each store token of a run that signs images whose
// namespace is gone or going: after a teardown at once, else every
// imagesTokenSweep, for what a crash left.
func (s *CISpawner) sweepImageTokens(ctx context.Context) {
	if s.now().Before(s.tokensDue) {
		return
	}
	s.tokensDue = s.now().Add(imagesTokenSweep)
	if err := s.revokeImageTokens(ctx); err != nil {
		log.Printf("ci spawner: revoke the store's tokens of the image jobs: %v", err)
		s.tokensDue = s.now().Add(time.Minute)
	}
}

func (s *CISpawner) revokeImageTokens(ctx context.Context) error {
	admin, err := forge.AdminLogin(ctx, s.cfg.OpenBao)
	if err != nil {
		return err
	}
	names, err := s.forgejo.AdminTokenNames(ctx, admin, packageUser)
	if errors.Is(err, kernel.ErrNotFound) {
		return nil // no such user yet, before the seed
	}
	if err != nil {
		return err
	}
	live, err := s.kube.ListNamespacesByLabel(ctx, CIMainLabel, "true")
	if err != nil {
		return err
	}
	return RevokeRunTokens(ctx, s.forgejo, admin, packageUser, imagesTokenPrefix, names, func(suffix string) bool {
		job, _, _ := strings.Cut(suffix, "-")
		return slices.ContainsFunc(live, func(ns kube.NamespaceInfo) bool { return ns.Name == s.cfg.NamespacePrefix+job && !ns.Terminating })
	})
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
