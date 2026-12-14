package main

import (
	"fmt"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	virt "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"

	vmv1 "github.com/openkubes/ok-vm/api/v1alpha1"
	"github.com/openkubes/ok-vm/internal/controller"
)

func main() {
	ctrl.SetLogger(zap.New())
	if err := run(); err != nil {
		ctrl.Log.Error(err, "manager stopped")
		os.Exit(1)
	}
}

func run() error {
	namespaces := make(map[string]cache.Config)
	for _, namespace := range strings.Split(os.Getenv("MANAGED_NAMESPACES"), ",") {
		if errs := validation.IsDNS1123Label(namespace); len(errs) != 0 {
			return fmt.Errorf("MANAGED_NAMESPACES must contain explicit Kubernetes namespaces: %s", strings.Join(errs, ", "))
		}
		namespaces[namespace] = cache.Config{}
	}
	qualificationNamespace := os.Getenv("GPU_QUALIFICATION_NAMESPACE")
	if _, managed := namespaces[qualificationNamespace]; qualificationNamespace != "" && !managed {
		return fmt.Errorf("GPU_QUALIFICATION_NAMESPACE must be one of the managed namespaces")
	}
	scheme := runtime.NewScheme()
	for _, register := range []func(*runtime.Scheme) error{corev1.AddToScheme, storagev1.AddToScheme, vmv1.AddToScheme, virt.AddToScheme, cdi.AddToScheme} {
		if err := register(scheme); err != nil {
			return err
		}
	}
	config, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(config, ctrl.Options{
		Scheme: scheme, Cache: cache.Options{DefaultNamespaces: namespaces},
		Metrics:                 server.Options{BindAddress: "0"},
		HealthProbeBindAddress:  ":8081",
		LeaderElection:          true,
		LeaderElectionID:        "ok-vm.vm.openkubes.io",
		LeaderElectionNamespace: os.Getenv("POD_NAMESPACE"),
	})
	if err != nil {
		return err
	}
	reconciler := &controller.Reconciler{
		Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), GPUQualificationNamespace: qualificationNamespace,
	}
	if err := reconciler.SetupWithManager(mgr); err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("health", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("health", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}
