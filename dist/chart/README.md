# aviz-operator

A Kubernetes operator for **Aviz ONES AI** fabrics. You declare ONES tenants,
GPU server allocations and VPC peerings as Kubernetes objects, and the operator
creates, updates and deletes them in ONES Fabric Manager.

It runs on any Kubernetes cluster that can reach ONES. On OpenShift you can
also install it from OperatorHub, where it is a Red Hat certified operator.

## Custom resources

| Kind | What it manages in ONES |
|---|---|
| `Tenant` | A tenant on a fabric |
| `GPUAllocation` | GPU servers, or individual GPUs, attached to a tenant |
| `VPCPeering` | A route leak between two VPCs, such as a tenant VPC and storage |

Every resource reports a `Ready` condition with the ONES status:
`kubectl get ot,oga,ovp -A`.

## Prerequisites

- [cert-manager](https://cert-manager.io), for the admission webhooks'
  certificate (or install with `--set webhook.enabled=false`)
- ONES Fabric Manager 4.5 or later for VPC peering
- ONES credentials in the Secret `ones-credentials`, in the release namespace

## Install

```sh
# cert-manager, if the cluster does not have it yet
helm install cert-manager oci://quay.io/jetstack/charts/cert-manager \
  -n cert-manager --create-namespace --set crds.enabled=true --wait

# ONES settings
kubectl create namespace aviz-operator-system
kubectl -n aviz-operator-system create secret generic ones-credentials \
  --from-literal=ONES_HOST=https://<ones-host> \
  --from-literal=ONES_USERNAME=<user> \
  --from-literal=ONES_PASSWORD=<password>

# the operator
helm install aviz-operator oci://ghcr.io/aviznetworks/charts/aviz-operator \
  -n aviz-operator-system --wait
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

## Main values

| Value | Default | Meaning |
|---|---|---|
| `manager.image.repository` | `ghcr.io/aviznetworks/aviz-operator` | Operator image |
| `manager.image.tag` | the chart's `appVersion` | Image tag |
| `webhook.enabled` | `true` | Admission checks that reject requests ONES would refuse |
| `certManager.enabled` | `true` | Webhook certificate from cert-manager; keep it on while the webhooks are on |
| `metrics.enabled` | `true` | Prometheus metrics, including `aviz_operator_ones_up` |

## Uninstall

```sh
helm uninstall aviz-operator -n aviz-operator-system
```

The CRDs stay installed, so your Tenant, GPUAllocation and VPCPeering objects
are kept. See the [project README](https://github.com/AvizNetworks/aviz-operator)
for the full documentation.
