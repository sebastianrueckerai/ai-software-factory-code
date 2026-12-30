package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/openbao"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/projects"
)

// parseRegistration reads register-project's flags: the project's name
// (its settings are its file's) and --rotate.
func parseRegistration(args []string) (name string, rotate bool, err error) {
	fs := flag.NewFlagSet("register-project", flag.ContinueOnError)
	fs.StringVar(&name, "name", "", "the project: its file projects/<name>.yaml says objects factory")
	fs.BoolVar(&rotate, "rotate", false, "mint the project's tokens again")
	if err := fs.Parse(args); err != nil {
		return "", false, err
	}
	if name == "" || fs.NArg() > 0 {
		return "", false, errors.New("register-project --name <project> [--rotate]; the settings are projects/<name>.yaml's")
	}
	return name, rotate, nil
}

// registerProject is `factoryd register-project`: Registrar.Register, with
// the Forgejo admin's login from OpenBao, then the gateway YAML the infra
// commit adds for the project's hostnames.
func registerProject(ctx context.Context, args []string, stdout io.Writer, reg *projects.Registrar) error {
	name, rotate, err := parseRegistration(args)
	if err != nil {
		return err
	}
	p, err := reg.Register(ctx, name, rotate)
	if err != nil {
		return err
	}
	fmt.Fprint(stdout, factoryd.ListenerYAML(p))
	return nil
}

// staticLogins is `factoryd static-logins`: it fails while a registered project
// still has a login from before those of one run (Registrar.StaticLogins).
func staticLogins(ctx context.Context, args []string, stdout io.Writer, reg *projects.Registrar) error {
	if len(args) > 0 {
		return errors.New("static-logins takes no argument")
	}
	left, read, err := reg.StaticLogins(ctx)
	if err != nil {
		return err
	}
	for _, l := range left {
		fmt.Fprintln(stdout, l)
	}
	if len(left) > 0 || read == 0 {
		return fmt.Errorf("%d projects read, static logins are left: the release that no longer serves them must wait", read)
	}
	fmt.Fprintf(stdout, "%d projects read, no static login is left\n", read)
	return nil
}

// checkProject is the new-project button's judgement: the tree at infra's
// head with projects/<name>.yaml added, judged as the loader will
// (projects.CheckProjectFile); a refusal is its lines.
func checkProject(ctx context.Context, src forge.ConfigSource, name string, file []byte, ladder []string) ([]string, error) {
	return atHead(ctx, src, func(files map[string][]byte) error { return projects.CheckProjectFile(files, name, file, ladder) })
}

// checkChange is the judgement of a change of a project's file: the tree
// at infra's head with changes made, judged as the loader will
// (factoryd.CheckChange); a refusal is its lines.
func checkChange(ctx context.Context, src forge.ConfigSource, changes map[string][]byte, ladder []string) ([]string, error) {
	return atHead(ctx, src, func(files map[string][]byte) error { return factoryd.CheckChange(files, changes, ladder) })
}

// atHead judges the tree at infra's head; a refusal is its lines.
func atHead(ctx context.Context, src forge.ConfigSource, judge func(files map[string][]byte) error) ([]string, error) {
	head, err := src.Head(ctx)
	if err != nil {
		return nil, err
	}
	files, err := src.Files(ctx, head)
	if err != nil {
		return nil, err
	}
	if err := judge(files); err != nil {
		return strings.Split(err.Error(), "\n"), nil
	}
	return nil, nil
}

