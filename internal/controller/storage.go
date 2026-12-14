package controller

import (
	"context"
	"slices"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/utils/ptr"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	vmv1 "github.com/openkubes/ok-vm/api/v1alpha1"
)

type resolvedStorage struct {
	class   vmv1.StorageClass
	access  corev1.PersistentVolumeAccessMode
	mode    corev1.PersistentVolumeMode
	reason  string
	message string
}

func (r *Reconciler) resolveStorage(ctx context.Context, vm *vmv1.OpenKubesVM, existingMode corev1.PersistentVolumeMode) (resolvedStorage, error) {
	spec := vm.Spec.Storage
	className := storageClassName(spec)
	access := corev1.ReadWriteOnce
	gpuTest := className == vmv1.StorageGPUTest
	if gpuTest != (vm.Spec.SchedulingProfile == vmv1.SchedulingGPUSingleReplica) {
		return resolvedStorage{reason: "QualificationProfileMismatch", message: "Select the GPU test storage class and scheduling profile together."}, nil
	}
	switch className {
	case vmv1.StorageBlock, vmv1.StorageLocal:
	case vmv1.StorageShared:
		access = corev1.ReadWriteMany
	case vmv1.StorageGPUTest:
		if r.GPUQualificationNamespace == "" || vm.Namespace != r.GPUQualificationNamespace {
			return resolvedStorage{reason: "QualificationProfileDisabled", message: "The GPU test profile requires a dedicated, enabled qualification namespace."}, nil
		}
	default:
		return resolvedStorage{reason: "UnsupportedStorageClass", message: "Select a stable ok-storage contract."}, nil
	}

	key := client.ObjectKey{Name: string(className)}
	class, err := read(ctx, r.Reader, key, &storagev1.StorageClass{})
	if err != nil {
		return resolvedStorage{}, err
	}
	if class == nil || !class.DeletionTimestamp.IsZero() {
		return resolvedStorage{reason: "StorageClassUnavailable", message: "The selected ok-storage StorageClass is unavailable."}, nil
	}
	if gpuTest && (class.Provisioner != "driver.longhorn.io" ||
		class.Parameters["numberOfReplicas"] != "1" || class.Parameters["nodeSelector"] != "openkubes-gpu-demo" ||
		class.Parameters["diskSelector"] != "" || class.Labels["openkubes.io/high-availability"] != "false" ||
		class.Labels["openkubes.io/lifecycle"] != "demo") {
		return resolvedStorage{reason: "StorageClassIncompatible", message: "The GPU test class must match the OK-136 single-replica storage profile."}, nil
	}
	if !gpuTest && className != vmv1.StorageLocal && (!ptr.Deref(class.AllowVolumeExpansion, false) ||
		ptr.Deref(class.ReclaimPolicy, corev1.PersistentVolumeReclaimDelete) != corev1.PersistentVolumeReclaimRetain) {
		return resolvedStorage{reason: "StorageClassIncompatible", message: "Persistent ok-storage classes require expansion and Retain reclaim policy."}, nil
	}

	profile, err := read(ctx, r.Reader, key, &cdi.StorageProfile{})
	if err != nil {
		return resolvedStorage{}, err
	}
	if profile == nil || !profile.DeletionTimestamp.IsZero() ||
		ptr.Deref(profile.Status.StorageClass, "") != class.Name || ptr.Deref(profile.Status.Provisioner, "") != class.Provisioner {
		return resolvedStorage{reason: "StorageProfileUnavailable", message: "Waiting for CDI to observe capabilities for the selected ok-storage class."}, nil
	}

	required := corev1.PersistentVolumeMode(spec.VolumeMode)
	if existingMode != "" {
		required = existingMode
	}
	mode, ok := selectVolumeMode(profile.Status.ClaimPropertySets, access, required)
	if !ok {
		return resolvedStorage{reason: "StorageProfileIncompatible", message: "The CDI StorageProfile does not advertise the required access and volume modes."}, nil
	}
	return resolvedStorage{class: className, access: access, mode: mode}, nil
}

func storageClassName(spec vmv1.Storage) vmv1.StorageClass {
	if spec.StorageClass == "" {
		return vmv1.StorageBlock
	}
	return spec.StorageClass
}

func selectVolumeMode(sets []cdi.ClaimPropertySet, access corev1.PersistentVolumeAccessMode, required corev1.PersistentVolumeMode) (corev1.PersistentVolumeMode, bool) {
	var blockAvailable bool
	for _, set := range sets {
		if !slices.Contains(set.AccessModes, access) {
			continue
		}
		mode := ptr.Deref(set.VolumeMode, corev1.PersistentVolumeFilesystem)
		if required != "" && mode == required {
			return mode, true
		}
		if required == "" && mode == corev1.PersistentVolumeFilesystem {
			return mode, true
		}
		blockAvailable = blockAvailable || mode == corev1.PersistentVolumeBlock
	}
	if required == "" && blockAvailable {
		return corev1.PersistentVolumeBlock, true
	}
	return "", false
}

func (r *Reconciler) validateVolumeStorage(ctx context.Context, vm *vmv1.OpenKubesVM, volume *cdi.DataVolume) (reason, message string, err error) {
	spec := vm.Spec.Storage
	disk := volume.Spec.Storage
	if disk == nil || ptr.Deref(disk.StorageClassName, "") != string(storageClassName(spec)) {
		return "RootVolumeDrift", "The root DataVolume no longer uses the selected ok-storage class.", nil
	}
	currentMode := ptr.Deref(disk.VolumeMode, corev1.PersistentVolumeFilesystem)
	storage, err := r.resolveStorage(ctx, vm, currentMode)
	if err != nil || storage.reason != "" {
		return storage.reason, storage.message, err
	}
	if len(disk.AccessModes) != 1 || disk.AccessModes[0] != storage.access ||
		(spec.VolumeMode != "" && currentMode != corev1.PersistentVolumeMode(spec.VolumeMode)) {
		return "RootVolumeDrift", "The root DataVolume no longer uses the required access or volume mode.", nil
	}
	return "", "", nil
}
