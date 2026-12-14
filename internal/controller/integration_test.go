//go:build integration

package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/utils/ptr"
	virt "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	vmv1 "github.com/openkubes/ok-vm/api/v1alpha1"
)

func TestAPIAndReconciliation(t *testing.T) {
	env := &envtest.Environment{
		UseExistingCluster:       ptr.To(false),
		CRDDirectoryPaths:        []string{"testdata", filepath.Join("..", "..", "charts", "ok-vm", "crds")},
		ErrorIfCRDPathMissing:    true,
		BinaryAssetsDirectory:    os.Getenv("KUBEBUILDER_ASSETS"),
		ControlPlaneStartTimeout: 20 * time.Second,
		ControlPlaneStopTimeout:  10 * time.Second,
	}
	config, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	defer cancel()

	scheme := runtime.NewScheme()
	for _, register := range []func(*runtime.Scheme) error{corev1.AddToScheme, storagev1.AddToScheme, vmv1.AddToScheme, virt.AddToScheme, cdi.AddToScheme} {
		must(t, register(scheme))
	}
	api, err := client.New(config, client.Options{Scheme: scheme})
	must(t, err)
	must(t, api.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ok-vm-test"}}))
	installPolicy(t, ctx, api)
	createStorage := func(t *testing.T, name vmv1.StorageClass, access corev1.PersistentVolumeAccessMode, expansion bool) {
		t.Helper()
		class := &storagev1.StorageClass{
			ObjectMeta:           metav1.ObjectMeta{Name: string(name)},
			Provisioner:          "storage.test.example/example",
			AllowVolumeExpansion: ptr.To(expansion),
			ReclaimPolicy:        ptr.To(corev1.PersistentVolumeReclaimRetain),
		}
		must(t, api.Create(ctx, class))
		profile := &cdi.StorageProfile{ObjectMeta: metav1.ObjectMeta{Name: class.Name}}
		must(t, api.Create(ctx, profile))
		profile.Status = cdi.StorageProfileStatus{
			StorageClass: &class.Name, Provisioner: &class.Provisioner,
			ClaimPropertySets: []cdi.ClaimPropertySet{{AccessModes: []corev1.PersistentVolumeAccessMode{access}}},
		}
		must(t, api.Status().Update(ctx, profile))
	}
	createStorage(t, vmv1.StorageBlock, corev1.ReadWriteOnce, true)
	r := &Reconciler{Client: api, Reader: api}
	reconcile := func(t *testing.T, vm *vmv1.OpenKubesVM) {
		t.Helper()
		for i := 0; i < 8; i++ {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(vm)})
			must(t, err)
		}
		must(t, api.Get(ctx, client.ObjectKeyFromObject(vm), vm))
	}

	t.Run("GPU qualification requires explicit namespace and profile", func(t *testing.T) {
		vm := sampleVM("gpu-development")
		vm.Spec.SchedulingProfile = vmv1.SchedulingGPUSingleReplica
		if err := api.Create(ctx, vm); !apierrors.IsInvalid(err) {
			t.Fatalf("the profile alone must be rejected, got %v", err)
		}
		vm.Spec.Storage.StorageClass = vmv1.StorageGPUTest
		vm.Spec.SchedulingProfile = ""
		if err := api.Create(ctx, vm); !apierrors.IsInvalid(err) {
			t.Fatalf("the class alone must be rejected, got %v", err)
		}
		vm.Spec.SchedulingProfile = vmv1.SchedulingGPUSingleReplica
		must(t, api.Create(ctx, vm))
		key := client.ObjectKey{Namespace: vm.Namespace, Name: "gpu-development-root"}
		volume := &cdi.DataVolume{}

		r.GPUQualificationNamespace = "some-other-namespace"
		t.Cleanup(func() { r.GPUQualificationNamespace = "" })
		reconcile(t, vm)
		wantMissing(t, api.Get(ctx, key, volume))
		if condition := meta.FindStatusCondition(vm.Status.Conditions, conditionStorage); condition == nil ||
			condition.Reason != "QualificationProfileDisabled" {
			t.Fatalf("expected a disabled profile, got %+v", condition)
		}

		r.GPUQualificationNamespace = vm.Namespace
		class := &storagev1.StorageClass{
			ObjectMeta: metav1.ObjectMeta{Name: string(vmv1.StorageGPUTest), Labels: map[string]string{
				"openkubes.io/high-availability": "false", "openkubes.io/lifecycle": "demo",
			}},
			Provisioner:   "driver.longhorn.io",
			Parameters:    map[string]string{"numberOfReplicas": "1", "nodeSelector": "openkubes-gpu-demo"},
			ReclaimPolicy: ptr.To(corev1.PersistentVolumeReclaimDelete),
		}
		must(t, api.Create(ctx, class))
		profile := &cdi.StorageProfile{ObjectMeta: metav1.ObjectMeta{Name: class.Name}}
		must(t, api.Create(ctx, profile))
		profile.Status = cdi.StorageProfileStatus{
			StorageClass: &class.Name, Provisioner: &class.Provisioner,
			ClaimPropertySets: []cdi.ClaimPropertySet{{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}}},
		}
		must(t, api.Status().Update(ctx, profile))
		reconcile(t, vm)
		must(t, api.Get(ctx, key, volume))
		native := &virt.VirtualMachine{}
		must(t, api.Get(ctx, client.ObjectKeyFromObject(vm), native))
		if got := native.Spec.Template.Spec.NodeSelector[hostnameLabel]; got != gpuQualificationNode {
			t.Fatalf("GPU qualification VM selected %q", got)
		}
		if got := ptr.Deref(volume.Spec.Storage.StorageClassName, ""); got != string(vmv1.StorageGPUTest) {
			t.Fatalf("GPU qualification disk selected %q", got)
		}
	})

	t.Run("protected lifecycle and retained disk", func(t *testing.T) {
		vm := sampleVM("demo")
		must(t, api.Create(ctx, vm))
		if vm.Spec.PowerState != vmv1.Stopped || !ptr.Deref(vm.Spec.DeletionProtection, false) ||
			vm.Spec.Storage.StorageClass != vmv1.StorageBlock {
			t.Fatalf("unexpected API defaults: %+v", vm.Spec)
		}
		edited := vm.DeepCopy()
		edited.Spec.Storage.SizeGiB++
		if err := api.Update(ctx, edited); !apierrors.IsInvalid(err) {
			t.Fatalf("disk resize should be rejected, got %v", err)
		}
		reconcile(t, vm)

		key := client.ObjectKeyFromObject(vm)
		native := &virt.VirtualMachine{}
		must(t, api.Get(ctx, key, native))
		volume := &cdi.DataVolume{}
		volumeKey := client.ObjectKey{Namespace: vm.Namespace, Name: "demo-root"}
		must(t, api.Get(ctx, volumeKey, volume))
		if vm.Status.RootVolumeUID != string(volume.UID) || vm.Status.VirtualMachineUID != string(native.UID) ||
			!matchesStrategy(native, virt.RunStrategyHalted) || len(volume.OwnerReferences) != 0 ||
			len(native.Spec.Template.Spec.NodeSelector) != 0 ||
			!meta.IsStatusConditionTrue(vm.Status.Conditions, conditionStopped) ||
			volume.Spec.Storage == nil || ptr.Deref(volume.Spec.Storage.StorageClassName, "") != string(vmv1.StorageBlock) ||
			len(volume.Spec.Storage.AccessModes) != 1 || volume.Spec.Storage.AccessModes[0] != corev1.ReadWriteOnce {
			t.Fatalf("unexpected initial VM and disk state: %+v", vm.Status)
		}
		if err := api.Delete(ctx, vm); !apierrors.IsInvalid(err) && !apierrors.IsForbidden(err) {
			t.Fatalf("protected deletion should be denied by admission, got %v", err)
		}

		claim := &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name: volume.Name, Namespace: volume.Namespace,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(volume, cdi.SchemeGroupVersion.WithKind("DataVolume"))},
			},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				Resources:   volume.Spec.Storage.Resources,
			},
		}
		must(t, api.Create(ctx, claim))
		claim.Status.Phase = corev1.ClaimBound
		must(t, api.Status().Update(ctx, claim))
		volume.Status.Phase = cdi.Succeeded
		must(t, api.Status().Update(ctx, volume))
		vm.Spec.PowerState = vmv1.Running
		must(t, api.Update(ctx, vm))
		reconcile(t, vm)

		live := &virt.VirtualMachine{}
		must(t, api.Get(ctx, key, live))
		if live.UID != native.UID || !matchesStrategy(live, virt.RunStrategyAlways) ||
			vm.Status.RootPVCUID != string(claim.UID) || !meta.IsStatusConditionTrue(vm.Status.Conditions, conditionStorage) {
			t.Fatalf("start changed a resource identity or missed storage readiness: %+v", vm.Status)
		}
		revision := live.ResourceVersion
		statusRevision := vm.ResourceVersion
		reconcile(t, vm)
		must(t, api.Get(ctx, key, live))
		if live.ResourceVersion != revision || vm.ResourceVersion != statusRevision {
			t.Fatal("steady-state reconciliation wrote the VM or parent status")
		}
		vm.Spec.PowerState = vmv1.Stopped
		vm.Spec.DeletionProtection = ptr.To(false)
		must(t, api.Update(ctx, vm))
		if err := api.Delete(ctx, vm); !apierrors.IsInvalid(err) && !apierrors.IsForbidden(err) {
			t.Fatalf("stale observation should block deletion, got %v", err)
		}
		reconcile(t, vm)
		must(t, api.Get(ctx, key, live))
		if live.UID != native.UID || !matchesStrategy(live, virt.RunStrategyHalted) {
			t.Fatal("stop replaced the VirtualMachine or failed to halt it")
		}
		must(t, api.Delete(ctx, vm))
		for i := 0; i < 3; i++ {
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
			must(t, err)
		}
		wantMissing(t, api.Get(ctx, key, vm))
		wantMissing(t, api.Get(ctx, key, live))
		must(t, api.Get(ctx, volumeKey, volume))
		must(t, api.Get(ctx, volumeKey, claim))
		if string(volume.UID) != vm.Status.RootVolumeUID || string(claim.UID) != vm.Status.RootPVCUID {
			t.Fatal("managed VM deletion did not retain the original disk")
		}
	})

	t.Run("requires compatible contract capabilities and never falls back to local", func(t *testing.T) {
		vm := sampleVM("shared")
		vm.Spec.Storage.StorageClass = vmv1.StorageShared
		must(t, api.Create(ctx, vm))
		key := client.ObjectKey{Namespace: vm.Namespace, Name: rootVolumeName(vm)}
		reconcile(t, vm)
		assertStorageReason(t, vm, "StorageClassUnavailable")
		wantMissing(t, api.Get(ctx, key, &cdi.DataVolume{}))

		createStorage(t, vmv1.StorageShared, corev1.ReadWriteOnce, true)
		reconcile(t, vm)
		assertStorageReason(t, vm, "StorageProfileIncompatible")
		wantMissing(t, api.Get(ctx, key, &cdi.DataVolume{}))

		profile := &cdi.StorageProfile{}
		must(t, api.Get(ctx, client.ObjectKey{Name: string(vmv1.StorageShared)}, profile))
		profile.Status.ClaimPropertySets[0].AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
		must(t, api.Status().Update(ctx, profile))
		reconcile(t, vm)
		volume := &cdi.DataVolume{}
		must(t, api.Get(ctx, key, volume))
		if ptr.Deref(volume.Spec.Storage.StorageClassName, "") != string(vmv1.StorageShared) ||
			len(volume.Spec.Storage.AccessModes) != 1 || volume.Spec.Storage.AccessModes[0] != corev1.ReadWriteMany {
			t.Fatalf("shared class did not request RWX: %+v", volume.Spec.Storage)
		}

		createStorage(t, vmv1.StorageLocal, corev1.ReadWriteOnce, false)
		local := sampleVM("local")
		local.Spec.Storage.StorageClass = vmv1.StorageLocal
		must(t, api.Create(ctx, local))
		reconcile(t, local)
		dv := &cdi.DataVolume{}
		must(t, api.Get(ctx, client.ObjectKey{Namespace: local.Namespace, Name: rootVolumeName(local)}, dv))
		if ptr.Deref(dv.Spec.Storage.StorageClassName, "") != string(vmv1.StorageLocal) {
			t.Fatal("explicit local class did not reach CDI")
		}
		experimental := sampleVM("unsupported")
		experimental.Spec.Storage.StorageClass = "ok-storage-local-quota"
		if err := api.Create(ctx, experimental); !apierrors.IsInvalid(err) {
			t.Fatalf("experimental class should be rejected by the schema, got %v", err)
		}
	})

	t.Run("native VM is never adopted", func(t *testing.T) {
		vm := sampleVM("existing")
		native := makeVM(vm, "amd64", "")
		must(t, api.Create(ctx, native))
		must(t, api.Create(ctx, vm))
		reconcile(t, vm)
		check := &virt.VirtualMachine{}
		must(t, api.Get(ctx, client.ObjectKeyFromObject(vm), check))
		ready := meta.FindStatusCondition(vm.Status.Conditions, conditionReady)
		if ready == nil || ready.Reason != "VirtualMachineConflict" || len(check.OwnerReferences) != 0 ||
			check.ResourceVersion != native.ResourceVersion {
			t.Fatalf("unexpected treatment of existing VM: %+v", vm.Status)
		}
		wantMissing(t, api.Get(ctx, client.ObjectKey{Namespace: vm.Namespace, Name: "existing-root"}, &cdi.DataVolume{}))
	})

	t.Run("missing managed disk is not replaced", func(t *testing.T) {
		vm := sampleVM("missing-root")
		must(t, api.Create(ctx, vm))
		reconcile(t, vm)
		volumeKey := client.ObjectKey{Namespace: vm.Namespace, Name: rootVolumeName(vm)}
		volume := &cdi.DataVolume{}
		must(t, api.Get(ctx, volumeKey, volume))
		must(t, api.Delete(ctx, volume))
		reconcile(t, vm)
		ready := meta.FindStatusCondition(vm.Status.Conditions, conditionReady)
		if ready == nil || ready.Reason != "RootVolumeMissing" {
			t.Fatalf("the missing disk was not reported: %+v", vm.Status)
		}
		wantMissing(t, api.Get(ctx, volumeKey, volume))
	})

	t.Run("BYOH protection fences enrolled resources and allows other VMs", func(t *testing.T) {
		vm := sampleVM("enrolled")
		vm.Spec.PowerState = vmv1.Running
		must(t, api.Create(ctx, vm))
		native := makeVM(vm, "amd64", "")
		must(t, api.Create(ctx, native))
		instance := &virt.VirtualMachineInstance{
			ObjectMeta: metav1.ObjectMeta{Name: vm.Name, Namespace: vm.Namespace},
		}
		must(t, api.Create(ctx, instance))
		volume := &cdi.DataVolume{
			ObjectMeta: metav1.ObjectMeta{Name: rootVolumeName(vm), Namespace: vm.Namespace},
		}
		must(t, api.Create(ctx, volume))
		launcher := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "virt-launcher-enrolled-abc12", Namespace: vm.Namespace},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "compute", Image: "example.com/fixture"}}},
		}
		must(t, api.Create(ctx, launcher))
		installPolicies(t, ctx, api, os.Getenv("OK_VM_TEST_BYOH_POLICY"))

		checkDenial := func(err error) {
			t.Helper()
			if !apierrors.IsInvalid(err) && !apierrors.IsForbidden(err) {
				t.Fatalf("enrollment protection should deny the operation, got %v", err)
			}
		}
		// Wait for the asynchronously installed admission binding, using dry-run.
		for deadline := time.Now().Add(10 * time.Second); ; {
			err := api.Delete(ctx, native, client.DryRunAll)
			if err != nil || time.Now().After(deadline) {
				checkDenial(err)
				break
			}
			time.Sleep(100 * time.Millisecond)
		}

		vm.Spec.PowerState = vmv1.Stopped
		checkDenial(api.Update(ctx, vm, client.DryRunAll))
		native.Spec.RunStrategy = ptr.To(virt.RunStrategyHalted)
		checkDenial(api.Update(ctx, native, client.DryRunAll))
		native.Status.StateChangeRequests = []virt.VirtualMachineStateChangeRequest{{Action: virt.StopRequest}}
		checkDenial(api.Status().Update(ctx, native, client.DryRunAll))
		checkDenial(api.Delete(ctx, instance, client.DryRunAll))
		checkDenial(api.Delete(ctx, volume, client.DryRunAll))
		checkDenial(api.Delete(ctx, launcher, client.DryRunAll))
		launcher.Spec.Containers[0].Image = "example.com/replacement"
		checkDenial(api.Update(ctx, launcher, client.DryRunAll))
		replacement := makeVM(sampleVM("enrolled-missing"), "amd64", "")
		checkDenial(api.Create(ctx, replacement, client.DryRunAll))
		checkDenial(api.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: vm.Namespace}}, client.DryRunAll))

		unprotected := makeVM(sampleVM("enrolled-sibling"), "amd64", "")
		must(t, api.Create(ctx, unprotected, client.DryRunAll))
		peer := launcher.DeepCopy()
		peer.ObjectMeta = metav1.ObjectMeta{Name: "virt-launcher-enrolled-sibling-def34", Namespace: vm.Namespace}
		must(t, api.Create(ctx, peer, client.DryRunAll))
		otherNamespace := "byoh-other"
		must(t, api.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: otherNamespace}}))
		replacement.Namespace = otherNamespace
		must(t, api.Create(ctx, replacement, client.DryRunAll))
		replacement.Namespace = vm.Namespace

		protectedPolicies := os.Getenv("OK_VM_TEST_BYOH_POLICY")
		releasedPolicies := os.Getenv("OK_VM_TEST_BYOH_RELEASE")
		applyRevision := func(filename, suffix string) {
			t.Helper()
			for _, policy := range readPolicies(t, filename) {
				if policy.GetKind() != "ValidatingAdmissionPolicy" || !strings.HasSuffix(policy.GetName(), suffix) {
					continue
				}
				current := &unstructured.Unstructured{}
				current.SetGroupVersionKind(policy.GroupVersionKind())
				must(t, api.Get(ctx, client.ObjectKeyFromObject(policy), current))
				policy.SetResourceVersion(current.GetResourceVersion())
				must(t, api.Update(ctx, policy))
			}
		}
		waitAdmission := func(allowed bool, probe func() error) {
			t.Helper()
			for deadline := time.Now().Add(5 * time.Second); ; {
				err := probe()
				if allowed && err == nil {
					return
				}
				if !allowed && err != nil && strings.Contains(err.Error(), "enrolled BYOH VM") {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("admission allowed=%t did not converge: %v", allowed, err)
				}
				time.Sleep(100 * time.Millisecond)
			}
		}
		deleteLauncher := func() error { return api.Delete(ctx, launcher, client.DryRunAll) }
		stopNative := func() error { return api.Update(ctx, native, client.DryRunAll) }

		// Interrupt the fixture revision after updating just the launcher policy.
		applyRevision(releasedPolicies, "-launcher")
		waitAdmission(true, deleteLauncher)
		waitAdmission(false, stopNative)
		applyRevision(protectedPolicies, "")
		waitAdmission(false, deleteLauncher)

		// The administrator releases a single host. The held name and namespace remain protected.
		applyRevision(releasedPolicies, "")
		waitAdmission(true, stopNative)
		waitAdmission(true, deleteLauncher)
		waitAdmission(true, func() error { return api.Delete(ctx, instance, client.DryRunAll) })
		waitAdmission(true, func() error { return api.Delete(ctx, volume, client.DryRunAll) })
		err := api.Delete(ctx, vm, client.DryRunAll)
		if err == nil || !strings.Contains(err.Error(), "disable deletionProtection") {
			t.Fatalf("the ordinary OK-VM deletion guard should still apply: %v", err)
		}
		checkDenial(api.Create(ctx, replacement, client.DryRunAll))
		checkDenial(api.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: vm.Namespace}}, client.DryRunAll))

		originalUID := native.UID
		must(t, api.Update(ctx, native))
		native.Spec.RunStrategy = ptr.To(virt.RunStrategyAlways)
		must(t, api.Update(ctx, native))
		if native.UID != originalUID {
			t.Fatalf("maintenance replaced the native VM: %s", native.UID)
		}
		applyRevision(protectedPolicies, "")
		native.Spec.RunStrategy = ptr.To(virt.RunStrategyHalted)
		waitAdmission(false, stopNative)
		waitAdmission(false, deleteLauncher)
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantMissing(t *testing.T, err error) {
	t.Helper()
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected NotFound, got %v", err)
	}
}

