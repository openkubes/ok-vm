package controller

import (
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	virt "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/yaml"

	vmv1 "github.com/openkubes/ok-vm/api/v1alpha1"
)

const (
	finalizer    = "vm.openkubes.io/cleanup"
	retainedFor  = "vm.openkubes.io/retained-for-uid"
	ownerName    = "vm.openkubes.io/retained-for-name"
	imageRelease = "https://cloud-images.ubuntu.com/releases/noble/release-20261017/"
)

func guestImage(image vmv1.Image) (architecture, url string, err error) {
	switch image {
	case vmv1.Ubuntu2404AMD64:
		architecture = "amd64"
	case vmv1.Ubuntu2404ARM64:
		architecture = "arm64"
	default:
		return "", "", fmt.Errorf("unknown image")
	}
	return architecture, imageRelease + "ubuntu-24.04-server-cloudimg-" + architecture + ".img", nil
}

func makeCloudInit(vm *vmv1.OpenKubesVM) (string, error) {
	config := map[string]any{
		"hostname": vm.Name, "preserve_hostname": false,
		"ssh_pwauth": false, "disable_root": true, "ssh_deletekeys": true,
		"growpart":      map[string]any{"mode": "auto", "devices": []string{"/"}},
		"resize_rootfs": true,
	}
	if vm.Spec.SSH != nil {
		keys := make([]string, 0, len(vm.Spec.SSH.PublicKeys))
		for _, raw := range vm.Spec.SSH.PublicKeys {
			key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(raw))
			if err != nil || len(options) != 0 || len(rest) != 0 {
				return "", fmt.Errorf("invalid SSH public key")
			}
			switch key.Type() {
			case ssh.KeyAlgoED25519, ssh.KeyAlgoRSA, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521:
				keys = append(keys, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))))
			default:
				return "", fmt.Errorf("unsupported SSH public key type")
			}
		}
		config["users"] = []map[string]any{{
			"name": "ubuntu", "lock_passwd": true, "shell": "/bin/bash",
			"groups": []string{"sudo"}, "sudo": "ALL=(ALL) NOPASSWD:ALL",
			"ssh_authorized_keys": keys,
		}}
	}
	userData, err := yaml.Marshal(config)
	return "#cloud-config\n" + string(userData), err
}

func rootVolumeName(vm *vmv1.OpenKubesVM) string {
	return vm.Name + "-root"
}

func makeVolume(vm *vmv1.OpenKubesVM, url string, resolved resolvedStorage) *cdi.DataVolume {
	storage := &cdi.StorageSpec{
		StorageClassName: ptr.To(string(resolved.class)),
		AccessModes:      []corev1.PersistentVolumeAccessMode{resolved.access},
		VolumeMode:       &resolved.mode,
		Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{
			corev1.ResourceStorage: *resource.NewQuantity(int64(vm.Spec.Storage.SizeGiB)<<30, resource.BinarySI),
		}},
	}
	return &cdi.DataVolume{
		ObjectMeta: metav1.ObjectMeta{
			Name: rootVolumeName(vm), Namespace: vm.Namespace,
			Annotations: map[string]string{retainedFor: string(vm.UID), ownerName: vm.Name},
		},
		Spec: cdi.DataVolumeSpec{
			Source:  &cdi.DataVolumeSource{HTTP: &cdi.DataVolumeSourceHTTP{URL: url}},
			Storage: storage,
		},
	}
}

func desiredStrategy(vm *vmv1.OpenKubesVM) virt.VirtualMachineRunStrategy {
	if vm.Spec.PowerState == vmv1.Running {
		return virt.RunStrategyAlways
	}
	return virt.RunStrategyHalted
}

// Ubuntu renders this NoCloud network configuration with systemd-networkd.
// Match the virtio NIC independently of its guest-assigned interface name.
const podNetworkData = `version: 2
renderer: networkd
ethernets:
  pod:
    match:
      driver: virtio_net
    dhcp4: true
`

const (
	hostnameLabel        = "kubernetes.io/hostname"
	gpuQualificationNode = "ok-gpu"
)

func makeVM(vm *vmv1.OpenKubesVM, architecture, userData string) *virt.VirtualMachine {
	guestMemory := resource.NewQuantity(int64(vm.Spec.Compute.MemoryMiB)<<20, resource.BinarySI)
	var nodeSelector map[string]string
	if vm.Spec.SchedulingProfile == vmv1.SchedulingGPUSingleReplica {
		nodeSelector = map[string]string{hostnameLabel: gpuQualificationNode}
	}
	return &virt.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: vm.Name, Namespace: vm.Namespace},
		Spec: virt.VirtualMachineSpec{
			RunStrategy: ptr.To(desiredStrategy(vm)),
			Template: &virt.VirtualMachineInstanceTemplateSpec{Spec: virt.VirtualMachineInstanceSpec{
				Architecture: architecture,
				NodeSelector: nodeSelector,
				Domain: virt.DomainSpec{
					CPU:    &virt.CPU{Cores: vm.Spec.Compute.VCPU},
					Memory: &virt.Memory{Guest: guestMemory},
					Devices: virt.Devices{
						Disks: []virt.Disk{
							{Name: "rootdisk", DiskDevice: virt.DiskDevice{Disk: &virt.DiskTarget{Bus: virt.DiskBusVirtio}}, BootOrder: ptr.To(uint(1))},
							{Name: "cloudinit", DiskDevice: virt.DiskDevice{Disk: &virt.DiskTarget{Bus: virt.DiskBusVirtio}}},
						},
						Interfaces: []virt.Interface{{
							Name: "default", Model: "virtio", InterfaceBindingMethod: virt.InterfaceBindingMethod{Masquerade: &virt.InterfaceMasquerade{}},
							Ports: []virt.Port{{Name: "ssh", Port: 22}},
						}},
					},
				},
				Networks: []virt.Network{{Name: "default", NetworkSource: virt.NetworkSource{Pod: &virt.PodNetwork{}}}},
				Volumes: []virt.Volume{
					{Name: "rootdisk", VolumeSource: virt.VolumeSource{DataVolume: &virt.DataVolumeSource{Name: rootVolumeName(vm)}}},
					{
						Name: "cloudinit",
						VolumeSource: virt.VolumeSource{CloudInitNoCloud: &virt.CloudInitNoCloudSource{
							UserData: userData, NetworkData: podNetworkData,
						}},
					},
				},
			}},
		},
	}
}

func ownedBy(child metav1.Object, parent metav1.Object, apiVersion, kind string) bool {
	ref := metav1.GetControllerOf(child)
	return ref != nil && ref.UID == parent.GetUID() && ref.Name == parent.GetName() &&
		ref.APIVersion == apiVersion && ref.Kind == kind
}

func hasRootVolume(native *virt.VirtualMachine, expected string) bool {
	if native.Spec.Template == nil {
		return false
	}
	for _, volume := range native.Spec.Template.Spec.Volumes {
		if volume.Name == "rootdisk" {
			return volume.DataVolume != nil && volume.DataVolume.Name == expected
		}
	}
	return false
}
