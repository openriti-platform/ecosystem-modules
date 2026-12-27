# AI Gateway — Roar AI Cloud Module for OpenRiti

This module routes component LLM traffic through the [Roar AI Cloud gateway](https://roar-ai.com/gateway), a managed inference provider that serves many models behind one OpenAI-compatible API. The models available to you depend on your account; list them with [`GET /v1/models`](#listing-models).

It ships a single ClusterTrait, `roar-ai-gateway`. Nothing is installed in the cluster: Roar is a hosted service, and the trait wires the gateway endpoint and a per-environment API key into components that run as a Kubernetes `Deployment`. Other workload types are not supported (see [Notes and Limitations](#notes-and-limitations)).

## Use Cases

- **One endpoint, many models**: Apps use the standard OpenAI SDK against `OPENAI_BASE_URL`; switch models without code changes. Apps on the Anthropic SDK can call Claude models through `ANTHROPIC_BASE_URL`
- **Per-environment spend control**: Each environment resolves its own Roar key automatically, so development and production have separate spend caps, enforced by Roar (`402 budget_exceeded`). Developers do not configure keys
- **Per-environment models**: Run an inexpensive model in development and a stronger one in production through ReleaseBinding overrides
- **Data guardrails**: Roar's account-level guardrails can redact, block or route sensitive content to a private model. They are off by default; ask Roar to turn them on for your account
- **API key management**: Keys stored in OpenBao (or any External Secrets backend), injected via External Secrets Operator

## Architecture

```mermaid
flowchart LR
    subgraph DP["Data Plane"]
        OB[("OpenBao<br/>roar/#lt;env#gt;")] -- "ESO sync" --> ES["ExternalSecret"]
        ES --> SEC["Secret<br/>#lt;name#gt;-#lt;instance#gt;-roar"]
        SEC -- "secretKeyRef" --> POD["Component Pod<br/>OPENAI_BASE_URL / OPENAI_API_KEY<br/>ANTHROPIC_BASE_URL / ANTHROPIC_API_KEY<br/>LLM_MODEL"]
    end
    subgraph ROAR["Roar AI Cloud"]
        CHK["Key scope, spend cap,<br/>rate limits, guardrails (opt-in)"] --> INF["Roar model inference<br/>(same-model failover)"]
    end
    POD -- "HTTPS (egress)" --> CHK
```

The trait only acts at deploy time. At runtime the pod calls Roar directly over HTTPS; OpenRiti's ingress gateway is not in the LLM request path.

## Installation

### Step 1: Create Roar API Keys

The platform engineer sets up one Roar key per OpenRiti Environment. Every component that uses the trait in that environment shares the key, and its spend cap, unless the component overrides it (see [Per-Environment Overrides](#per-environment-overrides)).

List the environments that need a key:

```bash
kubectl get environments -A
```

In the [Roar console](https://cloud.roar-ai.com/console/signup), go to **API keys › New key** and create one key for each environment. Give each key the `inference` scope only and a blocking spend cap that fits the environment (for example, a small cap for `development` and a larger one for `production`). Keys are shown once.

- **Who can set spend caps**: Only an owner or admin of the Roar organization can set a per-key spend cap.
- **Country-pinned accounts**: If your Roar account is pinned to a country, use that country's regional address. See [Regional Endpoints](#regional-endpoints).

### Step 2: Store the Keys in the Secret Store

The trait reads the key from `roar/<environment>`, where `<environment>` is the Environment name exactly as listed above. Store each key at that path, in a property named `api-key`:

```bash
kubectl exec -it -n openbao openbao-0 -- \
  bao kv put secret/roar/development api-key='roar_live_...'
kubectl exec -it -n openbao openbao-0 -- \
  bao kv put secret/roar/staging api-key='roar_live_...'
kubectl exec -it -n openbao openbao-0 -- \
  bao kv put secret/roar/production api-key='roar_live_...'
```

- **Secret store**: The key is read through the `ClusterSecretStore` of the data plane that hosts the environment (OpenBao by default; any External Secrets backend works). If environments run on different data planes, store each key in that data plane's backend.
- **Property name**: The property defaults to `api-key`. To use another name, change the `apiKeyProperty` default in the ClusterTrait.
- **Missing key**: If no key exists at `roar/<environment>`, the ExternalSecret fails to sync and the component's pod cannot start, because `OPENAI_API_KEY` references a Secret that does not exist. Run `kubectl get externalsecret -A | grep roar` to find failed syncs.
- **New environments**: When you add an Environment, store a key at `roar/<new-environment>` before you promote components that use the trait into it.
- **Rotating a key**: See [Rotating a Key](#rotating-a-key). Do not revoke the old key first.

### Step 3: Apply the ClusterTrait

```bash
kubectl apply -f https://raw.githubusercontent.com/openriti-platform/ecosystem-modules/main/ai-gateway-roar/roar-ai-gateway-trait.yaml
```

### Step 4: Allow the Trait on a ComponentType

The ComponentType must render a `Deployment`. For the default `service` type:

```bash
kubectl patch clustercomponenttype service --type=json \
  -p='[{"op":"add","path":"/spec/allowedTraits/-","value":{"kind":"ClusterTrait","name":"roar-ai-gateway"}}]'
```

`deployment/service` is how a Component refers to this type (`<workloadType>/<name>`). The resource itself is named `service`. Repeat the command for other Deployment-based types, such as `web-application` or `worker`.

## Samples

### Support-Triage Agent

A FastAPI agent ([`samples/support-agent/app`](samples/support-agent/app)) that triages support tickets with an LLM tool call. The app only uses the OpenAI SDK. It lets the model choose the tool call (`tool_choice: auto`), because some models, including Claude Sonnet, refuse a forced one, and it returns gateway errors to the caller as described in [Handling Gateway Errors](#handling-gateway-errors).

| File | Purpose |
|---|---|
| [`component.yaml`](samples/support-agent/component.yaml) | Component with the `roar-ai-gateway` trait, and its Workload |
| [`releasebinding.yaml`](samples/support-agent/releasebinding.yaml) | Development and production bindings, with a production model override. Production deploys only after you promote a release |

```bash
# 1. Build and push the agent image, then set it in component.yaml
docker build -t <your-registry>/support-agent:0.1.0 samples/support-agent/app
docker push <your-registry>/support-agent:0.1.0

# 2. Store the keys (Step 2) and apply the samples
kubectl apply -f samples/support-agent/component.yaml
kubectl apply -f samples/support-agent/releasebinding.yaml

# 3. Check the key was synced and injected
kubectl get externalsecret -A | grep roar

# 4. Wait for the deployment, then get the public URL
kubectl get releasebinding support-agent-development -n default \
  -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.message}{"\n"}{end}'
kubectl get releasebinding support-agent-development -n default \
  -o jsonpath='{.status.endpoints[?(@.name=="http")].externalURLs}'

# 5. Test the agent. Build <endpoint-url> from the scheme, host, port and path above, e.g.
#    http://development-default.openritiapis.localhost:19080/support-agent-http
curl -s -X POST <endpoint-url>/triage -H 'content-type: application/json' \
  -d '{"text":"Our production API has been returning 503s for 20 minutes and customers cannot log in."}'

# Sample response:
# {"decision":{"team":"platform","priority":"p1","summary":"Production API outage causing login failures"},"model":"deepseek-v4.1-flash"}
```

Check the ReleaseBinding, not the Component, to see whether the sample is running: a Component reports `Ready` once it is valid, even if nothing is deployed.

> [!WARNING]
> The sample's `/triage` endpoint is public and has no authentication, so anyone with the URL can use up the environment's Roar spend cap. Use a key with a small spend cap and remove the sample after testing. Add authentication before you use it for anything else.

#### Promote to production

`autoDeploy` only deploys to the first environment of the pipeline. To run the sample in production with its `claude-sonnet-5-5` override, promote the release that runs in development. Use the portal's **Deploy** tab to promote through each environment in the pipeline. To try production directly, set the release on its binding, which skips `staging`:

```bash
RELEASE=$(kubectl get releasebinding support-agent-development -n default -o jsonpath='{.spec.releaseName}')
kubectl patch releasebinding support-agent-production -n default --type=merge \
  -p "{\"spec\":{\"releaseName\":\"$RELEASE\"}}"
```

Each request appears in the Roar console under **Usage**, attributed to the key of the environment that made it.

## Usage

### Attaching the Trait

```yaml
spec:
  traits:
    - kind: ClusterTrait
      name: roar-ai-gateway
      instanceName: llm
      parameters:
        model: deepseek-v4.1-flash
```

### Listing Models

The catalogue depends on your account and key. List the model IDs a key can use. If your account is pinned to a country, set `BASE_URL` to its [regional address](#regional-endpoints):

```bash
BASE_URL=https://api.roar-ai.com/v1
curl -s "$BASE_URL/models" -H 'Authorization: Bearer roar_live_...' | jq -r '.data[].id'
```

### Regional Endpoints

A Roar account that is pinned to a country must use that country's regional address. Requests to any other address fail with `403 wrong_region`.

| Country | `baseUrl` |
|---|---|
| Sri Lanka | `https://api.lk.roar-ai.com/v1` |
| India | `https://api.in.roar-ai.com/v1` |
| Singapore | `https://api.sg.roar-ai.com/v1` |

Set it per component:

```yaml
      parameters:
        model: deepseek-v4.1-flash
        baseUrl: https://api.lk.roar-ai.com/v1
```

If every component uses the same regional address, change the `baseUrl` default in the ClusterTrait instead.

### Using the Anthropic SDK

The trait also sets `ANTHROPIC_BASE_URL` and `ANTHROPIC_API_KEY`, so apps on the Anthropic SDK reach Roar's `/v1/messages` endpoint without code changes. The endpoint serves Claude models only, so set `model` to a Claude model ID. The SDK does not read `LLM_MODEL`; pass it as the request's model.

These variables take precedence over values of the same name that the component loads from its own configuration. Do not attach the trait to a component that must call Anthropic directly.

### Handling Gateway Errors

Roar refuses requests with these errors. Handle them in your app, so that users do not see a generic `500`:

| Status | Code | Meaning | What to do |
|---|---|---|---|
| 402 | `budget_exceeded` | A spend cap is used up | Raise the cap, or wait for the next period |
| 402 | `insufficient_credits` | The Roar account is out of credit | Add credit in the Roar console |
| 403 | `wrong_region` | The account is pinned to a country and the request used another address | Set the [regional `baseUrl`](#regional-endpoints) |
| 429 | `rate_limit_exceeded` | Too many requests | Retry after the time in the `retry-after` header |

The [sample app](samples/support-agent/app/main.py) passes 402 and 429 to its caller with the error code, returns `502` for other gateway errors, and logs the details with the Roar request ID.

### Rotating a Key

Env vars are read at pod start, so running pods keep the old key until they restart. Revoke the old key last:

1. Create the new key in the Roar console, with the same scope and spend cap.
2. Store it at the same path:

   ```bash
   kubectl exec -it -n openbao openbao-0 -- \
     bao kv put secret/roar/production api-key='roar_live_<new>'
   ```

3. Sync the Secret in the data plane. Otherwise it refreshes within `refreshInterval` (1h), and pods restarted before then get the old key again:

   ```bash
   kubectl get externalsecret -A | grep roar
   kubectl annotate externalsecret <name> -n <namespace> force-sync=$(date +%s) --overwrite
   ```

4. Restart the pods of every component that uses the key, and wait for them to be ready:

   ```bash
   kubectl rollout restart deployment/<name> -n <namespace>
   kubectl rollout status deployment/<name> -n <namespace>
   ```

5. Check in the Roar console that requests use the new key, then revoke the old one.

### Per-Environment Overrides

No environment config is required. By default, a component uses its environment's key at `roar/<environment>`. To override the key or model for one component in one environment, set it in that environment's ReleaseBinding. An override applies only to that component and environment; other environments keep the default.

```yaml
spec:
  environment: production
  traitEnvironmentConfigs:
    llm:                                     # trait instanceName
      remoteKey: roar/production/billing     # optional: key path for this component in production
      model: claude-sonnet-5-5               # optional: model for this component in production
```

For example, to give the `billing` component its own production key and spend cap, create the key in Roar and store it at the override path before you deploy:

```bash
kubectl exec -it -n openbao openbao-0 -- \
  bao kv put secret/roar/production/billing api-key='roar_live_...'
```

In the portal, set these under the component's **Deploy** tab › environment gear icon › **Traits**.

## Trait Parameters Reference

### Parameters (Component)

| Parameter | Type | Default | Description |
|---|---|---|---|
| `model` | string | `llama-3.3-70b` | Model ID routed through Roar |
| `baseUrl` | string | `https://api.roar-ai.com/v1` | Roar gateway base URL, ending in `/v1`. Country-pinned accounts must use a [regional address](#regional-endpoints) |
| `apiKeyProperty` | string | `api-key` | Property in the remote secret holding the key |

### Environment Configs (ReleaseBinding)

| Field | Type | Required | Description |
|---|---|---|---|
| `remoteKey` | string | no | Secret store path of this environment's Roar key. Defaults to `roar/<environment>` |
| `model` | string | no | Overrides `model` for this environment |

## Resources Created by the Trait

| Resource | Name | Purpose |
|---|---|---|
| `ExternalSecret` | `<name>-<instanceName>-roar` | Syncs the environment's Roar key into a Kubernetes Secret of the same name |

## Injected Environment Variables

| Variable | Value |
|---|---|
| `OPENAI_BASE_URL` | `baseUrl` (default `https://api.roar-ai.com/v1`) |
| `OPENAI_API_KEY` | From the synced Secret |
| `ANTHROPIC_BASE_URL` | `baseUrl` without the `/v1` suffix (default `https://api.roar-ai.com`), because the Anthropic SDK adds `/v1/messages` itself |
| `ANTHROPIC_API_KEY` | From the synced Secret (the same Roar key) |
| `LLM_MODEL` | Environment `model` override, else the component `model` |

## Notes and Limitations

- **Deployments only**: The trait patches the first container of a `Deployment`. On ComponentTypes that render another workload, such as the CronJob-based `scheduled-task`, it injects no environment variables and reports no error, so do not allow it on those types.
- **Key rotation**: Env vars are read at pod start. After rotating a key, the Secret refreshes within `refreshInterval` (1h), but running pods keep the old key until restarted. Follow [Rotating a Key](#rotating-a-key), or use a tool such as Stakater Reloader to restart them automatically. Either way, revoke the old key only after the pods have restarted.
- **Egress policies**: Pods must reach `api.roar-ai.com:443`, or the regional address if you use one. With default-deny network policies, allow this egress (FQDN rules need a CNI such as Cilium).
- **Tracing**: Roar returns an `x-roar-request-id` header on every response; log it to correlate OpenRiti traces with Roar's request logs.
