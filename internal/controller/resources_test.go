package controller

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	virt "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/yaml"

	vmv1 "github.com/openkubes/ok-vm/api/v1alpha1"
)

func sampleVM(name string) *vmv1.OpenKubesVM {
	return &vmv1.OpenKubesVM{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ok-vm-test"},
		Spec: vmv1.OpenKubesVMSpec{
			Compute: vmv1.Compute{VCPU: 2, MemoryMiB: 2048},
			Image:   vmv1.Ubuntu2404AMD64,
			Storage: vmv1.Storage{SizeGiB: 20},
		},
	}
}

func TestGuestResources(t *testing.T) {
	vm := sampleVM("demo")
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	authorizedKey := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	vm.Spec.SSH = &vmv1.SSHAccess{PublicKeys: []string{authorizedKey + " comment"}}
	init, err := makeCloudInit(vm)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"#cloud-config", "hostname: demo", "ssh_pwauth: false", "lock_passwd: true", "ssh_deletekeys: true", authorizedKey} {
		if !strings.Contains(init, want) {
			t.Errorf("cloud-init lacks %q", want)
		}
	}
	vm.Spec.SSH.PublicKeys = []string{"ssh-ed25519 invalid"}
	if _, err := makeCloudInit(vm); err == nil {
		t.Error("accepted an invalid SSH public key")
	}
	vm.Spec.SSH.PublicKeys = []string{"no-pty " + authorizedKey}
	if _, err := makeCloudInit(vm); err == nil {
		t.Error("accepted an SSH key with options")
	}
	if spec := makeVM(vm, "amd64", init).Spec; !hasRootVolume(&virt.VirtualMachine{Spec: spec}, "demo-root") ||
		*spec.RunStrategy != virt.RunStrategyHalted || spec.Template.Spec.Architecture != "amd64" {
		t.Errorf("unexpected VM template: %+v", spec)
	}
	vm.Spec.PowerState = vmv1.Running
	if got := desiredStrategy(vm); got != virt.RunStrategyAlways {
		t.Errorf("Running rendered as %v", got)
	}
}

func TestMasqueradePodNetworkConfiguresGuestDHCP(t *testing.T) {
	native := makeVM(sampleVM("demo"), "amd64", "#cloud-config\n")
	template := native.Spec.Template.Spec
	iface := template.Domain.Devices.Interfaces[0]
	if iface.Model != "virtio" || iface.Masquerade == nil || template.Networks[0].Pod == nil {
		t.Fatalf("the cloud-init match expects a virtio pod interface using masquerade: %+v", iface)
	}
	var cloudInit *virt.CloudInitNoCloudSource
	for _, volume := range template.Volumes {
		if volume.Name == "cloudinit" {
			cloudInit = volume.CloudInitNoCloud
		}
	}
	if cloudInit == nil {
		t.Fatal("missing NoCloud seed")
	}
	var network struct {
		Version   int    `json:"version"`
		Renderer  string `json:"renderer"`
		Ethernets map[string]struct {
			Match map[string]string `json:"match"`
			DHCP4 bool              `json:"dhcp4"`
		} `json:"ethernets"`
	}
	if err := yaml.UnmarshalStrict([]byte(cloudInit.NetworkData), &network); err != nil {
		t.Fatal(err)
	}
	pod := network.Ethernets["pod"]
	if network.Version != 2 || network.Renderer != "networkd" || !pod.DHCP4 || pod.Match["driver"] != "virtio_net" {
		t.Fatalf("NoCloud network data must enable DHCPv4 on the virtio NIC: %+v", network)
	}
}

func TestGuestImages(t *testing.T) {
	for image, want := range map[vmv1.Image]string{vmv1.Ubuntu2404AMD64: "amd64", vmv1.Ubuntu2404ARM64: "arm64"} {
		architecture, url, err := guestImage(image)
		if architecture != want || err != nil || !strings.HasSuffix(url, want+".img") {
			t.Errorf("guest image %s resolved to %s, %s, %v", image, architecture, url, err)
		}
	}
	if _, _, err := guestImage("https://example.com/image"); err == nil {
		t.Error("accepted an unknown image")
	}
}

func TestInstanceIPs(t *testing.T) {
	instance := &virt.VirtualMachineInstance{Status: virt.VirtualMachineInstanceStatus{
		Interfaces: []virt.VirtualMachineInstanceNetworkInterface{
			{IP: "192.0.2.1", IPs: []string{"192.0.2.1", "invalid"}},
			{IP: "2001:0db8::1", IPs: []string{"2001:db8::1"}},
		},
	}}
	if got := strings.Join(instanceIPs(instance), ","); got != "192.0.2.1,2001:db8::1" {
		t.Errorf("unexpected IPs %s", got)
	}
}

func TestStorageProfileSelectsModeFromMatchingAccessSet(t *testing.T) {
	sets := []cdi.ClaimPropertySet{
		{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, VolumeMode: ptr.To(corev1.PersistentVolumeBlock)},
		{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}},
	}
	if mode, ok := selectVolumeMode(sets, corev1.ReadWriteOnce, ""); !ok || mode != corev1.PersistentVolumeBlock {
		t.Fatalf("RWO detected an unrelated or missing mode: %s", mode)
	}
	if mode, ok := selectVolumeMode(sets, corev1.ReadWriteMany, ""); !ok || mode != corev1.PersistentVolumeFilesystem {
		t.Fatalf("missing mode did not default to Filesystem: %s", mode)
	}
	if _, ok := selectVolumeMode(sets, corev1.ReadWriteMany, corev1.PersistentVolumeBlock); ok {
		t.Fatal("combined access and volume modes from different capability sets")
	}
}
