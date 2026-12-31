package controller

import (
	"testing"

	"github.com/openstack-k8s-operators/designate-operator/internal/designate"
	"github.com/openstack-k8s-operators/lib-common/modules/common/service"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestMultipoolServiceOverrides(t *testing.T) {
	reconciler, helper, instance := tsigTestHelper(t, "")
	nodePort := service.OverrideSpec{Spec: &service.OverrideServiceSpec{Type: corev1.ServiceTypeNodePort}}
	instance.Spec.Override.Services = []service.OverrideSpec{nodePort, nodePort}
	config := &designate.MultipoolConfig{Pools: []designate.PoolConfig{
		{Name: "default", BindReplicas: 1},
		{Name: "east", BindReplicas: 2, Services: []service.OverrideSpec{nodePort}},
		{Name: "west", BindReplicas: 2, Services: []service.OverrideSpec{{}, nodePort}},
	}}
	if _, err := reconciler.reconcileMultipoolServices(t.Context(), instance, helper, config, nil); err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string]corev1.ServiceType{
		"designate-backendbind9-0":       corev1.ServiceTypeClusterIP,
		"designate-backendbind9-pool1-0": corev1.ServiceTypeNodePort,
		"designate-backendbind9-pool1-1": corev1.ServiceTypeClusterIP,
		"designate-backendbind9-pool2-0": corev1.ServiceTypeClusterIP,
		"designate-backendbind9-pool2-1": corev1.ServiceTypeNodePort,
	} {
		svc := &corev1.Service{}
		if err := reconciler.Get(t.Context(), types.NamespacedName{Namespace: instance.Namespace, Name: name}, svc); err != nil {
			t.Fatal(err)
		}
		if svc.Spec.Type != expected {
			t.Errorf("%s: got %s, want %s", name, svc.Spec.Type, expected)
		}
	}
}

func TestBind9ServiceOverrideTransitions(t *testing.T) {
	reconciler, helper, instance := tsigTestHelper(t, "")
	labels := map[string]string{"component": "designate-backendbind9"}
	reconcile := func(overrides string) *corev1.Service {
		t.Helper()
		pools, err := designate.ParsePoolConfigs("- name: default\n  bindReplicas: 1\n" + overrides)
		if err != nil {
			t.Fatal(err)
		}
		config := &designate.MultipoolConfig{Pools: pools}
		if _, err := reconciler.reconcileMultipoolServices(t.Context(), instance, helper, config, labels); err != nil {
			t.Fatal(err)
		}
		svc := &corev1.Service{}
		if err := reconciler.Get(t.Context(), types.NamespacedName{Namespace: instance.Namespace, Name: "designate-backendbind9-0"}, svc); err != nil {
			t.Fatal(err)
		}
		return svc
	}
	svc := reconcile(`  services:
    - metadata:
        labels:
          pool: east
        annotations:
          metallb.io/address-pool: public
          example.org/custom: east
      spec:
        type: LoadBalancer`)
	if svc.Labels["pool"] != "east" || svc.Annotations["metallb.io/address-pool"] != "public" {
		t.Fatalf("missing custom metadata: %v %v", svc.Labels, svc.Annotations)
	}
	svc.Labels["external"] = "keep"
	svc.Annotations["example.org/external"] = "keep"
	if err := reconciler.Update(t.Context(), svc); err != nil {
		t.Fatal(err)
	}

	const shorthand = "  loadBalancerIPs: [192.0.2.80]"
	svc = reconcile(shorthand)
	if svc.Annotations[service.MetalLBLoadBalancerIPs] != "192.0.2.80" || svc.Annotations[service.MetalLBAddressPoolAnnotation] != "designateext" {
		t.Fatalf("missing shorthand annotations: %v", svc.Annotations)
	}
	if svc.Labels["pool"] != "" || svc.Annotations["metallb.io/address-pool"] != "" || svc.Annotations["example.org/custom"] != "" {
		t.Fatalf("stale custom metadata: %v %v", svc.Labels, svc.Annotations)
	}
	if next := reconcile(shorthand); next.ResourceVersion != svc.ResourceVersion {
		t.Error("reapplying the same overrides changed the Service")
	}

	svc = reconcile("")
	if svc.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Errorf("expected ClusterIP, got %s", svc.Spec.Type)
	}
	if len(svc.Annotations) != 1 || svc.Annotations["example.org/external"] != "keep" {
		t.Errorf("expected only external annotations, got %v", svc.Annotations)
	}
	if len(svc.Labels) != 2 || svc.Labels["external"] != "keep" || svc.Labels["component"] != labels["component"] {
		t.Errorf("expected external and base labels, got %v", svc.Labels)
	}
}
