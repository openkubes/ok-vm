#!/usr/bin/env python3
"""Teardown of an OK-VM in a DEV namespace through the installed APIs."""

import json
import subprocess
import sys
import time


VM = "openkubesvms.vm.openkubes.io"
DV = "datavolumes.cdi.kubevirt.io"
PVC = "persistentvolumeclaims"
CONFIGMAP = "configmaps"
NATIVE = "virtualmachines.kubevirt.io"
INSTANCE = "virtualmachineinstances.kubevirt.io"
PV = "persistentvolumes"
POD = "pods"
API = {
    VM: "/apis/vm.openkubes.io/v1alpha1",
    DV: "/apis/cdi.kubevirt.io/v1beta1",
    PVC: "/api/v1",
    CONFIGMAP: "/api/v1",
}
STORAGE = (DV, PVC)
RESOURCES = (VM, NATIVE, INSTANCE, DV, PVC, PV, POD)
RECORD = "vm.openkubes.io/dev-teardown"
RETAINED_UID = "vm.openkubes.io/retained-for-uid"
RETAINED_NAME = "vm.openkubes.io/retained-for-name"


def meta(obj):
    return obj["metadata"]


def owner(api_version, kind, name, uid):
    return (api_version, kind, name, uid)


def owners(obj):
    return {
        owner(ref["apiVersion"], ref["kind"], ref["name"], ref["uid"])
        for ref in meta(obj).get("ownerReferences", [])
    }


def volume_names(spec, status):
    volumes = list(spec.get("volumes", []))
    for request in status.get("volumeRequests", []):
        volumes.append(request.get("addVolumeOptions", {}).get("volumeSource", {}))
    for volume in volumes:
        yield volume.get("dataVolume", {}).get("name")
        yield volume.get("persistentVolumeClaim", {}).get("claimName")
        yield volume.get("ephemeral", {}).get("persistentVolumeClaim", {}).get("claimName")
        yield volume.get("memoryDump", {}).get("claimName")


