package controller

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	virt "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	vmv1 "github.com/openkubes/ok-vm/api/v1alpha1"
)

const (
	conditionReady   = "Ready"
	conditionStorage = "StorageReady"
	conditionStopped = "Stopped"
)

type Reconciler struct {
	client.Client
	// Read directly from the API for ownership, UID and deletion decisions.
	Reader client.Reader
	// GPUQualificationNamespace enables the non-HA profile in one explicit namespace.
	GPUQualificationNamespace string
}

func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&vmv1.OpenKubesVM{}).
		Owns(&virt.VirtualMachine{}).
		Complete(r)
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	vm := &vmv1.OpenKubesVM{}
	if err := r.Reader.Get(ctx, req.NamespacedName, vm); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !vm.DeletionTimestamp.IsZero() {
		return r.reconcileDeletion(ctx, vm)
	}
	if !controllerutil.ContainsFinalizer(vm, finalizer) {
		before := vm.DeepCopy()
		controllerutil.AddFinalizer(vm, finalizer)
		return ctrl.Result{RequeueAfter: time.Second}, r.Patch(ctx, vm, optimistic(before))
	}

	before := vm.DeepCopy()
	vm.Status.ObservedGeneration = vm.Generation
	progress, err := r.reconcileResources(ctx, vm)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !apiequality.Semantic.DeepEqual(before.Status, vm.Status) {
		if err := r.Status().Patch(ctx, vm, optimistic(before)); err != nil {
			return ctrl.Result{}, err
		}
	}
	if progress {
		return ctrl.Result{RequeueAfter: time.Second}, nil
	}
	return ctrl.Result{RequeueAfter: 10 * time.Second}, nil
}

