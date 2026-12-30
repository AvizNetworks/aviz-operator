<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/aviz-logo-full-dark.png">
    <img src="docs/images/aviz-logo-full.png" alt="Aviz Networks: AI for Networks, Networks for AI" width="480">
  </picture>
</p>

# aviz-operator

[![GitHub release](https://img.shields.io/github/v/release/AvizNetworks/aviz-operator?sort=semver)](https://github.com/AvizNetworks/aviz-operator/releases)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://opensource.org/licenses/Apache-2.0)

A Kubernetes operator for **Aviz ONES AI** fabrics. You declare
ONES tenants, GPU server allocations, VPC peerings and network policies as
Kubernetes objects,
and the operator creates, updates and deletes them in ONES
through the [ONES GFX Go SDK](https://github.com/AvizNetworks/ones-gfx-sdk).

![A platform admin applies CRs to Kubernetes with kubectl or Helm; Kubernetes sends requests to aviz-operator, which pushes configs to your network through ONES  and reports status back](docs/images/aviz-operator-overview.png)

## Compatibility with ONES

| Operator version | ONES |
|---|---|
| v0.1.0 | 4.4 |


## Deploying the operator

The operator runs in any Kubernetes cluster that can reach ONES, and needs
Kubernetes 1.31 or later.

- **Helm**: `helm install aviz-operator oci://ghcr.io/aviznetworks/charts/aviz-operator`,
  or from the Helm repo at <https://aviznetworks.github.io/charts>
  (`helm repo add aviz https://aviznetworks.github.io/charts`, then
  `aviz/aviz-operator`), after installing cert-manager and creating the ONES Secret. See
  [Helm on vanilla Kubernetes](#helm-on-vanilla-kubernetes).
- **Manifests**: `install.yaml` (cert-manager) or `install-openshift.yaml`
  (OpenShift service CA) from each [release](https://github.com/AvizNetworks/aviz-operator/releases).
  See [Install a release](#install-a-release).
- **OpenShift OperatorHub**: as a Red Hat certified operator (certification in
  progress).

Samples for every resource are in [`config/samples/`](config/samples/).

## What this version does

Version 0.2.x manages four kinds of ONES objects from Kubernetes. Every
resource reports a `Ready` condition with the state ONES reports.

- **Tenants** (`Tenant`): creates and deletes ONES tenants on a fabric, with
  description, GPU quota (`maxGpusAllowed`) and sharing. Its status mirrors
  ONES: configuration status, VLAN, VNI, subnets, GPUs and servers. An
  existing ONES tenant can be adopted instead of created, and
  `deletionPolicy: Retain` keeps it in ONES when the Kubernetes object is
  deleted.
- **Server and GPU allocation** (`GPUAllocation`): attaches whole servers to a
  tenant, which puts them in the tenant's network. Despite the name, this
  includes CPU-only servers: list them without GPUs (see
  [CPU-only and GPU servers](#cpu-only-and-gpu-servers)). With
  `scope: ParticularGPU`, it attaches individual GPUs of a shared server, so
  that several tenants share one server. On fabrics with DPUs it also assigns the
  servers' DPU virtual functions (VFs) to the tenant, so the host reaches the
  tenant network through them. Servers, GPUs and VFs can be added and removed
  at any time. The operator only removes what it attached; servers attached in
  the ONES UI or by another tool are left alone.
- **VPC peering** (`VPCPeering`): peers a tenant VPC with the fabric's storage
  VPC, so the tenant reaches storage, or with another tenant's VPC; ONES
  configures the route leak on the fabric. Deleting the object removes the
  peering.
- **Network policy** (`FabricNetworkPolicy`): allows or denies traffic from a
  tenant, or a service (a set of endpoints) in a tenant, to another tenant or
  service, optionally only some protocols and ports. ONES configures the route
  leaks and the ACLs on the switches and DPUs. Changing the spec replaces the
  ONES policy; deleting the object removes it.
- **Allowed namespaces**: manages objects only in the namespaces an admin
  allows, by default its own. See [Allowed namespaces](#allowed-namespaces).
- **Admission checks**: requests ONES would refuse, such as invalid names, a
  missing GPU quota or a server that two tenants would fight over, are rejected
  when they are applied. See [Admission checks](#admission-checks).
- **ONES connection**: logs in, renews its session, and logs in again when
  ONES rejects it. It verifies the ONES certificate, against a CA you provide
  if needed, and supports mutual TLS. The metric `aviz_operator_ones_up` shows
  whether ONES is reachable. See [Connecting to ONES](#connecting-to-ones).
- **Simulator**: `ONES_SIMULATOR=true` runs against an in-memory ONES, for demos
  and trying manifests without a fabric.

## What this version does not do

- **Change a tenant or a peering in place.** ONES has no update call for them,
  so their spec is immutable: delete and recreate the object.
- **Configure the servers.** It assigns servers, GPUs and DPU VFs to a
  tenant in ONES, which configures the fabric and the DPUs. It does not give
  the VF's host interface an address (unless ONES IPAM or DHCP does), or hand
  the VF to a pod or VM, for example with the SR-IOV Network Operator, so
  workloads on a server do not join the tenant network by themselves.
- **Repair fabric configuration.** It reports what ONES reports and retries
  failed requests, but does not inspect switches or DPUs, or re-apply
  configuration that ONES has lost.
- **Manage the fabric itself.** Fabrics, devices, users and ONES settings are
  managed in ONES. Kubernetes Services of type `LoadBalancer`, BGP, and CNI
  integration are not provided.
- **Work with more than one ONES.** One installation manages one ONES, for
  the [namespaces you allow](#allowed-namespaces).
- **Run on Arm nodes.** The image is built for `amd64` only.

Known ONES behaviour to plan for:

- VPC peering needs a Fabric Manager that can read peerings back, the FM 4.5.0
  build (as in the tested ONES 4.4 setup); with an older one the VPCPeering
  reports this in its `Ready` condition.
- ONES peers two tenant VPCs only when it can place both tenants on one
  device, for example two tenants sharing a server through per-GPU allocation.
  Otherwise it refuses the peering, and the VPCPeering shows the ONES error and
  keeps retrying. Peering a tenant with storage has no such limit.
- VF assignment needs Fabric Manager 4.5.0. The operator reaches the VF calls
  on FM itself, port 8443 of the ONES host, and ONES takes about 30 seconds to
  assign or unassign each VF.
- Network policies need a Fabric Manager with the network policy API, and
  port rules (`spec.rules`) the FM build of 8 December 2026 or later and a
  fabric with DPUs; elsewhere ONES refuses rules (`reason=InvalidSpec`). ONES
  keeps one policy per pair of tenants and refuses a second, which then shows
  `reason=AlreadyExists`.
- ONES joins only tenants it has configured on the fabric, which it does once
  a tenant first has servers. Until then the policy, or a change to it, waits
  with `reason=TenantNotReady`, and the ONES policy stays as it is.
- ONES can add to a network policy but not replace it, so the operator applies
  a change to the source, destination or rules by deleting the ONES policy and
  creating it again. The traffic it allows is cut meanwhile; each ONES policy
  call takes from one to about ten minutes, and the operator works on up to
  four policies at once.
- The operator checks the policy's rules and service endpoints against ONES
  every five minutes, or as often as `ONES_RESYNC_INTERVAL` says.
  Rules or endpoints changed in ONES directly are reported, not put back:
  `reason=Drifted`, and the message lists those only in ONES and only in
  the spec. To keep the ONES ones, add them to the spec; the operator accepts
  that without making the policy again. To go back to the spec's, delete the
  policy in ONES, and the operator creates it again.
- ONES applies a network policy to the DPU VFs its tenants have when the
  policy is created. A VF assigned later is not covered until the policy is
  created again, for example by changing its spec.
- ONES refuses to delete a tenant while any of the fabric's DPUs is
  unreachable; the operator keeps retrying, and the delete completes once the
  DPU is back.

## Architecture

The operator never talks to switches directly. It calls ONES Fabric Manager,
which pushes configuration to the fabric and reports progress back as
`config_status`. Before the Kubernetes API stores a resource, it asks the
operator's admission webhooks, so a spec ONES would refuse is rejected at
apply time.

```mermaid
flowchart TB
    user["kubectl, oc or GitOps<br/>applies resource YAML"]

    subgraph k8s["Kubernetes or OpenShift"]
        api["Kubernetes API<br/>resources and status"]
        subgraph op["aviz-operator pod"]
            wh["Admission webhooks<br/>refuse bad specs"]
            ctl["Controllers<br/>Tenant, GPUAllocation,<br/>VPCPeering, FabricNetworkPolicy"]
            oc["ONES client (SDK)<br/>session renewal,<br/>optional mTLS"]
            mon["ONES monitor<br/>aviz_operator_ones_up"]
        end
        cert["Webhook certificate<br/>cert-manager, OpenShift<br/>service CA or OLM"]
        secret["Secrets<br/>ones-credentials,<br/>optional ones-tls"]
    end

    fm["ONES Fabric Manager<br/>REST API"]
    sw["AI fabric<br/>switches and DPUs<br/>VNI, VLAN, ports"]

    user --> api
    api -->|admit?| wh
    api <-->|watch, update status| ctl
    ctl --> oc
    mon --> oc
    cert --> wh
    secret --> oc
    oc <-->|HTTPS| fm
    fm --> sw
```

With `ONES_SIMULATOR=true`, an in-memory ONES takes the place of the
`onesclient`, and nothing reaches a real fabric.

## Provisioning flow

What happens to a Tenant: the admission check when it is applied, then what
the Tenant controller does each time it reconciles it:

```mermaid
flowchart TB
    w{"Admission webhook:<br/>valid name, GPU quota,<br/>not a duplicate?"}
    r["Refused at apply<br/>nothing reaches ONES"]
    a["Tenant applied<br/>finalizer added"]
    b{"Tenant already<br/>in ONES?"}
    x["Ready=False<br/>AlreadyExists:<br/>add adopt annotation"]
    c["Create tenant in ONES<br/>with idempotency key"]
    d{"Poll<br/>config_status"}
    f["Ready=False<br/>ConfigurationFailed,<br/>retry every 30 s"]
    e["Ready=True<br/>VNI, VLAN, subnets"]
    g["GPUAllocations proceed<br/>servers, GPUs, then VFs"]
    h["Re-check<br/>every 5 minutes"]

    w -->|no| r
    w -->|yes| a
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
  maps individual GPUs afterwards, and then it assigns the listed VFs.
  Deletion runs in reverse: unmap GPUs and unassign VFs, then detach servers.
- **VPCPeering** creates the peering if it's missing, as an async ONES
  operation that it polls, and checks that the two VPCs match the spec. A
  peering has no `config_status`, so it's Ready as soon as ONES reports it.
  On deletion it removes the peering only if ONES has it and it joins the
  spec's VPCs (the storage VPC may be spelled `<fabric>-Storage` or
  `<fabric>-Storage-VPC`); a peering that joins other VPCs is left alone.
- **FabricNetworkPolicy** waits for its tenants to exist in ONES, creates the
  policy, and is Ready once ONES lists it with the spec's source and
  destination. If the source, destination or rules changed since the operator
  made the policy, it deletes and recreates it; other changes, such as
  `deletionPolicy`, do not touch ONES. On deletion it removes the policy if ONES
  has it.
- **Deleting a Tenant** waits until its GPUAllocations, and the
  FabricNetworkPolicies naming it, are gone, deletes the tenant in ONES, and
  then removes the finalizer.

## Custom resources

API group `ones.aviznetworks.com/v1alpha1`. All resources are namespaced.

| Kind | Short name | ONES object | Updatable |
|---|---|---|---|
| `Tenant` | `ot` | Tenant on a fabric | No: ONES has no update call for description, quota or sharing. Spec is immutable. |
| `GPUAllocation` | `oga` | Servers, CPU-only or GPU (whole-server), or GPUs (per-GPU) attached to a tenant, and DPU VFs assigned to it | Yes: add or remove servers, GPUs and VFs freely |
| `VPCPeering` | `ovp` | Route leak between two VPCs | No: spec is immutable |
| `FabricNetworkPolicy` | `onp` | Network policy between tenants or services | Yes: the operator recreates the ONES policy. `fabric` and `policyName` are immutable |

Every resource reports a `Ready` condition. `kubectl get ot,oga,ovp,onp` shows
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
  maxGpusAllowed: 64       # GPU quota, -1 = unlimited; required by ONES 4.5
  shared: false
  deletionPolicy: Delete   # Retain keeps the tenant in ONES
```

`status` mirrors ONES: `id`, `configStatus` (`Pass`, `InProgress`, `Fail`, …),
`vniId`, `vlanId`, subnets, `gpusAllocated` and `allottedServers`. `Ready`
becomes True once ONES reports the configuration has reached the devices.

`status.ipam` shows how ONES assigns the tenant's server addresses. IPAM is
a fabric-wide setting: one mode for every tenant on the fabric. The operator
reads it, and changes it only to switch the fabrics an admin lists to DHCP
(below).

| Field | Meaning |
|---|---|
| `mode` | `Off`, `Static` or `DHCP`, the fabric's IPAM mode |
| `pool` | the range ONES assigns the tenant's addresses from, part of `vlanSubnetCPU` |
| `dhcpPool` | the range ONES's DHCP server leases from, in DHCP mode |
| `allocated`, `allocatable` | the pool's assigned and assignable address counts, while IPAM is on |

The pools come with the tenant record ONES returns. The mode and counts take
two more reads: once while the tenant is not yet Ready, then at each check of
a Ready tenant (every 5 minutes by default). A failed read keeps the last
values and does not affect `Ready`. With an older ONES that has no IPAM API,
`mode` stays empty. `kubectl get tenants -o wide` shows the pool.

To have the operator turn DHCP on for a fabric, add the fabric's ONES name to
`ones-credentials` and restart the operator (separate several with commas):

```sh
kubectl -n aviz-operator-system patch secret ones-credentials --type=merge \
  -p '{"stringData":{"ONES_IPAM_DHCP_FABRICS":"GTC_Berlin"}}'
kubectl -n aviz-operator-system delete pod -l control-plane=controller-manager   # OLM would undo a rollout restart
```

Once after each start, when the operator reads a listed fabric whose IPAM is
off, it asks ONES to turn IPAM on in DHCP mode, keeping ONES's saved lease
time, and never forces the change. ONES then gives each tenant with a VLAN and
an IP pool its own DHCP range, shown as `dhcpPool`.

- The switch changes every tenant on the fabric, including tenants made in the
  ONES UI. Only people who can edit the Secret can ask for it.
- ONES accepts the change only on fabrics it treats as externally managed;
  others answer `FABRIC_NOT_EXTERNALLY_MANAGED`. When ONES refuses, the
  operator logs ONES's answer, `mode` stays `Off`, and it does not ask again
  until it restarts. Other failures, such as a timeout, a login error or a
  fabric FM has not synced yet, are tried again at the next check.
- A fabric already in `DHCP` or `Static` mode is left as it is. The operator
  never turns IPAM off: do that in ONES, and remove the fabric from the list,
  or the operator turns DHCP on again when it next starts.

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
    vfs: [eth17, eth18]     # DPU VFs to assign to the tenant, by host interface; optional
```

The operator attaches listed servers and detaches servers it attached that
are no longer listed. It tracks what it attached in
`status.appliedServers`. A server attached to the tenant some other way (the
ONES UI, another tool) is left alone and is never detached. A Tenant
being deleted waits until every GPUAllocation that points to it is gone,
because ONES will not delete a tenant that still has servers.

#### CPU-only and GPU servers

`GPUAllocation` attaches any server, with or without GPUs; the name comes from
the GPU case. Attaching a server is what puts it in the tenant's VLAN and VNI,
so it is also how a CPU-only server gets the tenant's network isolation. ONES
does not require GPUs on the server.

| Servers | Spec |
|---|---|
| CPU-only | `scope: WholeServer` (the default), servers by name, no `gpus` |
| Whole GPU servers | The same; whether the tenant also gets the servers' GPUs depends on the fabric (the Tenant's `status.gpusAllocated` shows it) |
| Some GPUs of a shared server | `scope: ParticularGPU`, with `shared: true` and `gpus` |

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: GPUAllocation
metadata:
  name: tenant1-cpu-servers
spec:
  tenantRef: tenant1
  servers:                  # CPU-only: no gpus; scope defaults to WholeServer
  - name: cpu-node01
  - name: cpu-node02
```

- A tenant can have several allocations, for example one for its CPU servers
  now and one for GPU servers later. Each attaches and detaches only its own
  servers, so deleting one leaves the other's servers attached.
- `scope` cannot change once the allocation exists, so particular GPUs of a
  shared server need an allocation of their own.
- `maxGpusAllowed` is required and cannot change. CPU-only servers count no
  GPUs; set it to the GPUs the tenant will get later, or `-1` for no limit.
- With only CPU servers, the Tenant's `status.gpusAllocated` stays 0 and
  `status.allottedServers` lists the servers.

`vfs` names VFs of the server's DPU by their host interface, `serverIf` (such
as `eth17`) in `GET /fabrics/{fabric}/servers/{server}/vf-interfaces`. The
operator assigns them after attaching the server and unassigns them before
detaching it; on a server attached some other way, which it leaves alone, it
assigns none. `status.appliedServers[].vfs` lists the VFs it assigned, with
the tenant's VLAN and VNI and the gateway on the DPU; without ONES IPAM, give
the host interface an address from the tenant's IP pool and route through that
gateway. A VF that ONES does not list, or lists as another tenant's, sets
Ready=False with reason `InvalidSpec`; the other VFs are still assigned. A VF
the operator assigned and that was freed outside it is assigned again. A VF
put in the tenant some other way is left alone and never unassigned, and a VF
is unassigned only while ONES lists it as the tenant's.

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

### FabricNetworkPolicy

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: FabricNetworkPolicy
metadata:
  name: tenant1-to-tenant2-db
spec:
  fabric: Fab101
  # policyName: tenant1-to-tenant2-db   # defaults to metadata.name, at most 24 characters
  source:
    type: Tenant            # every workload in the tenant
    tenantName: tenant1
  destination:
    type: Service           # only these endpoints of the tenant
    tenantName: tenant2
    serviceName: db
    endpoints: [10.20.1.21]
  rules:                    # omit to allow all traffic
  - protocol: TCP           # TCP, UDP or ICMP
    port: "5432"            # a port or a range such as "8000-8080"
    action: Allow           # or Deny
```

`tenantName` is the tenant's name in ONES, like `vpc` in a VPCPeering. Each
side is a whole tenant or a service in a tenant, so a policy can join two
tenants, a tenant and a service, or two services of one tenant or of two. It is
a ONES policy, enforced on the fabric's switches and DPUs, not a Kubernetes
NetworkPolicy. Without `rules`, a policy allows all traffic between its sides.

### Admission checks

A validating webhook rejects, when an object is created or its servers
change:

- any object outside the [allowed namespaces](#allowed-namespaces);
- a Tenant whose ONES name (`spec.tenantName`, or the object name) ONES would
  refuse: it must start with a letter, have at most 12 characters, and contain
  only letters, digits, `-` and `_`;
- a Tenant without `maxGpusAllowed`, which ONES requires (neither this nor
  the name rule applies to a Tenant that adopts an existing ONES tenant);
- a Tenant for a ONES tenant (fabric and name) that another Tenant in the
  cluster already manages, since deleting either would delete it;
- a VPCPeering whose ONES peering, by name or by VPC pair, another VPCPeering
  already manages;
- a FabricNetworkPolicy whose ONES name (`spec.policyName`, or the object name)
  is over 24 characters or has characters other than letters, digits, `-` and
  `_`, or whose ONES policy another FabricNetworkPolicy on the fabric already
  manages;
- a GPUAllocation server that another GPUAllocation on the same fabric
  already lists. Two allocations may share a server only for different
  tenants, both with `shared: true`, and without a GPU in common.

It warns, without rejecting, about a VPCPeering VPC not named like the
fabric's storage VPC (`<fabric>-Storage-VPC`) or a tenant VPC
(`<tenant>-<fabric>-north-south`): ONES names are usually so, but the storage
VPC is whatever `defaultStorageName` in `GET /fabrics` reports.
A GPUAllocation whose Tenant does not exist yet is accepted with a warning.
Deletions and metadata updates are never checked, so cleanup cannot be
blocked. If the webhook cannot be reached, creates fail and updates go
through. Either way the controller does not attach a server that another
GPUAllocation holds: it sets Ready=False, reason=ServerConflict, and waits. The CRDs also reject a VPCPeering with `vpc` equal to `peerVpc`, and a
FabricNetworkPolicy side or rule ONES would refuse, such as a Service without
endpoints or an ICMP rule with a port.
`ENABLE_WEBHOOKS=false` turns the webhooks off, for example with `make run`.

### Existing ONES objects

If a Tenant, VPCPeering or FabricNetworkPolicy with the same name already
exists in ONES, the operator will not take it over. Instead it sets `Ready=False`,
`reason=AlreadyExists`, and deleting the Kubernetes object leaves the ONES
object untouched. To manage it, add the annotation
`ones.aviznetworks.com/adopt: "true"`. Add `deletionPolicy: Retain` too if
deleting the Kubernetes object should keep the ONES object. A VPC peering
that ONES made for a network policy is never taken over by a VPCPeering, even
with the annotation.

## Connecting to ONES

The operator reads its settings from environment variables. The default
deployment loads them from the Secret `ones-credentials`:

| Variable | Required | Meaning |
|---|---|---|
| `ONES_HOST` | yes | ONES web address (the gateway), e.g. `https://10.4.5.61`. FM-direct calls use port 8443 on the same host |
| `ONES_USERNAME` | yes | ONES user |
| `ONES_PASSWORD` | yes | ONES password |
| `ONES_INSECURE` | no | `true` skips TLS certificate verification (self-signed certificates) |
| `ONES_CA_FILE` | no | PEM CA bundle to verify ONES against, instead of the system roots. Not with `ONES_INSECURE` |
| `ONES_CLIENT_CERT_FILE`, `ONES_CLIENT_KEY_FILE` | no | PEM client certificate and key for mutual TLS, set together |
| `ONES_CALL_TIMEOUT` | no | Timeout for each ONES call, Go duration, default `15m` |
| `ONES_RESYNC_INTERVAL` | no | How often each Ready object is checked against ONES, Go duration, default `5m`, at least `30s` |
| `ONES_SIMULATOR` | no | `true` runs against an in-memory ONES; the other settings are not needed |
| `ONES_ALLOWED_NAMESPACES` | no | Namespaces whose objects the operator manages, separated by commas. Default: only the operator's own. See [Allowed namespaces](#allowed-namespaces) |

The operator logs in on its first call, renews the ONES token shortly before
it expires, and logs in again if ONES rejects the session. Logins use the
same TLS settings as every other call.

For the CA and client certificate, create a Secret `ones-tls` in the
operator's namespace. The deployment mounts it, if present, at
`/etc/ones-tls`:

```sh
kubectl -n aviz-operator-system create secret generic ones-tls \
  --from-file=ca.crt --from-file=tls.crt --from-file=tls.key
# and in ones-credentials:
#   ONES_CA_FILE=/etc/ones-tls/ca.crt
#   ONES_CLIENT_CERT_FILE=/etc/ones-tls/tls.crt
#   ONES_CLIENT_KEY_FILE=/etc/ones-tls/tls.key
```

Every minute the operator checks that ONES answers and accepts its login. The
result is the metric `aviz_operator_ones_up` (1 or 0), and each change is
logged ("ONES is reachable" / "ONES is not reachable"). It does not affect
readiness: the controllers keep retrying while ONES is down.

### Allowed namespaces

The operator acts on every object with its own ONES login, so whoever can
create a Tenant, GPUAllocation, VPCPeering or FabricNetworkPolicy in a namespace
it manages controls the whole fabric. By default it manages only its own namespace. It ignores
objects anywhere else, and the admission webhooks reject new ones.

To use other namespaces, list them all in `ones-credentials`, including the
operator's own if you use it, then restart the operator. List only namespaces
where every user with edit rights may change the fabric (on OpenShift, see
below). Create each namespace before you list it, and keep it while it is
listed: on OpenShift any user can create a project with an unused name and
becomes its admin.

```sh
kubectl -n aviz-operator-system patch secret ones-credentials --type=merge \
  -p '{"stringData":{"ONES_ALLOWED_NAMESPACES":"aviz-operator-system,fabric-admins"}}'
kubectl -n aviz-operator-system delete pod -l control-plane=controller-manager   # OLM would undo a rollout restart
```

**Upgrading from operator v0.1.0** (charts 0.1.0 and 0.1.1), which managed
every namespace: run
`kubectl get ot,oga,ovp -A` and list the namespaces you keep objects in before
you upgrade. Objects in other namespaces stay in ONES, but the operator no
longer updates them, and deleting one waits until its namespace is listed. The
operator names such objects in its log when it starts.

### OpenShift and other OLM installs

OLM, which installs operators on OpenShift, adds the operator's resources to
the built-in `admin`, `edit` and `view` roles. So every user who can edit a
project can create these objects in it. The operator ignores them outside the
allowed namespaces, but in an allowed namespace they act on ONES. This comes
from OLM and affects every operator it installs with namespaced resources:
Red Hat's [CVE-2026-133354](https://access.redhat.com/security/cve/cve-2026-133354).

To remove the permission, a cluster admin turns off OLM role aggregation on an
OpenShift release that has the setting (see Red Hat's bulletin
[RHSB-2026-022](https://access.redhat.com/security/vulnerabilities/RHSB-2026-022)).
Clusters installed with OpenShift 5.1 or later have it off already. It applies
to every OLM operator on the cluster.

```yaml
apiVersion: operators.coreos.com/v1
kind: OLMConfig
metadata:
  name: cluster
spec:
  features:
    roleAggregation:
      disable: true
```

Then grant access where it is wanted with the operator's own roles, such as
`aviz-operator-tenant-editor-role`, bound in an allowed namespace. Installs
with Helm or `install.yaml` do not use OLM, and no built-in role includes these
resources.

### Simulator

With `ONES_SIMULATOR=true` the operator runs against an in-memory ONES, for
demos and for trying manifests without a fabric. Nothing is sent anywhere,
and the state is lost when the pod restarts. As in ONES, a new tenant stays
`NotStarted` until a server is attached.

## Install a release

Each GitHub release `vX.Y.Z` comes with the image tag `vX.Y.Z` and:

- `install.yaml`: everything in one file, with the webhook certificate from
  cert-manager, which must be installed first;
- `install-openshift.yaml`: the same, with the certificate from the OpenShift
  service CA;
- `aviz-operator-X.Y.Z.tgz`: a Helm chart (cert-manager by default), also
  published as `oci://ghcr.io/aviznetworks/charts/aviz-operator`, added to the
  Helm repo at <https://aviznetworks.github.io/charts> and listed on Artifact Hub.

The installers and the chart use the image from
`ghcr.io/aviznetworks/aviz-operator`, which any Kubernetes cluster can pull.
On OpenShift, the certified operator in OperatorHub uses the same image from
`registry.connect.redhat.com`.

Create the `ones-credentials` Secret (see [Deploy](#deploy)) in
`aviz-operator-system`, then for example:

```sh
kubectl apply -f install.yaml
# or
helm install aviz-operator oci://ghcr.io/aviznetworks/charts/aviz-operator \
  --version X.Y.Z -n aviz-operator-system
# or, from the Helm repo
helm repo add aviz https://aviznetworks.github.io/charts
helm install aviz-operator aviz/aviz-operator --version X.Y.Z -n aviz-operator-system
```

### Helm on vanilla Kubernetes

The chart gets the webhook certificate from cert-manager, so install
cert-manager first. The operator reads ONES settings from the Secret
`ones-credentials`, which the chart does not create; create it before the
install, or restart the operator after creating it.

```sh
helm install cert-manager oci://quay.io/jetstack/charts/cert-manager \
  -n cert-manager --create-namespace --set crds.enabled=true --wait
kubectl create namespace aviz-operator-system
kubectl -n aviz-operator-system create secret generic ones-credentials \
  --from-literal=ONES_HOST=https://<ones-host> \
  --from-literal=ONES_USERNAME=<user> \
  --from-literal=ONES_PASSWORD=<password>
helm install aviz-operator oci://ghcr.io/aviznetworks/charts/aviz-operator \
  -n aviz-operator-system --wait
kubectl get pods -n aviz-operator-system
```

From a checkout, `make helm-deploy IMG=<registry>/aviz-operator:<tag>`
installs `dist/chart` with that image. Keep `certManager.enabled=true`
while the webhooks are on: the chart has no other way to provide the webhook
certificate, and without one the operator does not start.
`--set webhook.enabled=false` runs without the admission checks.

It also publishes the OLM bundle image `aviz-operator-bundle:vX.Y.Z`, for
installing with Operator Lifecycle Manager (the OpenShift OperatorHub way);
OLM provides the webhook certificate itself. `make bundle IMG=… VERSION=…`
generates and validates the bundle locally, in `bundle/`.

To publish a release, push a tag: `git tag vX.Y.Z && git push origin vX.Y.Z`.
The release workflow pushes the image to `ghcr.io/aviznetworks/aviz-operator`
unless the repository variable `IMAGE_REPO` names another one. For Red Hat's
hosted registry, `IMAGE_REPO` is the component's
`quay.io/redhat-isv-containers/<component id>` and `PUBLISHED_IMAGE_REPO` is
`registry.connect.redhat.com/<company>/<image>`, which the bundle, installers
and chart name; the release also carries the bundle files Red Hat certifies
(see `.github/workflows/release.yml`).

Before tagging, point the OLM upgrade at the previous bundle in
`config/manifests/bases/aviz-operator.clusterserviceversion.yaml`: set
`spec.replaces` to the last published version (`aviz-operator.vA.B.C`) and
raise the upper bound of the `olm.skipRange` annotation to the new version.
OLM then offers the new bundle as an upgrade to installs of any version in
that range; without the link it offers none.

These fields drive catalogs built from the bundles. Red Hat's certified
catalog lists aviz-operator as a file-based catalog (`fbc.enabled` in its
`ci.yaml`), whose upgrade edges come instead from the `release-config.yaml`
submitted with each bundle, next to it in
`operators/aviz-operator/<version>/`. Set the same edge there, for 0.2.0:

```yaml
---
catalog_templates:
  - template_name: basic.yaml
    channels: [alpha]
    replaces: aviz-operator.v0.1.0
    skipRange: '>=0.1.0 <0.2.0'
```

Without it, the new `alpha` entry has no edge from the previous version, and
OperatorHub offers its installs no upgrade.

## Deploy

```sh
make docker-build docker-push IMG=<registry>/aviz-operator:<tag>
make install                                     # CRDs
kubectl create namespace aviz-operator-system
kubectl -n aviz-operator-system create secret generic ones-credentials \
  --from-literal=ONES_HOST=https://<ones-host> \
  --from-literal=ONES_USERNAME=<user> \
  --from-literal=ONES_PASSWORD=<password> \
  --from-literal=ONES_INSECURE=true
make deploy IMG=<registry>/aviz-operator:<tag>     # needs cert-manager; on OpenShift use make deploy-openshift
kubectl apply -n aviz-operator-system -k config/samples/   # edit the samples first
```

The admission webhooks need a serving certificate. `make deploy` gets it from
[cert-manager](https://cert-manager.io), which must be installed first.
`make deploy-openshift` gets it from the OpenShift service CA instead, so
nothing extra is needed on OpenShift.

`make build-installer IMG=…` writes the same as single files,
`dist/install.yaml` and `dist/install-openshift.yaml`. The Secret still has to
be created separately.

To run locally against your current kubeconfig, managing the namespace `default`
unless `ONES_ALLOWED_NAMESPACES` is set:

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

### Real ONES test

`make test` runs against an in-memory ONES. `make test-ones` runs the same
controllers against a real ONES and **changes it**: it creates a tenant
`e2e-NNNN`, attaches a server, peers the tenant's VPC, creates two more
tenants `e2e-NNNN-a` and `e2e-NNNN-b` and checks that a network policy between
them waits for ONES to configure them, checks ONES after each step, and
deletes it all again (also when a step fails). With
`ONES_TEST_POLICY_TENANTS` it also creates, changes, drifts, keeps, adopts and deletes
a network policy between those two configured tenants, which must have no
policy between them; its rules need a fabric with DPUs. It takes about
twenty minutes.

```sh
ONES_HOST=https://<ones-host> ONES_USERNAME=<user> ONES_PASSWORD=<password> ONES_INSECURE=true \
ONES_TEST_FABRIC=<fabric> \
ONES_TEST_SERVER=<a server not attached to any tenant> \
ONES_TEST_PEER_VPC=<fabric>-Storage-VPC \
ONES_TEST_POLICY_TENANTS=<tenant>,<tenant> \
make test-ones
```

Without `ONES_TEST_PEER_VPC` the peering steps are skipped, and without
`ONES_TEST_POLICY_TENANTS` the steps that create a network policy in ONES.

Layout:

- `api/v1alpha1/`: CRD types
- `internal/onesclient/`: the ONES SDK behind a small `API` interface, with config, login and the ONES monitor
- `internal/onesclient/onesfake/`: the in-memory ONES used by the tests and the simulator
- `internal/controller/`: the Tenant, GPUAllocation and VPCPeering reconcilers
- `internal/webhook/v1alpha1/`: the admission checks
- `test/ones/`: the real ONES test
- `config/`: kustomize manifests, with samples in `config/samples/` and the OpenShift variant in `config/openshift/`

### Design notes

- It uses current kubebuilder and controller-runtime, with finalizers and
  `status.conditions`. The ONES state for each resource lives in its `status`.
- Creates send an idempotency key derived from the object UID. Before each
  attach, the operator records the server in status, so a call that times out
  after ONES completed it is still recognised as the operator's own work.

## License

Apache 2.0.
