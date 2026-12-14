# OpenKubes Virtual Machines

OK-VM reconciles namespaced `OpenKubesVM` resources into KubeVirt virtual machines and CDI root disks. VMs are independent infrastructure resources with their own lifecycle. See the [API and ownership decisions](docs/architecture.md) and [roadmap](ROADMAP.md).

## Installation

Use an infrastructure cluster with Kubernetes 1.30 or later, KubeVirt, CDI, and a working [ok-storage](https://github.com/openkubes/ok-storage) class. Select the corresponding KubeVirt/CDI combination for the cluster version. The operator observes only the namespaces named in the chart. Create them before installing.

```bash
kubectl --context "$INFRA_CONTEXT" create namespace vm-lab
helm --kube-context "$INFRA_CONTEXT" upgrade --install ok-vm oci://ghcr.io/openkubes/charts/ok-vm \
  --version 0.1.0 --namespace ok-vm-system --create-namespace \
  --set 'managedNamespaces[0]=vm-lab'
```

The OCI command requires a published release. To use a development image from an accessible registry, install `./charts/ok-vm` with `--set image.repository=REGISTRY/IMAGE --set image.digest=sha256:DIGEST` in place of the OCI chart and version. Helm installs the CRD on initial installation. Upgrading its schema requires explicitly applying the new chart CRD before upgrading the controller.

## Ubuntu VM

Provide a public SSH key file. The optional third argument selects `amd64` or `arm64`. The fourth argument selects a stable StorageClass from [ADR-Platform-009](https://github.com/openkubes/openkubes/blob/main/architecture/decisions/ADR-Platform-009-storage-contract.md).

| StorageClass | VM use |
| --- | --- |
| `ok-storage-block` | Default persistent disk, ReadWriteOnce. |
| `ok-storage-shared` | Persistent shared disk, ReadWriteMany. It satisfies the storage prerequisite for live migration. |
| `ok-storage-local` | Explicit opt-in for reproducible data. This node-local disk has no replica or node-failure recovery guarantee. |

The controller checks the selected StorageClass and the CDI StorageProfile for compatible access and volume modes. The persistent classes must also advertise expansion and a Retain reclaim policy. Volume replication and snapshot/restore qualification belong to the ok-storage deployment. An unavailable or incompatible class prevents provisioning or power-on and is reported in `StorageReady`. See [the example manifest](examples/ubuntu-2404.yaml).

### GPU-node qualification

The [OK-136 development profile](https://github.com/openkubes/ok-cluster/blob/main/docs/adoption/OK-136/ok-iot-runbook.md) pins an amd64 VM to `ok-gpu`. Its existing `ok-storage-block-gpu-test` class keeps one replica on the `openkubes-gpu-demo` Longhorn node. Verify the node tag, available capacity and CDI access modes before use. A node or disk failure can make the VM and its data unavailable. The class uses a Delete reclaim policy when the claim is removed.

Enable the Helm value `gpuQualificationNamespace` for one managed test namespace. Each VM must explicitly set `spec.schedulingProfile: ok-gpu-single-replica` and `spec.storage.storageClass: ok-storage-block-gpu-test`. Use the default `ok-storage-block` contract for replicated-storage acceptance.

```bash
./examples/render-ubuntu.sh ubuntu-demo "$HOME/.ssh/id_ed25519.pub" |
  kubectl --context "$INFRA_CONTEXT" -n vm-lab apply -f -
kubectl --context "$INFRA_CONTEXT" -n vm-lab patch okvm ubuntu-demo --type=merge \
  -p '{"spec":{"powerState":"Running"}}'
kubectl --context "$INFRA_CONTEXT" -n vm-lab wait okvm/ubuntu-demo --for=condition=Ready --timeout=10m
virtctl --context "$INFRA_CONTEXT" -n vm-lab ssh ubuntu@vm/ubuntu-demo
```

The `Pod` profile uses masquerade and exposes SSH through authorized KubeVirt access. The NoCloud seed configures IPv4 DHCP on the guest virtio interface. Each cloud-init boot identity uses the VM name as hostname and generates SSH host keys on first boot. Keep a separate known-hosts file when qualifying disposable guests.

To remove the VM, request `Stopped`, explicitly set `deletionProtection: false`, wait for the current generation's `Stopped=True` condition, then use `kubectl delete okvm`. The DataVolume and PVC stay in the namespace for operator recovery. Name reuse is blocked while the retained disk occupies that VM name. Treat namespace deletion and removal of retained storage as separate data-destruction operations.

### Protect BYOH VM identities

Before enrollment, configure the guest network and record the UIDs of each ready VM, VMI, launcher and root disk. Enable the Helm values `byohProtection.namespace` and `byohProtection.names` for exactly that group of guests. Set `byohProtection.kubevirtNamespace` if KubeVirt uses a different namespace. Verify server-side denial of native halt, delete, eviction and replacement before handing the guests to BYOH.

The admission policies hold the VM intent, native VM and VMI, root storage, and launcher in place regardless of controller availability. Automatic replacement is suspended while a guest is allocated. Give the enrollment operator only the permissions needed for enrollment and keep admission configuration under infrastructure administrator control. Verify that BYOH has released the hosts and completed cluster teardown before releasing the protection.

## Development

Run `make generate test build` and `make integration` with Go, Helm and the Kubernetes API test binaries. The integration suite uses a disposable API server to exercise the generated CRD, the installed admission policy, and the reconciler. Guest boot, CDI import and networking require live qualification.
