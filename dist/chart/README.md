# Aviz Operator

Manage Aviz ONES AI fabrics from Kubernetes. ONES tenants, GPU server
allocations, VPC peerings and network policies become Kubernetes objects, and the operator
creates, changes and deletes them in ONES Fabric Manager.

**Chart 0.2.0 installs Aviz Operator v0.2.0**. It manages objects only in the
namespaces you allow, by default the operator's own (see
[ONES settings](#ones-settings) and [Upgrade](#upgrade)). On OpenShift, install the
[Red Hat certified operator](https://catalog.redhat.com/en/software/container-stacks/detail/6b1824556cd42bf435a5c84b)
from OperatorHub instead (see [OpenShift](#openshift)).

| Kind (short name) | What it manages in ONES |
|---|---|
| `Tenant` (`ot`) | A tenant on a fabric |
| `GPUAllocation` (`oga`) | Whole servers, or particular GPUs, attached to a tenant |
| `VPCPeering` (`ovp`) | A route leak between two VPCs, such as a tenant VPC and storage |
| `FabricNetworkPolicy` (`onp`) | A network policy: which tenants or services may reach which, on what ports |

## Requirements

- Kubernetes 1.31 or later, and cluster-admin rights: the chart installs CRDs,
  cluster roles and an admission webhook.
- `kubectl`, and Helm 3.8 or later.
- **cert-manager** in the cluster. It issues the webhook's certificate, and the
  chart stops with the command to install it when it is missing. Step 1 below
  installs it.
- A ONES Fabric Manager that the cluster reaches on ports 443 and 8443, and a
  ONES user for the operator.

## Before you start: is it already installed?

```sh
helm list -A | grep aviz-operator
kubectl get crd | grep ones.aviznetworks.com
kubectl get csv -A 2>/dev/null | grep aviz-operator   # OpenShift and OLM
```

| You see | Do this |
|---|---|
| Nothing | Follow [Install](#install). |
| A Helm release | Follow [Install](#install) with that release's name and namespace: `helm upgrade --install` updates it in place. |
| An `aviz-operator` CSV | It was installed from OperatorHub. Use it, and do not install it with Helm as well. |
| Only the CRDs | They are left from an earlier install. [Install](#install) takes them over when the release name and namespace are the same as before; otherwise see *invalid ownership metadata* in [Troubleshooting](#troubleshooting). |

## Install

The commands use the release name `aviz-operator` and the namespace
`aviz-operator-system`. Each command can be run again safely.

1. cert-manager. Skip this if `kubectl get crd certificates.cert-manager.io`
   finds it.

   ```sh
   helm upgrade --install cert-manager oci://quay.io/jetstack/charts/cert-manager \
     --version v1.21.3 -n cert-manager --create-namespace --set crds.enabled=true --wait
   ```

2. The namespace and the ONES settings:

   ```sh
   kubectl create namespace aviz-operator-system --dry-run=client -o yaml | kubectl apply -f -
   # ONES_INSECURE=true is for a self-signed ONES certificate.
   # Remove that line if ONES has a CA-signed certificate.
   kubectl -n aviz-operator-system create secret generic ones-credentials \
     --from-literal=ONES_HOST=https://<ones-host> \
     --from-literal=ONES_USERNAME=<user> \
     --from-literal=ONES_PASSWORD='<password>' \
     --from-literal=ONES_INSECURE=true \
     --dry-run=client -o yaml | kubectl apply -f -
   ```

   [ONES settings](#ones-settings) lists every key, and how to check ONES's
   certificate with your own CA instead of turning the check off.

3. The operator:

   ```sh
   helm upgrade --install aviz-operator oci://ghcr.io/aviznetworks/charts/aviz-operator \
     --version 0.2.0 -n aviz-operator-system --wait
   ```

4. Check it:

   ```sh
   kubectl -n aviz-operator-system get pods,certificates
   kubectl -n aviz-operator-system logs deploy/aviz-operator-controller-manager | grep "ONES is reachable"
   ```

   The pod is `1/1 Running`, both certificates are `READY True`, and the log
   line appears within a minute. If you created or changed the Secret after the
   operator started, restart it first:

   ```sh
   kubectl -n aviz-operator-system rollout restart deploy/aviz-operator-controller-manager
   ```

5. Create a tenant and give it servers: see [Examples](#examples).

The **Install** button on this page shows Helm's generic command, which
installs the release `my-aviz-operator` into your current namespace. It works
once cert-manager is installed and the Secret is in that namespace, and the
notes Helm prints after the install give the deployment name to use.

## ONES settings

The operator reads these keys from the Secret `ones-credentials` in its own
namespace when it starts.

| Key | Required | Value |
|---|---|---|
| `ONES_HOST` | yes | The ONES web address without a port, such as `https://10.0.0.10`. The operator also uses port 8443 on this host. |
| `ONES_USERNAME` | yes | The ONES user |
| `ONES_PASSWORD` | yes | Its password |
| `ONES_INSECURE` | no | `true` skips the certificate check: for a self-signed certificate in a lab. Not together with `ONES_CA_FILE`. |
| `ONES_CA_FILE` | no | The CA that signed ONES's certificate: `/etc/ones-tls/ca.crt` (see below) |
| `ONES_CLIENT_CERT_FILE`, `ONES_CLIENT_KEY_FILE` | no | A client certificate and key for mutual TLS: `/etc/ones-tls/tls.crt` and `/etc/ones-tls/tls.key` |
| `ONES_CALL_TIMEOUT` | no | The time limit for each ONES call, such as `20m`. The default is `15m`. |
| `ONES_RESYNC_INTERVAL` | no | How often the operator checks each Ready object against ONES, such as `1m`. The default is `5m`; the minimum is `30s`. |
| `ONES_IPAM_DHCP_FABRICS` | no | Fabrics, separated by commas, whose IPAM the operator switches to DHCP. This changes every tenant on them; see [IPAM in the project README](https://github.com/AvizNetworks/aviz-operator#readme) first. |
| `ONES_SIMULATOR` | no | `true` uses a built-in ONES that keeps everything in memory, to try the operator without a fabric. The other keys are then not needed. |
| `ONES_ALLOWED_NAMESPACES` | no | The namespaces whose objects the operator manages, separated by commas. The default is only the operator's own namespace (see below). |

- A missing Secret or empty values do not stop the install. The operator starts,
  logs `ONES is not configured`, and your objects stay not Ready until you add
  the settings and restart it.
- To check ONES's certificate with your own CA, put the CA in the Secret
  `ones-tls` (add `tls.crt` and `tls.key` for mutual TLS). The chart mounts it
  at `/etc/ones-tls`:

  ```sh
  kubectl -n aviz-operator-system create secret generic ones-tls --from-file=ca.crt
  ```

  Then set `ONES_CA_FILE=/etc/ones-tls/ca.crt` in `ones-credentials` instead
  of `ONES_INSECURE`. The certificate must be issued for the name or address
  in `ONES_HOST`.
- Whoever can create objects in an allowed namespace controls the whole fabric
  through the operator's ONES login. Allow only namespaces where that is
  intended, and list the operator's own too if you use it. Objects in other
  namespaces are refused, and existing ones are ignored.
- To see which keys are set, without printing the password:

  ```sh
  kubectl -n aviz-operator-system get secret ones-credentials \
    -o go-template='{{range $k, $v := .data}}{{$k}}{{"\n"}}{{end}}'
  ```

## Examples

Each example is one file. Use your own fabric and server names, exactly as ONES
shows them. Apply a file with `kubectl apply -n aviz-operator-system -f <file>` and watch
the objects with `kubectl get ot,oga,ovp,onp -A`: each shows `READY True` once ONES
has applied it. When one does not, `kubectl describe <kind> <name>` with its
namespace shows ONES's answer.

`tenant.yaml`: a tenant. ONES counts every GPU of an attached server against
`maxGpusAllowed`, including on a shared server. A new tenant shows `READY False`
(`Configuring`) until it has a server: ONES configures it then.

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: Tenant
metadata:
  name: tenant1
spec:
  fabric: Fab101
  description: Training cluster tenant
  maxGpusAllowed: 32
```

`gpu-whole-server.yaml`: the tenant gets whole servers.

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: GPUAllocation
metadata:
  name: tenant1-servers
spec:
  tenantRef: tenant1
  scope: WholeServer
  servers:
    - name: hgx-su00-h00
    - name: hgx-su00-h01
```

`gpu-shared-server.yaml`: two tenants share one whole server. Create `tenant2`
from `tenant.yaml` first.

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: GPUAllocation
metadata:
  name: tenant1-shared
spec:
  tenantRef: tenant1
  servers:
    - name: hgx-su00-h02
      shared: true
---
apiVersion: ones.aviznetworks.com/v1alpha1
kind: GPUAllocation
metadata:
  name: tenant2-shared
spec:
  tenantRef: tenant2
  servers:
    - name: hgx-su00-h02
      shared: true
```

`gpu-per-gpu.yaml`: the tenant gets particular GPUs of a shared server. Another
tenant can take the other GPUs with its own allocation for the same server.

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: GPUAllocation
metadata:
  name: tenant1-gpus
spec:
  tenantRef: tenant1
  scope: ParticularGPU
  servers:
    - name: hgx-su00-h03
      shared: true
      scaleUnitIndex: "0"
      gpus: [G0, G1, G2, G3]
```

`gpu-vfs.yaml`: the tenant also gets virtual functions (VFs) of the server's
DPU, named by their host interface as ONES lists it.

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: GPUAllocation
metadata:
  name: tenant1-vfs
spec:
  tenantRef: tenant1
  servers:
    - name: hgx-su00-h04
      vfs: [eth17, eth18]
```

`vpc-peering.yaml`: the tenant's VPC reaches the storage VPC. ONES names a
tenant's VPC `<tenant>-<fabric>-north-south`.

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: VPCPeering
metadata:
  name: tenant1-storage
spec:
  fabric: Fab101
  vpc: tenant1-Fab101-north-south
  peerVpc: Fab101-Storage-VPC
```

`network-policy.yaml`: every workload of `tenant1` reaches one service of
`tenant2`, on one port. Rules need a fabric with DPUs.

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: FabricNetworkPolicy
metadata:
  name: tenant1-to-tenant2-db
spec:
  fabric: Fab101
  source:
    type: Tenant
    tenantName: tenant1
  destination:
    type: Service
    tenantName: tenant2
    serviceName: db
    endpoints: [10.20.1.21]
  rules:
    - protocol: TCP
      port: "5432"
      action: Allow
```

- `kubectl get ot -A -o wide` shows each tenant's IPAM mode and address pool.
- A GPUAllocation refers to a Tenant in its own namespace. To use other
  namespaces than the operator's, set `ONES_ALLOWED_NAMESPACES`
  ([ONES settings](#ones-settings)). Create each namespace before you list
  it, and keep it while it is listed: on OpenShift any user can create a
  project with an unused name and becomes its admin.
- Two allocations can list the same server only for different tenants, both
  marking it `shared`, with no GPU in common. The admission webhook refuses
  other overlaps.
- Deleting an object removes it from ONES, unless its `deletionPolicy` is
  `Retain`. A tenant is deleted after its allocations.
- Every field is described in the cluster: `kubectl explain tenant.spec`,
  `kubectl explain gpuallocation.spec.servers`, `kubectl explain vpcpeering.spec`,
  `kubectl explain fabricnetworkpolicy.spec`.

## Upgrade

```sh
helm upgrade aviz-operator oci://ghcr.io/aviznetworks/charts/aviz-operator \
  --version <version> -n aviz-operator-system --wait
```

The Secret and your objects stay as they are.

Operator v0.1.0 (charts 0.1.0 and 0.1.1) managed objects in every namespace;
later versions manage only the operator's own unless you list others. Before
upgrading from it, run
`kubectl get ot,oga,ovp -A` and put the namespaces you use in
`ONES_ALLOWED_NAMESPACES` ([ONES settings](#ones-settings)). An object in a
namespace you do not list is ignored but keeps its last status, such as
`READY True`; the operator's log names those objects when it starts.

Operator v0.1.0 also showed a GPUAllocation as Ready when ONES had refused a
server or a GPU. After the upgrade such an allocation shows `READY False` with
ONES's answer.

## Uninstall

1. Delete your objects while the operator is still running, so that it removes
   them from ONES. Skip this to leave them configured in ONES. Run this in each
   namespace the operator manages:

   ```sh
   kubectl delete fabricnetworkpolicies,vpcpeerings,gpuallocations --all -n <namespace> --wait
   kubectl delete tenants --all -n <namespace> --wait
   ```

   A delete in any other namespace waits forever, because the operator ignores
   it. List that namespace first, or remove the object's finalizer, which
   leaves it configured in ONES.

2. Remove the operator:

   ```sh
   helm uninstall aviz-operator -n aviz-operator-system
   ```

3. Only to remove everything: the CRDs stay after an uninstall, so that a
   reinstall keeps your objects. Deleting them also deletes every remaining
   Tenant, GPUAllocation, VPCPeering and FabricNetworkPolicy in the cluster,
   without changing ONES.

   ```sh
   kubectl delete crd tenants.ones.aviznetworks.com gpuallocations.ones.aviznetworks.com \
     vpcpeerings.ones.aviznetworks.com fabricnetworkpolicies.ones.aviznetworks.com
   kubectl delete namespace aviz-operator-system
   ```

   Keep cert-manager if other software in the cluster uses it.

## Troubleshooting

| Message or symptom | Fix |
|---|---|
| `cert-manager is required and is not installed`, or `no matches for kind "Certificate"` | Install cert-manager ([Install](#install), step 1), then run the install again. |
| `cannot re-use a name that is still in use` | The release exists. Use `helm upgrade --install` with the name and namespace that `helm list -A` shows. |
| `... exists and cannot be imported into the current release: invalid ownership metadata` | Objects from another install. If `kubectl get csv -A` shows `aviz-operator`, it came from OperatorHub: use that. Otherwise install with the release name and namespace the message names, or hand the CRDs to the new release with the commands below this table. |
| The pod is not `Running`, or a certificate is not `READY` | cert-manager must be running: `kubectl -n cert-manager get pods`. Then `kubectl -n aviz-operator-system describe certificates`. |
| `failed calling webhook` when you apply an object | The operator is not ready yet. Wait for `kubectl -n aviz-operator-system rollout status deploy/aviz-operator-controller-manager`, then apply again. |
| `the operator does not manage objects in namespace ...` | Create the object in the operator's namespace, or add the namespace to `ONES_ALLOWED_NAMESPACES` ([ONES settings](#ones-settings)) and restart the operator. |
| The log says `ONES is not configured`, or never `ONES is reachable` | Create or fix `ones-credentials` ([ONES settings](#ones-settings)), then restart the operator. |
| `x509: certificate signed by unknown authority`, or `certificate is valid for <name>, not <address>` | Set `ONES_CA_FILE` with the CA that signed ONES's certificate and use the certificate's name in `ONES_HOST`, or set `ONES_INSECURE=true` in a lab. Then restart the operator. |
| An object stays `READY False` | `kubectl describe <kind> <name>` shows ONES's answer, such as an unknown server or a server that another tenant has. Fix the file and apply it again. |
| A `FabricNetworkPolicy` turns `READY False` with reason `Drifted` | Its rules or endpoints were changed in ONES directly. `kubectl describe onp <name> -n <namespace>` lists the differences. To keep the ONES change, make the spec match it. To go back to the spec, delete the policy in ONES (not in Kubernetes), and the operator creates it again at its next check; the traffic it allows is cut until then. |
| `ONES refused to attach server ...` or `ONES refused to map GPUs ...` | ONES gives the reason, such as another tenant holding the GPUs. Free the server in ONES or take it out of the allocation. The operator tries again every 30 seconds, and the allocation's other servers are attached meanwhile. |
| A delete does not finish, or a namespace stays `Terminating` | The operator removes the object from ONES first, so it must be running, manage that namespace (`ONES_ALLOWED_NAMESPACES`) and reach ONES: `kubectl describe` shows what ONES answered. As a last resort, `kubectl patch <kind> <name> -n <namespace> --type=merge -p '{"metadata":{"finalizers":null}}'` deletes the object from Kubernetes only and leaves it in ONES. |

To hand CRDs left by another Helm release to the release you are installing,
set its name and namespace, then run:

```sh
RELEASE=aviz-operator NS=aviz-operator-system
for c in tenants gpuallocations vpcpeerings fabricnetworkpolicies; do
  kubectl annotate crd $c.ones.aviznetworks.com --overwrite \
    meta.helm.sh/release-name=$RELEASE meta.helm.sh/release-namespace=$NS
  kubectl label crd $c.ones.aviznetworks.com --overwrite app.kubernetes.io/managed-by=Helm
done
```

## OpenShift

On OpenShift, use the Red Hat certified operator. In the web console, open
**Operators > OperatorHub**, search for **Aviz Operator**, pick the one marked
**Certified** and install it into `aviz-operator-system`. OperatorHub provides
the webhook certificate, so cert-manager is not needed. Then create
`ones-credentials` as in [Install](#install), step 2, and restart the operator.

OLM, which installs operators on OpenShift, adds the operator's resources to
the built-in `admin`, `edit` and `view` roles, so every user who can edit a
project can create these objects. The operator ignores them outside the
allowed namespaces. To remove the permission, turn off OLM role aggregation
(Red Hat's bulletin [RHSB-2026-022](https://access.redhat.com/security/vulnerabilities/RHSB-2026-022)
for CVE-2026-133354) and grant the operator's own roles where they are wanted.
The Helm chart does not use OLM, and no built-in role includes these resources.

## Main values

| Value | Default | Meaning |
|---|---|---|
| `manager.image.repository` | `ghcr.io/aviznetworks/aviz-operator` | Operator image |
| `manager.image.tag` | the chart's `appVersion` (`v0.2.0`) | Image tag |
| `webhook.enabled` | `true` | Admission checks that refuse requests ONES would refuse |
| `certManager.enabled` | `true` | Certificates from cert-manager. Keep it `true`. |
| `metrics.enabled` | `true` | Prometheus metrics, including `aviz_operator_ones_up` |

The [project README](https://github.com/AvizNetworks/aviz-operator) has the
full documentation.
