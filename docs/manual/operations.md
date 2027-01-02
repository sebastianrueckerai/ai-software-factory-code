# Operations

Build and test machinery, the pull-request runner, the read gate, telemetry, factoryd's own network, day-to-day operation and shipping.

## Build and test

    go build ./...
    make test

`make test` runs `scripts/pg-test.sh go test -race -p 1 ./...`, the suite
`ci.yml` runs on main, and `bash check` runs it after vet, gofmt and gosec (the
runner image's `GOSEC_VERSION`). `.forgejo/gosec.sh` runs gosec the one way
`bash check`, `ci.yml` and `pr.yml` run it, over the packages `go list ./...`
names: from a short link to the checkout, so go/packages never splits a
package's list of file paths past 16,383 characters into parts that miss each
other's names. A checkout whose own path has at most 20 characters needs no
link, and there gosec reuses the packages that `go vet` compiled. The script
runs gosec without `-quiet`, so a type error fails every run. It refuses a
package whose list would pass that limit from the link: split the package. It
lives in `.forgejo/`, which no agent branch may change. `.forgejo/lint.sh`
beside it runs the programs for what is no Go code, one for each call. `bash
check`, `ci.yml` and `pr.yml` all run them this one way:

- shellcheck and shfmt read the shell scripts.
- hadolint reads the Dockerfiles.
- squawk reads the migrations that a change adds.
- `migrations` refuses an added migration whose name is older than one of the
  branch the change merges into.
- gitleaks reads the commits of a change.
- biome and tsc read the scripts of the console, the lab and the plugin.
- `guarded` refuses an object of `k8s/` in a namespace that the infra
  repository guards. A biome or a tsc of another version than
  `Dockerfile.runner` and the plugin's `package.json` name fails by name. `bash
  check changed` is the session's check. The worker runs it when a coding agent
  ends, before the push. It runs the static programs, compiles everything (`go
  vet ./...`) and tests, without the race detector and two at a time, the
  packages the session touched (`scripts/touched-packages.sh`). For each file
  changed since the branch point with `origin/HEAD`, untracked files included,
  that is the package of the nearest folder at or above it that holds a `.go`
  file and lies in no `testdata` folder. gosec examines the same packages. Each
  step ends with a line of its seconds, and a pass ends with a line that names
  the tested packages. The agent chooses any further test itself. The pull
  request's CI is the gate. `pr.yml` tests every package the change reaches
  through imports, test imports included. It tests the whole suite when a
  non-Go file changed, except as below for `k8s/` and `docs/manual/`
  (`scripts/affected-packages.sh`). When no package reads the change, no test
  runs. It runs the base's copy of that script, so a pull request cannot pick
  its own tests. The pod runs as many packages at once as its job requests CPUs
  (`ci.jobs` of the project file), two at the least. Main's CI runs the whole
  suite. For a project, a `check` file at the root with a mode `changed` is the
  contract. `changed` must end well inside 840 seconds, the worker's limit. At
  that limit the worker pushes with no verdict and the gate decides.
  `CHECK_REPORT=<file> bash check test <suite> [<name>]` runs one package, or
  the one named test in it, under `scripts/pg-test.sh`, and writes a JUnit XML
  report to the file. The criteria gate's runner reads that report and no test
  output. gotestsum is the sandbox image's binary (`GOTESTSUM_VERSION` of
  `Dockerfile.sandbox`), and `go run` builds that version where none is
  installed. `bash check fix` runs `shfmt -w` and `biome check --write` through
  `.forgejo/lint.sh fix`. `.githooks/pre-push` runs `bash check static` on the
  commit a push to `main` carries and refuses the push on a finding. So a push
  from a clone with the hook on cannot turn `main` red on vet, gofmt, gosec or
  those script checks (`git push --no-verify` skips it). Turn it on once per
  clone: `git config core.hooksPath .githooks`. The store tests run only with
  `FACTORYD_TEST_DATABASE_URL` set to a throwaway Postgres. `scripts/pg-test.sh` starts one in a
  temporary directory, listening only on a unix socket there. It sets the
  variable to its `postgres` database, runs the command and removes it all
  again. It needs PostgreSQL 17's `initdb`, `pg_ctl` and `postgres`, on `PATH`
  or in `/usr/lib/postgresql/17/bin`. The runner and sandbox images carry them,
  and main CI installs them. Each package with store tests
  migrates its own database `factory_test_<package>_<hash>`, dropped and
  created empty at its first test (`internal/schema/schematest`). A second run
  beside a live one in the same folder takes databases of its own. So the
  packages run in parallel; that URL's user must be allowed to create
  databases.

`pr.yml` checks a pull request in one job, `check`, on one runner pod. Its
first steps are, in this order, main's Go build cache, gofmt, `go vet`, gosec,
staticcheck, deadcode and the layers program. The nine programs of
`.forgejo/lint.sh` follow (shellcheck, shfmt, hadolint, squawk, migrations,
gitleaks, biome, tsc, guarded). Then come the tests of the selected packages,
and last the store tests of the rolled release. Each step from gofmt on runs
when a step before it failed, so one run names every fault. The steps share one
checkout, one module download and the packages that `go vet` compiled. The job
ends itself after 55 minutes (`timeout-minutes`), before its pod's deadline of
60 minutes, so the runner writes the end into the log.

The Go build cache is the folder where Go keeps each compiled package. Go
names an entry by a hash of all that went into it: the source files, the
compiler, the flags, the path of the folder and the packages it imports.
It uses an entry only when this hash matches. After its checks passed,
main writes such a folder as one archive, a pack, to the build cache store
(infra `k8s/platform/build-cache`). There are two packs, and
`.forgejo/go-cache.sh` reads and writes both: `cache/go-build:main` for the
checks of pull requests and `cache/go-build:race` for main's next check,
which compiles with the race detector. There is no other name, so the
store's cleanup deletes each older pack.

- **Main's side.** Main's job `check` starts with the pack `race`, and its
  last two steps write both. For `main` it unpacks the pack before, runs
  `go vet`, and compiles every package and every test in a folder of its
  own. It runs no test there and stores no test result (`-run '^$'`,
  `-count=1`). A pack leaves out every entry that this commit does not use,
  so it does not grow. A failure prints a warning, and main stays green.
- **The pull request's side.** The first step after the checkout reads the
  pack, compares it with the checksum in the store's manifest and unpacks
  it, within 60 seconds. When that fails, the step prints a warning, and
  the check compiles what is missing. Main compiles at the path
  `/tmp/src`, so the step makes a git worktree there and the Go steps run
  in it. Go then compiles only the packages that the change reaches.
- **The access.** The pod of this repository's job `check` can read the
  store, and no other project's check reaches it. Two pods can write
  it. The pod of main's job `images` can write everything in it. The pod of
  main's check can write every tag under
  `cache/go-build`, and so can any code that runs in that pod, such as a test
  or a dependency. So merged code can plant a compiled package that later
  checks take.
- **When every check compiles from zero.** Compare the two workflows:
  `GOFLAGS`, the module folder `/modcache` and the path `/tmp/src`
  must be the same. After a new runner image with another Go, the first
  check of main compiles from zero.

Main's `ci.yml` runs the same checks in its own job `check`, with the race
detector and over every package. It runs merged code, so its pod holds no
workflow secret and no login of the factory's own. factoryd makes that pod
for this one job, as for a pull request (see
[main's check](#the-untrusted-pull-request-runner)). The pod holds the token
that Forgejo makes for each job, in its environment, and that token ends with
the job. For a push to `main` it can write this repository, except where a
branch protection refuses it. The checkout does not store it. Both checks run in
the runner image that `CI_RUNNER_IMAGE` in `k8s/factoryd.yaml` pins, not in
one built from their commit. So a commit that changes `Dockerfile.runner` is
checked in the image before it. The job `images` builds the new image
after that check, and the first check in it is the one after a card moved
the pin.

The checks gate compares a red `check` of a pull request with main's red
`check`. It says the failure is on main too only when main's job failed the
same way. That means that each test that fails on the pull request fails on
main. Each failed step that names no test must also have failed on main under
its own name. When main fails another way, or its job cannot be read, the
finding stays the pull request's own.

The structure rules of this repository sit in its rule file
`architecture/layers.json`, and the program in `.forgejo/layers` checks them in
`bash check` and in both workflows. The file names groups of packages and the
rules. A package is in a group when it is an entry of the group or below one.
An import rule names five things:

- `record`: the number of its decision record.
- `says`: what it protects, one sentence without a full stop.
- `action`: what a card that breaks it does.
- `not`: the groups whose packages it may not import.
- Its scope: `from` names the groups it holds for, every package of the module
  when absent, and `except` the groups it leaves out. Some rules need more than
  imports: the method counts, new `Pg` names, test files of a package's own
  package and the numbers of the decision records. These rules are code of the
  program, and the file gives each of them its record alone. The program
  refuses a file whose rule names no record in `architecture/decisions`, a
  group that does not exist, or a rule of the program that the file leaves out.
  The line it prints names the fault and the fix. For each rule that something
  breaks it prints one line, `<rule>: <says> (decision NNNN). <action>`, and
  then one line for each place, indented by two spaces. A plan that changes the
  architecture switches the rules it breaks off, and the architect's audit at
  its end changes, adds and removes rules in the file (gates.md). A new kind of
  rule, one that these fields cannot say, is a change of the program in
  `.forgejo/layers`: the architect's audit asks for it, and the audit's card
  writes it. The policy puts the program in the class `architecture`, so no
  other card may change it. The pull request's own copy of the program judges
  it, so one pull request brings a new kind and the rule that uses it.

The last step of the job `check` holds the rule that a migration only adds
(policy.md). It tests only when a pull request changes a migration or the
policy schema, and ends at once otherwise. The release that rolled last is the
commit that `FACTORY_COMMIT` of `k8s/factoryd.yaml` names at the pull request's
base. The step copies that commit's tree, adds each file of the head's
migration directories that the tree lacks, and puts the head's policy schema in
its place. Then the tree's own `scripts/pg-test.sh` runs the tree's store
tests: its test packages that use a test database, except `internal/schema`,
whose tests check each migration's own conversion. Each test migrates its
database with the rolled code and the head's schema, as the live database is
during a roll. A red test names what the rolled code needs that the head's
schema took away. The step sees only what a store test of the rolled release
touches. The pull request's SQL runs in the step and may do whatever the test
database allows, such as put a view where a renamed table was. So the step
cannot tell a migration that hides what it removes. The scan of each migration
at the push and in CI holds that (policy.md). One run took 14 minutes on four
cores, one package at a time. It runs after the tests of the whole suite,
because such a pull request changes a file that is no Go file. The job `check`
of such a pull request takes about twice as long as one of a pull request
without a migration.

A pull request that changes only `k8s/` tests the packages whose tests read
`k8s/` (`scripts/affected-packages.sh`). A changed page under `docs/manual/`
adds the packages that open the manual by a path or embed it, and the packages
that import an embedding one, to what the Go files of the change reach. The
revocation test runs only with the `FACTORYD_LIVE_*` variables set against the
live cluster. Main's CI (`.forgejo/workflows/ci.yml`) runs on a push to the
protected branch `main`. A push that changes only `k8s/` starts no run. The run
has three jobs in this order. `current` waits until the store holds the outside
images and files that the Dockerfiles read. `check` runs the tests. `images`
builds the images and pushes them into the Forgejo registry. Every job of every
workflow runs in a pod of its own, which factoryd makes for that job and
deletes after it. No workflow names a secret. Only the two jobs that build and
sign images need a login. factoryd makes it for their one run
([below](#the-untrusted-pull-request-runner)). A new host of the lists goes
into `upstreamFQDNs` in `internal/upkeep/upstream_pod.go`. Each image that the
factory uses and does not build is a line of `upstream-images.txt`. The line
pins the image by its linux/amd64 digest. The copy pod, which factoryd starts
for each round of copies and deletes after it, runs `scripts/upstream-copy`.
The script copies each line that the store lacks to
`git.aisoftwarefactory.world/upstream/<its name>`. The copy keeps the digest
and gets the upstream tag as well. Every Dockerfile, workflow and infra
manifest names the copy. The nodes' registry mirror (infra
`talos/patches.yaml`) serves the lines marked bootstrap, Talos's own images and
Cilium's from the store too, by digest or by that tag. It falls back to their
upstreams while the store does not answer. The Dockerfiles take their bases
from the store through `ARG UPSTREAM` (a local build without a login sets it
empty for the same digests at their upstreams). The file inputs come from the
store too:

 - Every `ADD` download and the build VM's buildkit tarball read the store's copy
   of an `upstream-files.txt` line at the line's sha256. `scripts/upstream-files`
   puts these copies there.
 - Each Go build restores the store's `go-modules` tarball of its `go.sum` and
   runs with `GOPROXY=off GOFLAGS=-mod=mod`. This holds for the CI check job, the
   images' builder stages and the build VM's build.
 - The sandbox image's `npm ci` runs `--offline` against the store's `npm-cache`
   tarball of the plugin lockfile.

 So no build reaches an upstream. A missing or wrong store copy fails the
 build. Go code that needs a pin reads it from the lists, which the root
 package `pins` (`pins.go`) compiles in. These pins are the build VM's buildkit
 line, the factory image's Go and Node (`FactoryStack`, the `golang` and `node`
 lines of `upstream-files.txt`) and the harness version the agent map names.
 The tests compare the places that name one pin with each other and hold no
 version, so a bump changes no `.go` file. A pull request's image build pulls
 from the store too. `DOCKER_CONFIG` names the folder in which `buildctl` and
 `crane` look for a login to the store, the login folder. `buildctl` gets an empty
 one, since the store gives out the packages of `upstream` without a login. The
 build runner's egress policy admits the edge gateway (entity `ingress`, 443),
 where buildctl fetches the VM's registry tokens.

The store gets a pull request's new inputs before its checks. Every minute
factoryd reads the open pull requests of its own code repository, a card's and
a human's alike. It compares the lists, `go.mod`, `go.sum` and the plugin
package files of each new head with those of the head's merge base. When one
differs, factoryd starts a copy pod for that head
(`internal/upkeep/upstream_pod.go`). The pod has the CI runner image at the
digest that factoryd pins. It runs `scripts/upstream-copy` and
`scripts/upstream-files` as main holds them, and they read the head's files.
Its Go takes the `go-modules` tarball's modules from Athens, which its egress
and Athens's ingress admit (`upstreamEnv`), never from proxy.golang.org, which
redirects a module's download to storage.googleapis.com, a host no pod but
Athens reaches. The pod runs no file of the head and no code of a dependency
(`go mod download` on the local toolchain, `npm ci --ignore-scripts`). It holds
the login of a store account that writes org `upstream`. factoryd makes this
account for the run and deletes it after the run ([Store
accounts](#store-accounts)). The pod reaches only the upstreams of a fixed list
in code and the store through the edge gateway. Each copy posts the commit status `factory/upstream` on the head.
The status is success when the copy made every line. A failure names each line
it could not copy with what the script printed, such as `its URL does not serve
the pinned sha256 <sum>`, or with the host the list lacks. No other project
gets a copy: the scripts run with a login that writes the store.

The pass `upstream_main` copies what `main` itself holds. It runs once at
factoryd's start, which also fills the empty store of a rebuild, and again when
a push changes one of these files. That copy's pod has the priority class of
main's CI pods, so a platform pod that needs room takes an ordinary CI pod's
first. The placer is the part of factoryd that finds a node with room for a pod
and keeps that room for it. Every copy pod asks the placer for room and prefers
the node that the placer found. When no node has room, the copy pod starts all
the same and waits as Pending. A copy that fails is a failed status
`factory/upstream` on `main`'s head and runs again after 10 minutes. Its second
failure raises the alert `The store lacks a copy of a build input of main`. The
next good copy clears both. The last copy's status stands, so a copy after a
restart of factoryd clears an earlier failure. A head with nothing to copy gets
no status. The checks gate and a human read that status as they read the CI's.
`pr.yml`'s `changes` job then runs `.forgejo/store-holds.sh` before
image-build's VM is made. The script waits while the copy of an open pull
request's new head runs, at most 30 minutes. It fails naming each input the
changed Dockerfiles read and the store lacks: `the store lacks <package>
<version> <file>: the copy before the checks did not make it`. Debian packages
come from snapshot.debian.org at one `DEBIAN_SNAPSHOT` and PostgreSQL's from
apt-archive.postgresql.org at exact versions. Nothing moves on its own: a
routine of `pass: update` (`files: pull-request`) keeps a project's pins
current. Its terms:

- A **unit** is a set of pinned versions that move together, such as Go
  with its images.
- An **update card** moves one unit to one version. Its source is `bump`
  and its title is "Move X from a to b".
- A **part** is a group of files of a project whose repository describes a
  cluster. Its update card has the source `part`, and no agent works on it:
  the factory merges the move, tests the cluster and takes a bad move back
  ([The move of a part](policy.md#the-move-of-a-part)).
- The **finder** is the routine's run, on the routine's schedule
  (`internal/upkeep/bumppass.go`). It files the update cards.
- A **dropped** version is one that did not pass. The update tries it once
  more ("The second try" below), then it waits for the unit's next version.

The project's own commands look up and write the versions. The checks
decide which move lands. A model works on a move only when its checks stay
red:

- **The update file.** Every project with a routine of `pass: update` and no
  `parts` keeps `factory/update.yaml` at the root of its repository, and its
  template brings one. It names two commands and the hosts they reach. `list`
  writes the move of every unit it can move and prints each moved unit as one
  JSON line: `{"name": ..., "from": ..., "to": ...}`. A line may add
  `packages`, the packages the unit moves as OSV names them, such as
  `[{"ecosystem": "Go", "name": "stdlib"}]`. The daily scan puts the unit's
  card first when it finds a vulnerability in one of them. A line with `"held":
  true` is no unit: a line the update never moves, which stands at `from` while
  `to` is its newest version. A line with `failed` is no unit either: a move
  the command could not make, or a unit whose lookup failed. `failed` says why
  on one line, and the line leaves out `to` when the lookup gave no version.
  The command never leaves such a unit out, since a unit without a line has
  nothing to move. The daily scan puts a finding its packages name on the scan
  card with that reason, and the finder names the move in its note and in the
  weekly report. A move that keeps the version and takes a new digest prints
  `to` as the version, `@` and the digest's first 12 hex digits
  (`bookworm-slim@311f7a192fd9`), so each digest is a version of its own.
  `apply <unit>...` writes the move of the named units, of every unit when it
  names none, with the lock files, and prints the pull request's text. `egress`
  lists the hosts both reach on 443, and a `*` stands inside one label. `pins`
  lists the files whose lines hold the versions: the session of an update card
  may not change them. The factory names no language and no package manager:
  the commands are the project's. A pull request that changes the file has it
  checked at its head by the policy gate (`policy.ParseUpdateFile`), as
  `factory/images.yaml` is.
- **The update pod.** factoryd runs both commands in a one-shot pod of the
  copy's shape, with no model (`UpstreamPod.Update`,
  `internal/upkeep/update_pod.go`). The pod has the project's `default` image,
  as its sessions run. It clones main's head with a read token of the bot on
  the repository alone, minted for the run and revoked at its end. It runs the
  `list` command, resets the checkout, then runs `apply` over the named units.
  The pod reaches the forge, the module proxy and the file's `egress`, and
  nothing else; its env names the module proxy, Athens, as `GOPROXY` and its
  checksum database as `GOSUMDB` (`proxyEnv`). It hands back the listed units,
  the apply's text and the files apply changed or deleted. A file under a
  workflow directory (but `.forgejo/layers`, whose toolchain line moves with
  Go), a path outside the repository, a link or a malformed unit line refuses
  the run for good with what to change. A main with no `factory/update.yaml`,
  or a broken one, refuses the run for good too. The file `UPDATE_REFUSED`
  names holds the pins the store could not copy, each with why: both commands
  hold each unit that would move to one.
- **Older versions.** An update can offer versions that are not the newest, so
  that a unit with many releases does not wait for ever. The file `UPDATE_SEEN`
  names holds the versions that the finder saw, by unit, the newest first:
  `{"<unit>": [{"to": ..., "pins": ..., "old": true}]}`. `pins` is a string of
  the command's own that names one version exactly, with its digests and
  checksums. `old` says that the unit may move to it. `list` then adds three
  keys to a unit's line. `pins` holds the pins of the version `to`, and `main`
  those of the version on main. `aged`, `{"to": ..., "pins": ...}`, is the
  newest version with `old` that stands before main's own in the file and that
  its maker still offers. The file `UPDATE_PINS` names holds pins by unit, and
  both commands move such a unit to them and to nothing else. A version whose
  registry cannot be read is not left out: `list` then names no `aged`, so that
  no card goes back. A command that prints no `pins` works as before: its units
  wait for 3 days without a newer version. The factory cannot see there that a
  maker replaced the files of a version. So such a command prints a new digest
  in `to`, and a unit with a release every 3 days or sooner does not move.
- **The code repository's commands.** Its `factory/update.yaml` runs
  `upstream-bump list` and `upstream-bump apply` (`cmd/upstream-bump`,
  `internal/bump`) with `go run` over the repository itself, its Go on the
  pod's Athens. Each line goes to the newest stable release of its major. A tag
  that is no version (`bookworm-slim`, `22-bookworm-slim`) moves to the digest
  it has now. A word after a line of `upstream-images.txt` refines the move:
  `patch` keeps the minor, `major` lets the line move to a newer major, and
  `hold` never moves the line. A part that holds state names `major` only once
  the infra project's file says `restore: proven` for it, since a rollback of
  its image does not roll back its data. The move then makes a backup first and
  restores it after a failure. Forgejo is the one part with state that names it
  today: it numbers each release line as a major. Forgejo, Temporal and LiteLLM
  store data that a newer minor may change. The card of the part in the infra
  project moves the cluster to the line under a pause of the factory, with a
  backup first and a restore after a failed move. So their lines need no word
  for this: Temporal and LiteLLM move within their major, and their new major
  is a human's decision. Two words bound how far one move goes, on a line
  without a rule or with `hold`. `step` goes at most to the next minor, at its
  newest patch: Talos and Cilium carry it, since their makers test an upgrade
  between neighbouring minors alone. Temporal and its chart carry it for the
  same reason. `minor-of <image>` goes at most to the minor of that image's
  line: the k8s tools image and kubectl follow
  `registry.k8s.io/kube-apiserver`, or stand at the newest minor below it until
  their makers have that one. `named-by <image or package>`, alone or after
  `hold`, gives a line of `upstream-images.txt` no version of its own to look
  for. The line takes exactly the version that the release of that image, or of
  that package of `upstream-files.txt`, names for it. It moves with that line
  alone, on one card. Kubernetes's components, the kubelet, etcd, coredns and
  pause carry `named-by ghcr.io/siderolabs/talosctl`, since a Talos release is
  tested with one set of them and the nodes pull the tags it names. The lookup
  reads that set from the source of Talos at the release's tag
  (`pkg/machinery/constants/constants.go` and `pkg/images/list.go`) and runs
  nothing of the release. The page of a release on GitHub does not name the set
  each time. A newer patch of Kubernetes alone moves nothing. `cilium-envoy`
  carries `named-by quay.io/cilium/cilium`: Cilium's agent runs with the build
  of envoy that its chart pins, and the lookup reads that tag from the chart's
  values in Cilium's source at the release's tag
  (`install/kubernetes/cilium/values.yaml`). Flux's four controllers carry
  `named-by flux2`, the package of the release's `install.yaml`: the lookup
  reads that file at the release and takes the image of the Deployment of each
  controller's name. The table `naming` (`internal/bump/sources.go`) names
  these three lines and how each is read, and a line named-by any other stays.
  The lookup can fail, and the release can name no version for one of these
  lines or an older one than the list holds. Then the release and all the lines
  that follow it stay, and the text says why. For an envoy of the same version
  the time of the build in its tag decides which is older. A `hold` on the
  followed line or on any line that follows it holds them all. Then `group
  <name>` puts the line in a group. A line of `upstream-files.txt` takes the
  same words after its sha256. The lines of both lists that name one group move
  together: the lookup looks up each line, and the group moves to the newest
  version that each line has, or no line of it moves. The text names a group
  that waits for a line (`group go: 1.26.12 is missing from
  docker.io/library/golang`), and a group that could not move with the line and
  why. A file whose URL names no release takes the group's version in place of
  its own, so a vendored manifest of the infra repository
  (`local-path-provisioner`) moves with the image it runs. The lines of a group
  stand at one version, and its lines without `hold` carry one rule and all of
  them one bound, or the group stays. A held line holds its whole group: the
  text names that group once, and each of its lines as a held line. The Go
  group is the Debian `golang` image, which every build stage uses, and
  go.dev's tarball, and go.mod's toolchain follows it. go.mod's direct
  requirements move by families: a family is the modules that their upstream
  releases together. OpenTelemetry's modules (`go.opentelemetry.io`: otel,
  contrib and proto) are one, since each contrib release requires the otel
  release of its day. A GitHub repository's modules are one. Any other module
  is a family alone (`go.temporal.io/sdk` and `go.temporal.io/api`, each of
  `golang.org/x/`). The lookup lists each module's versions at the Go module
  proxy and moves it to the newest release of its major; a family moves whole,
  or stays and is named with its failed lookup. A family is one unit, named by
  its key (`go.opentelemetry.io`, `github.com/jackc/pgx`), and moves on its own
  card like any unit. Its list line names as packages every module whose
  version in go.mod the move replaces, the indirect ones too, such as
  `go.opentelemetry.io/otel/exporters/otlp/otlptrace`. The daily scan starts
  the unit for a vulnerability in one of them. A family that could not move
  names its own modules. A newer major, a newer first number of the same path
  or the module path of a newer major (`github.com/jackc/pgx/v6`, gopkg.in's
  `.v4`), stands among the newer lines and is never taken. It changes the
  imports, which is code's work. After each family's move `go mod tidy` writes
  go.sum and what the new versions require, through Athens, and runs no code of
  a dependency. A family whose tidy fails stays, and go.mod and go.sum keep its
  old versions. The text names it with the tool's error, each URL's query cut,
  and `list` prints it with `failed`. So no pull request carries a go.mod line
  without its go.sum. A new module version reaches Athens as a moved tool's
  did. The tidy and the pull request's tests fetch it through Athens. Athens
  takes it from proxy.golang.org on the first request and keeps it in its
  cache. The image builds read the store's `go-modules` tarball of the new
  go.sum, which the copy before the checks makes from Athens too. The lookup
  alone reads proxy.golang.org, for version lists, which it answers itself;
  only a module's download may go on to storage.googleapis.com. A held line is
  looked up like any other and never moved. The text names it as `held at X,
  newest Y` when a newer version exists, or for an image whose tag is no
  version (`trixie-slim`) a newer digest. It also names a failed lookup, and
  only counts the held lines with nothing newer. The lines of the parts that a
  human moves by hand (Flux, the Forgejo runner with its docker-in-docker and
  job image) hold at the version the cluster runs. So that text is the reminder
  that an upgrade is due, and the upgrade moves the line. The lines of Talos,
  Kubernetes and Cilium do not hold: the update moves them by a card, and the
  infra project's parts `talos`, `kubernetes` and `cilium` follow the lists by
  cards of their own. The job `node-update` carries each move of the first two
  to one node after the other ([Policy](policy.md)). The parts that run outside
  the cluster, on the runbook's machine, hold the same way. In
  `upstream-files.txt` they are OpenTofu, its Hetzner provider, the flux CLI,
  which is not the cluster's Flux, and the helm CLI. In `upstream-images.txt`
  it is the Debian image of the local base's images. The runbook machine's
  talosctl and the local base's Talos disk image take the version of group
  talos, and the machine's kubectl takes that of the kube-apiserver line. The
  comment above each of these lines names the infra file that holds its pin, or
  says that the line is the pin. The held lines of kind `bootstrap` (Flux's
  controllers, the Debian image) and of `upstream-files.txt` that are behind
  also go to `list` with `"held": true`. The run files one human card that
  names them and asks for the update round with a local agent (skill
  `update-round`). It files none while that card waits, and at most one every
  60 days from its filing (`heldCard`, `internal/upkeep/bumppass.go`). The
  round moves those lines with `upstream-bump -held apply name...`, never by
  hand. A name, as `list` prints it, moves its line to the newest version of
  its major, with `step` of the next minor. `name:tag` moves it to that tag, of
  its major, no older and not past that minor. The name of a line that follows
  another is refused. The line's group moves with it, as `apply` moves a unit,
  and the command prints each moved line, then the round's arguments (`round
  TALOS K8S`); a name of no held line writes nothing. The update pod names its
  units after `apply`, where the program refuses a flag, so an update card
  never moves a held line (`bump.MoveHeld`). An image's digest is its
  linux/amd64 manifest's; a file's sha256 is the program's hash of its own
  download, made only when its version moves, since the store keeps a version's
  first upload. The program keeps every place in step:

  - The list lines.
  - The `FROM` digests, `ADD --checksum` sums and version ARGs of every
    Dockerfile (`bump.Dockerfiles`, the fake provider's among them, which a
    test of `internal/reproducible` holds to the repository's Dockerfiles).
  - `DEBIAN_SNAPSHOT` at the date of the Debian image's dated tag.
  - The PostgreSQL ARGs at what bookworm-pgdg serves (libpq within its major).
  - go.mod's toolchain at the version of group `go`.
  - The plugin at opencode's version.

  It runs `go mod tidy` after each family of libraries, then `npm install
  --package-lock-only --ignore-scripts --before=<time>`. The time is 3 days
  ago, so npm picks no younger version by itself for a package that the move
  brings along. Where the move names a version that is younger, the time is an
  hour after that version, since npm refuses a version published later. A group
  moves whole: the program computes every place of every line of the group
  first and writes them together, so a download whose version ARG it cannot
  find keeps its old sum too. A group it cannot move stays as it is and stands
  in the pull request's text with the error, beside the newer lines the rules
  leave (`opencode v2.4.1`).
- **The finder.** It runs `list` alone over main's head (`updatePass`).
  It then compares each listed move with the open update cards of the
  project:

  | Case | What the finder does |
  |---|---|
  | The version is dropped (`bump_drops`) | It files no card but the one of the second try. |
  | The unit has no open card | It files one, queued, with no pull request. |
  | The newest version is new: the finder saw it first less than 3 days ago (`update_seen`) | It takes the newest version that is old enough in its place. When there is none, it files no card and moves none. |
  | The open card moves to the same version | Nothing. |
  | The open card moves to an older version, and no session worked on it | It moves the card to the new version (`retarget`). |
  | A session worked on the open card | Nothing. The next version waits for the card's end. |

  A new version waits because a maker often withdraws a bad or a stolen
  release within days (`versionAge`, `internal/upkeep/seen.go`). While the
  newest version is too new, the unit's card moves to the newest one that
  the finder saw at least 3 days ago, and that its maker still offers. So a
  unit whose maker releases every day follows 3 days behind. The card keeps
  the version's exact pins, digests and checksums, and its start takes those
  bytes and no others. A unit with no version old enough waits, and the note
  and Monday's report name it with the day its wait ends. When another unit's move
  raises a Go library, that library's newer versions keep the days that they
  waited. A unit that the vulnerability scan names takes the version that is old
  enough when that one reaches every fixed version the scan names, and else the
  newest one at once. Its card keeps the pins that the finder saw. The versions of
  a project with `parts` do not wait again: they come from the lists of the
  code repository, where they waited.

  The title of a card names the unit and its versions, and no digest
  (`moveTitle`): the card's text holds those. A part whose references are
  digests alone takes the version of their lines in the lists. A card that the
  finder cannot file, move or close stops no other card of the run. The run
  does the rest and then fails with the name of each such unit. Nothing is
  dropped, so the next run tries these units again.

  A queued card whose unit the list no longer names closes. A unit that
  the list names with `failed`, so a failed lookup too, keeps its card. The new version of a card in
  review is one more commit on its pull request, and its run takes the new
  head through every gate. A card whose branch holds more than the factory's
  own move (`OwnMove`) keeps its version. A commit that an earlier try made
  and did not record is recorded and not made again. A second run over the same list changes nothing,
  and the run ends itself. The routine's history names in a note what the
  run filed, moved and closed, and which units stay, with why.
- **The second try.** A dropped version gets one more try (`tryAgain`).
  The finder files its card after the night's other cards, and the card says
  that it is the second try.
  - Units of pinned versions that dropped within 7 days of each other get one
    joint card. It moves all of them at once, since some versions pass only
    together.
  - Any other dropped version waits until the move of another unit of the
    project merged after the drop. The card names that unit. A part always
    takes this way: it never shares a card. A part of the nodes gets no second
    try while the job node-update marks its version as failed.

  The joint card is the second try of each of its units. If the second try
  fails too, the drop keeps both causes (`first_why`, and `moved_with` for a
  joint card), and the version is never tried again. A second try that ends for
  a cause outside its card counts as no try, as for any update card. A joint
  card moves exactly the versions it names. If the list no longer names all of
  them when the card starts, the card moves nothing.
- **The turn.** Update cards of one project run one at a time (`UpdateTurn`,
  `internal/factoryd/bounded.go`). A queued one waits on the one in flight,
  then on the queued ones ahead of it: the higher priority first, then the
  older. Its card says "waits for #N". The units that the daily scan names
  have priority 2, so a vulnerable unit goes first among the update cards,
  not among all cards. A card is in flight from its admission to its merge
  or its end, a part's card until its test is over. Queued update cards do not count for `queue_cap` and
  `refill_below`.
- **The budget.** `budget_eur` bounds what the project's update cards that
  started in the last 24 hours spent. At the bound no further one starts,
  and its card says so. 0 sets no bound.
- **The start.** When its turn comes, the card's run makes the move
  (`BumpMove`, `internal/upkeep/bumpcard.go`). It runs `list` and `apply`
  for the one unit over main of that moment, copies what the move adds into
  the store, commits the files on the card's branch and opens the pull
  request. The store must hold the copy of each new line. When it lacks
  one, factoryd runs the update again with that line refused, two runs at
  most. When main holds the version already, the card ends done. When the
  move cannot be made, or its lookup fails, it ends failed with why, and
  the next night tries again. The step beats: when a roll restarts factoryd
  in it, the move is made again within minutes.
- **Green checks.** The card takes the policy gate, the audit of a class that
  has one, and the merge at its turn in the merge queue. At full auto it merges
  with no review and no approval of the project agent: the checks, the 3 days that
  the version waited and what follows the merge judge it. That holds while the
  pull request changes main as the factory's own commit does. The policy gate
  measures it by the changes of both commits (`OwnMove`), so a merge of main or an
  empty commit changes nothing. Once a session changed the branch, the card takes
  the review and the approval of every card. A class that the policy keeps with a
  human still asks. When a human decides on the merge, the review runs also for the
  factory's own move.
- **Red checks.** Red checks run once more at once, so a CI pod that its
  node killed does not count. Red again, they are recorded (`bump_red`) and
  go to a session on the same card, with the log's last lines. From there
  the card is like any other: its sessions, its time and its money have the
  usual limits. A push that changes a pin file is refused
  (`RefusePinChange`): a pin file passes as the session started on it, or as
  the clean merge of main writes it. When every red check fails on main too, the move is
  not the cause: the card ends failed with no session and drops nothing.
- **The human.** Below full auto a human approves merges, and an update card
  waits for that approval as any card does. The project's other update cards
  wait behind it. No update card waits for a human on any other stop. A stop
  goes through the factory's own rungs, as for any card. When it would reach
  a human, the factory closes the card with its pull request and its branch,
  and main keeps the old version (`closeUpdate`, `internal/factoryd/ladder.go`):

  | The stop | The version |
  |---|---|
  | The card's own, such as a session cap or an agent's question | Dropped |
  | A stop on a class that the policy keeps with a human, at full auto the merge approval too | Dropped, and the reports say that the policy keeps a human on that change |
  | From outside the card (`Outside` in the kind table): the provider refuses or does not answer, the pod does not start, the image does not come, the platform ends the sessions, a day, month or project cap, or no judgment budget | Tried again by the next run |
- **The memory.** The card's run knows why it ends, and `BumpDrop` decides from
  that. It writes the drop (`bump_drops`: the unit, the version, the pull
  request and the failed checks) only for a cause of the move's own. Such a
  cause is that the card closed, a gate refused the change, or a human closed
  the pull request. An error of a step, such as checks that never finish or a
  forge that does not answer, drops nothing, also after a session. A human who
  does not want a version closes its card, and the card of its second try too.
  A failed update card has no retry, so its issue closes with it.
- **The weekly report.** The finder's scheduled run on Monday tells the
  inbox which units stay at their version: the dropped ones, each with its
  checks and pull request, and the ones the list could not move, with why.
  Any other run tells nothing.
- **The cost.** A green card costs one run of the checks, a review and an
  audit, about 0.15 EUR together, and the project agent's approval, about
  0.07 EUR. A red one adds its sessions, up to the card's budget.
Each build imports and exports (`mode=max`)
its image's layer cache in the in-cluster build cache,
`build-cache.forgejo.svc.cluster.local:5000/cache/<image>:main` (infra
`k8s/platform/build-cache`), which the pull-request builds
read; a cache outage only warns.


## The daily vulnerability scan

A vulnerability is a known flaw in a version of a package, by its ID in
OSV's database, such as `GO-2026-1` or `GHSA-…`. policy.yaml's report
routine of `pass: scan` scans main of every active project, but one whose
models are scripted (`model_alias_target`), once a day
(`scanPass`, `internal/upkeep/scanpass.go`). A pull request's checks
scan nothing: a commit's verdict does not change with the age of a
database, and the scan carries the date.

- **The copy.** The store keeps a dated copy of OSV's database, the
  generic package `osv-database` of the org `upstream`, version the day in
  UTC as `yyyymmdd`, one file `<ecosystem>.zip` for each ecosystem, such as
  `Go.zip`. Each run first makes the day's copy of every ecosystem the
  newest copy holds. The copy runs in a pod of its own
  (`UpstreamPod.CopyDatabase`): the CI runner image, the login of a [store
  account](#store-accounts) of its own, and egress to
  `osv-vulnerabilities.storage.googleapis.com` and the store alone. A
  download that is no whole zip is not stored, and the report names its
  ecosystem. The store keeps the newest seven copies.
- **The scan.** For each project, a pod (`UpstreamPod.Scan`) clones main with a
  read token of the bot on the repository alone and reaches the in-cluster
  forge alone, no internet. It reads the day's copy from the store's public
  package path and holds no write credential. osv-scanner (`Dockerfile.runner`)
  lists main's packages, then scans every lockfile of the repository offline,
  with no call analysis, and with the Go version of `go.mod`'s `toolchain`
  line. A project whose file sets `scan_call_analysis: true` is scanned with
  call analysis instead. Its pod also reaches the module proxy. Each finding on
  its card says `the code reaches it` or `nothing reaches it`, and the card
  lists the reached ones first. A call analysis that fails falls back to one
  scan without it, and the card says so. An ecosystem of main that the copy
  lacks is copied into the day's copy, and that main is scanned again. When
  this second scan fails, the run's note names the main as not scanned, and its
  card stays as it is.
- **A finding with a fixed version.** factoryd runs the project's `list`
  command of `factory/update.yaml` alone, with no `apply`. A unit that can move
  counts before one that the list names with `failed`. When a listed unit names
  the finding's package in its `packages`, the scan starts a run of the
  project's routine of `pass: update` for those units at once (trigger `scan`).
  The finder gives the cards of these units priority 2, and a card it files
  says first what the scan found. A project the console files from a template
  gets such a routine, `update`, each night at 01:00 with `budget_eur: 5`. The
  registrar starts it once too, trigger `ready`, due at the project's
  `ready_at`. It does so after the first clean reconcile that finds the
  project's `default` image pinned and the routine without a run
  (`Routines.ProjectReady`). So the units the template left behind get their
  cards at once. A second start before the run's row exists has the same
  workflow ID, which Temporal refuses. Two runs of one project go one after the
  other (`updateLocks`). The `ts-go` template's `factory/update.mjs` lists a
  unit for each npm package of the lock file that moves by its own name. Its
  `packages` are every package the move takes along, such as `@vitest/mocker`,
  which `vitest` pins. It also lists a unit for each Go module `go.mod`
  requires, direct or indirect.
- **Every other finding.** The project's one open human card of the routine
  (source `routine`) is "Decide what <project> does about <n> known
  vulnerabilities no update moves". A finding with no fixed version goes on it,
  and so does one whose package no listed unit names. So does one whose unit's
  move to that version the update dropped (`bump_drops`), once or twice. On a
  project without an update routine every finding goes on it. The first such
  finding files the card; its case goes to the project agent first, then to a
  human. The card lists the findings by package and version, each with its
  advisory IDs and the fixed version where OSV names one. It says why no update
  moves a fixable one: no unit moves it, or the dropped move's pull request.
  Each later scan writes the card's text, and its issue's title and body, again
  with the current list instead of commenting; a finding the scan no longer
  finds leaves the list. When the list is empty, the scan closes the card with
  a comment saying so. The list leaves out each finding that another card of
  the project carries while that card has not ended. The advisory ID or an
  alias decides it. A card carries a finding that its text names. The agent
  card that a hand-over of a scan card ("Have the factory do it") filed carries
  the scan card's findings whatever its own text says, since the hand-over's
  claim names the agent card. So a finding such a card carries files no second
  card, and the scan leaves that card as it is; a finding no card carries gets
  the scan card, filed anew when none is open. Once the carrying card ends,
  done, closed or failed, with the finding still in main, the next scan lists
  it again. A scan card whose findings other cards all carry closes, saying so.
- **An accepted vulnerability.** A human can accept a vulnerability that
  cannot harm the project. The entry stands in the project's file in the
  infra repository:

  ```yaml
  accepted_vulnerabilities:
    - id: GHSA-fjhj-hvgg-j937
      reason: The fault needs the exporter's retry, which is off
      accepted: 2026-12-30
      until: 2027-03-30
  ```

  All four keys are required. `accepted` is the day of the decision, and
  `until` the day the acceptance ends, at most one year later. An ID covers
  its aliases and holds for every package of the project. factoryd writes
  each entry in force into the scan pod's `osv-scanner.toml` as
  `[[IgnoredVulns]]`, so osv-scanner leaves it out. The scan reads no such
  file of the scanned repository, so an agent of the project cannot hide a
  finding. The card names each accepted vulnerability with its day and its
  reason, apart from the open findings, and so does the note of each run in
  the routine's history. An accepted one keeps no card open. From the
  start of the day `until`, in UTC, the scan lists the vulnerability again.
  The ended entry stays valid and does nothing: remove it, or accept again
  with new dates.
- **The result.** The result of a run stands in the note of the run, in the
  routine's history. The note says how many mains the run scanned and
  against which copy of the database. It then names each ecosystem the copy
  lacks, each main the run could not scan, with why, and each accepted
  vulnerability. The scan writes no inbox row. A run that did nothing ends
  `no change`.


## The untrusted pull-request runner

Agent pull requests come from the bot's fork, never from a branch of the
repository itself. Forgejo hands a same-repository PR job a per-run token that
can push to the repository, and hands a fork PR job a read-only one and no
secrets. factoryd creates the private fork `factory-agent/<repo>` at boot and
before every session if it is missing, as the bot. It switches the fork's
Actions unit off, so a session token cannot run a workflow there by pushing the
fork's `main`. The per-task write token is scoped to the fork alone, and the
base clone uses a second token scoped read-only to the repository. `pr.yml`'s
`job-env-audit` job proves both on every PR: no credential-shaped variable
beyond the job-token names, no credential file, and a push with the job token
refused.

`.forgejo/workflows/pr.yml` runs on those pull requests, `runs-on:
pr-untrusted`. factoryd's CI spawner (`internal/chain/chain_ci.go`) polls
Forgejo for Actions jobs waiting on that label. For each one it registers an
ephemeral runner of the job's repository, with a token `ci-write` that it makes
for this call and that never enters the runner pod (below, at the spawner's own
tokens). It then creates a namespace `factory-agents-ci-<job id>` holding one
`runtimeClassName: gvisor` pod running `forgejo-runner one-job --wait`. At most
`CI_MAX_CONCURRENT`, 8, are live at a time, and further jobs wait in Forgejo's
queue for a later tick. The pod runs as non-root with dropped capabilities and
no automounted ServiceAccount token. Its egress is default-deny
(`ciEgressSpec`) and admits only these:

- The in-cluster Forgejo.
- Athens, the factory's Go module proxy (infra k8s/platform/athens), on its
  HTTP port 3000.
- `data.forgejo.org` and `registry.npmjs.org`.
- The build cache on tcp 5000, for the code repository's job `check` and for a
  build job.
- `auth.docker.io`, for a build job (BuildKit fetches the build VM's registry
  tokens through the `buildctl` session).

The policy denies `169.254.169.254/32` explicitly. The module proxy remains the
covert channel named above, accepted as the price of a usable Go toolchain. The
namespace and the ephemeral runner registration are torn down when the pod
finishes or its 60-minute deadline passes. The spawner stores the death of an
ended or gone runner pod before its namespace goes, also for a pod that ended
Succeeded while it was being deleted. The record names what ended it as
Kubernetes names it. That is the pod's `DisruptionTarget` condition while the
pod can be read, and the scheduler's `Preempted` or the taint manager's
`TaintManagerEviction` event once it is gone. It is "deleted outside the
factory" only for a deletion Kubernetes names no cause of. A job whose pod
reaches that deadline gets no re-run: the deadline is the job's own limit, and
the red check's finding says so. A pod that cannot pull its image
(`ErrImagePull` or `ImagePullBackOff` for more than 3 minutes since the spawner
first saw it) is torn down too, so its storage frees. Its job gets a new pod
with a new copy of the pull secret. After 3 such pods the job gets one more pod
every 15 minutes. Each poll between logs the pull's failure and when the next
try comes. A runner pod the scheduler refuses room on the node it is pinned to
for 30 seconds is torn down as well, and its job takes room again at once. This
counts as no failed pull and raises no cause. The placer counts that node short
of the pod's room for 10 minutes. Idempotency is the Forgejo job id on the
namespace label, so a restart or a second poll tick never spawns twice. The job
that has waited longest is served first. Before a job of a `pull_request` run
gets a runner, the spawner reads its pull request. When it is closed, or its
head moved on from the run's commit (a push or force-push), the job gets no
runner. The spawner cancels its run, which takes it out of Forgejo's queue.
Forgejo 17 cancels neither by itself.

The spawner also serves the label `main-check`, which `ci.yml`'s job
`check` of this repository names. Before it makes the pod, it reads the
job's run from Forgejo. When the job is `check` of `ci.yml` and a push to
`main` of this repository started the run, the pod differs from a pull
request's in three points:

- **The infra repository's files.** factoryd reads the head of that
  repository's `main` and puts the files that the tests read (`infraPaths`)
  into the Secret `infra-files` of the job's namespace. The pod mounts it
  read-only. So the pod needs no login for that repository.
- **The write right.** The namespace carries the label
  `factory.ai/ci-main=true`, and the build cache's policy (infra) admits
  writes to `cache/go-build` from such a namespace.
- **The size.** The pod has the size of the race run (`mainCheckSize` and
  `mainCheckLimit`), not one of the project file.

Each job of main's run takes room on a node before every card that waits, since
every merge waits for these jobs. Among the CI jobs that wait, main's
`images` goes first and then the oldest. It ends no running pod. The
pause of a part's move holds it back as it holds every other job of this
repository, so main's CI stands still until the move ends, which can take
hours.

Any other job that names this label gets the pod of a pull request. While
Forgejo does not answer a read, the job waits, and after 10 minutes the
spawner raises the cause `CI runner pods do not start: factoryd cannot make
them`.

A job that asks for a label that the spawner does not serve waits for ever: a
typing error, or `ubuntu-latest`, the label of the examples. No runner stands
ready, and factoryd makes no pod for such a label. After 10
minutes the same alert comes with the cause `nothing serves their label`. Its
line names the job, the repository and the label to use, `pr-untrusted`. Cancel
the run and correct `runs-on`. factoryd looks in every repository whose jobs it
serves.

The spawner's pods are the only runners of this Forgejo. Each one is registered
for one repository, is named `ci-job-<job>`, takes one job and is gone after
it. Forgejo gives no second job to such a runner, so a job's code gains nothing
from its pod's registration. A runner that somebody else registers names its
labels itself. It could take a job of main and report it green. So the spawner
reads every runner that may take a job of a repository that it serves, the
organisation's and the instance's too. For one that it did not register it
raises `A runner that factoryd did not register can take CI jobs`. Delete that
runner, find who registered it, and run the infra repository's
`scripts/seed-secrets.sh`, which ends every registration token.

The spawner serves one more label of `ci.yml`, `main-images`. By the same proof,
the job `images` gets a build VM, as a pull request's image build does, and two
logins that factoryd makes for this one job (`internal/chain/chain_logins.go`):

- **The login of a store account** ([below](#store-accounts)). It writes the
  packages of `sf` and has no other right.
- **A signing token of OpenBao.** It can ask for signatures with the key
  `factory-images`, read that key's public half and end itself. It has 13 uses
  and lives 75 minutes at most (infra README, "Image signing").

Both lie as files in the Secret `main-images` of the job's namespace, which the
pod mounts read-only as its login folder. When the pod ends, factoryd ends the
signing token and deletes the namespace, and then the store account. The pod
reaches Forgejo, the store, the module proxy, its VM, OpenBao and the build
cache, and no outside host. The job
runs no action, since an action would run beside the two logins. OpenBao's own
policy (infra) lets it make only the two requests of a signature. The namespace
label `factory.ai/ci-main=true` admits its writes to the image caches.

The job builds the six images one after another on its one VM. The VM gets no
login to the store, since `buildctl` gets an empty login folder in place of the
pod's. Each image comes back to the pod as an OCI layout, a folder that holds an image. `crane` pushes it from
the pod to the store's address inside the cluster. The job stops when the digest
that `crane` names is not the digest that BuildKit built. `crane` also writes the
tag `sha256-<digest of the image manifest>`, which leads to the provenance entry,
and the infra repository's rule `package-cleanup` removes it as it removes the
commit's tag.

Each image's layer cache goes through the pod too: `crane` copies it from the
build cache into a folder, `buildctl` streams it to the VM, and the layers that
the folder lacks come back. Then the job runs the pinned opencode's test as a build
step on the sandbox image, which the VM reads from its layout. Last, cosign
signs each of the six by its digest, with the image's name in the signed
statement: the signature does not hold for the same digest under another name.
A job that fails before that leaves its images
unsigned, and the roller rolls none of them. It waits for the job's status
`ci / images (push)`.

The job shares the build machines with the pull requests' image builds. The
local base has one, so one of the two waits for the other.

It takes room before every waiting card, as main's `check` does. On a base
without build machines the job waits, and the spawner raises the same cause as
above. It also raises that cause when the job has waited 60 minutes for a build
machine. No new image reaches a base without them.

Two more labels of a main branch get a pod of their own, by the same proof:
factoryd reads from Forgejo which push or dispatch started the job's run.
Neither pod reaches an outside host, and neither job runs an action:

- **`main-project-image`** is for the job `project-image` of
  `project-image.yml`, when the run was dispatched on this repository's `main`.
  factoryd dispatches it once the image's outside files are in the store.
  The job builds one sandbox image of a project. Its pod gets a build VM and
  two logins of the same kinds as `images`, but its signing token signs with the
  key `project-images` alone and has 3 uses. It does not reach the build cache.
  The pod pulls the base image into an OCI layout, from which the VM reads it,
  and pushes the new image as `images` does.
  The job accepts only the factory's own sandbox base image as the base. An account that writes this
  repository can dispatch the job too. It then gets a signed image of Debian
  packages and files of the store, under a key that factoryd never asks for.
  `kubectl -n factory exec deploy/factoryd -- factoryd signed-images` says
  whether that key signed every project image that the policy in force pins,
  each under its own name. It prints a line `NOT YET <image>: <why>` for each
  other one. It ends with exit 1 then, and also when no image is pinned or one
  signature cannot be read. It writes nothing.
- **`main-config-check`** is for the job `config-check` of `config-check.yml`,
  when a push to `main` of the infra repository started the run. The pod gets no
  login. It reads the store with the token that Forgejo makes for each job.

Both jobs run the program of the live factoryd, and so does every other job of
the infra repository. The check of its pull requests (`pr.yml`) runs in an
ordinary pod of the untrusted runner, with no login. It loads the configuration
as the live factoryd does. The `ci` block of the infra repository's project
file sizes these pods. The pod's init container `factoryd` has the image that
the Deployment `factoryd` names, and copies the program to `/var/run/factoryd`,
so the job itself needs no right on that image.

A project's main jobs get their logins in the same way, by the job's name and
not by a label of its own. The project has a staging environment, and Forgejo
records that a push to its `main` started the run of `ci.yml`. Then the
job's pod has the Secret `run-logins`, mounted read-only at the path in
`RUN_LOGINS`:

- **`image`**: `config.json`, the login of a [store account](#store-accounts)
  that writes the packages of the project's organisation alone. The account
  `ci-<project>` only pulls the project's images.
- **`staging`, `promote`, `revert`**: `factory-token`, with which the job asks
  factoryd to roll or revert the project's environments and reads its alerts and
  its hold ([console.md](console.md)). The token lies in this Secret alone. factoryd
  reads it there at each request, so it ends with the namespace.
- **`smoke`**: `staging-secrets`, the values of staging's secrets as shell lines,
  read when the pod is made, and `staging-masks`, the commands that hide each
  value in the job's log. Of a value of several lines, a line of up to three
  characters stays readable. This pod alone has the label that the staging
  namespace admits, and the way to staging in its own policy.

While a login cannot be made, or the run cannot be read, the job waits and no
pod is made without it. After 10 minutes the alert above comes. The same job in
a pull request, on another branch or in another workflow file gets an ordinary
pod.

The spawner makes its own tokens with the site admin's login from OpenBao
(`internal/chain/chain_logins.go`). Forgejo shows a repository's jobs to an
owner alone, so the tokens belong to `factory-ci` for this and the infra
repository, and to `factory-projects` for a project's:

- `ci-read <repository>` reads the jobs, runs and runners of one repository. It
  lives in factoryd's memory. A token that Forgejo refuses is made anew.
- `ci-write <repository>` registers one runner, deletes one or cancels one run.
  The spawner makes it for that call and revokes it right after.

The spawner revokes all of them when it stops, and at its start whatever a crash
left. After a factoryd that was killed, and that an older version follows,
delete the tokens whose name begins with `ci-` by hand.

While OpenBao is sealed or Forgejo does not answer, the spawner reads no jobs,
so no pull request gets its checks. After 10 minutes it raises the cause `CI
runner pods do not start: factoryd cannot read which jobs wait`.

A new test that reads another file of the infra repository lands in two
releases. The first adds the path to `infraPaths`, and factoryd must run it
before the second adds the test. A pull request skips such a test, and with
both in one commit main turns red: the factoryd that makes the pod does not
know the path yet.

**When main's `check` waits and no pod comes.** Main's CI needs a factoryd
whose spawner works. A factoryd with a broken spawner cannot build its own
repair, so take the last good one back by hand:

1. Read why: `kubectl -n factory logs deploy/factoryd | grep "ci spawner"`,
   and whether a node has room. A job that waits for room needs no repair.
2. Push the revert of the last roll's merge straight to `main`, as the user
   `controller`, whom the push whitelist admits. A pull request does not work
   here: its own check waits for a pod from the same spawner. The revert
   changes only `k8s/`, so it starts no CI run, and Flux puts the images
   before it back.
   The factoryd that it puts back must have the file
   `internal/chain/chain_logins.go` (`git cat-file -e
   <FACTORY_COMMIT>:internal/chain/chain_logins.go`). An older one does not start
   without the public half of a signing key that `k8s/` no longer holds.
3. Then cancel every CI run that still waits, on its page in Forgejo. A green
   run without the repair would roll the broken spawner out again. The order
   matters: a cancelled run of `main`'s newest commit counts as red, and
   factoryd runs it once more. After step 2 the newest commit is the revert.
4. When the older factoryd runs, merge the repair through a pull request, such
   as the revert of the commit that broke the spawner. Its run gets its pod,
   and the roll after it brings the repaired factoryd.

**When main's job `images` fails and no roll can bring its repair.** factoryd
rolls only an image that this job built and OpenBao signed. A fault in the
workflow, in OpenBao or in the build machines needs no roll: repair it there and
run the job again. A fault that a new factoryd brought goes away with that roll's
revert, as above. If neither helps, commit the repair on `main`'s head in a
checkout on a workstation and run `scripts/bootstrap-images` there. It builds
and pushes every image and writes the pins. Commit `k8s/` and push both commits
straight to `main` as `controller`. Flux applies them, and no roll asks for a
signature.

A rebuild whose store came back empty has none of the factory's own images,
and no CI run can build them: the spawner needs the runner image for each pod,
and factoryd's own. `scripts/bootstrap-images` builds
and pushes every image that `k8s/` pins, from a workstation, and writes the new
pins (the infra repository's runbook, section 6).

The runner image (`Dockerfile.runner`) ships forgejo-runner, git, bash, node,
the Go toolchain, gosec, `buildctl` and `crane`. It also ships osv-scanner for
the daily scan and unzip for the database copy's check of each OSV download. It
has helm, kubectl and Python with PyYAML for the infra repository's
`config-check`, and PostgreSQL 17's server for `scripts/pg-test.sh`. It ships
nothing that builds images. No rootless BuildKit comes up under gVisor, and a
root build pod in the cluster was the one exception the admission policy had to
make. Image builds of pull requests run outside the cluster instead
(`internal/chain/chain_buildvm.go`), on a base that has build machines. Key
`build_machines` of ConfigMap `cluster-facts` says which. It is `hetzner` on
the Hetzner base, `local` on a local base whose container runs the
build-machine agent, and `none` on a local base without it. The internet cannot
reach the store of such a base, so a rented machine could fetch neither
buildkit nor a base image. factoryd reads it once at boot (`CI_BUILD_MACHINES`;
missing or another value stops it). `local` is `hetzner` with another provider,
the agent at `CI_LOCAL_BUILD_MACHINES_URL` (10.0.1.1:8780, the base container's
bridge address). The agent answers the few Hetzner API calls below with bearer
token `CI_LOCAL_BUILD_MACHINES_TOKEN` (secret `local-build-machines`, key
`token`). It runs each server as a throwaway qemu VM from the store's copy of
`upstream-files.txt`'s debian-cloud line, one at a time, server type and
location `local`, priced at 0. Its firewall admits the nodes' addresses on that
bridge (`CI_LOCAL_BUILD_VM_SOURCES`). With `none` factoryd makes no build VM
and runs no collector of the CI project. A `pr-untrusted-build` job then gets
an ordinary runner pod without `BUILDKIT_HOST` and with the egress of any other
job, and `image-build` ends green after the line `No image built: this base has
no build machines. Main's job images needs one too, so no new image reaches
this base.` The `changes` job's store check still runs. A project from template
`ts-go`, whose image builds only on a build machine, fails its image jobs at
once with a line that says so. A pull request cannot choose this: the runner's
environment is factoryd's, from the base's ConfigMap. With `hetzner`:

- **The VM.** A job whose `runs_on` includes `pr-untrusted-build` gets a
  throwaway server in the Hetzner CI project, which holds nothing else. That
  job is `pr.yml`'s `image-build`. It has the label only when the `changes` job
  selected an image, since Forgejo hands a job to a runner before evaluating
  its `if`. The server has the type `CI_BUILD_VM_TYPE` (default `cx33`) and
  debian-12. It stands in fsn1, else nbg1, else hel1 while a location answers
  `resource_unavailable`. Its cloud-init installs the checksum-pinned buildkitd
  release of `upstream-files.txt`'s buildkit line (with the release's own runc)
  and serves it on tcp 1234 behind mTLS. No SSH key, no credential: the VM
  holds only its own server key. The user_data (the server key and the CA
  certificate) stays readable from inside the VM through Hetzner's metadata
  service, so a Dockerfile's `RUN` step can read it. That gives nothing: the
  key authenticates only this VM, and the CA key that could sign another client
  is gone.
- **The certificates.** factoryd mints a CA per VM, signs a server certificate
  (fixed DNS name `buildkitd`, since the IP is unknown until the server exists)
  and a client certificate, and drops the CA key. The CA and the client pair go
  into secret `buildkit-client` in the job's namespace, mounted into the runner
  pod; the pod gets `BUILDKIT_HOST`, `BUILDKIT_TLS_DIR` and
  `BUILDKIT_TLS_SERVERNAME`. Before the runner starts, the pod's init container
  `buildkitd-ready` (same image, same mount and egress) waits up to three
  minutes for `buildctl debug workers` and, once it answers, writes `ready` as
  its termination message. A job's first VM that never answers fails the pod
  there, before the runner takes the job, and the spawner replaces the VM at
  once. On that second VM (`BUILDKITD_LAST_TRY`) the init container exits 0
  either way. So a VM that never answers fails the job loudly in
  `image-build`'s own wait (one more minute), not in a loop of fresh VMs.
  `image-build` then builds the changed Dockerfiles in parallel, output to
  `/dev/null`; nothing is pushed.
- **The cache.** Before each build the runner pod copies the image's cache,
  which main CI wrote, from the in-cluster build cache into a local OCI layout
  (`crane pull --format=oci`, by digest). It passes the layout with
  `--import-cache type=local,...,digest=<digest>`. buildctl streams what the
  build needs to the VM over the session it already holds. The VM never reaches
  the cache and holds no credential for it; nothing does: the cache's network
  policy is the access control, and a CI namespace (label `factory.ai/ci=true`)
  may only GET and HEAD. A missing cache (a new image, the first build after a
  rebuild) logs `no cache for <image>` and builds cold.
- **The network.** A Hetzner firewall per VM lets the VM out on tcp 80/443 and
  tcp/udp 53 only. It admits tcp 1234 only from the IPv4s the cluster's nodes
  reach the internet from. These are the nodes' own addresses on a Hetzner
  base, and the one address the nodes leave through on the local base. factoryd
  reads them as `CI_BUILD_VM_SOURCES` from ConfigMap `cluster-facts`, which
  `scripts/cluster-facts <base>` of the infra repository writes. The runner
  pod's egress policy gains exactly `<vm ip>/32` on tcp 1234. The VM's egress
  is not name-restricted (Hetzner firewalls match IPs): the build context is
  code the agent already had, and the lease bounds the window.
- **The lifecycle.** Every server and firewall is a row in `cloud_resources`,
  written before the create call and labelled `factory=ci`, `job=<id>`,
  `resource=<row>`. When the job's pod finishes (success, failure, deadline)
  the spawner deletes the server, then the firewall, then the namespace. It
  tries the firewall once: a firewall its deleting server still holds is left
  to the collector, so teardown never stalls the poll loop. For three minutes
  after a runner finished, its job is not claimed again even if Forgejo still
  lists it waiting. The collector (every minute) is the backstop. It deletes
  resources whose lease (job deadline plus 15 minutes) expired or whose job
  namespace is gone. It deletes any server or firewall in the project the
  registry does not know and any primary IP no server holds. It marks rows
  whose resource vanished. Deletes are idempotent; primary-IP counts lag a few
  seconds after a delete, so nothing trusts one snapshot. A server the provider
  lists `off` serves nothing and nobody powers it on again, so the collector
  deletes it too (the VM died). A stop or a start of factoryd takes no machine.
  The job's runner pod runs on through a roll, and the row and the job's
  namespace carry the machine across it. The next factoryd's collector ends the
  machine by the same rules. A crash leaves nothing more behind: what no row
  knows, the next pass deletes. The bounds: a machine whose job hangs ends with
  its lease, 75 minutes after its creation, whenever a collector runs. Three
  faults leave the machines (two at most, one on the local base) until a
  collector runs again: a factoryd that crashes and never comes back, a stop
  with no factoryd after it, and a collector whose list call fails. The
  shutdown of the whole factory (`scripts/factory-off` of the infra repository)
  waits until no Actions run is open. On the Hetzner base it then deletes every
  server left in the CI project once the nodes are off, when no runner pod is
  left to use one.
- **A machine gone under its job.** The namespace of a job that gets a machine
  carries `factory.ai/build-machine=true`. The collector can read the job's
  server as gone or off. A registry restored to an earlier time never had the
  server, and then the collector deletes it as unknown. In both cases no open
  server row is the job's while its runner pod runs, and the spawner ends the
  job at once. Otherwise `buildctl` would wait on an address where nothing
  answers until the workflow's own timeout. For a job its runner took it first
  stores the runner pod's death under the runner's registration UUID, class
  `platform`, rule `machine_gone` ("its build machine was gone"). Then it
  cancels the job's run in Forgejo, and last it tears the namespace down. A
  death it cannot store leaves the job for the next poll: no cancel goes out
  without its record. A runner that lost its machine before it took its job is
  torn down alone, and the job, still waiting, gets a new machine at once. The
  run goes again by code, with no card. This holds for a run whose red jobs are
  all cancelled and one of whose runner pods died of a platform cause. On main
  the chain poller runs it again, on a pull request the checks gate, once. Both
  use Forgejo's job re-run, which takes the jobs that need a re-run job with
  it. A run taken down again at its re-run goes the way of any red run. A guest
  that dies while the provider still lists its server running is not seen: its
  job waits until the workflow's own timeout and then goes red, with no re-run.
- **The interlock.** The collector deletes whatever its project holds, so a
  wrong token would wipe another project. A pass deletes nothing and logs
  `refusing the pass: ...` in three cases. It lists a server or a primary IP on
  one of the cluster nodes' IPv4s (the cluster's own addresses sit unassigned
  during a rebuild). It lists a server, firewall, volume or primary IP labelled
  `factory=` another project. Or it has no node IPs to compare. A hand-made
  unlabelled server off the node addresses is still deleted. The gateway's
  agent-project collector runs the same check.
- **Failure and back-off.** The price catalogue is read once an hour (a
  failed refresh keeps the last one). A failed provision (the API down, a
  bad token, the quota) pauses build claims for a minute, so an outage
  costs no runner registration and namespace per tick. The Hetzner
  client retries a 429 after its `Retry-After` (at most three tries, only
  short waits). A missing or malformed `cluster-facts` stops factoryd at
  boot, not just the builds: intake, heal and settle wait for it too, as
  with an invalid policy.
- **The cap and the cost.** At most `CI_BUILD_VMS_MAX` (2, the project's
  primary-IP quota) VMs live at once; further build jobs stay queued in
  Forgejo while other jobs run. A build costs one billed hour of `cx33`
  plus its IPv4.


### Store accounts

The **store** is the container and package registry inside Forgejo. A **store
account** is a Forgejo account that factoryd makes for one run that writes the
store (`internal/chain/run_accounts.go`). Five kinds of run get one:

| Run | The account's team | It writes |
|---|---|---|
| The jobs `images` and `project-image` | `factory-package-push` of `sf` | the packages of `sf` |
| The job `image` of a project | `ci` of the project's organisation | the packages of that organisation |
| The copy pod and the database pod | `upstream-copy` of `upstream` | the packages of `upstream` |

The account's name is `run-<unix time>-<8 hex digits>`, and its full name in
Forgejo is the run's namespace. It is in this one team, which factoryd makes when
it is missing. It has one token with the scope `write:package`.

The store reads the account on every request. So when factoryd deletes the
account, every login made from it stops, also one that somebody copied out of the
pod.

factoryd finds the accounts to delete by the namespaces. It writes the account's
name on the run's namespace as the label `factory.ai/store-account`, before it
makes the account. At the end of the run it deletes the namespace. The next poll
of the spawner comes within 10 seconds. It deletes each store account that no
namespace names, and a namespace that Kubernetes is deleting does not count. The
spawner also looks at factoryd's start, every 10 minutes, and
1 minute after a failure.

Forgejo refuses a plain delete of an account that is in a team. So factoryd uses
the option to **purge**. A purge also deletes what the account owns, even an
organisation whose last owner it is. So factoryd deletes an account only when all of this holds:

- The name has the form above, and the email is `<name>@factory.local`.
- The account is no site admin.
- It is in one organisation at most, and it owns none.

The alert `factoryd cannot delete a store account` has two causes:

- **The delete or a read has failed for 10 minutes.** The value names each account
  that is left, with the error. When factoryd cannot read which accounts are left,
  the value holds that error alone. The error names the part that fails: Forgejo,
  the cluster or OpenBao, which keeps factoryd's login for Forgejo. Once that part
  answers again, factoryd deletes the accounts within a minute.
- **An account has the name of a store account and fails another check.** The
  alert comes at once, and factoryd leaves the account alone. Somebody else made
  or changed it. Only a human with Forgejo's site administration can end this
  cause. If somebody uses the account, the human renames it. If nobody does, the
  human takes it out of its organisation and deletes it without the option to
  purge. Without it Forgejo refuses while the account still owns something.

The alert ends once no account with such a name is left without its run. A restart
of factoryd does not end it. While factoryd is down it deletes nothing. The alert
on missing telemetry tells that, and the first poll after the start deletes what
is left.

factoryd logs a line that begins with `store accounts:` when it makes an account
and when it deletes one. The line holds the account's name, its number and the
namespace, which names the job. After the delete Forgejo shows `Ghost` with the
number -1 as the creator of an image. Only its database keeps the account's
number, as `creator_id`. So find the account by that number in factoryd's log.

An older factoryd does not delete store accounts. After a return to one, a human
waits until no run is live. Then the human deletes each account `run-*` in
Forgejo's site administration with the option to purge.

## The read gate

An agent reads its project through a gate: the repositories, the
namespaces of the cluster with the logs of their pods, and for the
factory's own projects the factory's database and SigNoz. The gate is one
pod per project that holds the project's read credentials and refuses
every write. None of the gate's credentials sits in a pod that runs an
agent's command, no project reads another's, and what a project may read
comes from its file alone.

- **The gate.** One pod in the namespace `factory-agents-gate-<project>`, which
  no project lists (label `factory/gate`, pod security `restricted`). It runs
  the gate image (`Dockerfile.gate`: Debian's git, pgbouncer and caddy,
  PostgreSQL 17's psql, kubectl, bash and jq, and no binary of this repository)
  as user 1000 under gVisor. It has no automounted token: the account's own
  token is projected for an hour where kubectl reads it in the cluster.
  factoryd's admission policy refuses a gate's Deployment without gVisor, a
  non-root user, limits on every container and no automounted token. Its
  program `gate/gate.sh` runs each part in the background and ends when one of
  them ends, so the pod starts again. factoryd makes a customer project's gate
  (`objects: factory`) in its reconcile, once the project's namespaces stand
  (`internal/projects/gate.go`), with the image that `GATE_IMAGE` names. A
  project not registered yet waits, since its keys need its repository, and the
  removal of a project deletes the gate's namespace with the project's. The
  factory's own projects (`objects: seed`) share one gate, named `factory`,
  which Flux applies from this repository's `k8s/gate-factory.yaml`, and the
  roll pins its image there and in factoryd's `GATE_IMAGE` (Ship).
- **The cluster.** The gate's ServiceAccount `gate` is bound to
  Kubernetes' ClusterRole `view` by a RoleBinding `factory-gate` in each
  of the project's `namespaces` and in no other namespace. `view` reads
  pods and their logs, events, Deployments, Services and ConfigMaps. It
  reads no Secret and no RBAC object, and it writes nothing. A customer
  project gets no cluster-wide binding. The factory's gate is bound in
  `factory`, `platform`, `forgejo`, `flux-system` and `cnpg-system`, and
  its one right beyond them is the ClusterRole `factory-gate-nodes`, which
  reads nodes. A namespace the project's file no longer lists loses its
  binding at the next reconcile.
- **The repositories.** The gate serves the project's `repository` and each of
  its `companions`. It holds one read-only deploy key per repository, titled
  `factory-read-gate`, and a key of that title that may write is deleted. It
  clones each repository once as a mirror over Forgejo's SSH, with the host key
  checked against the file `/known_hosts/known_hosts`, and fetches each every
  60 seconds. It logs a fetch that fails and tries it again 60 seconds later. A
  repository whose key is missing is not fetched. `git daemon` serves the
  copies at `git://<gate>:9418/<owner>/<name>`: a clone and a fetch pass, a
  push fails with `service not enabled`. A customer project is its own Forgejo
  organisation. The loader refuses a companion of another owner (`companion
  <repository> belongs to another owner: a project reads only repositories of
  its own owner`). So its gate's keys reach its own repositories alone. The
  factory's gate serves `sf/ai-software-factory-code`,
  `sf/ai-software-factory-infra` and `sf/ai-software-factory`.
- **The database, the factory's gate alone.** pgbouncer on port 6432 logs every
  connection in to the `gateway` database as `factory_reader`, a role that may
  `SELECT` and nothing else: every table of the schema, but no column that
  holds a credential. `console_sessions` it does not read at all. Six tables it
  reads column by column:

  - `projects` without its five tokens.
  - A mirror without its token.
  - A live session without its message token.
  - A chat proposal without its token.
  - A chat message without its proposal, token and tool calls.
  - A chat token without its hash and sealed half.

  pgbouncer asks the client for no password and ignores the user it names, so
  the network policy is the access control. The inspection pods of the
  factory's projects (the pods of the `inspect` tool, below) alone reach the
  port. The grants are three migrations. The first is
  `20261220190223_factory_reader.sql`. By
  `20261224150000_factory_reader_later_tables.sql` the migrating role grants
  the role SELECT on every table a later migration adds.
  `20261228160000_factory_reader_connect.sql` exists since CloudNativePG from
  1.31 on makes a database that only its owner may connect to. The migrations
  grant only when the role exists, since the seed creates the role outside
  them. A migration applies once, so the role must exist before the first boot
  that applies the files. A base that gets the role later needs their rows
  deleted from `schema_migrations` and factoryd or the gateway restarted, which
  applies them again. The test `TestEveryCredentialColumnIsDecided` holds the
  set. A column must be readable by the role, on the test's deny list, or
  `console_sessions`'s. A readable column whose name says credential fails the
  test. So a new table that holds a credential takes the grant back in its
  migration.
- **SigNoz, the factory's gate alone.** caddy on port 8080 forwards to
  SigNoz's server with the header `SIGNOZ-API-KEY`, the key of the service
  account `factory-gate`, which holds SigNoz's viewer role, and without
  the client's `Authorization` and `Cookie`. Only `GET` and `POST` to
  `/api/v5/query_range`, `/api/v1/logs*`, `/api/v1/traces*`,
  `/api/v1/alerts`, `/api/v1/fields/keys`, `/api/v1/fields/values`,
  `/api/v3/autocomplete/attribute_keys`,
  `/api/v3/autocomplete/attribute_values`, `/api/v1/services/list`,
  `/api/v1/services` and `/api/v1/listErrors` pass, the queries for
  metrics, logs, traces and alerts and the lists that name what to ask
  for. Every other method and path answers 403. The reader sends no
  credential and never sees the key. The image holds `curl` and the note
  `/etc/gate/signoz.md`, which shows one working `query_range` call and
  the field names: a namespace of a log is `resource.k8s.namespace.name`,
  since a filter on `attribute.k8s.namespace.name` finds no log row. Each
  read lands in the gate's log with its method and path. The logs of the
  gate's namespace reach SigNoz's logs, the gates' audit trail. The
  inspection pods run in that namespace, so the whole output of each
  `inspect` command reaches SigNoz's logs unscrubbed: the scrub applies to
  the answer the agent gets alone. The API server's audit events of the
  gates' accounts (every request they make, at level `Metadata`, from
  the node's audit log) reach SigNoz's logs as the service
  `kube-apiserver-audit`, kept as long as SigNoz keeps logs.
- **Who reaches it.** The gate's network policy admits two kinds of pod on 8001
  and 9418. They are the project's sandboxes (pods labelled `factory/project:
  <project>` in task namespaces) and its inspection pods (in the gate's own
  namespace, labelled `factory/inspect: <project>`). It admits the inspection
  pods alone on 6432 and 8080. Out, a gate reaches the API server, Forgejo's
  SSH and kube-dns for their names. The factory's gate also reaches the primary
  of `sf-cluster` on 5432 (CNPG moves that label to the new primary at a
  switchover) and SigNoz's server on 8080. No gate reaches another. A sandbox's
  egress admits its own gate's Service on 8001 and 9418 and kube-dns for its
  name alone, so no sandbox reaches another project's gate. An inspection pod
  reaches its gate alone on the ports the gate serves, and kube-dns for the
  gate's name: no API server, no other pod, no address outside the cluster.
- **From a sandbox.** A session pod's environment names its gate twice:
  `GATE_KUBE` is the proxy,
  `http://gate.factory-agents-gate-<project>.svc.cluster.local:8001`, and
  `GATE_GIT` the daemon, `git://` on the same host and port 9418. The value of
  `GATE_GIT` carries no path, and `<owner>/<name>` is appended for a
  repository. A third variable, `GATE_NAMESPACES`, lists the namespaces the
  gate reads, space-separated: the project's own, and for the factory's
  projects those of both seed projects. Before the agent starts, the worker
  writes `~/.kube/config` with one cluster at the proxy and a context that
  names no user and the first of those namespaces. So the agent's kubectl holds
  no credential and reads with the gate's token alone. The cluster-wide lists
  (`namespaces`, and `pods` in `default`) are refused, so the agent passes `-n`
  for any other namespace. The proxy refuses every `POST`, `PUT`, `PATCH` and
  `DELETE` with 403 and keeps its default refused paths, so `exec` and `attach`
  into a pod are refused too. Anything that passed would meet `view`, which
  writes nothing. So `kubectl get`, `kubectl describe` and `kubectl logs`
  answer, and `apply`, `delete`, `exec`, `cp` and `port-forward` are refused. A
  `git` command against `$GATE_GIT/<owner>/<name>` clones and fetches, and no
  push reaches a repository. The brief tells the agent: "kubectl reads your
  project's namespaces ($GATE_NAMESPACES, pass -n) through a read-only gate,
  and git clone $GATE_GIT/<owner>/<name> reads its repositories."
- **The inspect tool.** The console's project agent and the architect have no
  sandbox, so their tool `inspect` runs one command for them
  ([console.md](console.md) names the tool). It runs in a pod beside the gate,
  in the gate's namespace, of the gate's image under `bash -lc`, deleted at
  every end. It holds no token and no volume. Its `KUBECONFIG` is the image's
  `/etc/gate/kubeconfig`, the proxy at its short name with no user and no
  namespace, its `GATE_GIT` is `git://gate:9418`, with no trailing slash, and
  its `GATE_NAMESPACES` lists the gate's namespaces. So it has a sandbox's
  reads, and beside the factory's gate also psql through pgbouncer
  (`PGHOST=gate`, `PGPORT=6432`, `PGUSER=factory_reader`, `PGDATABASE=gateway`)
  and the SigNoz proxy on `gate:8080`. The answer's first line is `exit <code>,
  <n> bytes`.
- **The proof.** A reconcile runs at boot, at each new configuration version
  and every hour. After every one that made or read the gate, factoryd asks the
  API server, as `kubectl auth can-i` does, what the account
  `system:serviceaccount:<gate namespace>:gate` may do:

  - `list pods` in a namespace of another project. That is the first namespace
    of the first other project by name, a customer project's for the factory's
    gate, since the factory's projects share it.
  - `get secrets` in each of the project's own namespaces.
  - `create deployments` in the project's first namespace.

  Each answer must be `no`. A fourth question lists the pods of each of the
  project's namespaces. No pod may carry an env var whose name holds
  `password`, `secret`, `token` or `key` (any case) with a literal value, since
  `view` reads pod specs. A name that ends in `_FILE`, `_PATH` or `_MODE`
  passes: it says where a credential is, not what it is. A passing proof writes
  no line. The first `yes` stops the proof and logs `project <name>: gate check
  <verb> <resource> in <namespace>: yes: card <id> asks`. For a customer
  project the factory then deletes the gate's RoleBindings `factory-gate` in
  each of the project's namespaces, so the gate reads no namespace until the
  next reconcile makes them again. A literal credential in a pod files its
  card, which names the pod, the container and the env var and never the value,
  and cuts nothing, since a literal is not a grant. For both kinds it files a
  human card on the project's repository, of source `read-gate`, titled `The
  gate of <project> may <verb> <resource> in <namespace>. Find the grant and
  remove it.`, which names where a grant nobody made on purpose hides. That is
  a RoleBinding or a ClusterRoleBinding of that account or of the groups
  `system:serviceaccounts` and `system:authenticated`, or a change to the
  `view` ClusterRole. For the factory's gate the factory cuts nothing, since
  Flux applies its bindings from `k8s/gate-factory.yaml`, and each of the
  factory's two projects proves the gate in its own reconcile and files on its
  own repository.

  A delete that fails leaves the bindings and changes the card's words to
  "The factory could not delete the gate's bindings to view. Remove them
  by hand."

  The card says what the deletion cannot do: a grant the factory did not make
  stands until a human removes it. The deletion takes the factory's own
  bindings alone. The next reconcile makes them again and asks once more. The
  factory keeps one `read-gate` card standing at a time and files a new one
  only once that card is closed. So a human who closes the card without
  removing the grant gets a new one at the next reconcile.
- **Where the credentials live.** In the Secret `gate-keys` of the gate's
  namespace, mounted read-only into the gate pod alone. The Secret holds one
  read-only deploy key per repository under `owner_name`, and `known_hosts`,
  Forgejo's host key. The pod sees that key as the file
  `/known_hosts/known_hosts` under the mounted directory `/known_hosts`. The
  factory's Secret also holds `pg`, the password of `factory_reader`, and
  `signoz`, the viewer key. For a customer project factoryd writes the Secret
  before the key reaches Forgejo. So a run cut between the two leaves Forgejo
  without a key, which the next reconcile makes again. It never leaves a key
  whose private half is lost. The seed of the infra repository writes the
  factory's (`scripts/seed-secrets.sh` there) and the SigNoz objects job its
  `signoz` key. pgbouncer and caddy start once the Secret holds their keys,
  which the gate looks for every 10 seconds, so a cold rebuild needs no restart
  of the gate. Every 60 seconds it compares each key with the one its program
  started with, and a key that changed ends the gate, so the pod starts again
  with the new one. Nothing of it reaches a sandbox or an inspection pod.
- **The limits.** An `inspect` command holds 1 to 8192 bytes and runs
  60 seconds at most, the deadline of its pod, and one that ignores the
  stop ends five seconds later. Its log is read to 1 MiB, scrubbed and
  cut at 32 KiB, with a last line that says so. Two commands of a project
  run at once, a third is refused. An inspection pod gets 0.5 CPU and
  256 Mi. A gate requests 0.1 CPU and 128 Mi, with limits of 1 CPU and
  512 Mi, and 2 Gi of room for the copies. A sandbox's reads through its
  gate have no bound of their own.


## Telemetry

Every binary sends OpenTelemetry metrics, traces and logs over OTLP HTTP
to `OTEL_EXPORTER_OTLP_ENDPOINT` (SigNoz's collector,
`signoz-otel-collector.platform:4318`), stamped with its own
`service.name`: `factoryd`, `factory-gateway`, `agent-worker`. Unset, all
three providers are no-ops. Every export is fire and forget: no retry, a
failed export drops its data and logs at most once a minute. Metrics go
out every 30 s, spans and log records in batches. Every span and log
record that belongs to a task carries `task.id`, so one search for a task
id in SigNoz shows its gateway calls, audit rows, sessions and factoryd
activities. The traces are separate: a session is its own trace, and no
binary accepts trace context from another. Durations are in `s`, money
in `EUR`.

### factoryd

Spans: one per Temporal activity (`ActivitySpans`), named after it
(`RunSession`, `WaitChecks`, ...), with `temporal.workflow_id`,
`temporal.attempt` and, for a task's workflow `task-<id>`, `task.id`; a
failed activity ends in error, described by its name only (`RunSession
failed`).

Metrics, the duration buckets 5, 10, 30, 60, 120, 300, 600, 900, 1200,
1800, 2700 and 3600:

- `factory.ci.job.duration{job,event,status}`: a 60 s poll of the code
  repository's `actions/tasks` (the registrar token), once per finished
  job, its `updated_at` minus `run_started_at`.
- `factory.ci.run.duration{event,status}`: the same poll of `actions/runs`,
  `event` the trigger (`push`, `pull_request`, `schedule`,
  `workflow_dispatch`), once per finished run, `stopped` minus `created`. That
  is the time from the push (or pull request event) to the last job's finish,
  queue time included. Forgejo stops a failed run at its first failing job, so
  a failed run's duration is the time to the first red job, not the wall time
  of all its jobs. What finishes while factoryd is down is lost.
- `factory.ci.job.queue{label,job}`: the time from the first poll that sees a
  job waiting to the first that sees it taken. The CI spawner polls
  `actions/runners/jobs` every 10 s for each label that it serves, and under
  the label `unserved` for the jobs that nothing serves. The list holds waiting
  and running jobs only, with no creation time. So a job a runner takes before
  a poll sees it waiting (the near-zero queues) is not measured. It counts in
  `factory.ci.job.queue.unmeasured{label,job}`, and the histogram's low
  quantiles read high by that share. A job that is taken and finishes between
  two polls is never listed, so it is not counted either. The first poll's time
  is kept in the store (`ci_job_waits`), so a job that waits across a restart
  is measured from it. The `checks` timeline step lists the head's jobs under
  `jobs`: `name`, `status`, `run_s` and, where measured, `queue_s`.
- `factory.ci.buildvm.lifetime`, `.ready` and `.cost`, each
  `{server_type,deleted_by}` with `deleted_by` `teardown` or `collector`, at
  the moment a build VM's row closes. `.cost` is the started hours times the
  row's hourly price. `.ready` runs from the create to buildkitd's first
  answer. A build runner pod's init container `buildkitd-ready` polls `buildctl
  debug workers` against its own VM for it, at most 3 minutes, before the job
  starts. The spawner reads that container's `finishedAt` before the teardown,
  only when its termination message is `ready`.
- `factory.roll.duration{deployment}`, `.apply` and `.ready`: from boot on,
  every 15 s, factoryd reads the newest `main` commit that touched `k8s/`.
  Forgejo's history simplification answers a merged pull request's head. So the
  head of a merged pull request stands for its merge commit, compared with the
  merge's first parent. factoryd reads the newest roll task's pull request by
  its number, any other among the 50 closed pull requests updated last. The
  roll targets are factoryd, gateway, worker, sandbox-base, ci-runner and
  fake-provider. factoryd takes every target whose pinned reference the commit
  changed against its parent, a manifest the commit adds included. It waits
  until the target's Deployment carries the new reference and is available on
  it (`NewReplicaSetAvailable` after the `kustomize-controller` apply). The
  reference is an image, or an env value for the worker, the sandbox base and
  the runner, which roll factoryd. factoryd then records one `rolls` row per
  target (`sha`, `image`, `deployment`, push, apply and ready times), emits the
  three histograms once per Deployment and logs `roll <sha> <deployment> live
  (<targets>): push to apply <n> s, apply to ready <n> s`. The push is the
  commit time of the merge: a roll's merge touches `k8s/` alone and starts no
  CI run. A commit that changed no reference records nothing.
- `factory.task.gate.duration{gate,outcome,model_alias}` from every
  timeline step that ends a gate (`factoryd.StepGates`) and carries
  `started`, labelled with the gate's name (session, checks, policy,
  migration, reproduction, review, approval, merge, commissioning,
  intake); commissioning ends at the step's `live`.
- `factory.activity.open_age{activity}`: the age of the oldest running
  activity per name.
- `factory.alert.count{kind,verdict}`: the `alerts` table at each export,
  verdict `real`, `noise`, `unjudged`, `same_cause` (rows from before the
  escalation alert went), or `open` for no verdict yet. A machine
  (screening, the supervisor, a task's outcome) sets the verdict; no
  console page does.

Task analytics, counted where they happen and exported as deltas
(`Providers.Analytics`). SigNoz sums a delta series, so a series' first count
and the counts before a restart are in a day's bar. An increase over a
cumulative series drops them. A panel sums them over the factoryd pods:

The four task metrics below also carry `process` and `track` from the
task row (`none` where it holds none: a human-lane task, a human-confirmed
alert verdict, a roll's process); a report task carries its
parent's.

-
  `factory.task.outcome{project,state,model_alias,attempts,merge_rule,process,track}`:
  once per task on every path that ends it, so it equals the tasks turned done,
  failed or closed. The paths are `Complete`, which `Finish` and the heal
  pass's failure of a malformed task go through, a closed backlog card, a
  closed human-lane issue and a resolved config task. `state` is that final
  status. `project` and `merge_rule` come from the repository's project file
  (the repository and `human` without one). `model_alias` is the alias of the
  task's last session (`tasks.model_alias`, set with each `sessions` row). It
  is `none` for a task that ran none, such as a roll or a human-lane task.
  `attempts` is the number of its sessions.
- `factory.task.cost{model_alias,outcome,process,track}`: the task's
  `spent_eur` at `Finish`, in EUR, buckets 0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1,
  2, 5 and 10. `outcome` is `merged` for a done task with a pull request, else
  the final state. Spend settled after `Finish` (LiteLLM's late batches) is not
  in it.
- `factory.review.verdict{verdict,strict_improvement,round,process,track}`: every
  model review answer, `verdict` approve, concerns or `none` (refused,
  failed or invalid), `strict_improvement` true, false or `unset`, `round`
  the review's round on the task. A roll's review asks no model and is
  not counted.
- `factory.human.intervention{kind,process,track}`: from the Forgejo intake
  when its event row is new (a redelivery or the heal pass's re-read counts
  nothing). The console acts as the human in Forgejo, so its actions and the
  same actions taken in Forgejo count alike. The kinds are:

  - `approve`: a writer's approving review of a factory pull request.
  - `request_changes`: a writer's review asking for changes.
  - `reject`: a human closing a factory pull request without a merge.
  - `escalation_answer`: a writer's new comment on a task waiting for a human,
    or waiting for its poster.
  - `poster_answer`: the poster's new comment on a task waiting for the poster.
  - `extra_time`: a human's answer raised the task's agent time. Uncounted: a
    human merging a factory pull request in Forgejo directly, resource
    approvals.
- `factory.task.reverted{project}`: the daily revert pass (at boot, then every
  24 hours) sets `tasks.reverted_at` on a done agent task (a pull request, not
  a roll) finished in the last 14 days. It does so in two cases, each after the
  task finished and within 14 days of it:

  - The task's alert is filed again (the SigNoz intake's refile).
  - A pull request merged into `main` of the same repository undoes every file
    the task's pull request changed. For each such file its net change, per
    line text the times added less the times removed, is then the exact
    opposite of the task's. So context, positions and how git aligned a moved
    block do not count. More files besides are allowed. A file left alone or
    changed otherwise is no revert. A quoted path is keyed by its whole header
    line. A diff over 1 MiB is never judged.

  Each mark counts once. A card whose own merge reverted work is not marked
  when that work comes back. The repair card of a red main marks the cards it
  takes off main at its merge. When a pull request undoes the work card of a
  person, a routine or the API on the direct track, the pass also files that
  card again, once. The new card has the same title and text, and its first
  line names the pull request that undid the work and its title. A plan's card
  files nothing: the mark tells its plan that the card's work is off main, and
  the plan's gates and its replan treat the card as not landed. An alert's fix
  follows its alert firing again, and every other card is the factory's own.

### factory-gateway

Spans: a server span per request (`otelhttp`, `/healthz` not traced), named
`POST /v1/chat/completions` or `POST /mcp`, with `task.id` once the token is
verified. Under it stands one client span per upstream call, `model <alias>`
for an admitted model call and `tool <tool>` for a paid tool call (web_scrape,
web_search, replicate_predict, fal_run). Each carries `task.id`, `project` (the
task's repository), `kind` (`model` or `tool`), `name` (the alias or the tool),
`upstream.status`, `hold_eur`, `cost_eur` (what the booking added to the task's
spend: the reported cost, else the hold) and `over_hold` (bool).
`upstream.status` is the HTTP status for a model call and `error` when LiteLLM
did not answer; for a tool `ok`, the provider's status when it refused or
failed, or `error`. Anything but 2xx or `ok` ends the span in error. The free
tools and commissioning have no upstream span; their audit rows are logged.

Metrics:

- `gateway.calls{kind,name,status}`: one per upstream call, `status` as
  `upstream.status`.
- `gateway.call.duration{kind,name}`: span start to the booking, buckets
  0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120 and 300.
- `gateway.spend.eur{project}`: what each model and tool booking added
  to the task's `spent_eur` (the ledger's amount, `policy.Booking.Booked`).
  The hold sweep and commissioned-resource accruals book outside a call
  and are not in it.
- `gateway.refusals{reason}`: every audit row whose decision starts with
  `refused_`, the decision as `reason`.

Audit log records: every audit row the store accepted is also one log record
(`Telemetry.Audited` wraps the store). Postgres stays the record. The log
record has the body `audit <decision>`, severity INFO, and the attributes
`task.id`, `audit.decision`, `audit.kind` (`agent`, factoryd's purpose, or
`factoryd`), `audit.reason`, `audit.model_alias`, `audit.tool`,
`audit.spend_eur`, `audit.policy_version`, `audit.output_limit`,
`audit.hold_eur`, `audit.over_hold`. A nil or empty column is left out.
`spend_eur` on an audit row is the task's running total after the call (the
per-call cost is the difference to the previous row of the same task). Swept
and accrued rows carry the event's own amount. `task.id` and `audit.decision`
are the gateway's own (the verified token's task, a constant) and go out as
they are. Every other string goes through the scrubber first (the upstream-body
rule is the gateway's, the rest `internal/redact`):

- A PEM block becomes `[pem redacted]`.
- The gateway's own keys (`LITELLM_MASTER_KEY`, the tool keys,
  `FACTORYD_TOKEN`, `HETZNER_AGENT_KEY`), URL userinfo, bearer and basic
  credentials, JWTs and `sk-` keys become `[redacted]`. So does any run of 32
  or more key characters that holds a digit, a `+` or an `=` and is no commit
  id, sha256 digest or lowercase path. Postgres keeps the whole text.
- The body an upstream error carries becomes `[body dropped]`, keeping the
  gateway's own `; cost not reported, booked the hold ... EUR` after it. Such
  an error reads `upstream <status>: ...`, `provider answered <status>: ...`,
  `key generate|block: status <status>: ...` or `unreadable prediction: ...`.

No request or response body is logged. An escalation's row carries the agent's
question (its first 500 bytes) as the reason. A model call LiteLLM answered
with an error status the gateway has no own decision for is audited
`error_upstream` with the reason `upstream <status>: <words>`. The words are
the provider's error message, or the body when it is no error object (`(empty
body)` for none). They are scrubbed by the rules above and cut at 500 bytes, so
the audit table keeps no key a provider echoes.

Postgres is the authoritative audit record. The SigNoz copy is not proof:
sandbox code may send OTLP to the same collector, so an agent
can forge a record with `service.name=factory-gateway`, an `audit`
body and any `task.id`.

On SIGTERM the gateway stops accepting, lets in-flight calls finish and
book (at most 10 s), then flushes its telemetry (at most 5 s), inside the
pod's 30 s grace period.

### agent-worker

One trace per session, with the root span `session` (`task.id`, `session.id`,
`model_alias`, `outcome`). Its children are `brief` (restoring the opencode
config, the clone, the brief and the checkpoint store), `run` (the harness) and
`push` (the commit and push, when the session finished or was stopped). Under
`run` stands one span per tool call from the harness event stream, named after
the tool (`bash` for a command) and timed from the tool's own `state.time`. It
carries `task.id`, `tool.name`, `tool.status` (`ok` or `error`, and a command
is ok on exit 0), `tool.exit_code` for a command and `tool.bytes`. `tool.bytes`
is a command's output length or a file change's size after it, not bytes
written. Arguments and outputs never reach a span, and a failed phase's status
says only `<phase> failed`. The worker ends the session span and flushes all
three signals (at most 5 s) before it prints its result line, because factoryd
deletes the pod on reading it.

Metrics:

- `worker.session.duration{outcome,model_alias}`: worker start to the
  result, `outcome` `pushed`, `no_changes`, `stopped` or `failed`,
  factoryd's buckets.
- `worker.tool.calls{tool,status}`.
- `worker.session.tokens{model_alias,direction}`: the tokens each model
  step reports, `direction` `input`, `output` or `reasoning`.

`model_alias` is the part of `MODEL` after the provider
(`small`), the gateway's alias.

### The instructions of a complex tool

The first call of a complex tool in a session or a chat thread answers with the
tool's instructions and does nothing else; the next call runs. The coding
steps' complex tools are `delegate`, `escalate`, `request_info` and
`request_tool`; the project agent's are `new_card`, `edit`, `escalate` and
`ask`. Each call is recorded, so four counts can be read per step. They are the
sessions that called a complex tool, the calls that got the instructions, the
sessions that never called a complex tool again after them, and the calls a
format refusal stopped. Any later call of a complex tool counts as calling
again, a refused one included.

A coding session's calls are gateway audit rows with the session and the step.
A call answered with the instructions is `skill_handed` (`reason` names them),
and the manual's read of a topic `skill_read`. A format refusal is
`refused_arguments` or `refused_brief`. Any other decision stands for a call
that ran. In the `gateway` database:

```sql
WITH c AS (
  SELECT id, task_id, session, step, decision FROM audit
  WHERE session <> '' AND tool IN ('delegate', 'escalate', 'request_info', 'request_tool')
    AND ts > now() - interval '30 days')
SELECT step,
  count(DISTINCT session) AS sessions,
  count(*) FILTER (WHERE decision = 'skill_handed') AS handed,
  count(DISTINCT session) FILTER (WHERE decision = 'skill_handed' AND NOT EXISTS (
    SELECT 1 FROM c AS later WHERE later.task_id = c.task_id AND later.session = c.session AND later.id > c.id)) AS stalled,
  count(*) FILTER (WHERE decision IN ('refused_arguments', 'refused_brief')) AS refused
FROM c GROUP BY step ORDER BY step;
```

A chat thread is one human's conversation in one project, and its calls
are the tool calls of its rows in `chat_messages`: `handed` names the
instructions a call was answered with. A format refusal is a call whose
arguments were no JSON object, or one refused with status 400, a field
the call got wrong:

```sql
WITH c AS (
  SELECT m.repository, m.login, m.conversation, m.id, n.ord, n.call->>'handed' AS handed,
    (n.call->>'status')::int AS status, n.call->>'result' AS result
  FROM chat_messages m, jsonb_array_elements(m.tool_calls) WITH ORDINALITY AS n(call, ord)
  WHERE n.call->>'name' IN ('new_card', 'edit', 'escalate', 'ask') AND m.at > now() - interval '30 days')
SELECT 'project-agent' AS step,
  count(DISTINCT (repository, login, conversation)) AS threads,
  count(*) FILTER (WHERE handed <> '') AS handed,
  count(DISTINCT (repository, login, conversation)) FILTER (WHERE handed <> '' AND NOT EXISTS (
    SELECT 1 FROM c AS later
    WHERE (later.repository, later.login, later.conversation) = (c.repository, c.login, c.conversation)
      AND (later.id, later.ord) > (c.id, c.ord))) AS stalled,
  count(*) FILTER (WHERE status = 400 OR result LIKE 'The arguments are no JSON object%') AS refused
FROM c;
```


## factoryd's own network

factoryd holds the LiteLLM master key, the bot password, the S3 keys and the
Hetzner CI token, so its egress is default-deny (`factoryd-egress` in
`k8s/factoryd.yaml`). It admits only these:

- kube-dns for exactly the names below.
- The API server, by entity. factoryd dials the injected
  `KUBERNETES_SERVICE_HOST`, no DNS.
- The `sf-cluster` Postgres instances on 5432.
- The in-cluster Forgejo on 3000 (`FORGEJO_URL`). The public host resolves to
  the edge gateway, and links for people use `FORGEJO_PUBLIC_URL`.
- LiteLLM on 4000 and the Temporal frontend on 7233.
- The S3 endpoint on 443 (its FQDN must match `S3_ENDPOINT`).
- `api.hetzner.cloud` on 443 (build VMs).
- SigNoz's collector (`signoz-otel-collector.platform`) on 4318, and SigNoz
  itself (`signoz.platform`) on 8080 (the projects' alerts endpoint).

Every callee is named in full and the pod runs with `ndots: 1`, so the first
DNS query is the admitted one. A new callee needs a rule here first. Ingress
(`factoryd-ingress`) on 8080 admits the node (probes), Forgejo's webhooks and
the gateway's escalation hand-over. It also admits a project's CI runner pods
(namespace label `factory.ai/ci-project`) on 8080 for the alerts endpoint, and
SigNoz (`signoz-0` in `platform`) on 8080 for its webhook. The edge gateway's
Envoy (entity `ingress`) reaches the console port 8090 only.


## Operating it

- Submit a task through the authenticated intake. Port-forward to factoryd with
  an explicit PID (`kubectl -n factory port-forward deploy/factoryd <port>:8080
  &`, then `kill <pid>`). Read the bearer token from secret `factoryd-intake`
  (key `token`) into a shell variable, and never print it. Then `POST /tasks`
  with `objective`, `repository`, optional `sha` and `budget_eur`. Filing an
  issue labelled `agent` does the same through the webhook, with the policy's
  default budget.
- Follow a task: its issue's `state/*` label, factoryd's log
  (`webhook intake: issue #N …: agent task <id>`,
  `task <id>: workflow task-<id> started`,
  `task <id>: signal <name> from <user> delivered`),
  `GET /tasks/{id}/timeline`, and the session records
  `sessions/<task>/<session>.jsonl` in the sessions bucket.
- Webhook deliveries: this Forgejo has no delivery-list API. The web UI
  (repository settings, webhooks) or Forgejo's `hook_task` table shows them.
  Select id, event_type, is_succeed, delivered and the response status only:
  the request column carries the signature headers.
- PR job logs: this Forgejo has no job-log API; they are in the Forgejo
  storage bucket at
  `actions_log/<owner>/<repo>/<task id % 256, two hex digits>/<task id>.log.zst`.
- Agents cannot change workflows. The worker compares the tree entries of
  `.forgejo`, `.gitea` and `.github` between the base and the commit it is
  about to push, and refuses when any differs (a `push_failed` event in the
  session record). The commit never reaches the fork, so a follow-up push on an
  open PR cannot trigger the head's workflows either. factoryd refuses to open
  a PR for a commit whose entries differ from the base's, and closes an already
  open one. Object ids are compared, not diff path listings, so renames out of
  the directory and quoted non-ASCII names cannot slip past. The rule program
  in `.forgejo/layers` runs as no workflow, so the comparison leaves its
  directory out, as a tree by its exact name. The policy puts it in the class
  `architecture`, and the policy gate refuses its change by any card but the
  architect's.
- While a plan of the code repository is open on `main`, or has a card in the
  merge queue (in review, in gate `merge-queue` or holding a queue entry),
  factoryd keeps the Flux Kustomization `flux-system/factory` suspended, so no
  change under `k8s/` goes live. It resumes it once neither holds, and while a
  roll or a Deploy now goes out. Flux stays resumed while a roll task is open,
  so a plan card that merges while a roll is open goes live with it. Rolls
  themselves are held only while a plan is open on `main`. A plan card in the
  merge queue blocks no other work: a commit that rolls resumes Flux as its
  roll task is filed. A commit that goes live through Flux alone (it changes
  nothing outside `k8s/`, or no image) resumes Flux and waits unjudged, Flux
  held resumed, until the Kustomization's applied revision is that commit or a
  newer push commit of `main`. Then it is judged live (`factory/roll`
  `success`, `already live`), and that poll suspends again while the card is
  queued. A plan card that merges while Flux is resumed for such a commit may
  go live before that poll, as with an open roll. A plan open on `main`
  suspends Flux, and the commit is judged after the hold. Every roller poll
  sets the level, so while factoryd runs it undoes a hand suspend or resume
  within 15 seconds. Before suspending a Kustomization by hand (a shutdown's
  `flux suspend kustomization --all`, an incident), scale factoryd to 0 with
  `kubectl -n factory scale deployment factoryd --replicas=0`. Flux may apply
  factoryd's Deployment (`replicas: 1`) before the suspend lands. So check
  after it that factoryd is still at 0 (`kubectl -n factory get deployment
  factoryd` reads `0/0`). If not, scale it to 0 and suspend again. A failed
  suspend is logged and noted on the hold's ask, and the hold goes on; a failed
  resume stops the roll. If factoryd is down while a hold stands, a manifest
  fix needs `flux resume kustomization factory -n flux-system` by hand.
- The load test: `scripts/load-test.sh plan` prints the 24 cards it would file,
  twelve plan cards and twelve direct cards with their script line for the
  scripted model, and runs the preconditions. `scripts/load-test.sh` files them
  as issues of the `loadtest` project and drives the run. `FORGEJO_TOKEN`
  carries the token of a writer of `loadtest/loadtest`, a collaborator who is
  also an assignee. An issue of an outside account loses its `agent` and `plan`
  labels, and a writer's card skips the screening stage. Nothing is filed when
  `kubectl` does not reach the cluster, factoryd's `/readyz` does not answer,
  the project is not registered, a card of the repository is open, or a session
  or runner pod runs. While the factory works the cards, the driver samples
  every 10 s into `load-test-out/<time>/samples.log`: the pods not scheduled
  (`worker-s-*`, `ci-runner*`, `repro-*`), the `FailedScheduling` events, the
  queued cards with their reason and the money spent. Past 0.05 EUR it closes
  the cards and fails, because the calls then reach a real model. When the
  queue drains, or after 45 minutes, nine checks each print `PASS` or `FAIL`
  with what they saw:

  - No pod is unscheduled over a minute.
  - Every pod started.
  - Every queued card shows a reason.
  - Each card's agent time matches the script of its sessions within 30 s per
    session.
  - The platform killed no pod.
  - No flag blames an agent for a wait.
  - The queue drains in order and every card ends `done`.
  - The run spent no real money.
  - No case reaches a human.

  The last line is `load-test: PASS` or `load-test: FAIL (<letters>)`, and the
  cards still open are closed.
- Prove a gate by hand with the proof's own question. It answers `no` while the
  gate reads no namespace beyond its project's. This is the question for a
  namespace of another project: `kubectl auth can-i
  --as=system:serviceaccount:factory-agents-gate-<project>:gate list pods -n
  <namespace>`. A card of source `read-gate` names the question that answered
  `yes`. Remove the binding or the role change it names, then close the card.
  The next reconcile proves the gate again and files a new card while the
  answer is still `yes` (the read gate).


## Ship

CI pushes images by digest. A deploy is a commit that rolls the digests in
`k8s/factoryd.yaml`, `k8s/deployment.yaml` and `k8s/fake-provider.yaml`. They
pin factoryd, the gateway, `WORKER_IMAGE`, `SANDBOX_BASE_IMAGE`,
`CI_RUNNER_IMAGE`, `GATE_IMAGE` and the load test's fake provider. factoryd
opens the deploy as a task of source `roll`. Every roll sets `FACTORY_COMMIT`
to the commit it is cut at, whose build every pin it writes is. The images
carry no commit, so a commit that changes no image still builds the same digest
and rolls nothing. Every minute it reads the code repository's push runs. It
judges the green runs of `main` it has not judged, newest first until one files
or folds the roll. At its first judgement it takes the newest only. It never
takes one older than a run whose commit a roll carries, which would roll `main`
back. A push to `main` that changes files under `k8s/` alone (a roll's merge, a
hand roll) starts no `ci.yml` run. The run of the newest commit below it that
changes a file outside `k8s/` or carries a commit status of a CI stands for it.
A status that factoryd posts itself (`factory/upstream`, `factory/roll`) is none.
That commit is the one `main`'s head was tested as (`TestedCommit`). A project whose
CI runs for a `k8s/` push has its own. The `current` job of the run that stands
for the push compares the run's commit with `main`'s head outside `k8s/` only.
A run rolls in two cases. In the first its commit is the one `main`'s head was
tested as, and the roll's branch is then cut at `main`'s head. In the second
its commit holds `main`'s files, and the branch is cut at the run's commit. It
holds them when its `k8s/deployment.yaml`, `k8s/factoryd.yaml` and
`k8s/fake-provider.yaml` equal `main`'s head's, whole content. The reason is
that Forgejo refuses a roll whose branch edits a line next to one `main`
changed. Either way its pull request's checks judge code whose tests passed.
Any other run waits, and the log names the run, its commit, the file and the
commit on `main` that changed it; the next run, which descends from that
change, rolls. A run the live pins' history holds is judged first, whatever
`main`'s files are. It reads the images main CI tagged with the commit's short
sha from the registry (in-cluster Forgejo, `/v2`). It reads as user
`factory-registry-read` with its `read:package` token from secret
`forgejo-registry-read`, which cannot overwrite a tag. factoryd reads that
token once at boot, so a rotation restarts factoryd. The `forgejo-registry`
pull secret serves image pulls only. The roller compares each image with the
one `k8s/` pins by the linux/amd64 image manifest inside the index. Main CI's
indexes carry a provenance attestation with build timestamps, so a rebuild of
unchanged inputs pushes a new index digest around the same image. A pin the
registry does not hold (a seed, a digest the store collected) counts as
changed. No changed image: a `roll_requests` row `skipped`. Otherwise it files
the task: the issue `roll <sha7>: <targets>` and a row `opened`. The issue
names the new references, the commits since the last roll (merges and roll
commits left out) and the pull requests merged among them (the roll tasks' own
left out). The workflow runs no session and makes no model call. `RollCommit`
syncs the bot's fork and cuts `factory/<task>` where the newest of its runs
rolls (above). It writes one commit on it that bumps the changed digests (the
index digest main CI published) and sets `FACTORY_COMMIT` to the rolled commit.
The commit's message is the summary's first line alone, since a carried
commit's `[skip ci]` in the message would start no run on the pull request. The
pull request's body keeps the whole summary. `RollCommit` records the commit it
wrote and sets the task's base to the cut. The head then goes through the pull
request, the checks (no image build: no Dockerfile input changed), the policy
gate (`k8s/**` is high) and the card. The approver's click, `factory-merge`
merges, Flux applies, and the roll watcher records the rows. The merge runs at
once after the approval, with no wait for a gap between sessions: a session
survives factoryd's restart, since `RunSession` reattaches to its pod from the
`live_sessions` row. One open roll per repository. While it is open (and its
pull request exists), every newer run that holds `main`'s files is folded in,
whatever it builds, a docs-only merge included. Its images go live only with
the roll, so a verdict of live would end the cards of the commits the roll
carries before it merges. A hand roll or a card's edit of the roll's files that
merges while it is open moves `main`'s files past the roll's cut. The next run,
which holds them, folds in the same way. A fold records the run's build against
`main`'s pins, with a comment and a `roll_folded` signal that wakes the
approval wait (never a finding). The roll reads it again right before each
merge, on the merge rule auto too. A roll with a fold merges nothing and cuts
again. A roll ships one commit, its cut: the newest of its runs that rolls
(above). `RollCommit` closes the pull request with a note, cuts the branch
again at the cut and writes one commit of the cut's own build on a fresh pull
request, which the card names. That commit sets the cut's digest for each image
whose build differs from `main`'s pin, and `FACTORY_COMMIT` to the cut. The
fresh pull request's title and body are the cut's summary, which names the cut
and those images, and the workflow runs the stages again. The cut carries its
own commit and every older run's, its ancestors on `main`. Their requests stay
with the roll, their commits keep `factory/roll` pending, and they settle with
it, success when it merges and failure when it fails. A newer run's request,
whose commit the cut lacks, is taken back (`ForgetRollRequest`) and its commit
marked `factory/roll` pending `held:`. The roll's later runs carry its change.
A success would end their cards, since its run is newer than the carried ones.
A cut whose build is `main`'s pins in every image (a newer run reverted what
the roll would ship) has nothing to roll, and no roll changes `FACTORY_COMMIT`
alone. `RollCommit` writes nothing, closes the pull request with "nothing to
roll", and the task ends done with no rollout wait. So the requests the cut
carries settle live. Their status is `factory/roll` success "roll task done:
the change runs live", the text every roll that ends done posts. When no run of
the roll holds `main`'s files, `RollCommit` ends the roll naming the file and
the commit that changed it, marks each of its commits `factory/roll` success
`held:` and takes the requests back. So the next run that holds the files
rolls, and the end counts no failed attempt. Images that arrive after its merge
open the next roll. Every agent task's token writes the bot's fork, the roll's
branch included. So `RollCommit` refuses a branch whose head is not the commit
it wrote, for a fold and for a resumed run. The one exception is a head that is
an empty commit whose one parent is that write (the checks' re-fire, or a
human's push to fire them). A run that died between its write and its record
adopts the head only when it is exactly that write. Then its one parent is the
cut, and only the roll's files changed, each as the cut's build makes it.
Findings on a head `RollCommit` leaves as it is (red checks, a human's change
request) fail the roll: no agent answers them. A gate trip on a roll goes to a
human without the gate supervisor's model call. After the merge the roll waits
until every image it changed runs on its Deployment, then watches the 10
minutes of `rolloutSettle`. It reads the gateway's `/healthz` through its
Service and the dependency probes every 15 seconds (two failed reads in a row
count). It also watches the alerts of the factory namespace first raised in
those 10 minutes (the alert row's `raised_at`) whose rule carries neither the
label `provider: "true"` nor the label `no_change: "true"`. An alert already open before the rollout never counts,
however often it fires again. A provider's alert, such as a model provider's
failures, tells without judging the roll. factoryd sets `no_change` on each
alert of its own whose cause no release brings. There are five such causes. The
CI runner pods have no room, or a runner exists that factoryd did not register.
The store cannot copy a build input, or a project was not removed. Somebody
else made or changed an account that bears the name of a store account. A warning of
any other rule, such as
a Job that failed, counts. A firing the alert intake holds for a rollout's
window counts once the intake files it and never once it judges it the
rollout's noise. The watch waits past its 10 minutes for that judgment, until
32 minutes after the firing at the latest. These are the 30 minutes of
`RolloutCap`, the longest a window holds, and two of the intake's minute
sweeps. For a failed Job that waits for its CronJob's next run the limit is 14
minutes. A firing still held then fails the watch with words that say so. A
firing that a part's move holds ([The move of a
part](policy.md#the-move-of-a-part)) is that move's and counts here never. A
rollout the task's wall-clock cap passes unconfirmed, and a watch that finds a
failure, are reverted. The bot opens a pull request that reverts the roll's
merge (`factory/roll-revert-<sha>`). `factory-gate` approves it where `main`
asks for an approval, and `factory-merge` merges it once its checks hold, as it
merged the roll. The roll then waits for the earlier images to run again. The
roll ends failed in words that name the failure and the revert's pull request.
A revert that conflicts with `main`, is refused or does not run leaves the roll
waiting on a human's `roll_revert` case. The case names the failure and the
revert's pull request and offers two answers. Merge the revert makes and merges
the revert once more. Keep the roll closes the revert's pull request, deletes its
branch and ends the roll done, its images live by a human's choice. No rung of the ladder
answers it. A retried roll, a commit whose roll failed and whose pins `main`
already holds, is judged live only once the Deployments run those pins. A
failed roll is not retried: any new green commit on `main`, a no-op commit
included, opens the next roll, which compares with `main`'s pins and so carries
everything the failed one had. The infra repository's rolls stay human commits.
A hand roll still works and is pushed to both remotes:

    git push origin main && git push github main

While a plan of the code repository is open on `main` (from its first merged
card until its `plan_closed`, and a reverted card does not count), the roller
opens no roll. It also keeps the Flux Kustomization `flux-system/factory`
suspended, so no change under `k8s/` goes live either (Operating it). Flux is
suspended from the moment a card of the plan is in the merge queue. Flux stays
resumed while a roll task is open, so a plan card that merges while a roll is
open goes live with it. It logs `roller: plan #N is open on main: no roll until
no plan is open on main` once per commit. It posts `factory/roll` `success`
with a description starting `held:` on `main`'s newest commit it has not
judged, so a merged card still ends `done`. During a hold that status does not
block the commit: its CI runs decide, and green then means green on `main`, not
live. A commit whose roll is open or failed keeps its `pending` or `failure`.
The commit an approver released with Deploy now rolls. Once no plan is open on
`main`, the next poll rolls every commit since the last roll. A Retry the roll
answered during a hold resets the failed attempts; the fresh roll starts once
no plan is open on `main`. A red `main` pauses the queue, re-runs its failed
jobs and files its card during a hold as at any other time.

`kubectl rollout restart deployment/factoryd` restarts it twice: Flux
reverts the `restartedAt` annotation about five minutes later and rolls
it again. Both restarts are safe (Temporal retries the interrupted
activity). `kubectl -n factory delete pod -l app=factoryd` restarts it
once: the Deployment's template stays as Flux applied it, so nothing
reverts. A hand suspend of the `factory` Kustomization does not spare
the second restart: factoryd undoes it within 15 seconds (Operating it).

Order when a change spans them: the infra policy first (new keys before
the factoryd that reads them), then the gateway, then factoryd once the
gateway is Ready. factoryd's model calls go to the gateway, so a new
factoryd against an old gateway gets `refused_auth` on them (spurious
escalations and review notes, nothing merged); a new gateway serves an
old factoryd unchanged. The gateway reads the policy version at most
30 s old, so a call in the first 30 s after a new version can still be
judged under the previous one.

