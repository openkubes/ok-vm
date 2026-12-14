package v1alpha1

import metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

// +kubebuilder:validation:Enum=Running;Stopped
type PowerState string

const (
	Running PowerState = "Running"
	Stopped PowerState = "Stopped"
)

// +kubebuilder:validation:Enum=Ubuntu2404AMD64;Ubuntu2404ARM64
type Image string

const (
	Ubuntu2404AMD64 Image = "Ubuntu2404AMD64"
	Ubuntu2404ARM64 Image = "Ubuntu2404ARM64"
)

type Compute struct {
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=64
	VCPU uint32 `json:"vcpu"`
	// +kubebuilder:validation:Minimum=1024
	// +kubebuilder:validation:Maximum=262144
	MemoryMiB int32 `json:"memoryMiB"`
}

// +kubebuilder:validation:Enum=ok-storage-block;ok-storage-shared;ok-storage-local;ok-storage-block-gpu-test
type StorageClass string

const (
	StorageBlock   StorageClass = "ok-storage-block"
	StorageShared  StorageClass = "ok-storage-shared"
	StorageLocal   StorageClass = "ok-storage-local"
	StorageGPUTest StorageClass = "ok-storage-block-gpu-test"
)

// +kubebuilder:validation:Enum=ok-gpu-single-replica
type SchedulingProfile string

const SchedulingGPUSingleReplica SchedulingProfile = "ok-gpu-single-replica"

type Storage struct {
	// StorageClass selects the ok-storage contract. Local storage is node-local
	// and suitable only for reproducible data. The GPU test class requires the
	// matching qualification scheduling profile.
	// +optional
	// +kubebuilder:default=ok-storage-block
	StorageClass StorageClass `json:"storageClass,omitempty"`
	// +kubebuilder:validation:Minimum=8
	// +kubebuilder:validation:Maximum=65536
	SizeGiB int32 `json:"sizeGiB"`
	// Omit VolumeMode to select a mode the CDI StorageProfile advertises
	// for this class and contract access mode.
	// +optional
	// +kubebuilder:validation:Enum=Filesystem;Block
	VolumeMode string `json:"volumeMode,omitempty"`
}

type Network struct {
	// Pod attaches the VM to the infrastructure cluster pod network using masquerade.
	// +kubebuilder:default=Pod
	// +kubebuilder:validation:Enum=Pod
	Profile string `json:"profile,omitempty"`
}

type SSHAccess struct {
	// PublicKeys are installed for the Ubuntu user during first boot.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=8
	// +listType=set
	// +kubebuilder:validation:items:MaxLength=2048
	// +kubebuilder:validation:items:Pattern=`^(ssh-(ed25519|rsa)|ecdsa-sha2-nistp(256|384|521)) [A-Za-z0-9+/=]+( [^\r\n]*)?$`
	PublicKeys []string `json:"publicKeys"`
}

// +kubebuilder:validation:XValidation:rule="(self.storage.storageClass == 'ok-storage-block-gpu-test') == has(self.schedulingProfile)",message="ok-storage-block-gpu-test and ok-gpu-single-replica must be explicitly selected together"
// +kubebuilder:validation:XValidation:rule="has(self.schedulingProfile) == has(oldSelf.schedulingProfile) && (!has(self.schedulingProfile) || self.schedulingProfile == oldSelf.schedulingProfile)",message="the scheduling profile is immutable"
type OpenKubesVMSpec struct {
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="compute is immutable"
	Compute Compute `json:"compute"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="image is immutable"
	Image Image `json:"image"`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="root storage is immutable"
	Storage Storage `json:"storage"`
	// SchedulingProfile opts into development placement and single-replica
	// storage. An omitted profile uses normal KubeVirt scheduling.
	// +optional
	SchedulingProfile SchedulingProfile `json:"schedulingProfile,omitempty"`
	// +optional
	// +kubebuilder:default={profile:Pod}
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="the network is immutable"
	Network Network `json:"network,omitempty"`
	// +optional
	SSH *SSHAccess `json:"ssh,omitempty"`
	// +optional
	// +kubebuilder:default=Stopped
	PowerState PowerState `json:"powerState,omitempty"`
	// DeletionProtection has to be explicitly cleared before deleting a stopped VM.
	// +optional
	// +kubebuilder:default=true
	DeletionProtection *bool `json:"deletionProtection,omitempty"`
}

type OpenKubesVMStatus struct {
	ObservedGeneration int64    `json:"observedGeneration,omitempty"`
	VirtualMachineUID  string   `json:"virtualMachineUID,omitempty"`
	RootVolumeUID      string   `json:"rootVolumeUID,omitempty"`
	RootPVCUID         string   `json:"rootPVCUID,omitempty"`
	IPAddresses        []string `json:"ipAddresses,omitempty"`
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced,shortName=okvm
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 58 && self.metadata.name.matches('^[a-z]([-a-z0-9]*[a-z0-9])?$')",message="name must be a DNS label of at most 58 characters starting with a letter"
// +kubebuilder:printcolumn:name="Power",type=string,JSONPath=".spec.powerState"
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"
type OpenKubesVM struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	// +kubebuilder:validation:XValidation:rule="has(self.ssh) == has(oldSelf.ssh) && (!has(self.ssh) || self.ssh == oldSelf.ssh)",message="first-boot SSH access is immutable"
	Spec   OpenKubesVMSpec   `json:"spec"`
	Status OpenKubesVMStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type OpenKubesVMList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []OpenKubesVM `json:"items"`
}