func (r *Reconciler) reconcileResources(ctx context.Context, vm *vmv1.OpenKubesVM) (bool, error) {
	architecture, url, err := guestImage(vm.Spec.Image)
	if err != nil {
		setBlocked(vm, "InvalidImage", "Select an image supported by this controller.")
		return false, nil
	}
	userData, err := makeCloudInit(vm)
	if err != nil {
		setBlocked(vm, "InvalidSSHAccess", "Each SSH key must be a supported OpenSSH public key.")
		return false, nil
	}
	native, err := read(ctx, r.Reader, client.ObjectKeyFromObject(vm), &virt.VirtualMachine{})
	if err != nil {
		return false, err
	}
	nativeUID := vm.Status.VirtualMachineUID
	switch {
	case native != nil && (!ownedBy(native, vm, vmv1.GroupVersion.String(), "OpenKubesVM") ||
		(nativeUID != "" && nativeUID != string(native.UID))):
		setBlocked(vm, "VirtualMachineConflict", "The VirtualMachine at this name has a different identity.")
		return false, nil
	case native != nil && (!native.DeletionTimestamp.IsZero() || !hasRootVolume(native, rootVolumeName(vm))):
		setBlocked(vm, "VirtualMachineDrift", "The VirtualMachine is terminating or its root volume reference changed.")
		return false, nil
	}

	instance, err := read(ctx, r.Reader, client.ObjectKeyFromObject(vm), &virt.VirtualMachineInstance{})
	if err != nil {
		return false, err
	}
	if instance != nil && (native == nil || !ownedBy(instance, native, virt.GroupVersion.String(), "VirtualMachine")) {
		setBlocked(vm, "InstanceConflict", "The VM name is occupied by a VirtualMachineInstance with a different owner.")
		return false, nil
	}
	if native == nil && nativeUID != "" {
		setBlocked(vm, "VirtualMachineMissing", "The recorded VirtualMachine disappeared. Operator recovery is required.")
		observePower(vm, native, instance)
		return false, nil
	}
	observePower(vm, native, instance)

	// Stopping an existing VM stays available even if CDI or its storage is unhealthy.
	if native != nil && vm.Spec.PowerState != vmv1.Running && !matchesStrategy(native, virt.RunStrategyHalted) {
		return true, r.setStrategy(ctx, native, virt.RunStrategyHalted)
	}
	if vm.Spec.SchedulingProfile == vmv1.SchedulingGPUSingleReplica {
		if native != nil && (native.Spec.Template == nil || native.Spec.Template.Spec.NodeSelector[hostnameLabel] != gpuQualificationNode) {
			setBlocked(vm, "VirtualMachineDrift", "The VirtualMachine no longer selects the GPU qualification node.")
			return false, nil
		}
		if architecture != "amd64" {
			setBlocked(vm, "InvalidImage", "The GPU qualification node requires the amd64 image.")
			return false, nil
		}
	}

	key := client.ObjectKey{Namespace: vm.Namespace, Name: rootVolumeName(vm)}
	volume, err := read(ctx, r.Reader, key, &cdi.DataVolume{})
	if err != nil {
		return false, err
	}
	pvc, err := read(ctx, r.Reader, key, &corev1.PersistentVolumeClaim{})
	if err != nil {
		return false, err
	}
	switch {
	case volume == nil && (vm.Status.RootVolumeUID != "" || native != nil):
		setStorageBlocked(vm, "RootVolumeMissing", "The recorded root disk disappeared. Operator recovery is required.")
		return false, nil
	case volume == nil && pvc != nil:
		setStorageBlocked(vm, "RootClaimConflict", "A pre-existing claim occupies the root disk name.")
		return false, nil
	case volume == nil:
		storage, err := r.resolveStorage(ctx, vm, "")
		if err != nil {
			return false, err
		}
		if storage.reason != "" {
			setStorageBlocked(vm, storage.reason, storage.message)
			return false, nil
		}
		setStorageBlocked(vm, "ImportPending", "Creating the root DataVolume.")
		return true, r.Create(ctx, makeVolume(vm, url, storage))
	case volume.Annotations[retainedFor] != string(vm.UID) || len(volume.OwnerReferences) != 0 ||
		(vm.Status.RootVolumeUID != "" && vm.Status.RootVolumeUID != string(volume.UID)):
		setStorageBlocked(vm, "RootVolumeConflict", "The DataVolume at the root disk name has a different identity.")
		return false, nil
	case !volume.DeletionTimestamp.IsZero():
		setStorageBlocked(vm, "RootVolumeTerminating", "The recorded root disk is terminating.")
		return false, nil
	case pvc == nil && (vm.Status.RootPVCUID != "" || volume.Status.Phase == cdi.Succeeded):
		setStorageBlocked(vm, "RootClaimMissing", "The root claim disappeared. Operator recovery is required.")
		return false, nil
	case pvc != nil && (!ownedBy(pvc, volume, cdi.SchemeGroupVersion.String(), "DataVolume") ||
		(vm.Status.RootPVCUID != "" && vm.Status.RootPVCUID != string(pvc.UID)) ||
		!pvc.DeletionTimestamp.IsZero()):
		setStorageBlocked(vm, "RootClaimConflict", "The claim at the root disk name has a different identity or is terminating.")
		return false, nil
	}

	if vm.Status.RootVolumeUID == "" || (pvc != nil && vm.Status.RootPVCUID == "") {
		vm.Status.RootVolumeUID = string(volume.UID)
		if pvc != nil {
			vm.Status.RootPVCUID = string(pvc.UID)
		}
		return true, nil
	}

	if native == nil || !matchesStrategy(native, desiredStrategy(vm)) {
		reason, message, err := r.validateVolumeStorage(ctx, vm, volume)
		if err != nil {
			return false, err
		}
		if reason != "" {
			setStorageBlocked(vm, reason, message)
			return false, nil
		}
	}
	switch {
	case native == nil:
		// A VM can be the first consumer for storage with WaitForFirstConsumer binding.
		native = makeVM(vm, architecture, userData)
		if err := controllerutil.SetControllerReference(vm, native, r.Scheme(), controllerutil.WithBlockOwnerDeletion(false)); err != nil {
			return false, err
		}
		return true, r.Create(ctx, native)
	case nativeUID == "":
		vm.Status.VirtualMachineUID = string(native.UID)
		return true, nil
	case !matchesStrategy(native, desiredStrategy(vm)):
		return true, r.setStrategy(ctx, native, desiredStrategy(vm))
	}
	observeReadiness(vm, native, instance, volume, pvc)
	return false, nil
}

func observePower(vm *vmv1.OpenKubesVM, native *virt.VirtualMachine, instance *virt.VirtualMachineInstance) {
	if vm.Spec.PowerState == vmv1.Stopped && instance == nil && (native == nil || matchesStrategy(native, virt.RunStrategyHalted)) {
		setCondition(vm, conditionStopped, metav1.ConditionTrue, "VirtualMachineHalted", "KubeVirt reports no running instance.")
		return
	}
	setCondition(vm, conditionStopped, metav1.ConditionFalse, "VirtualMachineActive", "The VirtualMachine is running or changing power state.")
}

func observeReadiness(vm *vmv1.OpenKubesVM, native *virt.VirtualMachine, instance *virt.VirtualMachineInstance, volume *cdi.DataVolume, pvc *corev1.PersistentVolumeClaim) {
	vm.Status.IPAddresses = nil
	if volume.Status.Phase != cdi.Succeeded || pvc == nil || pvc.Status.Phase != corev1.ClaimBound {
		reason, message := "ImportPending", "Waiting for CDI to import the image and bind the root claim."
		if volume.Status.Phase == cdi.Failed {
			reason, message = "ImportFailed", "CDI reports an import failure. Inspect the DataVolume events."
		}
		setCondition(vm, conditionStorage, metav1.ConditionFalse, reason, message)
		setCondition(vm, conditionReady, metav1.ConditionFalse, reason, message)
		return
	}
	setCondition(vm, conditionStorage, metav1.ConditionTrue, "ImageImported", "CDI imported the image into the bound root claim.")
	switch {
	case instance != nil && native.Status.Ready && instance.Status.Phase == virt.Running && instance.DeletionTimestamp.IsZero() &&
		vm.Spec.PowerState == vmv1.Running:
		vm.Status.IPAddresses = instanceIPs(instance)
		setCondition(vm, conditionReady, metav1.ConditionTrue, "VirtualMachineRunning", "KubeVirt reports the VirtualMachine ready.")
	case vm.Spec.PowerState != vmv1.Running:
		setCondition(vm, conditionReady, metav1.ConditionFalse, "DesiredStopped", "The desired power state is Stopped.")
	default:
		setCondition(vm, conditionReady, metav1.ConditionFalse, "WaitingForVirtualMachine", "Waiting for KubeVirt to report readiness.")
	}
}