func installPolicy(t *testing.T, ctx context.Context, api client.Client) {
	t.Helper()
	installPolicies(t, ctx, api, os.Getenv("OK_VM_TEST_POLICY"))
	// The API server installs the admission binding asynchronously.
	probe := sampleVM("admission-probe")
	must(t, api.Create(ctx, probe))
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		err := api.Delete(ctx, probe, client.DryRunAll)
		if apierrors.IsForbidden(err) || apierrors.IsInvalid(err) {
			return
		}
		must(t, err)
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the rendered delete policy did not become active")
}

func installPolicies(t *testing.T, ctx context.Context, api client.Client, filename string) {
	t.Helper()
	for _, policy := range readPolicies(t, filename) {
		must(t, api.Create(ctx, policy))
	}
}

func readPolicies(t *testing.T, filename string) []*unstructured.Unstructured {
	t.Helper()
	content, err := os.ReadFile(filename)
	must(t, err)
	decoder := yamlutil.NewYAMLOrJSONDecoder(bytes.NewReader(content), 4096)
	var policies []*unstructured.Unstructured
	for {
		var data json.RawMessage
		err := decoder.Decode(&data)
		if err == io.EOF {
			break
		}
		must(t, err)
		if len(data) == 0 {
			continue
		}
		object := &unstructured.Unstructured{}
		must(t, object.UnmarshalJSON(data))
		policies = append(policies, object)
	}
	return policies
}

func assertStorageReason(t *testing.T, vm *vmv1.OpenKubesVM, want string) {
	t.Helper()
	condition := meta.FindStatusCondition(vm.Status.Conditions, conditionStorage)
	if condition == nil || condition.Reason != want {
		t.Fatalf("wanted storage reason %s, got %+v", want, condition)
	}
}
