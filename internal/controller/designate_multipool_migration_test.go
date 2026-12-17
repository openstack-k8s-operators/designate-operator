/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-logr/logr"
	"gopkg.in/yaml.v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	designatev1 "github.com/openstack-k8s-operators/designate-operator/api/v1beta1"
	"github.com/openstack-k8s-operators/designate-operator/internal/designate"
	keystonev1 "github.com/openstack-k8s-operators/keystone-operator/api/v1beta1"
	"github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/helper"
)

func multipoolMigrationTestHelper(t *testing.T, objects ...runtime.Object) (*DesignateReconciler, *helper.Helper, *designatev1.Designate) {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := designatev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	instance := &designatev1.Designate{
		ObjectMeta: metav1.ObjectMeta{Name: "designate", Namespace: "test", UID: "designate-uid"},
		Spec: designatev1.DesignateSpec{
			DesignateSpecBase: designatev1.DesignateSpecBase{
				NSRecords: []designatev1.DesignateNSRecord{{Hostname: "ns1.example.org.", Priority: 1}},
			},
			DesignateBackendbind9: designatev1.DesignateBackendbind9Spec{
				DesignateBackendbind9SpecBase: designatev1.DesignateBackendbind9SpecBase{
					Replicas: ptr.To(int32(2)),
				},
			},
		},
	}

	objs := append([]runtime.Object{instance}, objects...)
	r := &DesignateReconciler{Scheme: scheme}
	r.Client = fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...).Build()

	h, err := helper.NewHelper(instance, r.Client, nil, scheme, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}

	return r, h, instance
}

func getTranslatedPools(t *testing.T, r *DesignateReconciler) []designate.PoolConfig {
	t.Helper()

	configMap := &corev1.ConfigMap{}
	err := r.Get(context.Background(), types.NamespacedName{Name: designate.MultipoolConfigMapName, Namespace: "test"}, configMap)
	if err != nil {
		t.Fatalf("failed to get multipool ConfigMap: %v", err)
	}

	var pools []designate.PoolConfig
	if err := yaml.Unmarshal([]byte(configMap.Data[designate.MultipoolConfigMapKey]), &pools); err != nil {
		t.Fatalf("failed to unmarshal translated pools: %v", err)
	}
	return pools
}

func TestReconcileMultipoolConfigMapCreatesDefaultPool(t *testing.T) {
	r, h, instance := multipoolMigrationTestHelper(t)

	if err := r.reconcileMultipoolConfigMap(context.Background(), instance, h); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	pools := getTranslatedPools(t, r)
	if len(pools) != 1 {
		t.Fatalf("expected one pool, got %d", len(pools))
	}
	if pools[0].Name != designate.DefaultPoolName || pools[0].BindReplicas != 2 {
		t.Fatalf("unexpected translated pool: %+v", pools[0])
	}
	if len(pools[0].NSRecords) != 1 || pools[0].NSRecords[0].Hostname != "ns1.example.org." {
		t.Fatalf("unexpected NS records: %+v", pools[0].NSRecords)
	}
}

func TestReconcileMultipoolConfigMapKeepsExistingConfigMap(t *testing.T) {
	existing := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: designate.MultipoolConfigMapName, Namespace: "test"},
		Data:       map[string]string{designate.MultipoolConfigMapKey: "- name: default\n  bindReplicas: 7\n  nsRecords:\n    - hostname: existing.example.org.\n      priority: 1\n"},
	}
	r, h, instance := multipoolMigrationTestHelper(t, existing)

	if err := r.reconcileMultipoolConfigMap(context.Background(), instance, h); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	configMap := &corev1.ConfigMap{}
	if err := r.Get(context.Background(), types.NamespacedName{Name: designate.MultipoolConfigMapName, Namespace: "test"}, configMap); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(configMap.Data[designate.MultipoolConfigMapKey], "existing.example.org.") {
		t.Fatalf("existing multipool ConfigMap was overwritten: %s", configMap.Data[designate.MultipoolConfigMapKey])
	}
}

