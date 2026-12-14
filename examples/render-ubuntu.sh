#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 2 || $# -gt 4 ]]; then
  printf 'Usage: %s VM_NAME SSH_PUBLIC_KEY_FILE [amd64|arm64] [ok-storage-block|ok-storage-shared|ok-storage-local]\n' "$0" >&2
  exit 2
fi
ssh-keygen -l -f "$2" >/dev/null
python3 - "$1" "$2" "${3:-amd64}" "${4:-ok-storage-block}" <<'PY'
import json
from pathlib import Path
import sys

name, key_file, arch, storage_class = sys.argv[1:]
images = {"amd64": "Ubuntu2404AMD64", "arm64": "Ubuntu2404ARM64"}
if arch not in images:
    sys.exit("Select amd64 or arm64.")
if storage_class not in ("ok-storage-block", "ok-storage-shared", "ok-storage-local"):
    sys.exit("Select a stable ok-storage class.")
if storage_class == "ok-storage-local":
    print("ok-storage-local is node-local and non-replicated. Use it for reproducible data.", file=sys.stderr)
key = Path(key_file).read_text().strip()
if "\n" in key or "\r" in key or not key.startswith(("ssh-ed25519 ", "ssh-rsa ", "ecdsa-sha2-nistp")):
    sys.exit("Supply a file containing one OpenSSH public key.")
json.dump({
    "apiVersion": "vm.openkubes.io/v1alpha1",
    "kind": "OpenKubesVM",
    "metadata": {"name": name},
    "spec": {
        "image": images[arch],
        "compute": {"vcpu": 2, "memoryMiB": 2048},
        "storage": {"storageClass": storage_class, "sizeGiB": 20},
        "ssh": {"publicKeys": [key]},
        "powerState": "Stopped",
        "deletionProtection": True,
    },
}, sys.stdout, indent=2)
print()
PY
