# aviz-operator

A Kubernetes operator for **Aviz ONES AI** fabrics. You declare ONES tenants,
GPU server allocations and VPC peerings as Kubernetes objects, and the operator
creates, updates and deletes them in ONES Fabric Manager.

It runs on any Kubernetes cluster that can reach ONES, including OpenShift.
Red Hat certification for OperatorHub is in progress.

## Custom resources

| Kind | What it manages in ONES |
|---|---|
| `Tenant` | A tenant on a fabric |
| `GPUAllocation` | GPU servers, or individual GPUs, attached to a tenant |
| `VPCPeering` | A route leak between two VPCs, such as a tenant VPC and storage |

Every resource reports a `Ready` condition with the ONES status:
`kubectl get ot,oga,ovp -A`.

## Prerequisites

- Kubernetes 1.31 or later (tested on 1.31, 1.34 and OpenShift 5.0)
- Helm 3.8 or later
- [cert-manager](https://cert-manager.io), for the admission webhooks'
  certificate. The install below adds it; to go without it, see
  [Without cert-manager](#without-cert-manager).
- A ONES Fabric Manager the cluster can reach, and a ONES user for the
  operator. To try the operator without ONES, see
  [Try it without ONES](#try-it-without-ones).

## Where the chart is published

Every release publishes the chart in two places; the commands below use the
first, and either works:

- the OCI registry `oci://ghcr.io/aviznetworks/charts/aviz-operator`;
- the Helm repo at <https://aviznetworks.github.io/charts>:

  ```sh
  helm repo add aviz https://aviznetworks.github.io/charts
  helm install aviz-operator aviz/aviz-operator -n aviz-operator-system --wait
  ```

## Look at the chart first (optional)

```sh
helm show chart  oci://ghcr.io/aviznetworks/charts/aviz-operator
helm show values oci://ghcr.io/aviznetworks/charts/aviz-operator
helm pull        oci://ghcr.io/aviznetworks/charts/aviz-operator   # saves the .tgz
```

## Install

```sh
# 1. cert-manager, if the cluster does not have it yet
helm install cert-manager oci://quay.io/jetstack/charts/cert-manager \
  -n cert-manager --create-namespace --set crds.enabled=true --wait

# 2. ONES settings
kubectl create namespace aviz-operator-system
kubectl -n aviz-operator-system create secret generic ones-credentials \
  --from-literal=ONES_HOST=https://<ones-host> \
  --from-literal=ONES_USERNAME=<user> \
  --from-literal=ONES_PASSWORD=<password>

# 3. the operator
helm install aviz-operator oci://ghcr.io/aviznetworks/charts/aviz-operator \
  -n aviz-operator-system --wait

# 4. check it: the pod is Running and the log says "ONES is reachable"
kubectl -n aviz-operator-system get pods
kubectl -n aviz-operator-system logs deploy/aviz-operator-controller-manager | grep ONES
```

The operator reads the Secret when it starts. If you create or change it after
the install, restart the operator:
`kubectl -n aviz-operator-system rollout restart deploy/aviz-operator-controller-manager`.

If ONES uses a certificate from a private or self-signed CA, put the CA in the
Secret `ones-tls` as `ca.crt` and add
`ONES_CA_FILE=/etc/ones-tls/ca.crt` to `ones-credentials`; the chart mounts
`ones-tls` at `/etc/ones-tls`. `ONES_INSECURE=true` turns certificate
checking off and is meant for testing only.

## Example

Use your own fabric and server names, as ONES shows them.

```yaml
apiVersion: ones.aviznetworks.com/v1alpha1
kind: Tenant
metadata:
  name: tenant1
spec:
  fabric: Fab101
  description: Training cluster tenant
  maxGpusAllowed: 64
---
apiVersion: ones.aviznetworks.com/v1alpha1
kind: GPUAllocation
metadata:
  name: tenant1-servers
spec:
  tenantRef: tenant1
  scope: WholeServer
  servers:
    - name: hgx-su00-h00
```

Save it as `example.yaml`, then `kubectl apply -f example.yaml` and
`kubectl get ot,oga`. Both objects show `READY True` once ONES has configured
the tenant; if not, `kubectl describe tenant tenant1` shows what ONES said.

## Try it without ONES

The operator has a built-in simulator that keeps everything in memory, so
nothing reaches a real fabric. Use this Secret in step 2 instead:

```sh
kubectl -n aviz-operator-system create secret generic ones-credentials \
  --from-literal=ONES_SIMULATOR=true
```

The example above then becomes `READY True` within a minute.

## Without cert-manager

Turn off both the webhooks and the cert-manager resources:

```sh
helm install aviz-operator oci://ghcr.io/aviznetworks/charts/aviz-operator \
  -n aviz-operator-system --create-namespace \
  --set webhook.enabled=false --set certManager.enabled=false --wait
```

Without the webhooks, Kubernetes no longer rejects requests that ONES would
refuse; the operator reports them in the object's `Ready` condition instead.

## Main values

| Value | Default | Meaning |
|---|---|---|
| `manager.image.repository` | `ghcr.io/aviznetworks/aviz-operator` | Operator image |
| `manager.image.tag` | the chart's `appVersion` | Image tag |
| `webhook.enabled` | `true` | Admission checks that reject requests ONES would refuse |
| `certManager.enabled` | `true` | Certificates from cert-manager; set to `false` when cert-manager is not installed |
| `metrics.enabled` | `true` | Prometheus metrics, including `aviz_operator_ones_up` |

## Uninstall

Delete your Tenant, GPUAllocation and VPCPeering objects first if you want
them removed from ONES; the operator has to be running to do that. Then:

```sh
helm uninstall aviz-operator -n aviz-operator-system
```

The CRDs stay installed, and objects you did not delete keep their ONES
configuration. See the [project README](https://github.com/AvizNetworks/aviz-operator)
for the full documentation.
