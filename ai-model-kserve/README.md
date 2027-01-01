# Self-hosted AI models with KServe for OpenRiti

Runs language models inside your own cluster. Developers pick a model from a list you approve, and
their app gets a URL, a key and a model name for an OpenAI-compatible API.
[KServe](https://kserve.github.io/website/) manages the model, [vLLM](https://docs.vllm.ai/) runs it
and [agentgateway](https://agentgateway.dev/) checks the key.

If prompts may go to an outside provider, use
[`ai-gateway-agentgateway`](../ai-gateway-agentgateway) instead. It needs no GPUs.

```mermaid
flowchart LR
  subgraph cp["Control plane"]
    res["Resource and ResourceReleaseBinding"]
  end
  subgraph dp["Data plane"]
    app["Your application"]
    gw["agentgateway"]
    vllm["vLLM pods"]
    isvc["InferenceService"]
  end
  hf[("Hugging Face")]

  res -->|OpenRiti creates| isvc
  isvc -->|KServe runs| vllm
  app -->|URL and key| gw
  gw --> vllm
  hf -->|model files| vllm
```

Each model has its own key in each environment. The key is made on the data plane, and both the gateway
and vLLM check it.

## Install

You need:

- NVIDIA GPUs that Kubernetes can see, for example through the
  [GPU Operator](https://docs.nvidia.com/datacenter/cloud-native/gpu-operator/latest/getting-started.html).
  Very small models also run on CPU, for development.
- A network plugin that enforces NetworkPolicy. Without one, any pod can use the models without a key.

Steps 1 to 4 run on the **data plane** cluster, and step 5 on the **control plane**.

### 1. KServe

```bash
helm upgrade --install kserve-crd oci://ghcr.io/kserve/charts/kserve-crd \
  --namespace kserve --create-namespace \
  --version v0.21.0 --wait

helm upgrade --install kserve oci://ghcr.io/kserve/charts/kserve-resources \
  --namespace kserve \
  --version v0.21.0 \
  --values kserve-values.yaml --wait
```

If KServe is already installed, copy `domainTemplate` from [`kserve-values.yaml`](kserve-values.yaml).
Without it, KServe refuses models with OpenRiti's long names.

### 2. agentgateway

Skip the two `helm` commands if you already use the `ai-gateway-agentgateway` module.

```bash
helm upgrade --install agentgateway-crds oci://cr.agentgateway.dev/charts/agentgateway-crds \
  --namespace openriti-data-plane \
  --version v1.1.0 --wait

helm upgrade --install agentgateway oci://cr.agentgateway.dev/charts/agentgateway \
  --namespace openriti-data-plane \
  --version v1.1.0 --wait

kubectl apply -f gateway.yaml
```

### 3. vLLM runtime

```bash
kubectl apply -f serving-runtime.yaml
```

### 4. Agent permissions

```bash
kubectl apply -f cluster-agent-kserve-rbac.yaml
```

### 5. ResourceType

[Choose the models](#choose-the-models) first, then:

```bash
kubectl apply -f resource-type.yaml
```

## Choose the models

Edit the `enum` under `parameters.model` in [`resource-type.yaml`](resource-type.yaml):

```yaml
enum:
  - hf://Qwen/Qwen2.5-0.5B-Instruct:7ae557604adf67be50417f59c2c2f167def9a775
```

Always include the commit after the second colon. Without it, a restarted pod can come back with a
different version of the model.

vLLM must [support the model](https://docs.vllm.ai/en/latest/models/supported_models.html), and it must
download without a login.

Removing a model from the list does not stop apps that already run it.

## Run a model

The samples use the `default` namespace and a project called `shop`. Change `projectName` to one of
yours that is already deployed to the environment.

```bash
kubectl apply -f samples/resource.yaml
kubectl apply -f samples/resource-release-binding-development.yaml

kubectl wait -n default --for=jsonpath='{.status.latestRelease.name}' --timeout=1m resource/shop-llm
release=$(kubectl get resource shop-llm -n default -o jsonpath='{.status.latestRelease.name}')
kubectl patch resourcereleasebinding shop-llm-development -n default --type=merge \
  -p "{\"spec\":{\"resourceRelease\":\"$release\"}}"

kubectl wait -n default --for=condition=Ready --timeout=30m \
  resourcereleasebinding/shop-llm-development
```

The first start downloads the vLLM image, which is 10 GB for GPUs, and then the model. To run on
GPUs, use [`resource-release-binding-production.yaml`](samples/resource-release-binding-production.yaml) in
the same way.

Then use it from a Workload, as in [`samples/workload.yaml`](samples/workload.yaml):

```yaml
spec:
  dependencies:
    resources:
      - ref: shop-llm
        envBindings:
          baseURL: OPENAI_BASE_URL
          apiKey: OPENAI_API_KEY
          model: LLM_MODEL
```

OpenAI SDKs read the first two variables on their own. Your code sends `LLM_MODEL` as the model name.

A binding stays on the release you gave it. After a change to the Resource or to `resource-type.yaml`,
get the new release name and patch the binding again.

## Per-environment settings

Set these under `resourceTypeEnvironmentConfigs` on the `ResourceReleaseBinding`. OpenRiti does not
check the values when you apply them. A wrong one shows up later, as an error on the binding or a model
that does not start.

| Setting | Default | Description |
| :------ | :------ | :---------- |
| `replicas` | `1` | Copies of the model. With one, updates take the model offline |
| `gpus` | `1` | GPUs for each copy. `0` runs on CPU, for development only. Most models need 1, 2, 4 or 8. Use 1 with MIG |
| `gpuResource` | `nvidia.com/gpu` | GPU resource name. Only this and names starting with `nvidia.com/mig-` work |
| `cpu` | `"4"` | CPU request and limit for each copy, in quotes |
| `memory` | `16Gi` | Memory request and limit for each copy, not GPU memory |
| `contextLength` | `0` | Most tokens in one request, prompt and answer together. `0` uses the model's maximum |
| `cpuCacheGiB` | `1` | Part of `memory` that vLLM keeps for requests in progress. CPU only |
| `nodeSelector` | empty | Labels a node must have |
| `tolerations` | empty | Tolerations for tainted GPU nodes |
| `requestsPerMinute` | `0` | Request limit, counted by each gateway pod. `0` means none, and the highest is 1000000 |

On CPU, plan for much more memory than the size of the model. The 0.5B sample is a 1 GB download but
needs about 5 GiB.

## Ready does not mean running

The binding turns `Ready` when the model first loads, and stays `Ready` while it restarts or updates.
Otherwise OpenRiti would restart your apps without the URL and key, and an OpenAI SDK without a URL
calls `api.openai.com`.

To see whether a model is running now, check the data plane. The first command shows the `<name>` and
`<namespace>` that the commands below need:

```bash
kubectl get inferenceservices -A
kubectl get pods -n <namespace>
```

Apps get a 503 while no copy is running, and should retry.

## Switch to another model

Create a second Resource, wait until its binding is `Ready`, then change the `ref` in your Workload.
If you change `model` on the existing Resource and update its binding instead, the app gets errors until
the new model loads.

## Change the key

On the data plane:

```bash
kubectl delete secret <name>-api-key -n <namespace>
kubectl wait --for=create secret/<name>-api-key -n <namespace> --timeout=1m
kubectl delete pod -l serving.kserve.io/inferenceservice=<name> -n <namespace>
```

Then restart the apps that use it. The model is offline until it has loaded again.

## Change vLLM's version or arguments

Edit [`serving-runtime.yaml`](serving-runtime.yaml) and apply it. This restarts every model on the data
plane. Developers cannot set arguments themselves, because some let code from a model's repository run.

## Troubleshooting

`readyWhen returned false` and `readyWhen evaluation failed` on the binding are normal while a model
loads. If it takes too long, look at the data plane:

```bash
kubectl describe inferenceservice <name> -n <namespace>
kubectl logs -l serving.kserve.io/inferenceservice=<name> -n <namespace> --all-containers --tail=50
```

| What you see | Reason |
| :----------- | :----- |
| The Resource never gets a `latestRelease` | The model is not on the list. Only the log of OpenRiti's `controller-manager` says so |
| `ResourceApplyFailed` with "forbidden" | [Step 4](#4-agent-permissions) is missing |
| "must be no more than 63 characters" | KServe does not use the `domainTemplate` from `kserve-values.yaml` |
| The pod is `Pending` | No node has the GPUs, CPU or memory free, or a toleration is missing |
| `OOMKilled` in `kserve-container` | Raise `memory` |
| `OOMKilled` in `storage-initializer` | Raise the download limit in `kserve-values.yaml` |
| vLLM runs out of GPU memory at startup | Lower `contextLength` |

## Limits

- Every pod downloads the model when it starts. For large models, put the files on a shared volume and
  use `pvc://<claim>/<path>` in the list. The claim must exist in every data-plane namespace
  that uses it.
- There is no autoscaling.
- Do not let developers attach their own routes to `llm-gateway`. They could reach models without a key.
- Traffic inside the cluster is plain HTTP.
- All apps that use a model in one environment share its key.
- OpenRiti's cost reports do not include GPUs.

## Uninstall

Delete the bindings and Resources first, and wait until no model is left. Nothing else removes them once
KServe or the agent's permissions are gone.

```bash
# Data plane: should be empty
kubectl get inferenceservices -A

# Control plane
kubectl delete -f resource-type.yaml

# Data plane
kubectl delete -f cluster-agent-kserve-rbac.yaml -f serving-runtime.yaml -f gateway.yaml
helm uninstall kserve kserve-crd -n kserve

# Data plane, only if nothing else uses agentgateway
helm uninstall agentgateway agentgateway-crds -n openriti-data-plane
```

## Compatibility

| Component | Tested with |
| :-------- | :---------- |
| Kubernetes | 1.35 |
| OpenRiti | 1.4.0-m.4 |
| KServe | 0.21.0 |
| agentgateway | 1.1.0. Its CRDs do not install on Kubernetes 1.37 |
| vLLM | 0.36.0 on CPU. Not yet run on a GPU |