class Teardown:
    def __init__(self, context, namespace, name):
        self.namespace = namespace
        self.name = name
        self.root = name + "-root"
        self.record = name + ".ok-vm-teardown"
        self.command = ["kubectl", "--context=" + context, "--namespace=" + namespace]
        self.deadline = time.monotonic() + 600

    def request(self, *args, body=None):
        remaining = self.deadline - time.monotonic()
        if remaining <= 0:
            raise RuntimeError("Timed out waiting for teardown. Rerun the same command to resume.")
        result = subprocess.run(
            [*self.command, "--request-timeout=15s", *args],
            input=json.dumps(body) if body is not None else "",
            text=True,
            capture_output=True,
            timeout=min(remaining, 20),
            check=False,
        )
        if result.returncode:
            raise RuntimeError(result.stderr.strip() or f"kubectl {args[0]} failed")
        return json.loads(result.stdout) if result.stdout.strip() else None

    def get(self, resource, name):
        return self.request("get", resource, name, "--ignore-not-found", "-o", "json")

    def items(self, resource, all_namespaces=False):
        flags = ["--all-namespaces"] if all_namespaces else []
        return self.request("get", resource, "-o", "json", *flags)["items"]

    def patch_vm(self, vm, **spec):
        patch = {"metadata": {"resourceVersion": meta(vm)["resourceVersion"]}, "spec": spec}
        return self.request("patch", VM, self.name, "--type=merge", "-p", json.dumps(patch), "-o", "json")

    def delete(self, resource, obj):
        info = meta(obj)
        if info.get("deletionTimestamp"):
            return
        path = f"{API[resource]}/namespaces/{self.namespace}/{resource.split('.')[0]}/{info['name']}"
        options = {
            "apiVersion": "v1",
            "kind": "DeleteOptions",
            "propagationPolicy": "Background",
            "preconditions": {"uid": info["uid"], "resourceVersion": info["resourceVersion"]},
        }
        try:
            self.request("delete", "--raw=" + path, "-f", "-", body=options)
        except RuntimeError:
            if self.get(resource, info["name"]) is not None:
                raise

    def remember(self, identities, resource, obj):
        info = meta(obj)
        previous = identities[resource].setdefault(info["name"], info["uid"])
        if previous != info["uid"]:
            raise RuntimeError(f"{resource}/{info['name']} changed identity")

    def current(self, identities, resource, name):
        obj = self.get(resource, name)
        if obj and meta(obj)["uid"] != identities[resource][name]:
            raise RuntimeError(f"{resource}/{name} changed identity")
        return obj

    def stopped(self, identities):
        while vm := self.current(identities, VM, self.name):
            if vm["spec"]["powerState"] != "Stopped":
                raise RuntimeError("Desired VM power changed during teardown")
            if any(
                cond["type"] == "Stopped" and cond["status"] == "True"
                and cond.get("observedGeneration") == meta(vm)["generation"]
                for cond in vm.get("status", {}).get("conditions", [])
            ):
                return vm
            time.sleep(1)
        return None

    def inspect(self, ids, vm):
        vm_uid = ids[VM][self.name]
        vm_owner = owner("vm.openkubes.io/v1alpha1", "OpenKubesVM", self.name, vm_uid)
        native = self.get(NATIVE, self.name)
        instance = self.get(INSTANCE, self.name)
        for obj, resource, kind, parent in (
            (native, NATIVE, "VirtualMachine", vm_owner),
            (instance, INSTANCE, "VirtualMachineInstance",
             owner("kubevirt.io/v1", "VirtualMachine", self.name, meta(native)["uid"]) if native else None),
        ):
            if obj:
                if owners(obj) != {parent}:
                    raise RuntimeError(f"Cannot verify ownership of {resource}/{self.name}")
                self.remember(ids, resource, obj)

        status = vm.get("status", {}) if vm else {}
        for resource, name, status_key in (
            (NATIVE, self.name, "virtualMachineUID"),
            (DV, self.root, "rootVolumeUID"),
            (PVC, self.root, "rootPVCUID"),
        ):
            known = ids[resource].get(name)
            if value := status.get(status_key):
                if known and known != value:
                    raise RuntimeError(f"{resource}/{name} differs from the UID recorded by OK-VM")
                ids[resource][name] = value

        parents = {vm_owner}
        for resource, kind in ((NATIVE, "VirtualMachine"), (INSTANCE, "VirtualMachineInstance")):
            for name, uid in ids[resource].items():
                parents.add(owner("kubevirt.io/v1", kind, name, uid))

        live = {DV: {}, PVC: {}}
        claim_parents = set(parents)
        for dv in self.items(DV):
            info = meta(dv)
            name = info["name"]
            annotations = info.get("annotations", {})
            retained = annotations.get(RETAINED_UID) == vm_uid and annotations.get(RETAINED_NAME) == self.name
            refs = owners(dv)
            if (retained and not refs) or (len(refs) == 1 and refs <= parents):
                self.remember(ids, DV, dv)
                live[DV][name] = dv
            elif name == self.root or name in ids[DV] or refs & parents or retained:
                raise RuntimeError(f"Cannot prove exclusive ownership of DataVolume/{name}")
        claim_parents.update(owner("cdi.kubevirt.io/v1beta1", "DataVolume", name, uid) for name, uid in ids[DV].items())

        for claim in self.items(PVC):
            name = meta(claim)["name"]
            refs = owners(claim)
            if len(refs) == 1 and refs <= claim_parents:
                self.remember(ids, PVC, claim)
                live[PVC][name] = claim
                if pv_name := claim["spec"].get("volumeName"):
                    self.inspect_pv(ids, claim, pv_name)
            elif name == self.root or name in ids[PVC] or refs & claim_parents:
                raise RuntimeError(f"Cannot prove exclusive ownership of PVC/{name}")

        self.check_consumers(ids, claim_parents)
        return live

    def inspect_pv(self, ids, claim, name):
        pv = self.get(PV, name)
        if pv is None and meta(claim).get("deletionTimestamp"):
            return
        info = meta(claim)
        ref = pv["spec"].get("claimRef", {}) if pv else {}
        if (ref.get("namespace"), ref.get("name"), ref.get("uid")) != (self.namespace, info["name"], info["uid"]):
            raise RuntimeError(f"Cannot verify the binding of PV/{name}")
        if pv["spec"].get("persistentVolumeReclaimPolicy") != "Delete":
            raise RuntimeError(f"PV/{name} requires reclaim policy Delete for complete DEV disk teardown")
        self.remember(ids, PV, pv)

    def check_consumers(self, ids, claim_parents):
        disks = set(ids[DV]) | set(ids[PVC])
        if not disks and not ids[NATIVE] and not ids[INSTANCE]:
            return
        claims = {
            owner("v1", "PersistentVolumeClaim", name, uid) for name, uid in ids[PVC].items()
        }
        for resource in (NATIVE, INSTANCE, POD):
            for obj in self.items(resource):
                refs = owners(obj)
                if resource != POD and meta(obj)["uid"] in ids[resource].values():
                    continue
                if resource == POD and len(refs) == 1 and refs <= claim_parents | claims:
                    self.remember(ids, POD, obj)
                    continue
                spec = obj.get("spec", {})
                if resource == NATIVE:
                    spec = (spec.get("template") or {}).get("spec", {})
                if disks.intersection(volume_names(spec, obj.get("status", {}))):
                    raise RuntimeError(f"{resource}/{meta(obj)['name']} also references a VM disk")

        if not disks:
            return
        # A PVC is mounted in its own namespace, but CDI and PVC clone sources
        # can refer to it across namespace boundaries.
        for dv in self.items(DV, all_namespaces=True):
            if meta(dv)["uid"] not in ids[DV].values():
                source = (dv.get("spec", {}).get("source") or {}).get("pvc") or {}
                if (source.get("namespace") or meta(dv)["namespace"]) == self.namespace and source.get("name") in disks:
                    raise RuntimeError(f"DataVolume/{meta(dv)['name']} clones a VM disk")
        for claim in self.items(PVC, all_namespaces=True):
            if meta(claim)["uid"] not in ids[PVC].values():
                spec = claim.get("spec", {})
                for field in ("dataSource", "dataSourceRef"):
                    source = spec.get(field) or {}
                    if (source.get("kind") == "PersistentVolumeClaim" and
                            (source.get("namespace") or meta(claim)["namespace"]) == self.namespace and
                            source.get("name") in disks):
                        raise RuntimeError(f"PVC/{meta(claim)['name']} clones a VM disk")

    def persist(self, receipt, ids):
        encoded = json.dumps(ids, sort_keys=True)
        if receipt and receipt["data"]["identities"] == encoded:
            return receipt
        if not receipt:
            receipt = {
                "apiVersion": "v1",
                "kind": "ConfigMap",
                "metadata": {"name": self.record, "annotations": {RECORD: "v1"}},
            }
            action = "create"
        else:
            action = "replace"
        receipt["data"] = {"identities": encoded}
        return self.request(action, "-f", "-", "-o", "json", body=receipt)

    def wait_gone(self, ids, *resources):
        while any(self.current(ids, resource, name) for resource in resources for name in ids[resource]):
            time.sleep(1)

    def run(self):
        receipt = self.get(CONFIGMAP, self.record)
        vm = self.get(VM, self.name)
        if receipt:
            if meta(receipt).get("annotations", {}).get(RECORD) != "v1":
                raise RuntimeError(f"ConfigMap/{self.record} is not an OK-VM teardown record")
            ids = json.loads(receipt["data"]["identities"])
            if (set(ids) != set(RESOURCES) or set(ids[VM]) != {self.name} or
                    any(set(ids[resource]) - {self.name} for resource in (NATIVE, INSTANCE))):
                raise RuntimeError("Invalid OK-VM teardown record")
            vm = self.current(ids, VM, self.name)
        elif vm:
            ids = {resource: {} for resource in RESOURCES}
            self.remember(ids, VM, vm)
        else:
            if self.get(DV, self.root) or self.get(PVC, self.root):
                raise RuntimeError("VM is absent and its former disk has no verified teardown record")
            print(f"{self.namespace}/{self.name} is already absent.")
            return

        live = self.inspect(ids, vm)
        if not receipt and vm and vm.get("status", {}).get("rootPVCUID") and self.root not in live[PVC]:
            raise RuntimeError("The recorded root PVC is already missing. Cannot verify its backing disk.")
        if vm and not meta(vm).get("deletionTimestamp"):
            if vm["spec"]["powerState"] != "Stopped":
                self.patch_vm(vm, powerState="Stopped")
            vm = self.stopped(ids)
            if vm and vm["spec"].get("deletionProtection", True):
                self.inspect(ids, vm)
                self.patch_vm(vm, deletionProtection=False)
                vm = self.stopped(ids)

        self.inspect(ids, vm)
        receipt = self.persist(receipt, ids)
        if vm:
            self.delete(VM, vm)

        self.wait_gone(ids, VM, NATIVE, INSTANCE)
        live = self.inspect(ids, None)
        receipt = self.persist(receipt, ids)
        for resource in STORAGE:
            for disk in live[resource].values():
                self.delete(resource, disk)
        self.wait_gone(ids, DV, PVC, PV, POD)
        self.delete(CONFIGMAP, receipt)
        self.wait_gone({CONFIGMAP: {self.record: meta(receipt)["uid"]}}, CONFIGMAP)
        print(f"Deleted {self.namespace}/{self.name} and its exclusively owned disks.")


if __name__ == "__main__":
    try:
        Teardown(*sys.argv[1:]).run()
    except (RuntimeError, ValueError, KeyError, subprocess.TimeoutExpired) as exc:
        sys.exit(f"vm-delete: {exc}")
