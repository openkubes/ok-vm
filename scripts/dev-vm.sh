#!/usr/bin/env bash
set -euo pipefail

fail() {
  printf '%s\n' "$*" >&2
  exit 2
}

[[ ${INFRA_CONTEXT:-} =~ [^[:space:]] ]] || fail "Set INFRA_CONTEXT to a DEV kubeconfig context."
namespace=${NAMESPACE:-}
[[ ${#namespace} -le 63 && $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] ||
  fail "Set NAMESPACE to a managed DEV namespace."

kube=(kubectl --context="$INFRA_CONTEXT" --namespace="$namespace")
resource=openkubesvms.vm.openkubes.io

case "${1:-}" in
  vm-create)
    file=${VM_FILE:-}
    [[ -f $file && -r $file ]] || fail "Set VM_FILE to a readable OpenKubesVM manifest."
    # Check the client-rendered object before sending a write. Reuse the checked
    # JSON so the submitted object is the one that passed the check.
    manifest=$("${kube[@]}" create --dry-run=client -f - -o json <"$file")
    printf '%s\n' "$manifest" | python3 -c '
import json
import sys

try:
    vm = json.load(sys.stdin)
except ValueError:
    sys.exit("VM_FILE must contain a single OpenKubesVM object.")
if (
    not isinstance(vm, dict)
    or vm.get("apiVersion") != "vm.openkubes.io/v1alpha1"
    or vm.get("kind") != "OpenKubesVM"
):
    sys.exit("VM_FILE must contain a single vm.openkubes.io/v1alpha1 OpenKubesVM.")
'
    "${kube[@]}" create -f - <<<"$manifest"
    ;;
  vm-list)
    "${kube[@]}" get "$resource"
    ;;
  vm-delete)
    name=${NAME:-}
    [[ ${#name} -le 58 && $name =~ ^[a-z]([-a-z0-9]*[a-z0-9])?$ ]] ||
      fail "Set NAME to an OpenKubesVM name."
    exec python3 scripts/dev-vm-delete.py "$INFRA_CONTEXT" "$namespace" "$name"
    ;;
  vm-get|vm-start|vm-stop|vm-wait)
    vm=${VM:-}
    [[ ${#vm} -le 58 && $vm =~ ^[a-z]([-a-z0-9]*[a-z0-9])?$ ]] ||
      fail "Set VM to an OpenKubesVM name."
    case "$1" in
      vm-get)
        "${kube[@]}" get "$resource" "$vm" -o yaml
        ;;
      vm-start|vm-stop)
        power=Stopped
        if [[ $1 == vm-start ]]; then
          power=Running
        fi
        "${kube[@]}" patch "$resource" "$vm" --type=merge -p "{\"spec\":{\"powerState\":\"$power\"}}"
        ;;
      vm-wait)
        condition=${WAIT_FOR:-Ready}
        case "$condition" in
          Ready|Stopped) ;;
          *) fail "Set WAIT_FOR to Ready or Stopped." ;;
        esac
        timeout=${WAIT_TIMEOUT:-10m}
        [[ $timeout != -* ]] || fail "Set WAIT_TIMEOUT to a non-negative kubectl duration."
        "${kube[@]}" wait "$resource/$vm" --for="condition=$condition" --timeout="$timeout"
        ;;
    esac
    ;;
  *)
    fail "Use a DEV VM target from the Makefile."
    ;;
esac
