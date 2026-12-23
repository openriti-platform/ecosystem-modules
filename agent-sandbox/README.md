# Agent Sandbox Module for OpenRiti

This module installs the [kubernetes-sigs/agent-sandbox](https://github.com/kubernetes-sigs/agent-sandbox) controller on the data plane, enabling kernel-level isolation for AI agent workloads deployed through OpenRiti.

> **Important:** The sandbox controller must run on every cluster where agent
> workloads are scheduled. See [What lands where](#what-lands-where) for how the
> chart's control-plane and data-plane resources are split.

## What it does

- Installs the upstream `kubernetes-sigs/agent-sandbox` controller and CRDs on the target cluster via a Helm pre-install hook
- Grants the data plane `cluster-agent` service account permissions to manage `SandboxTemplate`, `SandboxClaim`, `SandboxWarmPool`, and `Sandbox` resources
- Registers the `ai-agent` ClusterComponentType (`proxy/ai-agent`) that renders sandbox resources via the standard OpenRiti pipeline; this module provides the upstream controller that fulfills them on the data plane
- Bundles agent-specific ClusterComponentTypes with custom portal scaffolder templates (see below)

## Bundled agent component types

In addition to the generic `ai-agent` type, this module ships agent-specific
`ClusterComponentType`s that reference a fixed, pre-built agent image and a
tailored Backstage scaffolder template. Each such CCT carries a
`scaffolder.openriti.dev/backstage-template-url` annotation; when the portal
detects it, it fetches that custom template (which omits the irrelevant Build &
Deploy steps) instead of auto-generating one.

The `ClusterComponentType` ships in the Helm chart (`helm/templates/`) and is
applied to the cluster on install. The scaffolder template lives under
`agent-sandbox/templates/<name>.yaml` (outside the chart) and is served raw over
HTTP via the annotation URL.

| Component type | Template | Notes |
|---|---|---|
| `ai-agent-openclaw` | `templates/create-ai-agent-openclaw.yaml` | Multi-provider OpenClaw agent on a fixed image, always kata-isolated. Prompts for an LLM provider + model, injects the provider's API key env var, requires a gateway token (`OPENCLAW_GATEWAY_TOKEN`) to gate access to the Control UI, and mounts `openclaw.json` (via `OPENCLAW_CONFIG_PATH`) to set the default model — usable without `openclaw setup`. |
| `ai-agent-claude` | `templates/create-ai-agent-claude.yaml` | Claude Code CLI on the fixed [`docker/sandbox-templates:claude-code`](https://docs.docker.com/ai/sandboxes/agents/claude-code/) image, always kata-isolated. Prompts for an Anthropic model + API key; injects `ANTHROPIC_MODEL` and `ANTHROPIC_API_KEY`. |
| `ai-agent-codex` | `templates/create-ai-agent-codex.yaml` | OpenAI Codex CLI on the fixed [`docker/sandbox-templates:codex`](https://docs.docker.com/ai/sandboxes/agents/codex/) image, always kata-isolated. Prompts for an OpenAI model + API key; injects `OPENAI_MODEL` and `OPENAI_API_KEY`. |
| `ai-agent-gemini` | `templates/create-ai-agent-gemini.yaml` | Gemini CLI on the fixed [`docker/sandbox-templates:gemini`](https://docs.docker.com/ai/sandboxes/agents/gemini/) image, always kata-isolated. Prompts for a Google model + API key; injects `GEMINI_MODEL` and `GEMINI_API_KEY`. |
| `ai-agent-opencode` | `templates/create-ai-agent-opencode.yaml` | Multi-provider OpenCode CLI on the fixed [`docker/sandbox-templates:opencode`](https://docs.docker.com/ai/sandboxes/agents/opencode/) image, always kata-isolated. Prompts for an LLM provider (Anthropic/OpenAI/OpenRouter) + model, injects the provider's API key env var, and mounts `opencode.json` (via `OPENCODE_CONFIG`) to set the default model. |
| `ai-agent-cursor` | `templates/create-ai-agent-cursor.yaml` | Cursor CLI on the fixed [`docker/sandbox-templates:cursor-agent`](https://docs.docker.com/ai/sandboxes/agents/cursor/) image, always kata-isolated. Prompts for a Cursor API key; injects `CURSOR_API_KEY`. The model is selected at runtime (`cursor-agent --model`), so there's no model parameter. |
| `ai-agent-copilot` | `templates/create-ai-agent-copilot.yaml` | GitHub Copilot CLI on the fixed [`docker/sandbox-templates:copilot`](https://docs.docker.com/ai/sandboxes/agents/copilot/) image, always kata-isolated. Prompts for a model + a GitHub token (a user-owned fine-grained PAT with the "Copilot Requests" permission; requires an active Copilot subscription); injects `COPILOT_MODEL` and `COPILOT_GITHUB_TOKEN`. |

## Upstream CRDs installed

| CRD | API Group | Description |
|---|---|---|
| `Sandbox` | `agents.x-k8s.io` | Stateful pod with stable identity |
| `SandboxTemplate` | `extensions.agents.x-k8s.io` | Pod spec + isolation config |
| `SandboxClaim` | `extensions.agents.x-k8s.io` | Claims a sandbox from a warm pool |
| `SandboxWarmPool` | `extensions.agents.x-k8s.io` | Pre-warmed sandbox pool |

## Prerequisites

- OpenRiti installed and running
- `kubectl` configured to point at the target cluster
- `helm` v3.16+

### Node requirements

Sandboxes are scheduled onto nodes by isolation tier. **The cluster must be
prepared before agents will run** — the chart installs the controller, but it does
not install container runtimes, register `RuntimeClass`es, or label nodes. Pods
requesting a tier with no matching node stay `Pending`.

| Isolation tier | Requires `RuntimeClass` | Requires node label |
|---|---|---|
| `runc` (default) | — | — |
| `gvisor` | `gvisor` | `gvisor-enabled=true` |
| `kata` | `kata-qemu` | `kata-enabled=true` |

The bundled agent component types (`ai-agent-openclaw`, `ai-agent-claude`,
`ai-agent-codex`, `ai-agent-gemini`, `ai-agent-opencode`, `ai-agent-cursor`,
`ai-agent-copilot`) are **always** kata-isolated and expose no
`isolationTier` parameter, so they require `kata-qemu` and `kata-enabled=true`
nodes. They also tolerate the taint `sandbox=true:NoSchedule`, so you may
optionally taint sandbox nodes to keep other workloads off them.

Label a prepared node with:

```bash
kubectl label node <node> kata-enabled=true
# optional: reserve the node for sandboxes
kubectl taint node <node> sandbox=true:NoSchedule
```

Installing the runtimes themselves (gVisor/`runsc`, Kata Containers) and their
`RuntimeClass` objects is out of scope for this module; follow the
[gVisor](https://gvisor.dev/docs/user_guide/quick_start/kubernetes/) or
[Kata](https://github.com/kata-containers/kata-containers/blob/main/docs/install/README.md)
install guides for your distribution.

## Installation

```bash
helm upgrade --install agent-sandbox \
  oci://cr.openriti.dev/openriti-platform/helm-charts/agent-sandbox \
  --version 0.0.0-latest-dev \
  --namespace openriti-control-plane \
  --wait --timeout 10m
```

### What lands where

The chart targets a **single cluster** and installs three distinct groups of resources on it:

| Resource | Scope | Lands in |
|---|---|---|
| Upstream controller + CRDs | Cluster + namespaced | `agent-sandbox-system` (created by the pre-install Job) |
| `ClusterComponentType`s (`ai-agent`, …) | Cluster-scoped | The cluster's OpenRiti **control plane** API |
| `openriti-agent-sandbox-access` RBAC | Cluster-scoped | Bound to the **data plane** SA `cluster-agent-dataplane` |

Everything except the pre-install Job and its ServiceAccount is cluster-scoped.
The Job runs in the release namespace (the `--namespace` you pass), which must
already exist on the target cluster.

### Multi-cluster installs

The command above assumes the default **single-cluster** OpenRiti install, where
both planes coexist and every resource lands correctly.

On a **split control-plane/data-plane** topology the chart's resources belong to
two different clusters: `ClusterComponentType`s are control-plane resources (as in
the `ai-wso2-agent-manager` module, whose component types install against the
control plane context), while the upstream sandbox controller must run wherever
agent pods are scheduled, alongside the RBAC that grants the data plane
cluster-agent access. Install the chart once per cluster, using the toggles to
select each half:

```bash
# Control plane — register the component types only
helm upgrade --install agent-sandbox \
  oci://cr.openriti.dev/openriti-platform/helm-charts/agent-sandbox \
  --version 0.0.0-latest-dev \
  --kube-context <control-plane-ctx> \
  --namespace openriti-control-plane \
  --set upstream.install=false \
  --set rbac.create=false

# Each data plane — install the sandbox controller and RBAC
helm upgrade --install agent-sandbox \
  oci://cr.openriti.dev/openriti-platform/helm-charts/agent-sandbox \
  --version 0.0.0-latest-dev \
  --kube-context <data-plane-ctx> \
  --namespace openriti-data-plane \
  --set componentTypes.enabled=false \
  --wait --timeout 10m
```

Repeat the data plane install for every cluster where agent workloads run.

## Verify

```bash
# Upstream controller running
kubectl get pods -n agent-sandbox-system

# CRDs registered
kubectl get crd | grep agents.x-k8s.io

# Component types registered with OpenRiti
kubectl get clustercomponenttype | grep ai-agent

# RBAC applied
kubectl get clusterrole openriti-agent-sandbox-access
```

If the pre-install Job failed, inspect it with (the Job runs in the release
namespace — use the `--namespace` you installed with):

```bash
kubectl logs -n openriti-control-plane job/agent-sandbox-upstream-install
```

## Release resource tree

You need OpenRiti v1.3 or later. The release resource tree stops at the `SandboxClaim` and `SandboxWarmPool` that the component types render. The upstream controller creates the `Sandbox` and Pod beneath them. Add these rules so the tree can reach them. If you already have an `openritiApi.config.resourceTree.rules` list, append the rules to it.

```yaml
openritiApi:
  config:
    resourceTree:
      rules:
        - root: {group: extensions.agents.x-k8s.io, version: v1beta1, kind: SandboxClaim, resource: sandboxclaims}
          children:
            - kind: {group: agents.x-k8s.io, version: v1beta1, kind: Sandbox, resource: sandboxes}
              children:
                - kind: {version: v1, kind: Pod, resource: pods}
        - root: {group: extensions.agents.x-k8s.io, version: v1beta1, kind: SandboxWarmPool, resource: sandboxwarmpools}
          children:
            - kind: {group: agents.x-k8s.io, version: v1beta1, kind: Sandbox, resource: sandboxes}
              children:
                - kind: {version: v1, kind: Pod, resource: pods}
```

The tree shows a `Sandbox` and its Pod under the `SandboxClaim`, and one pair per unclaimed replica under the `SandboxWarmPool`. Every component type renders a warm pool, because a claim finds its template through one. The bundled agent types keep it at zero replicas, and the generic `ai-agent` type sizes it with `warmPoolSize`. When a claim adopts a sandbox from the pool, the sandbox moves under the claim.

No extra RBAC is needed. The module's `openriti-agent-sandbox-access` ClusterRole already grants the data-plane cluster-agent `get` and `list` on `sandboxclaims`, `sandboxwarmpools` and `sandboxes`, and the data plane chart covers Pods.

See [Release Resource Tree Rules](https://openriti.dev/docs/next/platform-engineer-guide/resource-tree-rules) for how to apply the rules and troubleshoot the tree.

## Configuration

| Value | Default | Description |
|---|---|---|
| `dataPlaneNamespace` | `openriti-data-plane` | Data plane namespace (for RBAC binding) |
| `dataPlaneServiceAccount` | `cluster-agent-dataplane` | Data plane SA for RBAC |
| `componentTypes.enabled` | `true` | Register the `ClusterComponentType`s (control plane). Set to `false` on data-plane-only installs |
| `rbac.create` | `true` | Create the `openriti-agent-sandbox-access` RBAC (data plane). Set to `false` on control-plane-only installs |
| `upstream.install` | `true` | Install upstream controller via pre-install Job |
| `upstream.version` | `v1.0.14` | Upstream release version |
| `upstream.manifestURL` | `""` | Override core manifest URL (auto-built from version if empty) |
| `upstream.extensionsManifestURL` | `""` | Override extensions manifest URL (auto-built from version if empty) |

## Upgrading from upstream v0.4.x

Earlier versions of this module installed upstream `v0.4.6`. Upstream removed the `v1alpha1` API in `v1.0.0`, so a cluster on `v0.4.x` can't move straight to `v1.0.14`. It has to pass through `v0.5.6` first, and some of the migration steps can't run from Helm.

`v0.5.6` serves both `v1alpha1` and `v1beta1`, so do everything that changes your components while it's running. Each OpenChoreo release keeps a frozen copy of the component type it was built from, so existing deployments keep rendering `v1alpha1` resources until they're deployed again. `v1.0.14` rejects those resources.

Every `helm upgrade` below keeps your existing values (for example `--reuse-values`) and adds `--set upstream.version=<version>`. If you set `upstream.manifestURL` or `upstream.extensionsManifestURL`, point them at the target version's files too, or clear them. Otherwise the installer applies the old files again.

1. **Back up** your sandbox resources, as the [v0.5.6 migration guide](https://github.com/kubernetes-sigs/agent-sandbox/blob/v0.5.6/docs/api-migration-guide.md#before-you-start-back-up-your-data) describes.

2. **Move every data plane to `v0.5.6`.** Follow the guide's "Flow A". Run its `bootstrap` phase **before** upgrading, while `v1alpha1` is still served.

   **Pause creation of new `v1alpha1` claims before bootstrapping.** Before running the bootstrap phase, pause new agent-component deployments and any automation or other process that can create `v1alpha1` `SandboxClaim` resources on the affected data-plane cluster. Keep this pause in place through Step 4, until the new component types are installed and all existing agent components have been redeployed in every environment. This prevents claims created after the bootstrap scan from referencing shadow pools that the scan did not create. On a split topology, maintain the pause while each data plane is migrated and until the control-plane release has been upgraded and the affected components have been redeployed.

   On a split topology, complete this sequence independently on **every data-plane cluster** before upgrading the control-plane release. For each data-plane-only Helm release, set `componentTypes.enabled=false` and keep `rbac.create=true`.

   First, select the data-plane cluster:

   ```bash
   kubectl config use-context <data-plane-ctx>
   ```

   From the root of the upstream Agent Sandbox v0.5.6 repository checkout, run:

   ```bash
   bash dev/tools/migrate.sh --phase=bootstrap
   ```

   Inspect the bootstrap output for `OPERATOR ACTION REQUIRED` entries. These identify claims referencing specific pools that do not exist. Create the missing pools or repoint the affected claims to existing pools. Verify that every listed action has been resolved before upgrading to `v1.0.14`; the conversion webhook does not create these missing pools automatically.

   Next, upgrade this chart with `upstream.version=v0.5.6`, preserving your existing Helm values. This takes the place of the guide's `kubectl apply` step.

   **Wait for the controller and conversion webhook to become ready before running the migration phase:**

   ```bash
   kubectl rollout status deploy/agent-sandbox-controller \
     -n agent-sandbox-system --timeout=5m

   deadline=$((SECONDS + 120))
   while true; do
     webhook_endpoints=$(kubectl get endpoints agent-sandbox-webhook-service \
       -n agent-sandbox-system \
       -o jsonpath='{.subsets[*].addresses[*].ip}') || exit 1

     if [ -n "$webhook_endpoints" ]; then
       break
     fi

     if (( SECONDS >= deadline )); then
       echo "Timed out waiting for ready webhook endpoints." >&2
       exit 1
     fi

     echo "Waiting for ready conversion-webhook endpoints..."
     sleep 2
   done
   ```

   After both checks succeed, return to the upstream Agent Sandbox v0.5.6 repository checkout and run:

   ```bash
   bash dev/tools/migrate.sh --phase=migrate
   ```

   Complete the bootstrap, upgrade, readiness checks and migration on **every data-plane cluster** before proceeding to step 3.

3. **Install the new component types.** On a single cluster, the upgrade in step 2 already did this. On a [split topology](#multi-cluster-installs), upgrade the control-plane release now with `componentTypes.enabled=true`, `upstream.install=false` and `rbac.create=false`.

4. **Deploy every agent component again, in every environment.** A component with `autoDeploy` gets a new release in its first environment on its own. Deploy the others, and promote each release to the rest of its environments. On a split topology, keep every data plane on `v0.5.6` until all its agent components have been redeployed with the new component types.

5. **Check that no claim still uses a bootstrap pool.** Run this against every data plane. The claim listing must succeed, and the check must find no pool names beginning with `shadow-pool-`, before proceeding:

   ```bash
   pool_names=$(kubectl --context <data-plane-ctx> get sandboxclaims -A \
     -o jsonpath='{range .items[*]}{.spec.warmPoolRef.name}{"\n"}{end}') || {
     echo "Failed to list SandboxClaims; refusing to proceed." >&2
     exit 1
   }

   if printf '%s\n' "$pool_names" | grep '^shadow-pool-'; then
     echo "Claims still reference a bootstrap shadow pool; refusing to proceed." >&2
     exit 1
   fi
   ```

6. **Move every data plane to `v1.0.14`.** Follow the [v1.0.14 migration guide](https://github.com/kubernetes-sigs/agent-sandbox/blob/v1.0.14/docs/api-migration-guide.md). On each data plane, while `v0.5.6` is still running, rewrite the `v1alpha1` owner references, check that every installed CRD's `storedVersions` is only `v1beta1`, and replace the CRDs with `kubectl replace`. Then upgrade this chart with `upstream.version=v1.0.14`.

   Restart kube-controller-manager after the owner-reference rewrite so its garbage-collector graph is rebuilt.

   The v1.0.14 migration guide identifies four legacy **namespaced** webhook resources that may remain after the upgrade. Clean them up with:

   ```bash
   kubectl delete -n agent-sandbox-system \
     svc/agent-sandbox-webhook-service \
     secret/agent-sandbox-webhook-certs \
     role/agent-sandbox-controller \
     rolebinding/agent-sandbox-controller \
     --ignore-not-found
   ```

   **Important:** Do not delete the cluster-scoped `ClusterRole/agent-sandbox-controller` or `ClusterRoleBinding/agent-sandbox-controller`. They are still required by the running controller.

7. **Delete the bootstrap pools.** Only after step 5 confirms that no claim references a `shadow-pool-*` warm pool on any data plane may those pools be deleted.

Update the [release resource tree rules](#release-resource-tree) to `v1beta1` as well.

## Uninstall

```bash
helm uninstall agent-sandbox -n openriti-control-plane
```

This removes only the resources Helm tracks: the `ClusterComponentType`s and the
`openriti-agent-sandbox-access` RBAC. On a split topology there are two releases
— also uninstall the data plane one (`helm uninstall agent-sandbox -n
openriti-data-plane --kube-context <data-plane-ctx>`) on each data plane cluster.

> **Important:** The upstream controller is applied by a pre-install Job using
> `kubectl apply --server-side`, so **Helm does not track any of it**. The
> controller, its namespace, and the CRDs all survive `helm uninstall` and must be
> removed manually.

Delete any remaining `Sandbox`/`SandboxClaim` resources first, then:

```bash
# Upstream controller, its Deployments, Service, SA and namespace
kubectl delete namespace agent-sandbox-system

# Cluster-scoped RBAC created by the upstream manifests
kubectl delete clusterrole agent-sandbox-controller agent-sandbox-controller-extensions
kubectl delete clusterrolebinding agent-sandbox-controller agent-sandbox-controller-extensions

# CRDs (deleting these deletes all remaining sandbox resources)
kubectl delete crd sandboxes.agents.x-k8s.io
kubectl delete crd sandboxclaims.extensions.agents.x-k8s.io
kubectl delete crd sandboxtemplates.extensions.agents.x-k8s.io
kubectl delete crd sandboxwarmpools.extensions.agents.x-k8s.io
```

## Compatibility

> **Note:** The Helm chart version specified in the installation command above is for the latest module version compatible with the development version of OpenRiti. Refer to the compatibility table below to determine the appropriate module version for your OpenRiti installation.

| Module Version | OpenRiti Version |
| -------------- | ------------------ |
| v0.1.x         | v1.x.x             |
