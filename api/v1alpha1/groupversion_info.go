// Package v1alpha1 defines the OpenKubes virtual machine API.
// +kubebuilder:object:generate=true
// +groupName=vm.openkubes.io
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	GroupVersion  = schema.GroupVersion{Group: "vm.openkubes.io", Version: "v1alpha1"}
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}
	AddToScheme   = SchemeBuilder.AddToScheme
)

func init() {
	SchemeBuilder.Register(&OpenKubesVM{}, &OpenKubesVMList{})
}
