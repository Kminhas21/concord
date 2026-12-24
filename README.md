# concord

A standalone Go service, backed by Dragonfly, that coordinates concurrent coding
agents through two independent layers:

- **The version check** — mandatory, blocking. Stops stale edits. It is the
  correctness layer.
- **The intent registry** — advisory, never blocks. Reduces duplicated work by
  reporting who is already working where.

It runs alongside a self-hosted Hindsight instance without being coupled to it.

## Status: working, no further development planned

Claude Code now does most of what the version check was built for. Since 2.1.208
its own Edit tool
[handles files that changed after the last read](https://code.claude.com/docs/en/tools-reference#edit-tool-behavior).
Checked on 2.1.358 with no concord hooks, two runs per case:

| Another writer changed the file, then the agent... | Claude Code alone | With concord |
|---|---|---|
| edits the same lines | refused, must re-read | same |
| overwrites the whole file | refused, must re-read | same |
| edits different lines | applied; the other change is kept and the agent is told about it | blocked until it re-reads |

So concord's version check adds one stricter rule: re-read before *any* edit to a
changed file. Neither compares more than one file, so a change that breaks code
elsewhere is caught by the merged result's compiler and tests, not here. The
intent registry has no direct equivalent in Claude Code, which offers
[worktrees, agent teams and messaging](https://code.claude.com/docs/en/agents)
instead.

For parallel agents, start with a worktree per agent. Use concord if agents must
share one checkout and you want the stricter rule. Platform pieces 5 to 7 are
[not planned](docs/PLATFORM-ROADMAP.md).

## The guarantee

> **No edit-tool call proceeds when the target file's current content hash
> differs from the hash the acting holder recorded at its last read of it.**
> Out-of-band writes — shell commands and the human's editor — are reconciled
> best-effort so a subsequent edit-tool call sees the true current hash; a write
> that no concord hook ever observes is outside the guarantee.

The version check requires no cooperation from other writers. Your own editor
calls no hook, but it changes the file's hash — so an agent editing against your
uncommitted change is still caught. It holds no leases, TTLs, or fencing tokens,
and needs no liveness detection or reaper.

**Availability (honest scope): the version check fails *open*.** When the daemon
is unreachable or does not answer within two seconds, its store fails, or the
hook cannot hash the target file, the `PreToolUse` hook exits 0 and the edit
proceeds — concord never bricks editing when its own machinery is down. In team
mode a rejected team token also fails open. Each time, the session shows a
warning that the edit was `UNPROTECTED` (ADR-0011). So "mandatory" means
*enforced whenever the daemon is reachable and the client is authorized*, not
*enforced unconditionally*. Keep the daemon running for the guarantee to hold; a crashed daemon degrades to no protection, not to a
block.

## A note on Dragonfly

Dragonfly is chosen for **access shape, not scale**. The state is ephemeral,
written at a high rate, and needs atomic set appends plus fast expiry — a
Redis-compatible in-memory store fits it well. (Path tokens are matched in the
daemon, not in the store.) The live keyspace is tiny
(~12KB at the observed peak of 6 concurrent subagents; ~120KB with 10× headroom;
see [docs/budgets.md](docs/budgets.md)). Nothing here needs Dragonfly's scale;
the choice is about fit.

## How it works

concord runs as one long-lived local daemon. Claude Code invokes the thin
`concord-hook` client at hook points, and the client calls the daemon over RPC:

| Hook | Tool | What it does |
|---|---|---|
| `PreToolUse` | Edit/Write/MultiEdit/NotebookEdit | `CheckEdit` — blocks a stale edit (exit 2) |
| `PreToolUse` | Bash/PowerShell | no RPC; snapshots HEAD and the dirty files' hashes, so the sweep can tell what the command wrote |
| `PreToolUse` | Agent/Task | no RPC; keeps the delegation prompt for `SubagentStart`, whose own input has none |
| `PostToolUse` | Read | `RecordRead` — records the read-hash (plus `AppendActual` with `CONCORD_RECORD_READS`) |
| `PostToolUse` | edit tools | `RecordRead` (advance own hash) + `AppendActual` |
| `PostToolUse`, `PostToolUseFailure` | Bash/PowerShell | `git status` sweep → `ReconcileFileChange` + `AppendActual` for files the command created, changed or deleted; the read-hash advances only if the actor was current on the file just before (ADR-0008) |
| `SubagentStart` | — | `RegisterPredicted` — the predicted footprint, from the kept delegation prompt |

The intent **read** path is not a hook: the orchestrator calls `QueryIntent`
before delegating and folds the answer into the delegation prompt (see
[docs/hooks/orchestrator-query.md](docs/hooks/orchestrator-query.md) and ADR-0005).

## Quickstart

Prerequisites: Go 1.26+, a running Docker daemon (tests boot a real ephemeral
Dragonfly), and a Dragonfly instance for the daemon itself.

```sh
# One-time: install the protobuf/Connect codegen tools.
make setup

# Generate code and run the green gate (build, vet, tests).
make gate

# Run a Dragonfly for the daemon.
docker run -d -p 6379:6379 docker.dragonflydb.io/dragonflydb/dragonfly:latest

# Build and run the daemon.
go build -o bin/concord ./cmd/concord
go build -o bin/concord-hook ./cmd/concord-hook
CONCORD_DRAGONFLY_ADDR=127.0.0.1:6379 ./bin/concord
```

Then wire the hooks: put `concord-hook` on your `PATH` and merge
[docs/hooks/settings.sample.json](docs/hooks/settings.sample.json) into your
Claude Code settings. The daemon stops cleanly on Ctrl+C / SIGTERM.

### Upgrading from v0.1.0

- **Copy the hook settings again** from
  [docs/hooks/settings.sample.json](docs/hooks/settings.sample.json). It has new
  entries (`PreToolUse` on `Agent`, `PostToolUseFailure`) and a timeout on every
  hook. Without them, predicted footprints are not registered and the writes of a
  failed shell command are not reconciled.
- **Update `concord` and `concord-hook` together.** If either one is old, a shell
  command can still advance a read-hash past a change the actor never read
  (ADR-0008).

### Releases

Pushing a version tag publishes cross-compiled binaries (linux/macOS/windows,
amd64/arm64) to GitHub Releases via GoReleaser, and the multi-arch `concord` and
`concord-operator` images to GHCR via buildx. Nothing is published unless all of
CI passes on the tagged commit and the tag is `v` + the `appVersion` of both
charts. To cut one: `git tag v0.2.0 && git push origin v0.2.0`.

### Configuration

| Env var | Read by | Default | Meaning |
|---|---|---|---|
| `CONCORD_ADDR` | daemon, hook | `127.0.0.1:8973` | Daemon: listen address. Hook: daemon address, as `host:port` or a full URL. The default is loopback, for solo/local mode; hosted mode binds a network address (`:8080` in the charts, ADR-0010). Set `CONCORD_TOKEN` before you listen beyond loopback. |
| `CONCORD_TOKEN` | daemon, hook | unset | Team token (ADR-0011). Daemon: every RPC must carry it. Hook: sent with every RPC. Empty means no authentication. |
| `CONCORD_DRAGONFLY_ADDR` | daemon | `127.0.0.1:6379` | Dragonfly address. |
| `CONCORD_INTENT_TTL` | daemon | `600s` | Silence window before an untouched intent record expires. |
| `CONCORD_METRICS_ADDR` | daemon | unset | Address to serve the Prometheus `/metrics` endpoint on (e.g. `:9464`). Empty disables telemetry entirely; coordination is unchanged. |
| `CONCORD_NATS_URL` | daemon, event-web | unset | NATS JetStream URL for domain events. Daemon: empty disables emission; coordination is unchanged. `event-web`: required. |
| `CONCORD_EVENTWEB_ADDR` | event-web | `:8081` | Listen address of the event feed. |
| `CONCORD_EVENTWEB_BUFFER` | event-web | `200` | How many recent events the feed keeps for a newly opened page. |
| `CONCORD_RECORD_READS` | hook | unset | Set to `1`, `true`, `yes` or `on` to also record *read* footprint — the opt-in for exploration dedup. Off by default. |

`concord-operator` takes command-line flags instead (`concord-operator --help`).

## Observability

concord instruments the daemon with OpenTelemetry and ships a local stack —
Prometheus + a provisioned Grafana dashboard — so you can *see* coordination
happen. Everything is wired from files in `deploy/observability/`
(dashboards-, datasource-, and scrape-config-as-code); no manual clicking.

```bash
# Bring the whole stack up (builds the image; starts Dragonfly, NATS,
# Prometheus, Grafana, and event-web).
make obs-up
#   Grafana:    http://localhost:3000  (admin / admin) — "concord — coordination overview"
#   Event feed: http://localhost:8081  — live, filterable table of coordination events
#   Prometheus: http://localhost:9090
#   concord:    RPC :8080, /metrics :9464
make obs-down            # tear it down (removes volumes)
```

Two complementary views. The **Grafana dashboard** shows aggregate trends: the
block rate (allowed vs blocked edits), overlaps and divergences per minute, RPC
latency p50/p99 per method, and a live-intents gauge. The **event feed**
(`event-web`) is the play-by-play — every coordination decision as it happens,
streamed over Server-Sent Events into a color-coded table you can filter by
actor, event type, or path. Domain events flow from the daemon to NATS JetStream
(durable, so the feed survives an `event-web` restart) and out to the browser,
which resumes after the last event it saw when it reconnects;
emission is best-effort and never slows or blocks a coordination decision.

`make obs-smoke` is the infra verification gate: it boots the stack, drives
traffic, asserts metrics flow end-to-end (daemon → Prometheus → Grafana), and
tears everything down. It needs the Docker daemon and is intentionally **not**
on the CI matrix (compose is too heavy for per-push).

## Kubernetes (Helm chart)

concord also ships as a container image and a Helm chart, so one coordination
unit (a stateless concord Deployment + its own Dragonfly data store) runs on any
Kubernetes cluster. This is the building block the hosted/team-mode operator
templates per team; solo/local mode is unchanged (ADR-0010).

```bash
# Prereqs: helm + kubeconform for chart-lint; docker + kind + kubectl + go for
# chart-test (go is used only to locate the kind binary on PATH).

make image         # build the canonical image (ghcr.io/kminhas21/concord:dev)
make chart-lint    # fast, no cluster: helm lint + kubeconform (schema) + helm unittest
make chart-test    # end-to-end on a real kind cluster (see below)
```

`make chart-lint` validates the chart without a cluster: `helm lint`,
`kubeconform` (every rendered manifest against the real Kubernetes API schema),
and `helm-unittest` (template-logic tests). It runs in CI. The one-time
helm-unittest plugin install:

```bash
helm plugin install https://github.com/helm-unittest/helm-unittest --version v1.2.0 --verify=false
```
(`--verify=false` is only needed on Helm 4.)

`make chart-test` is the end-to-end acceptance gate (the kind analog of
`obs-smoke`): it boots a `kind` cluster, `kind load`s the locally-built concord
image (no concord registry needed; the cluster pulls the upstream Dragonfly
image), `helm install`s the chart, waits for the concord + Dragonfly rollout, and
asserts a missing/wrong team token is **rejected** (`unauthenticated`), drives a
real stale `CheckEdit` that **blocks** (and a matching one that **allows**)
through the RPC seam against the in-cluster unit with the right token, checks
the concord pod goes NotReady when Dragonfly is scaled to 0 and Ready again at
1 — then tears the cluster down. Local/opt-in, not on the CI matrix.

### Team mode: auth, probes, NetworkPolicy

- **Auth** — set `concord.auth.existingSecret` to a Secret holding the team
  token (key `concord.auth.secretKey`, default `token`); it is injected as
  `CONCORD_TOKEN` and the RPC then requires `Authorization: Bearer <token>`.
  Empty (the default) leaves the RPC unauthenticated and `helm install` prints a
  warning. Clients (`concord-hook`) send the same token from their own
  `CONCORD_TOKEN` env, and `CONCORD_ADDR` may be a full URL; a rejected token
  fails open with a loud `UNPROTECTED` warning (ADR-0011).
  ```bash
  kubectl create secret generic team-token --from-literal=token="$(openssl rand -hex 16)"
  helm install team deploy/helm/concord --set concord.auth.existingSecret=team-token
  ```
- **Probes** — concord uses HTTP probes on the `rpc` port: `/healthz`
  (liveness, process up) and `/readyz` (readiness, Dragonfly reachable).
- **NetworkPolicy** — `networkPolicy.enabled` (default `true`) admits Dragonfly
  ingress only from this release's concord pods. It needs a CNI that enforces
  NetworkPolicy; where unenforced it is harmless.
- **Persistence** — Dragonfly is ephemeral by default. With
  `dragonfly.persistence.enabled`, Kubernetes keeps the PersistentVolumeClaim
  after `helm uninstall`; delete it yourself.

## Kubernetes (operator)

Instead of `helm install` per team, apply a `TeamCoordinator` and the operator
builds that team's coordination unit, keeps it as declared, and reports its status.

The operator installs from its own chart, `deploy/helm/concord-operator` (CRD, ClusterRole + binding, ServiceAccount, leader-election Role, Deployment). The image `ghcr.io/kminhas21/concord-operator` is the `operator` target of the same Dockerfile. v0.2.0 is the first release that publishes images; until it is tagged, or to try local changes, build and load both images and point the chart at the concord one:

```bash
docker build -f deploy/docker/Dockerfile -t ghcr.io/kminhas21/concord:dev .
docker build -f deploy/docker/Dockerfile --target operator -t ghcr.io/kminhas21/concord-operator:dev .
kind load docker-image ghcr.io/kminhas21/concord:dev ghcr.io/kminhas21/concord-operator:dev
helm install concord-operator deploy/helm/concord-operator -n concord-system --create-namespace \
  --set image.tag=dev --set concordImage=ghcr.io/kminhas21/concord:dev
```

`make operator-test` runs exactly this on a throwaway kind cluster and asserts the CR becomes `Ready`, auth and the version check work, and deleting the CR removes the unit. The manager metrics endpoint (`metricsPort`, default 8082) is plain HTTP with no authn; keep it cluster-internal. Helm installs `crds/` on first install but never upgrades them; to upgrade the CRD run `kubectl apply --server-side -f deploy/helm/concord-operator/crds/`. Without a cluster-side install you can still `go run ./cmd/concord-operator --concord-image <image>` against a cluster that has the CRD.

```bash
kubectl apply -f - <<'EOF'
apiVersion: concord.kminhas21.github.io/v1alpha1
kind: TeamCoordinator
metadata: {name: acme}
spec: {repo: github.com/acme/monorepo, replicas: 2}
EOF
kubectl get tc                                   # Ready, endpoint (Progressing is in .status.conditions)
kubectl get tc acme -o jsonpath='{.status.endpoint}'   # -> CONCORD_ADDR (http://<endpoint>)
kubectl get secret acme-token -o jsonpath='{.data.token}' | base64 -d   # -> CONCORD_TOKEN
```

The token Secret `<cr>-token` is generated once; set `spec.auth.secretRef` to
use your own. The operator rechecks a `secretRef` Secret every minute, so rotating it, or creating a missing one, takes effect within about a minute. A `TeamCoordinator` name must start with a letter, contain only lowercase letters, digits and `-`, and be at most 42 characters. Deleting `<cr>-token` regenerates it and rolls the pods automatically. Deleting the CR removes the unit's objects through owner-reference
garbage collection, but not two things:

- **The PersistentVolumeClaim**, if `spec.dataStore.persistence` is on. Kubernetes keeps `data-<cr>-dragonfly-0` by default. Delete it yourself; a new `TeamCoordinator` with the same name would reuse it, at its old size.
- **A Secret you supplied** through `spec.auth.secretRef`.

## Scope

concord owns only in-flight coordination state. Out of scope by design: leases,
TTL-based locking, fencing, deadlock detection; durable memory and cross-session
retrieval (Hindsight's job); multi-node or cross-machine coordination in solo/local mode (one
daemon per machine; hosted mode is one networked coordination unit per team,
ADR-0010, and coordination *across* units stays out of scope); and blocking on intent overlap in any form.

## Project docs

- [SPEC.md](SPEC.md) — the full specification.
- [CONTEXT.md](CONTEXT.md) — the domain glossary.
- [docs/adr/](docs/adr/) — architecture decision records.
- [DECISIONS.md](DECISIONS.md) — the running implementation-decision log.
- [docs/budgets.md](docs/budgets.md) — measured performance budgets.
- [TICKETS.md](TICKETS.md) — the implementation tickets.