// registerMain runs the subcommand in the factoryd pod, with its
// database, tokens and service account.
func registerMain(command string, args []string) {
	ctx := context.Background()
	store, err := factoryd.OpenStore(ctx, mustSecret("FACTORYD_DATABASE_URL"))
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer store.Close()
	// the mirror tokens the registration reads are sealed under it
	store.SetSealKey([]byte(mustSecret("CONSOLE_SESSION_KEY")))
	kubeClient, err := kube.NewInClusterKube()
	if err != nil {
		log.Fatalf("kube client: %v", err)
	}
	reg := newRegistrar(&projects.Store{PGStore: store}, newForgejo(), kubeClient, func() policy.Tree {
		v, _, err := store.CurrentPolicy(ctx)
		if err != nil {
			log.Printf("current policy: %v", err)
		}
		return v.Tree
	}, mustSecret("FORGEJO_WEBHOOK_SECRET"))
	do := map[string]func(context.Context, []string, io.Writer, *projects.Registrar) error{"register-project": registerProject, "static-logins": staticLogins}[command]
	if err := do(ctx, args, os.Stdout, reg); err != nil {
		log.Fatalf("not done: %v", err)
	}
}

func newForgejo() *forge.Forgejo {
	return &forge.Forgejo{
		BaseURL:       daemonURL("FORGEJO_URL"),
		PublicURL:     daemonURL("FORGEJO_PUBLIC_URL"),
		BotUser:       env("FORGEJO_BOT_USER", "factory-agent"),
		BotPassword:   mustSecret("FORGEJO_BOT_PASSWORD"),
		CIOrgToken:    mustSecret("FORGEJO_CI_ORG_TOKEN"),
		ProjectsToken: mustSecret("FORGEJO_PROJECTS_TOKEN"),
		// the one place a seed project's secrets are read: its file names
		// them (policy.SeedTokens)
		Seeded: map[string]string{
			policy.SecretCIRegistrar: mustSecret("FORGEJO_CI_REGISTRAR_TOKEN"),
			policy.SecretMerge:       mustSecret("FORGEJO_MERGE_TOKEN"),
			policy.SecretConfig:      mustSecret("FORGEJO_CONFIG_TOKEN"),
			policy.SecretGate:        mustSecret("FORGEJO_GATE_TOKEN"),
			policy.SecretChat:        mustSecret("FORGEJO_CHAT_TOKEN"),
		},
	}
}

// projectsUser is factory-projects, the owner of every project
// organisation.
func projectsUser() string { return env("FORGEJO_PROJECTS_USER", "factory-projects") }

func newRegistrar(store *projects.Store, forgejo *forge.Forgejo, kc projects.ProjectKube, tree func() policy.Tree, webhookSecret string) *projects.Registrar {
	return &projects.Registrar{Forgejo: forgejo, Kube: kc, Store: store, Mirrors: store, Policy: tree,
		WebhookURL:       daemonURL("FACTORYD_WEBHOOK_URL"),
		WebhookSecret:    webhookSecret,
		FactoryNamespace: env("FACTORY_NAMESPACE", "factory"), PullSecret: env("PULL_SECRET", "forgejo-registry"),
		GitURL: daemonURL("FORGEJO_PUBLIC_URL"), RegistryHost: daemonURL("REGISTRY_HOST"),
		HostKey: func(ctx context.Context) (string, error) {
			return kube.ScanHostKey(ctx, daemonURL("FORGEJO_SSH_ADDR"), 10*time.Second)
		},
		GateImage:    mustEnv("GATE_IMAGE"),
		ForgejoSSH:   daemonURL("FORGEJO_SSH_ADDR"),
		ProjectsUser: projectsUser(),
		GitHub: &forge.GitHub{API: "https://api.github.com", Git: "https://github.com",
			Forgejo: daemonURL("FORGEJO_URL")},
		Releases: store,
		OpenBao:  openBao("factoryd")}
}

// openBao is the client of OpenBao that logs in as role: factoryd, which
// reads the Forgejo site admin's login, or factoryd-images, which makes the
// signing token of a run of main's job images and reads the key's public half.
func openBao(role string) *openbao.Client {
	return &openbao.Client{BaseURL: daemonURL("OPENBAO_URL"), AuthRole: role, TokenFile: openbao.TokenPath, HTTP: &http.Client{Timeout: 15 * time.Second}}
}
