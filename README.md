# aviz-operator

A Kubernetes operator for **Aviz ONES Spectrum-X** fabrics. You declare
ONES tenants, GPU server allocations and VPC peerings as Kubernetes objects,
and the operator creates, updates and deletes them in ONES Fabric Manager
through the [ONES GFX Go SDK](https://github.com/AvizNetworks/ones-gfx-sdk).

## Architecture

The operator never talks to switches directly. It calls ONES Fabric Manager,
which pushes configuration to the fabric and reports progress back as
`config_status`.

```mermaid
flowchart TB
    user["kubectl or GitOps<br/><small>Applies resource YAML</small>"]

    subgraph k8s["Kubernetes cluster"]
        api["Kubernetes API<br/><small>Stores resources and status</small>"]
        secret["ones-credentials Secret<br/><small>Host, user, password</small>"]
        subgraph op["aviz-operator"]
            tc["Tenant controller"]
            gc["GPUAllocation controller"]
            vc["VPCPeering controller"]
            oc["onesclient (ONES Go SDK)"]
        end
    end

    fm["ONES Fabric Manager<br/><small>REST API at /api/fm</small>"]
    sw["Spectrum-X fabric switches<br/><small>VNI, VLAN, ports configured</small>"]

    user --> api
    api <-->|watch, update status| op
    secret --> op
    tc & gc & vc --> oc
    oc <-->|HTTPS| fm
    fm --> sw
```

## Provisioning flow

What the Tenant controller does each time it reconciles a Tenant:

```mermaid
flowchart TB
    a["Tenant resource applied<br/><small>Finalizer added</small>"]
    b{"Tenant already<br/>exists in ONES?"}
    x["Ready=False, AlreadyExists<br/><small>Add adopt annotation to manage it</small>"]
    c["Create tenant in ONES<br/><small>Sent with idempotency key</small>"]
    d{"Poll config_status"}
    f["Ready=False, ConfigurationFailed<br/><small>Retries every 30 seconds</small>"]
    e["Ready=True<br/><small>Status: VNI, VLAN, subnets</small>"]
    g["GPUAllocations proceed<br/><small>Attach servers, then GPUs</small>"]
    h["Re-check every 5 minutes"]

    a --> b
    b -->|exists, not ours| x
    b -->|no| c
    b -->|exists, ours or adopted| d
    c --> d
    d -->|NotStarted / InProgress| d
    d -->|Fail| f
    d -->|Pass| e
    e --> g --> h
```

The other two controllers follow the same pattern:

- **GPUAllocation** waits for its Tenant to be Ready, or `NotStarted`: ONES
  configures a new tenant only once servers attach. For each server it records
  ownership in status first, then asks ONES to attach it. With per-GPU scope it
  maps individual GPUs afterwards. Deletion runs in reverse: unmap GPUs, then
  detach servers.
- **VPCPeering** creates the peering if it's missing and checks that the two
  VPCs match the spec. A peering has no `config_status`, so it's Ready as soon
  as ONES reports it.
- **Deleting a Tenant** waits until its GPUAllocations are gone, deletes the
  tenant in ONES, and then removes the finalizer.

## Custom resources

API group `ones.aviznetworks.com/v1alpha1`. All resources are namespaced.

| Kind | Short name | ONES object | Updatable |
|---|---|---|---|
| `Tenant` | `ot` | Tenant on a fabric | No: ONES has no update call for description, quota or sharing. Spec is immutable. |
| `GPUAllocation` | `oga` | Servers (whole-server) or GPUs (per-GPU) attached to a tenant | Yes: add or remove servers and GPUs freely |
| `VPCPeering` | `ovp` | Route leak between two VPCs | No: spec is immutable |

Every resource reports a `Ready` condition. `kubectl get ot,oga,ovp` shows
status columns.

### Tenant

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: Tenant
metadata:
  name: tenant1
spec:
  fabric: Fab101
  description: Training cluster tenant
  maxGpusAllowed: 64       # -1 = unlimited; omit for the ONES default
  shared: false
  deletionPolicy: Delete   # Retain keeps the tenant in ONES
```

`status` mirrors ONES: `id`, `configStatus` (`Pass`, `InProgress`, `Fail`, …),
`vniId`, `vlanId`, subnets, `gpusAllocated` and `allottedServers`. `Ready`
becomes True once ONES reports the configuration has reached the devices.

### GPUAllocation

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: GPUAllocation
metadata:
  name: tenant1-servers
spec:
  tenantRef: tenant1        # a Tenant in the same namespace
  scope: WholeServer        # or ParticularGPU (externally managed fabrics only)
  servers:
  - name: hgx-su00-h00
  - name: hgx-su00-h01
    shared: true
    gpus: [G0, G1]          # ParticularGPU only
    scaleUnitIndex: "0"     # ParticularGPU only; default "0"
```

The operator attaches listed servers and detaches servers it attached that
are no longer listed. It tracks what it attached in
`status.appliedServers`. A server attached to the tenant some other way (the
ONES UI, another tool) is left alone and is never detached. A Tenant
being deleted waits until every GPUAllocation that points to it is gone,
because ONES will not delete a tenant that still has servers.

### VPCPeering

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: VPCPeering
metadata:
  name: tenant1-storage-route-leak
spec:
  fabric: Fab101
  vpc: tenant1-Fab101-north-south
  peerVpc: Fab101-Storage-VPC
```

VPC peering needs ONES Fabric Manager 4.5.0 or later, which can read
peerings back; with an older FM the VPCPeering reports that in its Ready
condition and nothing is created. FM can take over a minute to configure a
peering, so the operator submits it as an async ONES operation and polls it.

To find the names: a tenant's VPC is `vpc` in
`GET /fabrics/{fabric}/tenants/{tenant}/vpcpeering` (usually
`<tenant>-<fabric>-north-south`), and the fabric's default storage VPC is
`defaultStorageName` in `GET /fabrics`.

### Existing ONES objects

If a Tenant or VPCPeering with the same name already exists in ONES, the
operator will not take it over. Instead it sets `Ready=False`,
`reason=AlreadyExists`, and deleting the Kubernetes object leaves the ONES
object untouched. To manage it, add the annotation
`ones.aviznetworks.com/adopt: "true"`. Add `deletionPolicy: Retain` too if
deleting the Kubernetes object should keep the ONES object.

## Connecting to ONES

The operator reads its settings from environment variables. The default
deployment loads them from the Secret `ones-credentials`:

| Variable | Required | Meaning |
|---|---|---|
| `ONES_HOST` | yes | ONES web address (the gateway), e.g. `https://10.4.5.61`. FM-direct calls use port 8443 on the same host |
| `ONES_USERNAME` | yes | ONES user |
| `ONES_PASSWORD` | yes | ONES password |
| `ONES_INSECURE` | no | `true` skips TLS certificate verification (self-signed certificates) |
| `ONES_CALL_TIMEOUT` | no | Timeout for each ONES call, Go duration, default `5m` |

## Deploy

```sh
make docker-build docker-push IMG=<registry>/aviz-operator:<tag>   # needs SSH access to the ONES SDK, see below
make install                                     # CRDs
kubectl create namespace aviz-operator-system
kubectl -n aviz-operator-system create secret generic ones-credentials \
  --from-literal=ONES_HOST=https://<ones-host> \
  --from-literal=ONES_USERNAME=<user> \
  --from-literal=ONES_PASSWORD=<password> \
  --from-literal=ONES_INSECURE=true
make deploy IMG=<registry>/aviz-operator:<tag>
kubectl apply -k config/samples/                  # edit the samples first
```

`make build-installer IMG=…` writes a single `dist/install.yaml`. The Secret
still has to be created separately.

The ONES SDK is a private module, so `make docker-build` forwards an SSH agent
to the build. Without an agent, pass a key that can read the SDK repository:
`make docker-build IMG=… DOCKER_SSH=default=$HOME/.ssh/id_ed25519`.

To run locally against your current kubeconfig:

```sh
make install
ONES_HOST=https://<ones-host> ONES_USERNAME=<user> ONES_PASSWORD=<password> ONES_INSECURE=true make run
```

## Development

```sh
make generate manifests   # after changing api/v1alpha1
make test                 # envtest suite, controllers run against an in-memory fake ONES
make lint
```

Layout:

- `api/v1alpha1/`: CRD types
- `internal/onesclient/`: the ONES SDK behind a small `API` interface, with config and login
- `internal/controller/`: the Tenant, GPUAllocation and VPCPeering reconcilers, and `fake_ones_test.go`
- `config/`: kustomize manifests, with samples in `config/samples/`

### Design notes

- It uses current kubebuilder and controller-runtime, with finalizers and
  `status.conditions`. The ONES state for each resource lives in its `status`.
- Creates send an idempotency key derived from the object UID. Before each
  attach, the operator records the server in status, so a call that times out
  after ONES completed it is still recognised as the operator's own work.

## License

Apache 2.0.