func TestReconcileMultipoolConfigMapUsesLegacyNSRecords(t *testing.T) {
	legacy := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: designate.NsRecordsConfigMap, Namespace: "test"},
		Data: map[string]string{
			"ns_records": "- hostname: legacy.example.org.\n  priority: 1\n",
		},
	}
	r, h, instance := multipoolMigrationTestHelper(t, legacy)
	instance.Spec.NSRecords = nil

	if err := r.reconcileMultipoolConfigMap(context.Background(), instance, h); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	pools := getTranslatedPools(t, r)
	if len(pools) != 1 || len(pools[0].NSRecords) != 1 || pools[0].NSRecords[0].Hostname != "legacy.example.org." {
		t.Fatalf("legacy NS records were not translated: %+v", pools)
	}
}

func TestReconcileMultipoolConfigMapDefersWithoutNSRecords(t *testing.T) {
	r, h, instance := multipoolMigrationTestHelper(t)
	instance.Spec.NSRecords = nil

	if err := r.reconcileMultipoolConfigMap(context.Background(), instance, h); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	configMap := &corev1.ConfigMap{}
	err := r.Get(context.Background(), types.NamespacedName{Name: designate.MultipoolConfigMapName, Namespace: "test"}, configMap)
	if !k8s_errors.IsNotFound(err) {
		t.Fatalf("expected no multipool ConfigMap, got error %v", err)
	}
}

func TestReconcileMultipoolConfigMapStillTranslatesWithExternalBinds(t *testing.T) {
	r, h, instance := multipoolMigrationTestHelper(t)
	instance.Spec.ExternalBindsSecret = "external-binds"

	if err := r.reconcileMultipoolConfigMap(context.Background(), instance, h); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	pools := getTranslatedPools(t, r)
	if len(pools) != 1 || pools[0].Name != designate.DefaultPoolName {
		t.Fatalf("expected translated default pool, got %+v", pools)
	}
}

func TestReconcileMultipoolConfigMapReportsTranslationErrors(t *testing.T) {
	r, h, instance := multipoolMigrationTestHelper(t)
	instance.Spec.DesignateBackendbind9.Replicas = ptr.To(int32(0))

	err := r.reconcileMultipoolConfigMap(context.Background(), instance, h)
	if err == nil || !strings.Contains(err.Error(), designate.ErrInvalidBindReplicas.Error()) {
		t.Fatalf("expected invalid bind replicas error, got %v", err)
	}

	configMap := &corev1.ConfigMap{}
	getErr := r.Get(context.Background(), types.NamespacedName{Name: designate.MultipoolConfigMapName, Namespace: "test"}, configMap)
	if !k8s_errors.IsNotFound(getErr) {
		t.Fatalf("expected no multipool ConfigMap after translation error, got %v", getErr)
	}
}

func TestReconcileMultipoolConfigMapResetsDesiredPools(t *testing.T) {
	r, h, instance := multipoolMigrationTestHelper(t)
	instance.Status.Hash = map[string]string{designate.MultipoolPoolsHashKey: "default,pool1"}

	if err := r.reconcileMultipoolConfigMap(context.Background(), instance, h); err != nil {
		t.Fatal(err)
	}
	config := &designate.MultipoolConfig{Pools: getTranslatedPools(t, r)}
	removed := removedPoolNames(instance.Status.Hash[designate.MultipoolPoolsHashKey], config)
	if len(removed) != 1 || removed[0] != "pool1" {
		t.Fatalf("expected only pool1 to require validation, got %v", removed)
	}
}

