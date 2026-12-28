# concord on Kubernetes

Run concord as a shared service for a team instead of on one machine. For a single
developer, the [quickstart](../README.md#quickstart) is all you need.

- **[Helm chart](#helm-chart-one-team):** installs one unit, which is concord and its own
  Dragonfly.
- **[Operator](#operator-many-teams):** creates and looks after one unit per team from a
  short `TeamCoordinator` resource.

Run all commands from the repository root. The images are first published with v0.2.0; until
that release exists, build and load them as shown under
[Operator](#operator-many-teams).

## Connecting developers

A unit is reachable only from inside the cluster. From your own machine, forward its port
and keep this running (`helm install` prints the exact service name; for the operator it is
the first part of `.status.endpoint`):

```bash
kubectl port-forward svc/<service-name> 8080:8080
```

Then set two variables in the terminal that runs Claude Code, and
[connect the hooks](../README.md#4-connect-claude-code):

```bash
export CONCORD_ADDR=127.0.0.1:8080
export CONCORD_TOKEN=<the team token>
```

## Helm chart: one team

concord also ships as a container image and a Helm chart, so one coordination
unit (a stateless concord Deployment + its own Dragonfly data store) runs on any
Kubernetes cluster. This is the building block the hosted/team-mode operator
templates per team; solo/local mode is unchanged (ADR-0010).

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

### Build and test the chart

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

## Operator: many teams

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
