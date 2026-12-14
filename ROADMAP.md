# Roadmap

| Package | Deliverable | Acceptance |
| --- | --- | --- |
| WP1 | Namespaced VM API, KubeVirt/CDI controller, Helm and OCI workflows | API integration proves protection, steady-state reconciliation, native isolation and disk retention. |
| WP2 | Three Ubuntu 24.04 guests on isolated KubeVirt infrastructure | Record creation and image import, persistent-write proof across restart, network and key-only SSH, distinct host identities, stable UIDs and controlled retirement. |
| WP3 | Read-only Virtual Machines inventory in OpenKubes Console | Existing observed-state producer and BFF expose authorized, fresh status, compute, OS, storage, IPs, namespace and infrastructure cluster. Inventory distinguishes native KubeVirt from verified OpenKubes ownership. |
| WP4 | Existing OK CLI and BYOH lifecycle on the three qualified guests | Prove native and managed stop/delete/replace paths are denied while hosts are allocated. Use the qualified CLI, existing management plane and operations. Show 1 control plane plus 2 workers, both Console inventories, protected teardown and reuse of identical VM UIDs. |
| WP5 | Console self-service | Use authenticated requests and validated infrastructure capabilities for create, start, stop and delete. Storage capabilities come from live StorageClasses and CDI StorageProfiles. |
| WP6 | Production qualification | Close BYOH protection, admission and RBAC, tenancy and quota isolation, audit, failure recovery and restart, recovery contracts and supply chain evidence. |

The qualification gate for WP2 is a named test environment with an approved isolation boundary, supported compute and storage, and a recorded baseline. Capture qualification outside the repository. Route installer packaging and BYOH enrollment through the existing OpenKubes contracts.
