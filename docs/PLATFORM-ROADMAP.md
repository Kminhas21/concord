# Platform flagship — roadmap & playbook

The "local → platform" flagship turns concord from a local coordination daemon
into a multi-tenant Kubernetes platform, built in seven pieces. This doc is the
living map of **what's done, what's next, and the repeatable workflow** to take
each remaining piece from idea to merged code. The architecture itself lives in
[`docs/specs/platform.md`](specs/platform.md) and the one-page mental model in
[`docs/specs/platform-architecture-overview.md`](specs/platform-architecture-overview.md);
this doc is the process + status layer over them.

## The repeatable workflow (per piece)

Each piece is one turn of the same crank. Do them in order; don't skip the gate.

1. **Grill** — `/mattpocock-skills:grilling`. Map the design tree; settle every decision in rounds before writing anything. Facts are the agent's job (sub-agents/tools), decisions are yours.
2. **Spec** — `/to-spec`. Synthesize the grilled decisions into `docs/specs/<piece>.md` (problem, solution, a long user-story list, implementation + testing decisions, out-of-scope, the **test seam**). No interview — it just writes what grilling settled.
3. **Tickets** — `/mattpocock-skills:to-tickets`. Break the spec into tracer-bullet vertical slices with blocking edges, grouped into PR-sized checkpoints. Ticket files land in `.scratch/<piece>/issues/` (gitignored, local).
4. **Implement, ticket by ticket** — `/mattpocock-skills:implement` + `/tdd`. For each ticket: write the failing test/gate first, implement minimally, make the **verification gate** pass, update `DECISIONS.md` (and `CONTEXT.md`/ADRs when the model or a hard decision changes), then **spin a subagent for `/superpowers:requesting-code-review`**, apply verified findings (process them with `/superpowers:receiving-code-review` — verify before implementing, push back when wrong), and **checkpoint** with the user before moving on.
5. **PR per checkpoint** — push, open the PR, let the 4 required CI checks (gate ×2, lint, race) go green, merge, sync main. Then the next piece.

**Grounded testing is the through-line:** run the real control plane cheaply, mock nothing you can boot. Each piece adds a `make` acceptance gate analogous to `make obs-smoke` / `make chart-test`.

## Status

**Stopped on 2026-12-24.** Pieces 1 to 4 shipped. Pieces 5 to 7 are not planned; the
[README](../README.md) says why. Their scope notes below are kept for reference.

| # | Piece | Status | Spec | Acceptance gate |
|---|-------|--------|------|-----------------|
| 1 | **Observability** — OTel metrics + Grafana; NATS JetStream + event-web live SSE feed | ✅ **done** (PRs #5, #6) | [observability.md](specs/observability.md) | `make obs-smoke` |
| 2 | **Containerize + Helm** — canonical image → GHCR; chart for one concord+data unit | ✅ **done** (PRs #14, #15) | [containerize-helm.md](specs/containerize-helm.md) | `make chart-test` (kind) |
| 3 | **Team-mode app changes** — team-token auth, HTTP health/readiness, Dragonfly NetworkPolicy (tenancy = one unit per team) | ✅ **done** (PRs #16, #17) | [team-mode.md](specs/team-mode.md) | Go seam tests + extended `make chart-test` (kind: auth rejects bad token, readiness tracks Dragonfly) |
| 4 | **The operator** — `TeamCoordinator` CRD + controller-runtime, on minikube/kind | ✅ **done** (PRs #18, #19) | [operator.md](specs/operator.md) | envtest + chart-parity test + `make operator-test` (kind) |
| 5 | **IaC + EKS** — Terraform stands up AWS (EKS/VPC/EC2/IRSA/ECR/Route53/ACM) | ⏹️ not planned | _to spec_ | `terraform test` + LocalStack; real EKS on demand |
| 6 | **GitOps** — Argo CD app-of-apps, teams-as-code | ⏹️ not planned | _to spec_ | argocd CLI + kind |
| 7 | **Resilience** — k6 load + Toxiproxy fault injection | ⏹️ not planned | _to spec_ | k6 thresholds + Grafana |

## Remaining pieces — scope seeds (for the next grilling)

Each is a starting frontier, not a finished design — grill it properly when you get there. Pieces #1 to #4 have shipped; their specs are linked in the table above.

### #5 — IaC + EKS
- **Terraform** provisions EKS + VPC + EC2 node group + IAM/IRSA + ECR + Route53/ACM and bootstraps Argo CD; fully `terraform destroy`-able.
- Grounded gate: `terraform validate` + `terraform test` (`.tftest.hcl`) + `tflint`/`checkov`; **LocalStack** for VPC/IAM/ECR locally; a real short-lived EKS only when validating the whole thing (cost-gated).
- Add the AWS + Terraform MCP servers here (see below).

### #6 — GitOps
- **Argo CD** app-of-apps; `TeamCoordinator` CRs live in git so provisioning a team is a reviewable PR.
- Grounded gate: argocd CLI + kind (the cluster converges to git); Playwright for the Argo UI.

### #7 — Resilience
- **k6** load-tests the team service to measured thresholds; **Toxiproxy** injects latency/faults on the concord↔Dragonfly link to prove graceful degradation (fail-open) and measure its cost, observed on the piece-#1 Grafana dashboard.

## Grounded-testing tools (add just-in-time, per piece)

Already set up: **Go + testcontainers** (real Dragonfly/NATS), **Docker + docker-compose**, **kind + helm + kubeconform + helm-unittest + kubectl** (piece #2), **`setup-envtest`** (piece #4: a real apiserver + etcd), **context7 MCP** (up-to-date library docs — controller-runtime, client-go, Terraform provider, Argo CD, NATS), **Playwright MCP** (UIs). Add when the piece needs it, not upfront:

- **Any cluster piece:** optionally a **Kubernetes MCP** to read cluster state structurally.
- **#5:** `terraform` + `tflint`/`checkov`/`trivy`, **LocalStack** (+ its MCP), the **HashiCorp Terraform MCP** (schema/registry grounding) and **AWS MCP servers** (`aws-api`, `aws-documentation`, `eks`, `cost-analysis` — the cost one avoids surprise EKS bills).
- **#6:** `argocd` CLI, `helm/kind-action` for opt-in CI.
- **#7:** `k6`, `toxiproxy`.

MCPs add context cost — add each only when its piece needs it, and prefer the CLIs (envtest, kind, terraform, k6) as the real grounding; `claude mcp add <name>` is the user's to run.

## Where things live

- **Specs:** `docs/specs/<piece>.md` (source of truth per piece).
- **Tickets:** `.scratch/<piece>/issues/NN-*.md` (local, gitignored; TDD slices + verification gates).
- **Decisions:** `DECISIONS.md` (dated, append-only); **ADRs:** `docs/adr/NNNN-*.md` (hard, surprising, real-trade-off decisions — next number: 0013).
- **Glossary:** `CONTEXT.md` (use the exact vocabulary; update it when the domain model changes).
- **Acceptance gates:** `make` targets + `scripts/` (obs-smoke, chart-test, operator-test, …); CI in `.github/workflows/`.

## Non-negotiables carried through every piece

Solo/local mode stays a single local binary (loopback). The two-layer separation (ADR-0001), content-hash correctness with no reaper (ADR-0002), Dragonfly-as-shape-not-scale (ADR-0004), and strictly-best-effort observability (ADR-0009) are unchanged — the platform scales the *blast radius* of the same guarantee, it never alters the logic. Hosted mode's topology reversal of ADR-0007 is recorded in ADR-0010; any further reversal gets its own ADR.