func TestPoolResetPreservesBackendForTenantZone(t *testing.T) {
	ctx := context.Background()
	backend, h, bind := tsigTestHelper(t, designatev1.AZModeDisabled)
	parent, err := backend.getDesignateCR(ctx, h, bind)
	if err != nil {
		t.Fatal(err)
	}
	parent.Status.Hash = map[string]string{designate.MultipoolPoolsHashKey: "default,pool1"}
	parent.Spec.DesignateBackendbind9.Replicas = ptr.To(int32(1))
	parent.Spec.NSRecords = []designatev1.DesignateNSRecord{{Hostname: "ns.example.org.", Priority: 1}}
	if err := backend.Update(ctx, parent); err != nil {
		t.Fatal(err)
	}
	poolBackend := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: bind.Name + "-pool1", Namespace: bind.Namespace,
		Labels: map[string]string{"service": "designate-backendbind9", "component": "designate-backendbind9"}},
		Spec: appsv1.StatefulSetSpec{Replicas: ptr.To(int32(1))}}
	if err := backend.Create(ctx, poolBackend); err != nil {
		t.Fatal(err)
	}
	checkBackend := func() {
		t.Helper()
		result, err := backend.reconcileByPoolMode(ctx, bind, h, "", nil, nil, nil)
		if err != nil || result.RequeueAfter == 0 {
			t.Fatalf("expected backend to wait for validated removal, got %+v, %v", result, err)
		}
		if err := backend.Get(ctx, client.ObjectKeyFromObject(poolBackend), poolBackend); err != nil || *poolBackend.Spec.Replicas != 1 {
			t.Fatalf("pool1 backend not preserved: %v", err)
		}
	}
	checkBackend()
	reconciler := &DesignateReconciler{Client: backend.Client, Scheme: backend.Scheme}
	if err := reconciler.reconcileMultipoolConfigMap(ctx, parent, h); err != nil {
		t.Fatal(err)
	}
	api := http.NewServeMux()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	api.HandleFunc("POST /v3/auth/tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Subject-Token", "test-token")
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":{"expires_at":"2099-01-01T00:00:00Z","catalog":[
			{"type":"identity","endpoints":[{"interface":"internal","region":"RegionOne","url":%q}]},
			{"type":"dns","endpoints":[{"interface":"internal","region":"RegionOne","url":%q}]}]}}`, server.URL+"/v3/", server.URL+"/v2/")
	})
	var poolResponse, zonePool atomic.Value
	poolResponse.Store(`{"pools":[{"name":"pool1","id":"tenant-pool"}]}`)
	zonePool.Store("tenant-pool")
	api.HandleFunc("GET /v2/pools", func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Query().Get("name") != "pool1" {
			t.Errorf("unexpected pool lookup: %s", req.URL.RawQuery)
		}
		_, _ = fmt.Fprint(w, poolResponse.Load())
	})
	api.HandleFunc("GET /v2/zones", func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("X-Auth-All-Projects") != "true" {
			t.Error("pool removal must check other projects' zones")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"zones":[{"name":"tenant.example.","pool_id":%q,"project_id":"tenant"}]}`, zonePool.Load())
	})
	keystone := &keystonev1.KeystoneAPI{ObjectMeta: metav1.ObjectMeta{Name: "keystone", Namespace: bind.Namespace}}
	keystone.Spec.AdminUser, keystone.Spec.AdminProject, keystone.Spec.Region = "admin", "admin", "RegionOne"
	keystone.Spec.Secret, keystone.Spec.PasswordSelectors.Admin = "keystone-password", "AdminPassword"
	keystone.Status.APIEndpoints = map[string]string{"internal": server.URL + "/v3/"}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: keystone.Spec.Secret, Namespace: bind.Namespace}, Data: map[string][]byte{"AdminPassword": []byte("test-password")}}
	for _, obj := range []client.Object{keystone, secret} {
		if err := backend.Create(ctx, obj); err != nil {
			t.Fatal(err)
		}
	}
	config := &designate.MultipoolConfig{Pools: getTranslatedPools(t, reconciler)}
	result, err := reconciler.validatePoolRemovals(ctx, parent, h, config)
	input := parent.Status.Conditions.Get(condition.InputReadyCondition)
	if err != nil || result.RequeueAfter == 0 || input == nil || input.Status != corev1.ConditionFalse || !strings.Contains(input.Message, "pool has active DNS zones") {
		t.Fatalf("expected in-use pool to block reset, got %+v, %+v, %v", input, result, err)
	}
	checkBackend()
	zonePool.Store("default-pool")
	if result, err := reconciler.validatePoolRemovals(ctx, parent, h, config); err != nil || !result.IsZero() {
		t.Fatalf("zone in retained default pool should not block reset, got %+v, %v", result, err)
	}
	poolResponse.Store(`{}`)
	if _, err := reconciler.validatePoolRemovals(ctx, parent, h, config); err == nil {
		t.Fatal("incomplete pool lookup should block reset")
	}
}
