# rackctl

**The day-0 installer for a [nanohype](https://github.com/nanohype) platform.**

`rackctl apply` takes an operator from zero to a running, nanohype-shaped platform —
cloud, cluster, GitOps, controllers, and (optionally) the portal — then hands off to
the portal for day-2 operations.

rackctl is an **orchestrator, not a rewrite**: it drives the existing nanohype repos
(`landing-zone` Terragrunt, `eks-gitops` ArgoCD catalog, `eks-agent-platform` operator)
and automates the manual glue documented in `landing-zone/docs/first-deploy-aws.md` —
especially the footguns that strand a human working through it by hand.

## Install

```sh
curl -fsSL rackctl.sh/install | sh
```

## Usage

```sh
rackctl plan     -c rackctl.yaml          # what a provision would do (read-only)
rackctl apply    -c rackctl.yaml          # provision for real
rackctl apply    -c rackctl.yaml --tui    # interactive progress view
rackctl check    -c rackctl.yaml          # can this install succeed, and is a running one healthy
rackctl destroy  -c rackctl.yaml --yes    # reverse-order teardown
rackctl destroy  -c rackctl.yaml --yes --force-buckets     # ...also emptying non-emptyable buckets
rackctl destroy  -c rackctl.yaml --yes --force-buckets --account-scoped  # ...and the account-scoped roots
```

See [`examples/rackctl.yaml`](examples/rackctl.yaml) for the full config surface.
`cloud.region` and `environment` are required and have no default. Every other value the
config leaves out is filled in, and `plan`, `apply` and `check` list each one under their
title with the value used; `check --output json` carries the same list as `defaulted`.

## The bootstrap pipeline (0 → running)

| # | Phase | What it does |
|---|-------|--------------|
| 0 | preflight | tools, caller identity, EC2 vCPU quota (`apply` files a short quota's increase before its preflight gate, and refuses until AWS grants it) |
| 1 | acquire | clone `landing-zone` + `eks-agent-platform`, fork `eks-gitops` into the org, then verify a live root exists in both trees for every component this config will apply, and that every key of portal's datastore declaration has a mapping |
| 2 | identity | versioned S3 tfstate backend |
| 3 | cluster | VPC → EKS control plane (strict ordering) → kubeconfig |
| 4 | substrate | `secrets` → `agent-iam` → `managed-monitoring` → `observability` → `dns` → `model-import` → `cluster-addons` — every AWS resource ArgoCD will consume, built before ArgoCD exists |
| 5 | gitops | `cluster-bootstrap`: ArgoCD + app-of-apps pointing at the org's `eks-gitops` fork, then wait for convergence |
| 6 | platform | applies the agent-platform AWS substrate, then **waits for** the catalog-delivered operator — three CRD groups Established + the operator Deployment Available. It does not install the operator; the GitOps catalog owns that. |
| 7 | fleet *(opt-in)* | Crossplane + `eks-fleet` — clusters become `Cluster` CRs |
| 8 | portal *(opt-in)* | the day-2 operator UI |
| 9 | smoke *(opt-in)* | vends the first tenant from `eks-agent-platform/charts/tenant` and waits for `status.phase: Ready` |

Phases 0–6 are the core path (AWS-only, v1).

On failure the completed phases are torn down in reverse, so a half-failed apply does not
strand a VPC and an EKS control plane. That rollback is deliberately **not** unconditional
— four cases leave the platform standing instead, because destroying it would cost more
than it saves:

- an **optional** phase (7–9) failing — the platform underneath is already provisioned and
  nothing before it depended on the optional phase
- **ArgoCD failing to install or converge** in phase 5 — the cloud is built and the cluster
  is the only surface the failure can be diagnosed on
- **the agent operator failing to converge** in phase 6 — its CRDs never establishing, the
  operator never becoming Available, or the eval-runtime republish of cluster-bootstrap
  failing. The agent-platform tree is built by then, so this is a convergence failure; a
  failure to apply that tree is a failure to provision, and still rolls back
- a **refusal issued before anything was applied** — the acquire phase stating that a
  component this config will apply has no live root in this environment, in landing-zone or
  in eks-agent-platform, or that portal's datastore declaration carries a key rackctl cannot
  map onto tenant-substrate's variable, or the fleet phase
  refusing to install a Crossplane provider whose account-id placeholder did not substitute

Each prints why it stopped and leaves `rackctl destroy` as the explicit next step. A phase
that returns `engine.NoRollbackError` is opting into this; anything else rolls back.

### Footguns rackctl exists to kill

- **Catalog account-id plumbing** — the account id must never be committed to the (public) catalog. Almost every addon binds its IAM role through EKS Pod Identity, which needs no ARN in the values at all; the one ApplicationSet that does need a role ARN reads it from an annotation `cluster-bootstrap` stamps on the ArgoCD cluster Secret (phase 5). rackctl's writeback over `eks-gitops/addons/**/values-<env>.yaml` (phase 4) substitutes the account id into any values file that carries a `000000000000` placeholder — against this catalog there are none, and the phase says so rather than reporting a silent zero.
- **Missing live roots** — landing-zone's live tree is authored per account, region and environment (`live/aws/workload-<env>/<region>/<env>/<component>`), so any component this config applies can lack a leaf for the target region and environment, `agent-iam` included, which rackctl applies **by default**. The acquire phase stats every component this config will apply and fails naming the component, the environment, the exact missing path and the knob that turns it off (phase 1) — because the same failure discovered in phase 4 costs a VPC, an EKS control plane, and the teardown of both.
- **EKS endpoint posture** — landing-zone's committed tree is private-by-default and fail-closed: a public API endpoint with no allow-list is rejected at plan time (no `0.0.0.0/0` fallback). rackctl owns the fragile per-run input. An omitted `cluster.endpointPublicAccess` is public in development, where the kubectl and helm phases run from the operator's host, and private in staging and production; production refuses only an explicit `true`, and the plan says whether the posture came from the config or the default. `cluster.endpointPublicAccess` and `cluster.endpointAllowlist` ride `TF_VAR_cluster_endpoint_public_access(_cidrs)` into the cluster component (phase 3); a public endpoint with an empty allow-list auto-scopes to the operator's detected egress IP (`<ip>/32`) on the first apply, printed before it lands. A re-apply keeps the cluster's live allow-list instead of re-detecting from whichever host runs it, which would lock out the operator who built it; an explicit allow-list always wins and is how to change it. The live list counts only while the live endpoint is public: EKS reports `0.0.0.0/0` for a cluster whose public endpoint is off, so turning public access on over a private cluster detects as a first apply does, and a live list that admits every address is never kept without an explicit allow-list. A destroy never detects: it passes the live list, or a placeholder that admits nobody when that cannot be read.
- **Network topology, create or adopt** — `cluster.network.mode` defaults to `create`: the hub mints its own VPC, subnets, endpoints, egress and ELB role tags. `adopt` joins a VPC someone else owns (a shared VPC in the account, or one shared over AWS RAM) and builds **nothing** — the VPC, subnets, CIDR and AZs are resolved from the `adopt*` fields and re-exported through the same outputs, so the cluster wires identically either way. rackctl validates the shape up front (ids well-formed, no subnet in both tiers, at least three distinct private subnets for the zone spread landing-zone asserts) and sends `nat_gateways=1` / `enable_flow_logs=false` to neutralize create-mode values the staging and production leaves pin, which landing-zone rejects under adopt. Under `create`, a plain literal-CIDR VPC with local NAT is the default; the `cluster.network` levers `ipamPoolId` / `ipamNetmaskLength` / `transitGatewayId` / `centralizedEgress` opt it into the org's IPAM / transit-gateway topology, riding `TF_VAR_ipam_pool_id` / `TF_VAR_ipam_netmask_length` / `TF_VAR_transit_gateway_id` / `TF_VAR_centralized_egress` onto the network component (phase 3), layered over the generic committed tree like the endpoint posture. rackctl mirrors landing-zone's own preconditions (an IPAM pool excludes a non-default `vpcCidr` and needs a 16–20 netmask; a transit gateway needs the IPAM CIDR; centralized egress needs the transit gateway), so a bad combination fails in `rackctl plan` in a second rather than ~20 minutes into a `tofu apply`. `rackctl plan` prints each lever it would inject before anything is applied.
- **Observability tier vs. its substrate** — `cluster-bootstrap` takes `observability_tier` and `enable_managed_monitoring` as *independent* variables with nothing relating them, and every committed leaf pins the tier to `full`. So turning monitoring "off" by setting the flag false leaves the label at `full`: a cluster advertising the full tier with no AMP behind it, whose full-tier OTel gateway sits in `CreateContainerConfigError` waiting on an `AMP_REMOTE_WRITE_URL` Secret that external-secrets cannot sync, because the Secrets Manager entry behind it is written by `managed-monitoring` and `managed-monitoring` has not run. The real invariant is cross-root and unexpressible as a Terraform validation — `tier: full` requires the `managed-monitoring` component to have *applied*, and no variable block can see whether another root ran. rackctl can, so one field (`observability.tier`, default `full`) decides all three: whether the component is applied, the label, and the Grafana flag. No rackctl config can express the broken combination.
- **Service-quota deadlock** — fresh accounts cap ~32 vCPU, below the default `quotas.vcpu` of 256, and nodes Karpenter cannot launch sit Pending while every phase reports success. The preflight gate refuses a short quota, so the increase cannot wait for phase 0: with `quotas.autoRequest` on, `rackctl apply` files it in a step of its own before the gate, or finds the one already open, once the credentials match `cloud.accountId` (a mismatch files nothing and the gate refuses it), and exits `9` refused naming the request and its case id. Re-run once AWS grants it. With `autoRequest` off, the gate prints the command to file it by hand. The gate itself only reads.
- **Chart-registry chicken-and-egg** — `oci://ghcr.io/nanohype/charts/portal` is not published on a fresh org, so the portal phase falls back to the local chart in the cloned repo (phase 8). The agent *operator* is not installed by rackctl at all: the GitOps catalog owns it, and phase 6 waits for it to arrive. Phase 6 does apply the operator's AWS **substrate**, which the catalog cannot create.
- **Placeholders that install cleanly and do nothing** — `eks-fleet` ships `config/bootstrap/providers.yaml` with a literal `<FLEET_ACCOUNT_ID>`, and its stand-up doc substitutes the real ARN by hand at apply time. Applied unrendered it installs a provider that never receives credentials **while still reporting Healthy** — an error would be kinder. `controlPlane.fleetHubRoleArn` is therefore required whenever `eksFleet` is on, validated as an IAM role ARN, and substituted into the annotation with its indentation preserved; if the annotation is missing, appears more than once, or the placeholder survives, the phase refuses rather than installing something inert. The rendered copy is written outside the eks-fleet checkout and applied by absolute path, so the checkout is never left with an untracked file. A hub role in this account is asked for with `aws iam get-role` before anything is installed, and one that does not exist stops the phase; a hub in another account cannot be read from here and is reported unverified.
- **A credential nothing asked for** — setting `org.gitops.tenantsRepo` sends `TF_VAR_tenants_repo_url`, which arms `cluster-bootstrap`'s `provider "github"`. That provider authenticates from `GITHUB_TOKEN` and nothing else, so without one the apply 401s in phase 5 with the VPC and cluster already built. The documented setup path does not supply one: `gh auth login` stores the credential in gh's keyring and exports nothing. rackctl honours an exported `GITHUB_TOKEN`, otherwise asks gh for the token it already holds, and refuses before the apply if neither exists. Preflight asks the same question before a dollar is spent.
- **Tenant vending seam** — a `Platform` never gets a `Ready` *condition*. The operator reports readiness as `status.phase: Ready` (the CRD's printcolumn reads `.status.phase`; the only conditions it writes are `Suspended` / `ModelAccessScoped` / `NamespaceReady` / `VClusterReady`), so `kubectl wait --for=condition=Ready platform/<name>` blocks for its whole timeout against a tenant that is already up. And `charts/tenant` plants its CRs in `controlPlaneNamespace` (default `eks-agent-platform`), not in the Helm release namespace, so a namespace-blind wait looks in the wrong place. Phase 9 pins both: it drives the chart on its own value paths (`platform.name` / `platform.tenant` / `platform.persona`), passes the same namespace as `--namespace` *and* `--set controlPlaneNamespace=` so release and objects can never diverge, and waits on `--for=jsonpath={.status.phase}=Ready -n eks-agent-platform`. It proves the vending + identity path only — phase 9 sets none of the chart's `datastores`, `identity.capabilities` or `identity.directSecretReads` values, so the datastore, capability and secret-read grants a Platform declares through `spec.datastores`, `spec.identity.capabilities` and `spec.identity.directSecretReads` are not exercised.
- **Per-component TF_VAR scoping** — rackctl owns the fragile per-run inputs and layers them onto a committed tree that stays generic, and an ambient `TF_VAR_*` **overrides** whatever a terragrunt leaf pinned for that environment. So a variable set on the shared runner is not an input to one component, it is an input to every component applied after it: a runner-wide `TF_VAR_cluster_name` carrying the base name the `cluster` component takes would reach every later landing-zone component this config applies that declares `cluster_name` (`secrets`, `agent-iam`, `managed-monitoring`, `observability`, `druid`, `tenant-substrate`, `cluster-addons` and `cluster-bootstrap`), whose own envcommon hands it the *resolved* cluster name, and the leaked base name would win silently. Each variable is therefore scoped to the single invocation that declares it (`componentEnv`), restored afterwards, and shared by the apply and destroy paths so the two cannot drift. A variable is scoped or it is a global — there is no third thing, and `cmd/tgenv.go` holds the genuine globals.
- **Teardown safety, in both directions** — a failed `rackctl apply` destroys the completed phases in reverse (`terragrunt destroy` per component), so no stranded VPC/EKS. The harder half is knowing when *not* to: a rollback that runs when it should not is the more expensive bug. rackctl refuses to sweep a platform this run did not create, refuses to destroy an `eks-fleet` hub while it still has spokes (that orphans real clusters in other accounts), and treats an optional phase's failure or a phase-5 or phase-6 convergence failure as "leave it standing" rather than "demolish it".
- **A destroy decided by the config alone** — nothing records what an apply built, and the component set is a function of the config, so a destroy that consulted only the config would walk past the state of `druid`, `dns`, the portal, model-import, the agent platform or its cost tier once it is turned off after an apply, and print `platform destroyed` over resources still billing. So `rackctl destroy` reads the state of every component the config does not apply, straight from the state buckets and under `--dry-run` too, and tears down each one that still holds resources, naming it; a dns component taken down that way uses the zone its state records. A component whose state cannot be read is named and exits `7`. The account-scoped roots (`bedrock-account`, `cost-pipeline`) stay behind `--account-scoped`, and a destroy that leaves them holding state names them and exits `7` rather than `0`.
- **`--force-buckets` is two acts, and sometimes zero** — `force_destroy` has no effect until an apply has landed it in state, so injecting it only on the destroy path fails on `BucketNotEmpty`. The flag is applied first, then the teardown runs. druid is covered: the permitting apply clears its tenant Aurora's `deletion_protection` in the same act that lands `force_destroy`, so act 2 reaches the per-tenant deepstorage buckets and the DB cluster together. Without the flag that destroy deletes the deepstorage buckets (no versioning, no expiry, only copy) and *then* fails on `DeleteDBCluster` — segments gone, Aurora standing, sweep halted with the cluster, VPC and NAT gateways still billing. A rollback outside development lands the same permit on the components that run created, and only those, saying so before it acts, so the data it deletes is data that run created. Created means the component's state was empty before the run first applied it: an apply over state an earlier platform left behind adopts its buckets and Aurora, and a rollback leaves them. Anything else it names, with `rackctl destroy --force-buckets` as the remedy.

## Documentation

- [`AGENTS.md`](AGENTS.md) — the agent-facing contract: how to drive rackctl, its exit-code
  and JSON-report contracts, and how to add a phase, a config field or a gate
- [`docs/runbook.md`](docs/runbook.md) — what to do when an install, check or teardown goes
  wrong: whether the rollback ran, the failures that recur, and what rackctl deliberately
  leaves behind
- [`docs/exit-codes.md`](docs/exit-codes.md) — the eleven exit statuses and the
  `check --output json` shape
- [`.env.example`](.env.example) — every environment variable rackctl reads
- [`examples/rackctl.yaml`](examples/rackctl.yaml) — the full config surface, annotated

## Development

```sh
make build     # -> ./rackctl (version stamped from git)
make test      # go test -race ./...
make cover     # the coverage floors, enforced
make gates     # every gate proves it can still reject, then runs
make vet fmt
```

Layout:

```
cmd/            root · plan · apply · check · destroy · version
internal/
  config/       rackctl.yaml schema + load/default/validate
  exec/         dry-run-aware tool runner (tofu/terragrunt/kubectl/helm/aws/gh)
  engine/       phase interface + pipeline + teardown + events
  phases/       the 10 bootstrap phases (footgun guards encoded)
  preflight/    "would this install succeed?" checks; gates `rackctl apply`, surfaced by `check`
  doctor/       day-2 health checks (tools, cluster, ArgoCD, wedged finalizers)
  reap/         sweeps what Terraform does not own (operator IAM roles, PVCs, nodes, volumes)
  gitops/       catalog account-id writeback
  tf/           terragrunt output parsing
  tui/          bubbletea progress view
  ui/           shared lipgloss styling
```

## Status & scope

- v1: **AWS only** (no `aks-gitops` catalog exists yet).
- CRD group: **`*.nanohype.dev`** (canonical).
- The CLI, config schema, phase engine, all commands, and the TUI are wired.
  `rackctl plan` is read-only and `rackctl apply` executes against your account; on
  failure, completed phases tear down in reverse **unless the phase opted out** (see
  above). Live end-to-end provisioning is validated by running it — the engine ordering,
  both rollback and no-rollback paths, the live-root guard, per-component TF_VAR scoping,
  the tenant-vending argv, the apply/destroy component sets, output parsing, and config
  validation are covered by tests.
  Destructive-path fixes are mutation-tested: the bug is reintroduced and the guarding
  test must go red, because a test that cannot fail guards nothing.

## Author

Built by Brandon Stokes ([@stxkxs](https://github.com/stxkxs)) in 2026 as the installer for the
[nanohype](https://github.com/nanohype) platform, released under Apache-2.0 with the rest of it.
Contact: [stxkxs.dev](https://stxkxs.dev).

## License

[Apache 2.0](LICENSE)