func (r *Reconciler) reconcileDeletion(ctx context.Context, vm *vmv1.OpenKubesVM) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(vm, finalizer) {
		return ctrl.Result{}, nil
	}
	wait := ctrl.Result{RequeueAfter: 10 * time.Second}
	if ptr.Deref(vm.Spec.DeletionProtection, true) || vm.Spec.PowerState != vmv1.Stopped {
		return wait, nil
	}
	key := client.ObjectKeyFromObject(vm)
	instance, err := read(ctx, r.Reader, key, &virt.VirtualMachineInstance{})
	if err != nil || instance != nil {
		return wait, err
	}
	native, err := read(ctx, r.Reader, key, &virt.VirtualMachine{})
	if err != nil {
		return ctrl.Result{}, err
	}
	if native != nil && (vm.Status.VirtualMachineUID != "" || ownedBy(native, vm, vmv1.GroupVersion.String(), "OpenKubesVM")) {
		if !ownedBy(native, vm, vmv1.GroupVersion.String(), "OpenKubesVM") ||
			(vm.Status.VirtualMachineUID != "" && vm.Status.VirtualMachineUID != string(native.UID)) {
			return wait, fmt.Errorf("refusing to delete a VirtualMachine with an unexpected identity")
		}
		if !matchesStrategy(native, virt.RunStrategyHalted) {
			return wait, nil
		}
		return wait, client.IgnoreNotFound(r.Delete(ctx, native, client.Preconditions{
			UID: &native.UID, ResourceVersion: &native.ResourceVersion,
		}))
	}

	// The DataVolume has no VM ownership reference and is retained with its PVC.
	before := vm.DeepCopy()
	controllerutil.RemoveFinalizer(vm, finalizer)
	return ctrl.Result{}, r.Patch(ctx, vm, optimistic(before))
}

func matchesStrategy(native *virt.VirtualMachine, expected virt.VirtualMachineRunStrategy) bool {
	return native.Spec.Running == nil && ptr.Deref(native.Spec.RunStrategy, "") == expected
}

func (r *Reconciler) setStrategy(ctx context.Context, native *virt.VirtualMachine, strategy virt.VirtualMachineRunStrategy) error {
	before := native.DeepCopy()
	native.Spec.Running = nil
	native.Spec.RunStrategy = &strategy
	return r.Patch(ctx, native, optimistic(before))
}

func optimistic(before client.Object) client.Patch {
	return client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
}

func read[T client.Object](ctx context.Context, reader client.Reader, key client.ObjectKey, object T) (T, error) {
	err := reader.Get(ctx, key, object)
	if err != nil {
		var absent T
		return absent, client.IgnoreNotFound(err)
	}
	return object, nil
}

func setBlocked(vm *vmv1.OpenKubesVM, reason, message string) {
	vm.Status.IPAddresses = nil
	setCondition(vm, conditionReady, metav1.ConditionFalse, reason, message)
	setCondition(vm, conditionStopped, metav1.ConditionUnknown, reason, message)
	setCondition(vm, conditionStorage, metav1.ConditionUnknown, reason, message)
}

func setStorageBlocked(vm *vmv1.OpenKubesVM, reason, message string) {
	vm.Status.IPAddresses = nil
	setCondition(vm, conditionReady, metav1.ConditionFalse, reason, message)
	setCondition(vm, conditionStorage, metav1.ConditionFalse, reason, message)
}

func setCondition(vm *vmv1.OpenKubesVM, kind string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&vm.Status.Conditions, metav1.Condition{
		Type: kind, Status: status, ObservedGeneration: vm.Generation, Reason: reason, Message: message,
	})
}

func instanceIPs(instance *virt.VirtualMachineInstance) []string {
	var addresses []string
	for _, iface := range instance.Status.Interfaces {
		for _, value := range append(slices.Clone(iface.IPs), iface.IP) {
			if ip, err := netip.ParseAddr(value); err == nil {
				addresses = append(addresses, ip.String())
			}
		}
	}
	slices.Sort(addresses)
	return slices.Compact(addresses)
}
