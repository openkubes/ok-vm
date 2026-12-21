GO ?= go
HELM ?= helm
CONTROLLER_GEN = $(GO) run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.20.1
SETUP_ENVTEST = $(GO) run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.0.0-20261123162629-03342ca942bc

.PHONY: generate test integration build
generate:
	$(CONTROLLER_GEN) object paths=./api/...
	$(CONTROLLER_GEN) crd paths=./api/... output:crd:artifacts:config=charts/ok-vm/crds

test:
	$(GO) test -timeout=90s ./...

integration:
	mkdir -p bin
	$(HELM) template ok-vm charts/ok-vm --namespace ok-vm-system --set 'managedNamespaces[0]=ok-vm-test' -s templates/delete-policy.yaml > bin/delete-policy.yaml
	$(HELM) template ok-vm charts/ok-vm --namespace ok-vm-system --set 'managedNamespaces[0]=ok-vm-test' --set byohProtection.namespace=ok-vm-test --set 'byohProtection.names={enrolled,enrolled-missing}' -s templates/byoh-protection.yaml > bin/byoh-protection.yaml
	$(HELM) template ok-vm charts/ok-vm --namespace ok-vm-system --set 'managedNamespaces[0]=ok-vm-test' --set byohProtection.namespace=ok-vm-test --set 'byohProtection.names={enrolled-missing}' -s templates/byoh-protection.yaml > bin/byoh-protection-release.yaml
	assets="$$($(SETUP_ENVTEST) use 1.35.0 -p path)" && \
		KUBEBUILDER_ASSETS="$$assets" OK_VM_TEST_POLICY="$(CURDIR)/bin/delete-policy.yaml" \
		OK_VM_TEST_BYOH_POLICY="$(CURDIR)/bin/byoh-protection.yaml" \
		OK_VM_TEST_BYOH_RELEASE="$(CURDIR)/bin/byoh-protection-release.yaml" \
		python3 scripts/test-process-group.py 120 $(GO) test -tags=integration -timeout=90s -count=1 -v ./internal/controller

build:
	$(GO) build -trimpath -o bin/manager ./cmd/manager

.PHONY: vm-create vm-list vm-get vm-start vm-stop vm-wait vm-delete
vm-create vm-list vm-get vm-start vm-stop vm-wait vm-delete:
	@bash scripts/dev-vm.sh $@
