/*
Copyright 2024.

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

package functional_test

import (
	"fmt"
	"math/rand"
	"net"
	"regexp"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2" //revive:disable:dot-imports
	. "github.com/onsi/gomega"    //revive:disable:dot-imports
	"github.com/onsi/gomega/gbytes"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8s_errors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/openstack-k8s-operators/lib-common/modules/common/condition"
	"github.com/openstack-k8s-operators/lib-common/modules/common/service"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	//revive:disable-next-line:dot-imports
	validator "github.com/go-playground/validator/v10"
	designatev1 "github.com/openstack-k8s-operators/designate-operator/api/v1beta1"
	"github.com/openstack-k8s-operators/designate-operator/internal/designate"
	"github.com/openstack-k8s-operators/designate-operator/internal/designatecentral"
	"github.com/openstack-k8s-operators/designate-operator/internal/designateproducer"
	"github.com/openstack-k8s-operators/designate-operator/internal/designateunbound"
	rabbitmqv1 "github.com/openstack-k8s-operators/infra-operator/apis/rabbitmq/v1beta1"
	topologyv1 "github.com/openstack-k8s-operators/infra-operator/apis/topology/v1beta1"
	. "github.com/openstack-k8s-operators/lib-common/modules/common/test/helpers"
	mariadbv1 "github.com/openstack-k8s-operators/mariadb-operator/api/v1beta1"
)

func createAndSimulateKeystone(
	designateName types.NamespacedName,
) APIFixtures {
	apiFixtures := SetupAPIFixtures(logger)
	keystoneName := keystone.CreateKeystoneAPIWithFixture(namespace, apiFixtures.Keystone)
	DeferCleanup(keystone.DeleteKeystoneAPI, keystoneName)
	keystonePublicEndpoint := fmt.Sprintf("http://keystone-for-%s-public", designateName.Name)
	SimulateKeystoneReady(keystoneName, keystonePublicEndpoint, apiFixtures.Keystone.Endpoint())
	return apiFixtures
}

func createAndSimulateDesignateSecrets(
	designateName types.NamespacedName,
) {
	DeferCleanup(k8sClient.Delete, ctx, CreateDesignateSecret(designateName.Namespace))
}

func createAndSimulateTransportURL(
	transportURLName types.NamespacedName,
	transportURLSecretName types.NamespacedName,
) {
	DeferCleanup(k8sClient.Delete, ctx, CreateTransportURL(transportURLName))
	DeferCleanup(k8sClient.Delete, ctx, CreateTransportURLSecret(transportURLSecretName))
	infra.SimulateTransportURLReady(transportURLName)
}

func createAndSimulateNSRecordsConfigMap(
	NsRecordsConfigMapName types.NamespacedName,
) {
	configMap := CreateDesignateNSRecordsConfigMap(NsRecordsConfigMapName)
	err := k8sClient.Create(ctx, configMap)
	Expect(err).ToNot(HaveOccurred())

	Eventually(func() error {
		return k8sClient.Get(ctx, NsRecordsConfigMapName, &corev1.ConfigMap{})
	}, timeout, interval).Should(Succeed())

	DeferCleanup(k8sClient.Delete, ctx, configMap)
}
func simulateCentralReadyCount(designateName types.NamespacedName, readyCount int32) {
	// Patching Designate.Status.DesignateCentralReadyCount directly only sticks for one
	// reconcile: the Designate controller re-derives this field from the real
	// DesignateCentral CR's Status.ReadyCount on every pass, so a bare status patch here
	// gets clobbered back as soon as the next reconcile runs. Simulate readiness on the
	// actual backing Deployment instead, so it flows durably through
	// DesignateCentral.Status.ReadyCount -> Designate.Status.DesignateCentralReadyCount on
	// every reconcile, the same way the rest of the suite simulates readiness elsewhere.
	if readyCount > 0 {
		th.SimulateDeploymentReplicaReady(types.NamespacedName{
			Namespace: designateName.Namespace,
			Name:      fmt.Sprintf("%s-central", designateName.Name),
		})
	}
	Eventually(func(g Gomega) {
		designate := GetDesignate(designateName)
		designate.Status.DesignateCentralReadyCount = readyCount
		g.Expect(th.K8sClient.Status().Update(th.Ctx, designate)).To(Succeed())
	}, th.Timeout, th.Interval).Should(Succeed())
}

func createAndSimulateDB(spec map[string]any) {
	DeferCleanup(
		mariadb.DeleteDBService,
		mariadb.CreateDBService(
			namespace,
			spec["databaseInstance"].(string),
			corev1.ServiceSpec{
				Ports: []corev1.ServicePort{{Port: 3306}},
			},
		),
	)
	mariadb.CreateMariaDBAccount(namespace, spec["databaseAccount"].(string), mariadbv1.MariaDBAccountSpec{
		Secret:   "osp-secret",
		UserName: "designate",
	})
	mariadb.CreateMariaDBDatabase(namespace, designate.DatabaseCRName, mariadbv1.MariaDBDatabaseSpec{})
	mariadb.SimulateMariaDBAccountCompleted(types.NamespacedName{Namespace: namespace, Name: spec["databaseAccount"].(string)})
	mariadb.SimulateMariaDBDatabaseCompleted(types.NamespacedName{Namespace: namespace, Name: designate.DatabaseCRName})
}

func createAndSimulateBind9(bind9Name types.NamespacedName) {
	bind9Spec := GetDefaultDesignateBackendbind9Spec()
	DeferCleanup(k8sClient.Delete, ctx, CreateDesignateBackendbind9(bind9Name, bind9Spec))
}

func createAndSimulateMdns(mdnsName types.NamespacedName) {
	mdnsSpec := GetDefaultDesignateMdnsSpec()
	DeferCleanup(k8sClient.Delete, ctx, CreateDesignateMdns(mdnsName, mdnsSpec))
}

func createAndSimulateUnbound(unboundName types.NamespacedName) {
	unboundSpec := GetDefaultUnboundSpec()
	DeferCleanup(k8sClient.Delete, ctx, CreateDesignateUnbound(unboundName, unboundSpec))
}

var _ = Describe("Designate controller", func() {
	var name string
	var spec map[string]any
	var designateName types.NamespacedName
	var designateAPIName types.NamespacedName
	var designateCentralName types.NamespacedName
	var designateProducerName types.NamespacedName
	var designateBind9Name types.NamespacedName
	var designateMdnsName types.NamespacedName
	var designateNSRecordConfigMapName types.NamespacedName
	var transportURLName types.NamespacedName
	var transportURLSecretName types.NamespacedName
	var designateDBSyncName types.NamespacedName
	var designateRedisName types.NamespacedName
	var designateUnboundName types.NamespacedName
	var bind9ReplicaCount int
	var mdnsReplicaCount int
	var unboundReplicaCount int
	var designateTopologies []types.NamespacedName

	BeforeEach(func() {
		name = fmt.Sprintf("designate-%s", uuid.New().String()[:10])
		bind9ReplicaCount = rand.Intn(5) + 1   // #nosec G404
		mdnsReplicaCount = rand.Intn(5) + 1    // #nosec G404
		unboundReplicaCount = rand.Intn(5) + 1 // #nosec G404
		spec = GetDefaultDesignateSpec(bind9ReplicaCount, mdnsReplicaCount, unboundReplicaCount)

		designateName = types.NamespacedName{
			Namespace: namespace,
			Name:      name,
		}

		designateAPIName = types.NamespacedName{
			Namespace: namespace,
			Name:      fmt.Sprintf("%s-api", name),
		}

		designateCentralName = types.NamespacedName{
			Namespace: namespace,
			Name:      fmt.Sprintf("%s-central", name),
		}

		designateProducerName = types.NamespacedName{
			Namespace: namespace,
			Name:      fmt.Sprintf("%s-producer", name),
		}

		transportURLName = types.NamespacedName{
			Namespace: namespace,
			Name:      name + "-designate-transport",
		}

		transportURLSecretName = types.NamespacedName{
			Namespace: namespace,
			Name:      RabbitmqSecretName,
		}

		designateDBSyncName = types.NamespacedName{
			Namespace: namespace,
			Name:      designateName.Name + "-db-sync",
		}

		designateRedisName = types.NamespacedName{
			Namespace: namespace,
			Name:      "designate-redis",
		}

		designateBind9Name = types.NamespacedName{
			Namespace: namespace,
			Name:      fmt.Sprintf("designate-bind9-%s", uuid.New().String()),
		}

		designateMdnsName = types.NamespacedName{
			Namespace: namespace,
			Name:      fmt.Sprintf("designate-mdns-%s", uuid.New().String()),
		}

		designateUnboundName = types.NamespacedName{
			Namespace: namespace,
			Name:      fmt.Sprintf("designate-unbound-%s", uuid.New().String()),
		}

		designateNSRecordConfigMapName = types.NamespacedName{
			Namespace: namespace,
			Name:      designate.NsRecordsConfigMap,
		}
		designateTopologies = []types.NamespacedName{
			{
				Namespace: namespace,
				Name:      fmt.Sprintf("%s-global", designateName.Name),
			},
			{
				Namespace: namespace,
				Name:      fmt.Sprintf("%s-api", designateName.Name),
			},
			{
				Namespace: namespace,
				Name:      fmt.Sprintf("%s-central", designateName.Name),
			},
			{
				Namespace: namespace,
				Name:      fmt.Sprintf("%s-producer", designateName.Name),
			},
		}
	})

	When("a Designate instance is created", func() {
		BeforeEach(func() {
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
		})

		It("should have the Spec fields initialized", func() {
			designate := GetDesignate(designateName)
			Expect(designate.Spec.DatabaseInstance).Should(Equal("test-designate-db-instance"))
			Expect(designate.Spec.Secret).Should(Equal(SecretName))
		})

		It("should have the Status fields initialized", func() {
			designate := GetDesignate(designateName)
			Expect(designate.Status.DatabaseHostname).Should(Equal(""))
			Expect(designate.Status.TransportURLSecret).Should(Equal(""))
			Expect(designate.Status.DesignateAPIReadyCount).Should(Equal(int32(0)))
			Expect(designate.Status.DesignateCentralReadyCount).Should(Equal(int32(0)))
			Expect(designate.Status.DesignateWorkerReadyCount).Should(Equal(int32(0)))
			Expect(designate.Status.DesignateMdnsReadyCount).Should(Equal(int32(0)))
			Expect(designate.Status.DesignateProducerReadyCount).Should(Equal(int32(0)))
			Expect(designate.Status.DesignateBackendbind9ReadyCount).Should(Equal(int32(0)))
			Expect(designate.Status.DesignateUnboundReadyCount).Should(Equal(int32(0)))
		})

		It("should have Unknown Conditions initialized as TransportUrl not created", func() {
			for _, cond := range []condition.Type{
				condition.RabbitMqTransportURLReadyCondition,
				condition.DBReadyCondition,
				condition.ServiceConfigReadyCondition,
			} {
				th.ExpectCondition(
					designateName,
					ConditionGetterFunc(DesignateConditionGetter),
					cond,
					corev1.ConditionUnknown,
				)
			}
			// TODO(oschwart) InputReadyCondition is set to False while the controller is waiting for the transportURL to be created, this is probably not the correct behavior
			for _, cond := range []condition.Type{
				condition.InputReadyCondition,
				condition.ReadyCondition,
			} {
				th.ExpectCondition(
					designateName,
					ConditionGetterFunc(DesignateConditionGetter),
					cond,
					corev1.ConditionFalse,
				)
			}
		})

		It("should have a finalizer", func() {
			// the reconciler loop adds the finalizer so we have to wait for
			// it to run
			Eventually(func() []string {
				return GetDesignate(designateName).Finalizers
			}, timeout, interval).Should(ContainElement("openstack.org/designate"))
		})

		It("should not create a secret", func() {
			secret := types.NamespacedName{
				Namespace: designateName.Namespace,
				Name:      fmt.Sprintf("%s-%s", designateName.Name, "config-data"),
			}
			th.AssertSecretDoesNotExist(secret)
		})
	})

	// TransportURL
	When("a proper secret is provider, TransportURL is created", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
		})

		It("should be in state of having the input ready", func() {
			th.ExpectCondition(
				designateName,
				ConditionGetterFunc(DesignateConditionGetter),
				condition.InputReadyCondition,
				corev1.ConditionTrue,
			)
		})

		It("should be in state of having the TransportURL ready", func() {
			th.ExpectCondition(
				designateName,
				ConditionGetterFunc(DesignateConditionGetter),
				condition.RabbitMqTransportURLReadyCondition,
				corev1.ConditionTrue,
			)
		})

		It("should not create a secret", func() {
			secret := types.NamespacedName{
				Namespace: designateName.Namespace,
				Name:      fmt.Sprintf("%s-%s", designateName.Name, "config-data"),
			}
			th.AssertSecretDoesNotExist(secret)
		})
	})

	// DB
	When("DB is created", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			DeferCleanup(
				mariadb.DeleteDBService,
				mariadb.CreateDBService(
					namespace,
					GetDesignate(designateName).Spec.DatabaseInstance,
					corev1.ServiceSpec{
						Ports: []corev1.ServicePort{{Port: 3306}},
					},
				),
			)
		})

		It("should set DBReady Condition and set DatabaseHostname Status", func() {
			mariadb.SimulateMariaDBAccountCompleted(types.NamespacedName{Namespace: namespace, Name: GetDesignate(designateName).Spec.DatabaseAccount})
			mariadb.SimulateMariaDBDatabaseCompleted(types.NamespacedName{Namespace: namespace, Name: designate.DatabaseCRName})
			th.SimulateJobSuccess(designateDBSyncName)
			designate := GetDesignate(designateName)
			hostname := "hostname-for-" + designate.Spec.DatabaseInstance + "." + namespace + ".svc"
			Expect(designate.Status.DatabaseHostname).To(Equal(hostname))

			th.ExpectCondition(
				designateName,
				ConditionGetterFunc(DesignateConditionGetter),
				condition.DBReadyCondition,
				corev1.ConditionTrue,
			)

			th.ExpectCondition(
				designateName,
				ConditionGetterFunc(DesignateConditionGetter),
				condition.DBSyncReadyCondition,
				corev1.ConditionTrue,
			)
		})
	})

	When("the DB sync job is running", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
		})

		It("does not start services before the database migration completes", func() {
			// Wait for the input hash to be persisted and the job to be created.
			th.GetJob(designateDBSyncName)

			Consistently(func(g Gomega) {
				g.Expect(k8s_errors.IsNotFound(k8sClient.Get(ctx, designateCentralName, &designatev1.DesignateCentral{}))).To(BeTrue())
				g.Expect(k8s_errors.IsNotFound(k8sClient.Get(ctx, types.NamespacedName{
					Namespace: designateName.Namespace,
					Name:      designateName.Name + "-mdns",
				}, &designatev1.DesignateMdns{}))).To(BeTrue())
			}, 2*time.Second, interval).Should(Succeed())
		})
	})

	// Cluster Network defaults
	When("The Cluster Network is not set", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateUnbound(designateUnboundName)

			createAndSimulateDB(spec)
			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))

			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))

			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("falls back to default join subnets when cluster network is missing", func() {

			Eventually(func(g Gomega) {
				unboundName := types.NamespacedName{
					Namespace: designateName.Namespace,
					Name:      fmt.Sprintf("%s-unbound", designateName.Name),
				}
				secret := th.GetSecret(types.NamespacedName{Namespace: unboundName.Namespace, Name: fmt.Sprintf("%s-config-data", unboundName.Name)})
				g.Expect(secret).ToNot(BeNil())
				conf := string(secret.Data["00-base-unbound.conf"])
				g.Expect(conf).To(ContainSubstring(designateunbound.DefaultJoinSubnetV4))
				g.Expect(conf).To(ContainSubstring(designateunbound.DefaultJoinSubnetV6))
			}, timeout, interval).Should(Succeed())
		})
	})

	// Config
	When("The Config Secrets are created", func() {

		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateUnbound(designateUnboundName)

			createAndSimulateDB(spec)
			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))

			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))

			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("should set Service Config Ready Condition", func() {
			th.ExpectCondition(
				designateName,
				ConditionGetterFunc(DesignateConditionGetter),
				condition.ServiceConfigReadyCondition,
				corev1.ConditionTrue,
			)
		})

		It("should create the 00-config.conf file in a Secret", func() {
			instance := GetDesignate(designateName)

			configData := th.GetSecret(
				types.NamespacedName{
					Namespace: designateName.Namespace,
					Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
			Expect(configData).ShouldNot(BeNil())
			conf := string(configData.Data["00-config.conf"])

			dbs := []struct {
				Name            string
				DatabaseAccount string
				Keyword         string
			}{
				{
					Name:            designate.DatabaseName,
					DatabaseAccount: instance.Spec.DatabaseAccount,
					Keyword:         "connection",
				},
			}

			for _, db := range dbs {
				databaseAccount := mariadb.GetMariaDBAccount(
					types.NamespacedName{
						Namespace: namespace,
						Name:      db.DatabaseAccount})
				databaseSecret := th.GetSecret(
					types.NamespacedName{
						Namespace: namespace,
						Name:      databaseAccount.Spec.Secret})

				Expect(conf).Should(
					ContainSubstring(
						fmt.Sprintf(
							"%s=mysql+pymysql://%s:%s@%s/%s?read_default_file=/etc/my.cnf",
							db.Keyword,
							databaseAccount.Spec.UserName,
							databaseSecret.Data[mariadbv1.DatabasePasswordSelector],
							instance.Status.DatabaseHostname,
							db.Name)))
			}
			Expect(conf).Should(
				MatchRegexp(`backend_url=redis://designate-redis:6379/`),
			)
		})

		It("should create a Secret for the scripts", func() {
			scriptData := th.GetSecret(
				types.NamespacedName{
					Namespace: designateName.Namespace,
					Name:      fmt.Sprintf("%s-scripts", designateName.Name)})
			Expect(scriptData).ShouldNot(BeNil())
		})
	})

	// API Deployment
	When("Designate is created with nodeSelector", func() {
		BeforeEach(func() {
			spec["nodeSelector"] = map[string]any{
				"foo": "bar",
			}
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)

			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))

			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))

			th.SimulateJobSuccess(designateDBSyncName)

			// TODO: assert nodeSelector on more resources when supported
		})

		It("sets nodeSelector in resource specs", func() {
			Eventually(func(g Gomega) {
				g.Expect(th.GetJob(designateDBSyncName).Spec.Template.Spec.NodeSelector).To(Equal(map[string]string{"foo": "bar"}))
			}, timeout, interval).Should(Succeed())
		})

		It("updates nodeSelector in resource specs when changed", func() {
			Eventually(func(g Gomega) {
				g.Expect(th.GetJob(designateDBSyncName).Spec.Template.Spec.NodeSelector).To(Equal(map[string]string{"foo": "bar"}))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				newNodeSelector := map[string]string{
					"foo2": "bar2",
				}
				designate.Spec.NodeSelector = &newNodeSelector
				g.Expect(k8sClient.Update(ctx, designate)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				th.SimulateJobSuccess(designateDBSyncName)
				g.Expect(th.GetJob(designateDBSyncName).Spec.Template.Spec.NodeSelector).To(Equal(map[string]string{"foo2": "bar2"}))
			}, timeout, interval).Should(Succeed())
		})

		It("removes nodeSelector from resource specs when cleared", func() {
			Eventually(func(g Gomega) {
				g.Expect(th.GetJob(designateDBSyncName).Spec.Template.Spec.NodeSelector).To(Equal(map[string]string{"foo": "bar"}))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				emptyNodeSelector := map[string]string{}
				designate.Spec.NodeSelector = &emptyNodeSelector
				g.Expect(k8sClient.Update(ctx, designate)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				th.SimulateJobSuccess(designateDBSyncName)
				g.Expect(th.GetJob(designateDBSyncName).Spec.Template.Spec.NodeSelector).To(BeNil())
			}, timeout, interval).Should(Succeed())
		})

		It("removes nodeSelector from resource specs when nilled", func() {
			Eventually(func(g Gomega) {
				g.Expect(th.GetJob(designateDBSyncName).Spec.Template.Spec.NodeSelector).To(Equal(map[string]string{"foo": "bar"}))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				designate.Spec.NodeSelector = nil
				g.Expect(k8sClient.Update(ctx, designate)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				th.SimulateJobSuccess(designateDBSyncName)
				g.Expect(th.GetJob(designateDBSyncName).Spec.Template.Spec.NodeSelector).To(BeNil())
			}, timeout, interval).Should(Succeed())
		})
	})

	When("Designate Bind9 and Mdns services are created", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)

			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))

			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)

			createAndSimulateBind9(designateBind9Name)
			createAndSimulateMdns(designateMdnsName)
		})

		It("should have Unknown or False Conditions initialized for Designate services conditions initially", func() {
			// With actual controllers running, conditions may transition from Unknown to False
			// quickly if dependencies aren't ready yet. Both Unknown and False are acceptable
			// initial states.
			for _, cond := range []condition.Type{
				designatev1.DesignateMdnsReadyCondition,
				designatev1.DesignateUnboundReadyCondition,
				designatev1.DesignateWorkerReadyCondition,
				designatev1.DesignateAPIReadyCondition,
				designatev1.DesignateCentralReadyCondition,
				designatev1.DesignateProducerReadyCondition,
				designatev1.DesignateBackendbind9ReadyCondition,
			} {
				Eventually(func(g Gomega) {
					instance := GetDesignate(designateName)
					c := instance.Status.Conditions.Get(cond)
					g.Expect(c).NotTo(BeNil(), "condition %s should exist", cond)
					// Condition should be Unknown or False initially (not True)
					g.Expect(c.Status).To(Or(Equal(corev1.ConditionUnknown), Equal(corev1.ConditionFalse)),
						"condition %s should be Unknown or False initially, got: %s", cond, c.Status)
				}, timeout, interval).Should(Succeed())
			}
		})

		It("should create ConfigMaps for Bind9, Mdns and Unbound predictable IPs", func() {
			bindConfigMap := th.GetConfigMap(types.NamespacedName{
				Name:      designate.BindPredIPConfigMap,
				Namespace: namespace})
			// ConfigMap should have both bind_address_N and rndc_key_N entries
			Expect(bindConfigMap.Data).To(HaveLen(bind9ReplicaCount * 2))

			usedIPs := make(map[string]bool)
			bindAddressCount := 0
			rndcKeyCount := 0
			bindAddressRegex := regexp.MustCompile(`^bind_address_\d+$`)
			rndcKeyRegex := regexp.MustCompile(`^rndc_key_\d+$`)
			for key, value := range bindConfigMap.Data {
				// verify key format (either bind_address_N or rndc_key_N)
				if bindAddressRegex.MatchString(key) {
					bindAddressCount++
					// verify valid IP format
					ip := net.ParseIP(value)
					Expect(ip).NotTo(BeNil(), "Invalid IP format: %s", value)

					// check there are no duplicate IPs
					Expect(usedIPs[value]).To(BeFalse(), "Duplicate IP found: %s", value)
					usedIPs[value] = true
				} else if rndcKeyRegex.MatchString(key) {
					rndcKeyCount++
					// verify rndc key name format (rndc-key-N)
					Expect(value).To(MatchRegexp(`^rndc-key-\d+$`))
				} else {
					Fail(fmt.Sprintf("Unexpected key format in bind ConfigMap: %s", key))
				}
			}
			// Verify we have the correct number of each type
			Expect(bindAddressCount).To(Equal(bind9ReplicaCount))
			Expect(rndcKeyCount).To(Equal(bind9ReplicaCount))

			mdnsConfigMap := th.GetConfigMap(types.NamespacedName{
				Name:      designate.MdnsPredIPConfigMap,
				Namespace: namespace})
			Expect(mdnsConfigMap.Data).To(HaveLen(mdnsReplicaCount))
			for key, ipAddress := range mdnsConfigMap.Data {
				// verify key with mdns_address_N format
				Expect(key).To(MatchRegexp(`^mdns_address_\d+$`))

				// verify valid IP format
				ip := net.ParseIP(ipAddress)
				Expect(ip).NotTo(BeNil(), "Invalid IP format: %s", ipAddress)

				// check there are no duplicate IPs
				Expect(usedIPs[ipAddress]).To(BeFalse(), "Duplicate IP found: %s", ipAddress)
				usedIPs[ipAddress] = true
			}

			unboundConfigMap := th.GetConfigMap(types.NamespacedName{
				Name:      designate.UnboundPredIPConfigMap,
				Namespace: namespace})
			Expect(unboundConfigMap.Data).To(HaveLen(unboundReplicaCount))
			for key, ipAddress := range unboundConfigMap.Data {
				// verify key with unbound_address_N format
				Expect(key).To(MatchRegexp(`^unbound_address_\d+$`))

				// verify valid IP format
				ip := net.ParseIP(ipAddress)
				Expect(ip).NotTo(BeNil(), "Invalid IP format: %s", ipAddress)

				// check there are no duplicate IPs across all services
				Expect(usedIPs[ipAddress]).To(BeFalse(), "Duplicate IP found: %s", ipAddress)
				usedIPs[ipAddress] = true
			}
		})
	})

	When("Designate ns_records ConfigMap is created", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)

			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)

			createAndSimulateBind9(designateBind9Name)
			createAndSimulateMdns(designateMdnsName)
			createAndSimulateNSRecordsConfigMap(designateNSRecordConfigMapName)
			simulateCentralReadyCount(designateName, 1)
		})

		It("warns about planned deprecation of CR pool fields", func() {
			logs := gbytes.NewBuffer()
			GinkgoWriter.TeeTo(logs)
			DeferCleanup(GinkgoWriter.ClearTeeWriters)
			warning := regexp.QuoteMeta("spec.nsRecords, spec.designateBackendbind9.replicas, and "+
				"spec.designateBackendbind9.override.services are planned for deprecation in RHOSO 19.") + ".*" + regexp.QuoteMeta(designateName.Name)

			Eventually(func() error {
				instance := GetDesignate(designateName)
				replicas := *instance.Spec.DesignateBackendbind9.Replicas + 1
				instance.Spec.DesignateBackendbind9.Replicas = &replicas
				return k8sClient.Update(ctx, instance)
			}, timeout, interval).Should(Succeed())
			Eventually(logs, timeout, interval).Should(gbytes.Say(warning))

			multipool := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: designate.MultipoolConfigMapName, Namespace: namespace},
				Data: map[string]string{designate.MultipoolConfigMapKey: `- name: default
  bindReplicas: 1
  nsRecords:
    - hostname: ns-multipool.example.org.
      priority: 1`},
			}
			Expect(k8sClient.Create(ctx, multipool)).To(Succeed())
			DeferCleanup(k8sClient.Delete, ctx, multipool)
			poolsName := types.NamespacedName{Name: designate.PoolsYamlConfigMap, Namespace: namespace}
			Eventually(func(g Gomega) {
				pools := &corev1.ConfigMap{}
				g.Expect(k8sClient.Get(ctx, poolsName, pools)).To(Succeed())
				g.Expect(pools.Data[designate.PoolsYamlContent]).To(ContainSubstring("ns-multipool.example.org."))
			}, timeout, interval).Should(Succeed())
			Expect(logs.Clear()).To(Succeed())
			Consistently(logs, time.Second, interval).ShouldNot(gbytes.Say(warning))

			Eventually(func() error {
				instance := GetDesignate(designateName)
				instance.Spec.DesignateBackendbind9.Override.Services = []service.OverrideSpec{{
					Spec: &service.OverrideServiceSpec{Type: corev1.ServiceTypeClusterIP},
				}}
				return k8sClient.Update(ctx, instance)
			}, timeout, interval).Should(Succeed())
			Eventually(logs, timeout, interval).Should(gbytes.Say(warning))
		})

		It("publishes non-default TSIG identities outside AZ mode and watches key mapping updates", func() {
			multipool := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: designate.MultipoolConfigMapName, Namespace: namespace},
				Data: map[string]string{"pools": `- name: default
  bindReplicas: 1
  nsRecords:
    - hostname: ns1.example.org.
      priority: 1
- name: pool1
  bindReplicas: 1
  nsRecords:
    - hostname: ns2.example.org.
      priority: 1`},
			}
			// The CRD-based configuration may already have been translated into
			// the default-only multipool ConfigMap. Replace its data instead of
			// failing on AlreadyExists when installing this explicit config.
			err := k8sClient.Create(ctx, multipool)
			if k8s_errors.IsAlreadyExists(err) {
				existing := &corev1.ConfigMap{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(multipool), existing)).To(Succeed())
				existing.Data = multipool.Data
				Expect(k8sClient.Update(ctx, existing)).To(Succeed())
				multipool = existing
			} else {
				Expect(err).To(Succeed())
			}
			DeferCleanup(k8sClient.Delete, ctx, multipool)
			keyID := "11111111-1111-1111-1111-111111111111"
			canonical := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: designateName.Name + "-backendbind9" + designate.TsigSecretSuffix, Namespace: namespace},
				Data:       map[string][]byte{designate.TSIGKeyIDsDataKey: []byte(fmt.Sprintf(`{"default":"legacy-default-key","pool1":%q}`, keyID))},
			}
			err = k8sClient.Create(ctx, canonical)
			if k8s_errors.IsAlreadyExists(err) {
				existing := &corev1.Secret{}
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(canonical), existing)).To(Succeed())
				existing.Data = canonical.Data
				Expect(k8sClient.Update(ctx, existing)).To(Succeed())
				canonical = existing
			} else {
				Expect(err).To(Succeed())
			}
			DeferCleanup(k8sClient.Delete, ctx, canonical)
			expectedPools := 2
			pool2KeyID := ""
			checkPools := func(g Gomega, expectedKey string) {
				cm := th.GetConfigMap(types.NamespacedName{Name: designate.PoolsYamlConfigMap, Namespace: namespace})
				var pools []designate.Pool
				g.Expect(yaml.Unmarshal([]byte(cm.Data[designate.PoolsYamlContent]), &pools)).To(Succeed())
				g.Expect(pools).To(HaveLen(expectedPools))
				for _, pool := range pools {
					expected := ""
					switch pool.Name {
					case "pool1":
						expected = expectedKey
					case "pool2":
						expected = pool2KeyID
					}
					g.Expect(pool.Targets).NotTo(BeEmpty())
					for _, target := range pool.Targets {
						g.Expect(target.TSIGKeyID).To(Equal(expected))
					}
					for _, ns := range pool.Nameservers {
						g.Expect(ns.TSIGKeyID).To(BeEmpty())
					}
				}
			}
			Eventually(func(g Gomega) { checkPools(g, keyID) }, timeout, interval).Should(Succeed())
			// A canonical Secret event must trigger regeneration without a CR spec change.
			newID := "22222222-2222-2222-2222-222222222222"
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(canonical), canonical)).To(Succeed())
				canonical.Data[designate.TSIGKeyIDsDataKey] = []byte(fmt.Sprintf(`{"pool1":%q}`, newID))
				canonical.Annotations = map[string]string{"tsig-keys-ready": "false"}
				g.Expect(k8sClient.Update(ctx, canonical)).To(Succeed())
			}, timeout, interval).Should(Succeed())
			// A scheduling correction must reach BIND while key publication waits.
			// Otherwise a rollout that cannot start would block its own recovery.
			nodeSelector := map[string]string{"kubernetes.io/hostname": "recovered-bind-node"}
			Eventually(func(g Gomega) {
				instance := GetDesignate(designateName)
				instance.Spec.DesignateBackendbind9.NodeSelector = &nodeSelector
				g.Expect(k8sClient.Update(ctx, instance)).To(Succeed())
			}, timeout, interval).Should(Succeed())
			Eventually(func(g Gomega) {
				backendName := types.NamespacedName{Name: designateName.Name + "-backendbind9", Namespace: namespace}
				g.Expect(GetDesignateBackendbind9(backendName).Spec.NodeSelector).To(Equal(&nodeSelector))
				checkPools(g, keyID)
			}, timeout, interval).Should(Succeed())
			// A pool added during rollout must still be registered so the backend
			// can discover its UUID and create its key. Keep the applied identities.
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(multipool), multipool)).To(Succeed())
				multipool.Data["pools"] += `
- name: pool2
  bindReplicas: 1
  nsRecords:
    - hostname: ns3.example.org.
      priority: 1`
				g.Expect(k8sClient.Update(ctx, multipool)).To(Succeed())
			}, timeout, interval).Should(Succeed())
			expectedPools = 3
			Eventually(func(g Gomega) { checkPools(g, keyID) }, timeout, interval).Should(Succeed())
			// Keep the last working IDs until BIND acknowledges the new key material.
			Consistently(func(g Gomega) { checkPools(g, keyID) }, time.Second, interval).Should(Succeed())
			pool2KeyID = "33333333-3333-3333-3333-333333333333"
			Eventually(func(g Gomega) {
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(canonical), canonical)).To(Succeed())
				canonical.Data[designate.TSIGKeyIDsDataKey] = []byte(fmt.Sprintf(`{"pool1":%q,"pool2":%q}`, newID, pool2KeyID))
				canonical.Annotations["tsig-keys-ready"] = "true"
				g.Expect(k8sClient.Update(ctx, canonical)).To(Succeed())
			}, timeout, interval).Should(Succeed())
			Eventually(func(g Gomega) { checkPools(g, newID) }, timeout, interval).Should(Succeed())
		})

		It("should have created a valid pools.yaml configmap", func() {
			nsRecordsConfigMap := th.GetConfigMap(types.NamespacedName{
				Name:      designate.NsRecordsConfigMap,
				Namespace: namespace})
			Expect(nsRecordsConfigMap).ToNot(BeNil())

			poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
				Name:      designate.PoolsYamlConfigMap,
				Namespace: namespace})
			Expect(poolsYamlConfigMap).ToNot(BeNil())

			var pools []designate.Pool
			err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
			Expect(err).ToNot(HaveOccurred())

			validate := validator.New()
			for _, pool := range pools {
				Expect(pool.Name).ToNot(BeEmpty(), "Pool name should not be an empty string")
				Expect(pool.Description).ToNot(BeEmpty(), "Pool description should not be an empty string")

				// Check attributes if exists
				if len(pool.Attributes) > 0 {
					for _, v := range pool.Attributes {
						Expect(v).ToNot(BeEmpty(), "Attribute value should not be an empty string")
					}
				}

				// Check NS records
				Expect(pool.NSRecords).ToNot(BeEmpty(), "NS records should not be empty")
				for _, ns := range pool.NSRecords {
					err := validate.Var(ns.Hostname, "fqdn")
					Expect(err).ToNot(HaveOccurred(), "NS record hostname should be valid FQDN")
					Expect(ns.Priority).To(BeNumerically(">", 0), "NS record priority should be a positive number")
				}

				// Check nameservers
				Expect(pool.Nameservers).ToNot(BeEmpty(), "Nameservers should not be empty")
				for _, ns := range pool.Nameservers {
					ip := net.ParseIP(ns.Host)
					Expect(ip).NotTo(BeNil(), "Nameserver host should be valid IP")
					Expect(ns.Port).To(Equal(53), "Nameserver port should be 53")
				}

				// Check targets
				Expect(pool.Targets).ToNot(BeEmpty(), "Targets should not be empty")
				var numOfBindHosts int
				for i, target := range pool.Targets {
					// Check target type (Designate Backend)
					Expect(target.Type).To(Equal("bind9"), "Only Bind9 is a supported Designate backend")

					// Check description format
					serverNum := i
					expectedDesc := fmt.Sprintf("BIND9 Server %d (%s)", serverNum, target.Options.Host)
					multipoolDesc := fmt.Sprintf("BIND9 Server for pool %s (%s)", pool.Name, target.Options.Host)
					Expect(target.Description).To(Or(Equal(expectedDesc), Equal(multipoolDesc)), "Target description format mismatch")

					// Check masters
					Expect(target.Masters).To(HaveLen(mdnsReplicaCount), "Masters count should match mdnsReplicaCount")
					for _, master := range target.Masters {
						ip := net.ParseIP(master.Host)
						Expect(ip).NotTo(BeNil(), "Master host should be valid IP")
						Expect(master.Port).To(BeNumerically(">", 0), "Master port should be a positive number")
					}

					// Check options
					Expect(target.Options.Host).To(Equal(target.Options.RNDCHost), "Options Host and RNDCHost should match")

					// We can't know the order which the nameservers are stored, so we make sure they match the options
					// host and rndc_host. After this loop we assert the len(nameservers) == len(hosts)
					foundMatch := false
					for _, ns := range pool.Nameservers {
						if ns.Host == target.Options.Host {
							foundMatch = true
							numOfBindHosts++
							break
						}
					}
					Expect(foundMatch).To(BeTrue(), "Options Host should match one of the nameserver hosts")

					// Check options values
					Expect(target.Options.Port).To(Equal(53), "Options port should be 53")
					Expect(target.Options.RNDCPort).To(BeNumerically(">", 0), "RNDC port should be a positive number")

					// Validate RNDC config file path
					expectedRndcPath := fmt.Sprintf("/etc/designate/rndc-keys/rndc-key-%d", serverNum)
					Expect(target.Options.RNDCKeyFile).To(Equal(expectedRndcPath), "RNDC config file path mismatch")
				}

				// Validate len(nameservers) == len(hosts) - which are all Bind9 hosts
				Expect(numOfBindHosts).To(Equal(len(pool.Nameservers)))

				if pool.CatalogZone != nil {
					err := validate.Var(pool.CatalogZone.FQDN, "fqdn")
					Expect(err).ToNot(HaveOccurred())
					Expect(pool.CatalogZone.Refresh).To(BeNumerically(">", 0), "catalog_zone_refresh should be a positive number")
				}
			}
		})

		It("should create the same pools.yaml hash when provided the same designate configmaps", func() {
			bindConfigMap := th.GetConfigMap(types.NamespacedName{
				Name:      designate.BindPredIPConfigMap,
				Namespace: namespace})
			mdnsConfigMap := th.GetConfigMap(types.NamespacedName{
				Name:      designate.MdnsPredIPConfigMap,
				Namespace: namespace})
			nsRecordsConfigMap := th.GetConfigMap(types.NamespacedName{
				Name:      designate.NsRecordsConfigMap,
				Namespace: namespace})

			var allNSRecords []designatev1.DesignateNSRecord
			for _, data := range nsRecordsConfigMap.Data {
				var nsRecords []designatev1.DesignateNSRecord
				err := yaml.Unmarshal([]byte(data), &nsRecords)
				Expect(err).ToNot(HaveOccurred())
				allNSRecords = append(allNSRecords, nsRecords...)
			}

			_, poolsYamlHash, err := designate.GeneratePoolsYamlDataAndHash(bindConfigMap.Data, mdnsConfigMap.Data, allNSRecords, nil, make(map[string][]designate.ExternalBind), make(map[string][]string), nil)
			Expect(err).ToNot(HaveOccurred())

			// we used to have inconsistent ordering, so generate the pools.yaml 10 times and make sure it is has exactly the same content
			for range 10 {
				_, newPoolsYamlHash, err := designate.GeneratePoolsYamlDataAndHash(bindConfigMap.Data, mdnsConfigMap.Data, allNSRecords, nil, make(map[string][]designate.ExternalBind), make(map[string][]string), nil)
				Expect(err).ToNot(HaveOccurred())
				Expect(poolsYamlHash).Should(Equal(newPoolsYamlHash))
			}
		})

		It("should create an empty designate-external-rndc secret", func() {
			Eventually(func(g Gomega) {
				secret := th.GetSecret(types.NamespacedName{
					Name:      designate.ExternalRndcData,
					Namespace: namespace,
				})
				g.Expect(secret).ToNot(BeNil())
				g.Expect(secret.Data).To(BeEmpty())
			}, timeout, interval).Should(Succeed())
		})

		It("reports an error and does not recreate the multipool ConfigMap after it is deleted", func() {
			// The reconciler records the deployed pool list in status, which is
			// how it knows the deployment is already running in multipool mode.
			Eventually(func(g Gomega) {
				instance := GetDesignate(designateName)
				g.Expect(instance.Status.Hash[designate.MultipoolPoolsHashKey]).To(Equal(designate.DefaultPoolName))
			}, timeout, interval).Should(Succeed())

			Expect(k8sClient.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
				Name:      designate.MultipoolConfigMapName,
				Namespace: namespace,
			}})).To(Succeed())

			Eventually(func(g Gomega) {
				conditions := DesignateConditionGetter(designateName)
				g.Expect(conditions.IsFalse(condition.InputReadyCondition)).To(BeTrue())
				inputCondition := conditions.Get(condition.InputReadyCondition)
				g.Expect(inputCondition).NotTo(BeNil())
				g.Expect(inputCondition.Message).To(ContainSubstring(designate.ErrMultipoolConfigMapMissing.Error()))
			}, timeout, interval).Should(Succeed())

			// The CR only holds the legacy pool fields, so it must not be used to
			// rebuild a default-only ConfigMap for a multipool deployment.
			Consistently(func(g Gomega) {
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      designate.MultipoolConfigMapName,
					Namespace: namespace,
				}, &corev1.ConfigMap{})
				g.Expect(k8s_errors.IsNotFound(err)).To(BeTrue())
			}, time.Second, interval).Should(Succeed())
		})
	})

	When("Designate is configured with external BIND9 servers", func() {
		var externalBindsSecretName types.NamespacedName

		BeforeEach(func() {
			externalBindsSecretName = types.NamespacedName{
				Namespace: namespace,
				Name:      ExternalBindsSecretTestName,
			}
			spec["externalBindsSecret"] = ExternalBindsSecretTestName

			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)
			createAndSimulateExternalBinds(externalBindsSecretName)

			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)

			createAndSimulateBind9(designateBind9Name)
			createAndSimulateMdns(designateMdnsName)
			createAndSimulateNSRecordsConfigMap(designateNSRecordConfigMapName)
			simulateCentralReadyCount(designateName, 1)
		})

		It("creates designate-external-rndc secret with RNDC key blocks", func() {
			Eventually(func(g Gomega) {
				secret := th.GetSecret(types.NamespacedName{
					Name:      designate.ExternalRndcData,
					Namespace: namespace,
				})
				g.Expect(secret).ToNot(BeNil())
				g.Expect(secret.Data).To(HaveKey("default-rndc-0"))

				rndcBlock := string(secret.Data["default-rndc-0"])
				g.Expect(rndcBlock).To(ContainSubstring(`key "rndc-key"`))
				g.Expect(rndcBlock).To(ContainSubstring("algorithm hmac-sha256"))
				g.Expect(rndcBlock).To(ContainSubstring(fmt.Sprintf(`secret "%s"`, ExternalRndcSecretValue)))
			}, timeout, interval).Should(Succeed())
		})

		It("records external binds secret hash in status", func() {
			Eventually(func(g Gomega) {
				designateCR := GetDesignate(designateName)
				g.Expect(designateCR.Status.Hash[designate.ExternalBindsData]).ToNot(BeEmpty())
			}, timeout, interval).Should(Succeed())
		})

		It("includes external BIND9 targets in pools.yaml", func() {
			Eventually(func(g Gomega) {
				poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				})
				g.Expect(poolsYamlConfigMap).ToNot(BeNil())

				var pools []designate.Pool
				err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(pools).To(HaveLen(1))

				pool := pools[0]
				g.Expect(pool.Targets).To(HaveLen(bind9ReplicaCount + 1))
				g.Expect(pool.Nameservers).To(HaveLen(bind9ReplicaCount + 1))

				externalTarget := pool.Targets[len(pool.Targets)-1]
				g.Expect(externalTarget.Type).To(Equal("bind9"))
				g.Expect(externalTarget.Description).To(Equal(
					fmt.Sprintf("External BIND9 Server 0 (%s)", ExternalBindName)))
				g.Expect(externalTarget.Options.Host).To(Equal(ExternalBindAddress))
				g.Expect(externalTarget.Options.RNDCHost).To(Equal(ExternalBindAddress))
				g.Expect(externalTarget.Options.Port).To(Equal(53))
				g.Expect(externalTarget.Options.RNDCPort).To(Equal(953))
				g.Expect(externalTarget.Options.RNDCKeyFile).To(Equal(
					fmt.Sprintf("%s/default-rndc-0", designate.RndcConfDir)))

				externalNameserver := pool.Nameservers[len(pool.Nameservers)-1]
				g.Expect(externalNameserver.Host).To(Equal(ExternalBindAddress))
				g.Expect(externalNameserver.Port).To(Equal(53))
			}, timeout, interval).Should(Succeed())
		})

		It("mounts external RNDC keys in worker deployment", func() {
			workerDeploymentName := types.NamespacedName{
				Namespace: namespace,
				Name:      fmt.Sprintf("%s-worker", designateName.Name),
			}

			Eventually(func(g Gomega) {
				deployment := &appsv1.Deployment{}
				g.Expect(k8sClient.Get(ctx, workerDeploymentName, deployment)).Should(Succeed())

				var projectedVolume *corev1.Volume
				for i := range deployment.Spec.Template.Spec.Volumes {
					if deployment.Spec.Template.Spec.Volumes[i].Name == "worker-projected-volumes" {
						projectedVolume = &deployment.Spec.Template.Spec.Volumes[i]
						break
					}
				}
				g.Expect(projectedVolume).ToNot(BeNil())

				foundExternalRndc := false
				for _, source := range projectedVolume.VolumeSource.Projected.Sources {
					if source.Secret != nil && source.Secret.Name == designate.ExternalRndcData {
						foundExternalRndc = true
						g.Expect(source.Secret.Optional).ToNot(BeNil())
						g.Expect(*source.Secret.Optional).To(BeTrue())
					}
				}
				g.Expect(foundExternalRndc).To(BeTrue())

				var rndcMount *corev1.VolumeMount
				for i := range deployment.Spec.Template.Spec.Containers[0].VolumeMounts {
					if deployment.Spec.Template.Spec.Containers[0].VolumeMounts[i].Name == "worker-projected-volumes" {
						rndcMount = &deployment.Spec.Template.Spec.Containers[0].VolumeMounts[i]
						break
					}
				}
				g.Expect(rndcMount).ToNot(BeNil())
				g.Expect(rndcMount.MountPath).To(Equal(designate.RndcConfDir))
			}, timeout, interval).Should(Succeed())
		})
	})

	When("external binds secret is not found", func() {
		BeforeEach(func() {
			spec["externalBindsSecret"] = "nonexistent-external-binds-secret"

			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)

			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("should set InputReady condition to False", func() {
			Eventually(func(g Gomega) {
				designateCR := GetDesignate(designateName)
				cond := designateCR.Status.Conditions.Get(condition.InputReadyCondition)
				g.Expect(cond).ToNot(BeNil())
				g.Expect(cond.Status).To(Equal(corev1.ConditionFalse))
				g.Expect(cond.Message).To(ContainSubstring("External Binds Secret nonexistent-external-binds-secret not found"))
			}, timeout, interval).Should(Succeed())
		})
	})

	When("external binds secret is removed from spec", func() {
		var externalBindsSecretName types.NamespacedName

		BeforeEach(func() {
			externalBindsSecretName = types.NamespacedName{
				Namespace: namespace,
				Name:      ExternalBindsSecretTestName,
			}
			spec["externalBindsSecret"] = ExternalBindsSecretTestName

			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)
			createAndSimulateExternalBinds(externalBindsSecretName)

			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)

			createAndSimulateBind9(designateBind9Name)
			createAndSimulateMdns(designateMdnsName)
			createAndSimulateNSRecordsConfigMap(designateNSRecordConfigMapName)
			simulateCentralReadyCount(designateName, 1)
		})

		It("clears external BIND9 targets from pools.yaml", func() {
			Eventually(func(g Gomega) {
				poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				})
				var pools []designate.Pool
				err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(pools[0].Targets).To(HaveLen(bind9ReplicaCount + 1))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				designateCR := GetDesignate(designateName)
				designateCR.Spec.ExternalBindsSecret = ""
				g.Expect(k8sClient.Update(ctx, designateCR)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			simulateCentralReadyCount(designateName, 1)

			Eventually(func(g Gomega) {
				poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				})
				var pools []designate.Pool
				err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(pools[0].Targets).To(HaveLen(bind9ReplicaCount))
				g.Expect(pools[0].Nameservers).To(HaveLen(bind9ReplicaCount))

				for _, target := range pools[0].Targets {
					g.Expect(target.Description).ToNot(ContainSubstring("External BIND9 Server"))
				}
			}, timeout, interval).Should(Succeed())
		})

		It("clears designate-external-rndc secret data", func() {
			Eventually(func(g Gomega) {
				secret := th.GetSecret(types.NamespacedName{
					Name:      designate.ExternalRndcData,
					Namespace: namespace,
				})
				g.Expect(secret.Data).To(HaveKey("default-rndc-0"))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				designateCR := GetDesignate(designateName)
				designateCR.Spec.ExternalBindsSecret = ""
				g.Expect(k8sClient.Update(ctx, designateCR)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				secret := th.GetSecret(types.NamespacedName{
					Name:      designate.ExternalRndcData,
					Namespace: namespace,
				})
				g.Expect(secret.Data).To(BeEmpty())

				designateCR := GetDesignate(designateName)
				g.Expect(designateCR.Status.Hash[designate.ExternalBindsData]).To(BeEmpty())
			}, timeout, interval).Should(Succeed())
		})
	})

	When("Designate has external BIND9 with external master services", func() {
		var externalBindsSecretName types.NamespacedName

		BeforeEach(func() {
			externalBindsSecretName = types.NamespacedName{
				Namespace: namespace,
				Name:      ExternalBindsSecretTestName,
			}
			spec["externalBindsSecret"] = ExternalBindsSecretTestName

			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)
			createAndSimulateExternalBinds(externalBindsSecretName)

			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)

			createAndSimulateBind9(designateBind9Name)
			createAndSimulateMdns(designateMdnsName)
			createAndSimulateNSRecordsConfigMap(designateNSRecordConfigMapName)
			simulateCentralReadyCount(designateName, 1)
		})

		It("uses external master service IPs as masters for external targets in pools.yaml", func() {
			createExternalMasterService(namespace, "mdns-external-lb", "default", ExternalMasterServiceIP)

			Eventually(func(g Gomega) {
				poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				})
				g.Expect(poolsYamlConfigMap).ToNot(BeNil())

				var pools []designate.Pool
				err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(pools).To(HaveLen(1))

				pool := pools[0]
				g.Expect(pool.Targets).To(HaveLen(bind9ReplicaCount + 1))

				externalTarget := pool.Targets[len(pool.Targets)-1]
				g.Expect(externalTarget.Description).To(ContainSubstring("External BIND9 Server"))
				g.Expect(externalTarget.Masters).To(HaveLen(1))
				g.Expect(externalTarget.Masters[0].Host).To(Equal(ExternalMasterServiceIP))

				// Internal targets should still use internal mDNS masters
				internalTarget := pool.Targets[0]
				g.Expect(internalTarget.Masters).To(HaveLen(mdnsReplicaCount))
				for _, master := range internalTarget.Masters {
					g.Expect(master.Host).ToNot(Equal(ExternalMasterServiceIP))
				}
			}, timeout, interval).Should(Succeed())
		})

		It("requeues and then uses external master service IP once ingress is assigned", func() {
			svc := createExternalMasterService(namespace, "mdns-external-lb-no-ip", "default", "")

			// While the service has no ingress IP the controller requeues without updating
			// pools.yaml, so the configmap either doesn't exist yet or must not
			// contain the external master service IP.
			Consistently(func(g Gomega) {
				cm := &corev1.ConfigMap{}
				err := k8sClient.Get(ctx, types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				}, cm)
				if k8s_errors.IsNotFound(err) {
					return
				}
				g.Expect(err).ToNot(HaveOccurred())
				var pools []designate.Pool
				err = yaml.Unmarshal([]byte(cm.Data[designate.PoolsYamlContent]), &pools)
				if err != nil || len(pools) == 0 {
					return
				}
				externalTarget := pools[0].Targets[len(pools[0].Targets)-1]
				for _, master := range externalTarget.Masters {
					g.Expect(master.Host).ToNot(Equal(ExternalMasterServiceIP))
				}
			}, timeout, interval).Should(Succeed())

			// Now assign the ingress IP — the service watch triggers reconciliation.
			Eventually(func(g Gomega) {
				current := &corev1.Service{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{Name: svc.Name, Namespace: svc.Namespace}, current)).Should(Succeed())
				current.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: ExternalMasterServiceIP}}
				g.Expect(k8sClient.Status().Update(ctx, current)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				})
				g.Expect(poolsYamlConfigMap).ToNot(BeNil())

				var pools []designate.Pool
				err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(pools).To(HaveLen(1))

				externalTarget := pools[0].Targets[len(pools[0].Targets)-1]
				g.Expect(externalTarget.Description).To(ContainSubstring("External BIND9 Server"))
				g.Expect(externalTarget.Masters).To(HaveLen(1))
				g.Expect(externalTarget.Masters[0].Host).To(Equal(ExternalMasterServiceIP))
			}, timeout, interval).Should(Succeed())
		})

		It("only uses services matching the pool annotation", func() {
			createExternalMasterService(namespace, "mdns-lb-default", "default", ExternalMasterServiceIP)
			createExternalMasterService(namespace, "mdns-lb-other", "other-pool", ExternalMasterServiceAltIP)

			Eventually(func(g Gomega) {
				poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				})
				g.Expect(poolsYamlConfigMap).ToNot(BeNil())

				var pools []designate.Pool
				err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(pools).To(HaveLen(1))

				pool := pools[0]
				externalTarget := pool.Targets[len(pool.Targets)-1]
				g.Expect(externalTarget.Masters).To(HaveLen(1))
				g.Expect(externalTarget.Masters[0].Host).To(Equal(ExternalMasterServiceIP))
				// The "other-pool" service IP should NOT appear
				for _, master := range externalTarget.Masters {
					g.Expect(master.Host).ToNot(Equal(ExternalMasterServiceAltIP))
				}
			}, timeout, interval).Should(Succeed())
		})

		It("updates pools.yaml when external master service appears after initial reconciliation", func() {
			// First, verify external targets use internal mDNS masters (no service present yet)
			Eventually(func(g Gomega) {
				poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				})
				g.Expect(poolsYamlConfigMap).ToNot(BeNil())

				var pools []designate.Pool
				err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
				g.Expect(err).ToNot(HaveOccurred())

				pool := pools[0]
				externalTarget := pool.Targets[len(pool.Targets)-1]
				g.Expect(externalTarget.Description).To(ContainSubstring("External BIND9 Server"))
				g.Expect(externalTarget.Masters).To(HaveLen(mdnsReplicaCount))
			}, timeout, interval).Should(Succeed())

			// Now create the external master service — the controller watch should trigger reconciliation
			createExternalMasterService(namespace, "mdns-external-late", "default", ExternalMasterServiceIP)

			simulateCentralReadyCount(designateName, 1)

			Eventually(func(g Gomega) {
				poolsYamlConfigMap := th.GetConfigMap(types.NamespacedName{
					Name:      designate.PoolsYamlConfigMap,
					Namespace: namespace,
				})
				g.Expect(poolsYamlConfigMap).ToNot(BeNil())

				var pools []designate.Pool
				err := yaml.Unmarshal([]byte(poolsYamlConfigMap.Data[designate.PoolsYamlContent]), &pools)
				g.Expect(err).ToNot(HaveOccurred())

				pool := pools[0]
				externalTarget := pool.Targets[len(pool.Targets)-1]
				g.Expect(externalTarget.Masters).To(HaveLen(1))
				g.Expect(externalTarget.Masters[0].Host).To(Equal(ExternalMasterServiceIP))
			}, timeout, interval).Should(Succeed())
		})
	})

	When("Designate is created with topologyref", func() {
		var topologyRef, topologyRefAlt *topologyv1.TopoRef
		BeforeEach(func() {
			// Create Test Topology
			for _, t := range designateTopologies {
				// Build the topology Spec
				topologySpec, _ := GetSampleTopologySpec(designateName.Name)
				infra.CreateTopology(t, topologySpec)
			}
			spec := GetDefaultDesignateSpec(1, 1, 1)

			topologyRef = &topologyv1.TopoRef{
				Name:      designateTopologies[0].Name,
				Namespace: designateTopologies[0].Namespace,
			}
			topologyRefAlt = &topologyv1.TopoRef{
				Name:      designateTopologies[1].Name,
				Namespace: designateTopologies[1].Namespace,
			}
			spec["topologyRef"] = map[string]any{
				"name": topologyRef.Name,
			}
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)

			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))

			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)
			createAndSimulateMdns(designateMdnsName)
			createAndSimulateNSRecordsConfigMap(designateNSRecordConfigMapName)
		})
		It("sets topology in CR status", func() {
			Eventually(func(g Gomega) {
				designateAPI := GetDesignateAPI(designateAPIName)
				g.Expect(designateAPI.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateAPI.Status.LastAppliedTopology).To(Equal(topologyRef))
				designateCentral := GetDesignateCentral(designateCentralName)
				g.Expect(designateCentral.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateCentral.Status.LastAppliedTopology).To(Equal(topologyRef))
				designateProducer := GetDesignateProducer(designateProducerName)
				g.Expect(designateProducer.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateProducer.Status.LastAppliedTopology).To(Equal(topologyRef))
				//NOTE: MDNS and bind9 are simulated and the logic is the same
			}, timeout, interval).Should(Succeed())
		})
		It("updates topology when the reference changes", func() {
			// The initial topology must be applied before changing the reference;
			// otherwise a child can add its old finalizer without recording it in
			// status, leaving the test unable to observe its removal.
			Eventually(func(g Gomega) {
				g.Expect(GetDesignateAPI(designateAPIName).Status.LastAppliedTopology).To(Equal(topologyRef))
				g.Expect(GetDesignateCentral(designateCentralName).Status.LastAppliedTopology).To(Equal(topologyRef))
				g.Expect(GetDesignateProducer(designateProducerName).Status.LastAppliedTopology).To(Equal(topologyRef))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				designate.Spec.TopologyRef.Name = topologyRefAlt.Name
				g.Expect(k8sClient.Update(ctx, designate)).To(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				th.SimulateJobSuccess(designateDBSyncName)
				expectedTopology := &topologyv1.TopoRef{
					Name:      topologyRefAlt.Name,
					Namespace: topologyRefAlt.Namespace,
				}
				tp := infra.GetTopology(types.NamespacedName{
					Name:      expectedTopology.Name,
					Namespace: expectedTopology.Namespace,
				})
				// API, Central, Producer, Worker, Mdns, Unbound, Backendbind9 = 7 finalizers
				g.Expect(tp.GetFinalizers()).To(HaveLen(7))
				finalizers := tp.GetFinalizers()

				designateAPI := GetDesignateAPI(designateAPIName)
				g.Expect(designateAPI.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateAPI.Status.LastAppliedTopology).To(Equal(topologyRefAlt))
				g.Expect(finalizers).To(ContainElement(
					fmt.Sprintf("openstack.org/designateapi-%s", designateAPIName.Name)))

				designateCentral := GetDesignateCentral(designateCentralName)
				g.Expect(designateCentral.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateCentral.Status.LastAppliedTopology).To(Equal(topologyRefAlt))
				g.Expect(finalizers).To(ContainElement(
					fmt.Sprintf("openstack.org/designatecentral-%s", designatecentral.Component)))

				designateProducer := GetDesignateProducer(designateProducerName)
				g.Expect(designateProducer.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateProducer.Status.LastAppliedTopology).To(Equal(topologyRefAlt))
				g.Expect(finalizers).To(ContainElement(
					fmt.Sprintf("openstack.org/designateproducer-%s", designateproducer.Component)))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				// Get the previous topology and verify there are no finalizers
				// anymore
				tp := infra.GetTopology(types.NamespacedName{
					Name:      topologyRef.Name,
					Namespace: topologyRef.Namespace,
				})
				g.Expect(tp.GetFinalizers()).To(BeEmpty())
			}, timeout, interval).Should(Succeed())
		})
		It("overrides topology when the reference changes", func() {
			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				//Patch DesignateAPI Spec
				newAPI := GetDesignateAPISpec(designateAPIName)
				newAPI.TopologyRef.Name = designateTopologies[1].Name
				designate.Spec.DesignateAPI = newAPI
				//Patch DesignateCentral Spec
				newCentral := GetDesignateCentralSpec(designateCentralName)
				newCentral.TopologyRef.Name = designateTopologies[2].Name
				designate.Spec.DesignateCentral = newCentral
				//Patch DesignateProducer Spec
				newPr := GetDesignateProducerSpec(designateProducerName)
				newPr.TopologyRef.Name = designateTopologies[3].Name
				designate.Spec.DesignateProducer = newPr
				g.Expect(k8sClient.Update(ctx, designate)).To(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				th.SimulateJobSuccess(designateDBSyncName)

				expectedTopology := &topologyv1.TopoRef{
					Name:      designateTopologies[1].Name,
					Namespace: designateTopologies[1].Namespace,
				}
				tp := infra.GetTopology(types.NamespacedName{
					Name:      expectedTopology.Name,
					Namespace: expectedTopology.Namespace,
				})
				finalizers := tp.GetFinalizers()
				g.Expect(finalizers).To(HaveLen(1))

				designateAPI := GetDesignateAPI(designateAPIName)
				g.Expect(designateAPI.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateAPI.Status.LastAppliedTopology).To(Equal(expectedTopology))
				g.Expect(finalizers).To(ContainElement(
					fmt.Sprintf("openstack.org/designateapi-%s", designateAPIName.Name)))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				th.SimulateJobSuccess(designateDBSyncName)

				expectedTopology := &topologyv1.TopoRef{
					Name:      designateTopologies[2].Name,
					Namespace: designateTopologies[2].Namespace,
				}
				tp := infra.GetTopology(types.NamespacedName{
					Name:      expectedTopology.Name,
					Namespace: expectedTopology.Namespace,
				})
				finalizers := tp.GetFinalizers()
				g.Expect(finalizers).To(HaveLen(1))
				designateCentral := GetDesignateCentral(designateCentralName)
				g.Expect(designateCentral.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateCentral.Status.LastAppliedTopology).To(Equal(expectedTopology))
				g.Expect(finalizers).To(ContainElement(
					fmt.Sprintf("openstack.org/designatecentral-%s", designatecentral.Component)))
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				th.SimulateJobSuccess(designateDBSyncName)

				expectedTopology := &topologyv1.TopoRef{
					Name:      designateTopologies[3].Name,
					Namespace: designateTopologies[3].Namespace,
				}
				tp := infra.GetTopology(types.NamespacedName{
					Name:      expectedTopology.Name,
					Namespace: expectedTopology.Namespace,
				})
				finalizers := tp.GetFinalizers()
				g.Expect(finalizers).To(HaveLen(1))
				designateProducer := GetDesignateProducer(designateProducerName)
				g.Expect(designateProducer.Status.LastAppliedTopology).ToNot(BeNil())
				g.Expect(designateProducer.Status.LastAppliedTopology).To(Equal(expectedTopology))
				g.Expect(finalizers).To(ContainElement(
					fmt.Sprintf("openstack.org/designateproducer-%s", designateproducer.Component)))
			}, timeout, interval).Should(Succeed())
		})
		It("removes topologyRef from the spec", func() {
			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				// Remove the TopologyRef from the existing Designate .Spec
				designate.Spec.TopologyRef = nil
				g.Expect(k8sClient.Update(ctx, designate)).To(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				th.SimulateJobSuccess(designateDBSyncName)
				designateAPI := GetDesignateAPI(designateAPIName)
				g.Expect(designateAPI.Status.LastAppliedTopology).Should(BeNil())
				designateCentral := GetDesignateCentral(designateCentralName)
				g.Expect(designateCentral.Status.LastAppliedTopology).Should(BeNil())
				designateProducer := GetDesignateProducer(designateProducerName)
				g.Expect(designateProducer.Status.LastAppliedTopology).Should(BeNil())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				for _, topology := range designateTopologies {
					// Get the current topology and verify there are no finalizers
					tp := infra.GetTopology(types.NamespacedName{
						Name:      topology.Name,
						Namespace: topology.Namespace,
					})
					g.Expect(tp.GetFinalizers()).To(BeEmpty())
				}
			}, timeout, interval).Should(Succeed())
		})
	})

	// Quorum Queues Tests
	When("Designate is created with quorum queues enabled from start", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			DeferCleanup(k8sClient.Delete, ctx, CreateTransportURL(transportURLName))
			DeferCleanup(k8sClient.Delete, ctx, infra.CreateTransportURLSecret(designateName.Namespace, transportURLSecretName.Name, true))
			infra.SimulateTransportURLReady(transportURLName)
			createAndSimulateDB(spec)
			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("should configure quorum queues settings in 00-config.conf", func() {
			configData := th.GetSecret(
				types.NamespacedName{
					Namespace: designateName.Namespace,
					Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
			Expect(configData).ShouldNot(BeNil())
			conf := string(configData.Data["00-config.conf"])

			Expect(conf).Should(ContainSubstring("rabbit_quorum_queue=true"))
			Expect(conf).Should(ContainSubstring("rabbit_transient_quorum_queue=true"))
			Expect(conf).Should(ContainSubstring("amqp_durable_queues=true"))
		})
	})

	When("Designate starts with quorum queues disabled then enables them", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			DeferCleanup(k8sClient.Delete, ctx, CreateTransportURL(transportURLName))
			DeferCleanup(k8sClient.Delete, ctx, infra.CreateTransportURLSecret(designateName.Namespace, transportURLSecretName.Name, false))
			infra.SimulateTransportURLReady(transportURLName)
			createAndSimulateDB(spec)
			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("should update config when quorum queues are enabled", func() {
			// Initially, quorum queues should be disabled
			configData := th.GetSecret(
				types.NamespacedName{
					Namespace: designateName.Namespace,
					Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
			Expect(configData).ShouldNot(BeNil())
			conf := string(configData.Data["00-config.conf"])

			Expect(conf).ShouldNot(ContainSubstring("rabbit_quorum_queue=true"))
			Expect(conf).ShouldNot(ContainSubstring("rabbit_transient_quorum_queue=true"))
			Expect(conf).ShouldNot(ContainSubstring("amqp_durable_queues=true"))

			// Update the secret to enable quorum queues
			Eventually(func(g Gomega) {
				secret := &corev1.Secret{}
				g.Expect(k8sClient.Get(ctx, transportURLSecretName, secret)).Should(Succeed())
				secret.Data["quorumqueues"] = []byte("true")
				g.Expect(k8sClient.Update(ctx, secret)).Should(Succeed())
			}, timeout, interval).Should(Succeed())

			// Verify the configuration is updated with quorum queue settings
			Eventually(func(g Gomega) {
				configData := th.GetSecret(
					types.NamespacedName{
						Namespace: designateName.Namespace,
						Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
				g.Expect(configData).ShouldNot(BeNil())
				conf := string(configData.Data["00-config.conf"])

				g.Expect(conf).Should(ContainSubstring("rabbit_quorum_queue=true"))
				g.Expect(conf).Should(ContainSubstring("rabbit_transient_quorum_queue=true"))
				g.Expect(conf).Should(ContainSubstring("amqp_durable_queues=true"))
			}, timeout, interval).Should(Succeed())
		})
	})

	// RabbitMQ user and vhost support
	When("Designate is created with custom RabbitMQ user and vhost", func() {
		BeforeEach(func() {
			spec["messagingBus"] = map[string]any{
				"user":  "custom-user",
				"vhost": "custom-vhost",
			}
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
		})

		It("should set custom RabbitMQ user and vhost in TransportURL", func() {
			Eventually(func(g Gomega) {
				transportURL := infra.GetTransportURL(transportURLName)
				g.Expect(transportURL.Spec.Username).To(Equal("custom-user"))
				g.Expect(transportURL.Spec.Vhost).To(Equal("custom-vhost"))
			}, timeout, interval).Should(Succeed())
		})
	})

	When("Designate is created without custom RabbitMQ user and vhost", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
		})

		It("should use default RabbitMQ configuration", func() {
			Eventually(func(g Gomega) {
				transportURL := infra.GetTransportURL(transportURLName)
				// When not specified, Username and Vhost should be empty or default
				// The actual default values are set by the infra-operator
				g.Expect(transportURL.Spec.RabbitmqClusterName).To(Equal("rabbitmq"))
			}, timeout, interval).Should(Succeed())
		})
	})

	// Notifications bus support
	When("Designate is created with separate notifications bus", func() {
		var notificationsTransportURLName types.NamespacedName
		var notificationsTransportURLSecretName types.NamespacedName

		BeforeEach(func() {
			spec["messagingBus"] = map[string]any{
				"cluster": "rpc-rabbitmq",
				"user":    "rpc-user",
				"vhost":   "rpc-vhost",
			}
			spec["notificationsBus"] = map[string]any{
				"cluster": "notifications-rabbitmq",
				"user":    "notifications-user",
				"vhost":   "notifications-vhost",
			}
			notificationsTransportURLName = types.NamespacedName{
				Namespace: namespace,
				Name:      name + "-designate-notifications-transport",
			}
			notificationsTransportURLSecretName = types.NamespacedName{
				Namespace: namespace,
				Name:      "rabbitmq-notifications-secret",
			}
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			notifTransportURL := CreateTransportURL(notificationsTransportURLName)
			// The controller deletes the notifications TransportURL itself when
			// notifications are disabled, so tolerate a NotFound on cleanup.
			DeferCleanup(func() {
				if err := k8sClient.Delete(ctx, notifTransportURL); err != nil {
					Expect(k8s_errors.IsNotFound(err)).To(BeTrue())
				}
			})
			DeferCleanup(k8sClient.Delete, ctx, CreateTransportURLSecret(notificationsTransportURLSecretName))
			infra.SimulateTransportURLReady(notificationsTransportURLName)
			createAndSimulateDB(spec)
			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("should create separate TransportURLs for messaging and notifications", func() {
			Eventually(func(g Gomega) {
				// Check messaging bus TransportURL
				transportURL := infra.GetTransportURL(transportURLName)
				g.Expect(transportURL.Spec.RabbitmqClusterName).To(Equal("rpc-rabbitmq"))
				g.Expect(transportURL.Spec.Username).To(Equal("rpc-user"))
				g.Expect(transportURL.Spec.Vhost).To(Equal("rpc-vhost"))

				// Check notifications bus TransportURL
				notificationsTransportURL := infra.GetTransportURL(notificationsTransportURLName)
				g.Expect(notificationsTransportURL.Spec.RabbitmqClusterName).To(Equal("notifications-rabbitmq"))
				g.Expect(notificationsTransportURL.Spec.Username).To(Equal("notifications-user"))
				g.Expect(notificationsTransportURL.Spec.Vhost).To(Equal("notifications-vhost"))
			}, timeout, interval).Should(Succeed())
		})

		It("should set NotificationsTransportURLSecret in status", func() {
			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				g.Expect(designate.Status.TransportURLSecret).ToNot(BeEmpty())
				g.Expect(designate.Status.NotificationsTransportURLSecret).ToNot(BeEmpty())
			}, timeout, interval).Should(Succeed())
		})

		It("should mark notifications transport URL ready condition as true", func() {
			th.ExpectCondition(
				designateName,
				ConditionGetterFunc(DesignateConditionGetter),
				designatev1.DesignateRabbitMqNotificationsTransportURLReadyCondition,
				corev1.ConditionTrue,
			)
		})

		It("should configure notifications with driver=messagingv2 in 00-config.conf", func() {
			configData := th.GetSecret(
				types.NamespacedName{
					Namespace: designateName.Namespace,
					Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
			Expect(configData).ShouldNot(BeNil())
			conf := string(configData.Data["00-config.conf"])

			Expect(conf).Should(ContainSubstring("[oslo_messaging_notifications]"))
			Expect(conf).Should(ContainSubstring("driver=messagingv2"))
		})

		It("should configure separate transport_url for notifications in 00-config.conf", func() {
			Eventually(func(g Gomega) {
				configData := th.GetSecret(
					types.NamespacedName{
						Namespace: designateName.Namespace,
						Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
				g.Expect(configData).ShouldNot(BeNil())
				conf := string(configData.Data["00-config.conf"])

				// Should have notifications transport_url in oslo_messaging_notifications section
				g.Expect(conf).Should(ContainSubstring("[oslo_messaging_notifications]"))
				// Find the section and verify transport_url is set
				g.Expect(conf).Should(MatchRegexp(`(?s)\[oslo_messaging_notifications\].*?transport_url=`))
			}, timeout, interval).Should(Succeed())
		})
	})

	When("Designate is created without notifications bus", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)
			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("should not create notifications TransportURL", func() {
			Consistently(func(g Gomega) {
				notificationsTransportURLName := types.NamespacedName{
					Namespace: namespace,
					Name:      name + "-designate-notifications-transport",
				}
				err := k8sClient.Get(ctx, notificationsTransportURLName, &rabbitmqv1.TransportURL{})
				g.Expect(k8s_errors.IsNotFound(err)).To(BeTrue())
			}, "5s", interval).Should(Succeed())
		})

		It("should not report the notifications transport URL ready condition (optional)", func() {
			// When notifications are disabled the optional condition is removed
			// entirely rather than being marked True (matches neutron behavior).
			Eventually(func(g Gomega) {
				conditions := DesignateConditionGetter(designateName)
				g.Expect(conditions).NotTo(BeNil())
				g.Expect(conditions.Has(
					designatev1.DesignateRabbitMqNotificationsTransportURLReadyCondition)).To(BeFalse())
			}, timeout, interval).Should(Succeed())
		})

		It("should have empty NotificationsTransportURLSecret in status", func() {
			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				g.Expect(designate.Status.NotificationsTransportURLSecret).To(BeEmpty())
			}, timeout, interval).Should(Succeed())
		})

		It("should configure driver=messagingv2 but no separate transport_url in 00-config.conf", func() {
			configData := th.GetSecret(
				types.NamespacedName{
					Namespace: designateName.Namespace,
					Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
			Expect(configData).ShouldNot(BeNil())
			conf := string(configData.Data["00-config.conf"])

			// Should still have driver=messagingv2
			Expect(conf).Should(ContainSubstring("[oslo_messaging_notifications]"))
			Expect(conf).Should(ContainSubstring("driver=messagingv2"))
			// Should NOT have transport_url in oslo_messaging_notifications section
			Expect(conf).ShouldNot(MatchRegexp(`(?s)\[oslo_messaging_notifications\].*?transport_url=`))
		})
	})

	When("Designate starts with notifications enabled and then disables them", func() {
		var notificationsTransportURLName types.NamespacedName
		var notificationsTransportURLSecretName types.NamespacedName

		BeforeEach(func() {
			spec["messagingBus"] = map[string]any{
				"cluster": "rpc-rabbitmq",
				"user":    "rpc-user",
				"vhost":   "rpc-vhost",
			}
			spec["notificationsBus"] = map[string]any{
				"cluster": "notifications-rabbitmq",
				"user":    "notifications-user",
				"vhost":   "notifications-vhost",
			}
			notificationsTransportURLName = types.NamespacedName{
				Namespace: namespace,
				Name:      name + "-designate-notifications-transport",
			}
			notificationsTransportURLSecretName = types.NamespacedName{
				Namespace: namespace,
				Name:      "rabbitmq-notifications-secret",
			}
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			notifTransportURL := CreateTransportURL(notificationsTransportURLName)
			// The controller deletes the notifications TransportURL itself when
			// notifications are disabled, so tolerate a NotFound on cleanup.
			DeferCleanup(func() {
				if err := k8sClient.Delete(ctx, notifTransportURL); err != nil {
					Expect(k8s_errors.IsNotFound(err)).To(BeTrue())
				}
			})
			DeferCleanup(k8sClient.Delete, ctx, CreateTransportURLSecret(notificationsTransportURLSecretName))
			infra.SimulateTransportURLReady(notificationsTransportURLName)
			createAndSimulateDB(spec)
			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("should initially have notifications enabled", func() {
			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				g.Expect(designate.Status.NotificationsTransportURLSecret).ToNot(BeEmpty())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				configData := th.GetSecret(
					types.NamespacedName{
						Namespace: designateName.Namespace,
						Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
				g.Expect(configData).ShouldNot(BeNil())
				conf := string(configData.Data["00-config.conf"])
				g.Expect(conf).Should(ContainSubstring("[oslo_messaging_notifications]"))
				g.Expect(conf).Should(MatchRegexp(`(?s)\[oslo_messaging_notifications\].*?transport_url=`))
			}, timeout, interval).Should(Succeed())
		})

		It("should disable notifications when notificationsBus is removed", func() {
			nadIPs := map[string][]string{
				namespace + "/designate": {"172.28.0.50"},
			}

			// Drive every managed service to readiness for the currently
			// observed generation. Teardown of the notifications TransportURL is
			// deferred until the config that no longer references it has fully
			// rolled out (guardReady = allServicesReady && AllSubConditionIsTrue),
			// so this must be re-simulated each iteration until the whole
			// deployment stabilizes on the rolled generation.
			simulateDesignateReady := func() {
				keystone.SimulateKeystoneServiceReady(types.NamespacedName{
					Namespace: namespace, Name: "designate"})
				keystone.SimulateKeystoneEndpointReady(types.NamespacedName{
					Namespace: namespace, Name: "designate"})
				th.SimulateDeploymentReadyWithPods(types.NamespacedName{
					Namespace: namespace, Name: "designate-api"}, nadIPs)
				for _, suffix := range []string{"-central", "-worker", "-producer"} {
					th.SimulateDeploymentReadyWithPods(types.NamespacedName{
						Namespace: namespace, Name: designateName.Name + suffix}, nadIPs)
				}
				for _, suffix := range []string{"-mdns", "-unbound"} {
					th.SimulateStatefulSetReplicaReadyWithPods(types.NamespacedName{
						Namespace: namespace, Name: designateName.Name + suffix}, nadIPs)
				}
				bind9SSName := types.NamespacedName{
					Namespace: namespace, Name: designateName.Name + "-backendbind9"}
				bind9SS := &appsv1.StatefulSet{}
				if k8sClient.Get(ctx, bind9SSName, bind9SS) == nil {
					th.SimulateStatefulSetReplicaReadyWithPods(bind9SSName, nadIPs)
				}
			}

			// Bring the deployment to Ready with notifications enabled first.
			Eventually(func(g Gomega) {
				simulateDesignateReady()
				d := GetDesignate(designateName)
				g.Expect(d.Status.Conditions.IsTrue(condition.ReadyCondition)).To(BeTrue())
				g.Expect(d.Status.NotificationsTransportURLSecret).ToNot(BeEmpty())
			}, 3*timeout, interval).Should(Succeed())

			// Update the Designate spec to remove notificationsBus
			Eventually(func(g Gomega) {
				designate := GetDesignate(designateName)
				designate.Spec.NotificationsBus = nil
				g.Expect(k8sClient.Update(ctx, designate)).To(Succeed())
			}, timeout, interval).Should(Succeed())

			// Wait for notifications to be disabled. Teardown only happens once
			// the rolled config has fully deployed, so keep simulating readiness
			// each iteration until the transport secret ref is cleared.
			Eventually(func(g Gomega) {
				simulateDesignateReady()
				designate := GetDesignate(designateName)
				g.Expect(designate.Status.NotificationsTransportURLSecret).To(BeEmpty())
			}, 3*timeout, interval).Should(Succeed())

			// Verify the config no longer has transport_url in oslo_messaging_notifications
			Eventually(func(g Gomega) {
				configData := th.GetSecret(
					types.NamespacedName{
						Namespace: designateName.Namespace,
						Name:      fmt.Sprintf("%s-config-data", designateName.Name)})
				g.Expect(configData).ShouldNot(BeNil())
				conf := string(configData.Data["00-config.conf"])
				// Should still have the section but no transport_url
				g.Expect(conf).Should(ContainSubstring("[oslo_messaging_notifications]"))
				g.Expect(conf).Should(ContainSubstring("driver=messagingv2"))
				g.Expect(conf).ShouldNot(MatchRegexp(`(?s)\[oslo_messaging_notifications\].*?transport_url=`))
			}, timeout, interval).Should(Succeed())
		})
	})

	When("TransportURL consumer finalizer is managed", func() {
		BeforeEach(func() {
			createAndSimulateKeystone(designateName)
			createAndSimulateRedis(designateRedisName)
			createAndSimulateDesignateSecrets(designateName)
			createAndSimulateTransportURL(transportURLName, transportURLSecretName)
			createAndSimulateDB(spec)
			DeferCleanup(k8sClient.Delete, ctx, CreateNAD(types.NamespacedName{
				Name:      spec["designateNetworkAttachment"].(string),
				Namespace: namespace,
			}))
			DeferCleanup(th.DeleteInstance, CreateDesignate(designateName, spec))
			th.SimulateJobSuccess(designateDBSyncName)
		})

		It("should add the consumer finalizer to the transport secret", func() {
			Eventually(func(g Gomega) {
				secret := th.GetSecret(transportURLSecretName)
				g.Expect(secret.Finalizers).To(
					ContainElement(designate.TransportConsumerFinalizer))
			}, timeout, interval).Should(Succeed())
		})

		It("should remove the consumer finalizer from transport secret on CR deletion", func() {
			Eventually(func(g Gomega) {
				secret := th.GetSecret(transportURLSecretName)
				g.Expect(secret.Finalizers).To(
					ContainElement(designate.TransportConsumerFinalizer))
			}, timeout, interval).Should(Succeed())

			th.DeleteInstance(GetDesignate(designateName))

			Eventually(func(g Gomega) {
				secret := th.GetSecret(transportURLSecretName)
				g.Expect(secret.Finalizers).NotTo(
					ContainElement(designate.TransportConsumerFinalizer))
			}, timeout, interval).Should(Succeed())
		})

		nadIPs := map[string][]string{
			namespace + "/designate": {"172.28.0.50"},
		}

		simulateDesignateReady := func() {
			keystone.SimulateKeystoneServiceReady(types.NamespacedName{
				Namespace: namespace, Name: "designate"})
			keystone.SimulateKeystoneEndpointReady(types.NamespacedName{
				Namespace: namespace, Name: "designate"})
			th.SimulateDeploymentReadyWithPods(types.NamespacedName{
				Namespace: namespace, Name: "designate-api"}, nadIPs)
			for _, suffix := range []string{"-central", "-worker", "-producer"} {
				th.SimulateDeploymentReadyWithPods(types.NamespacedName{
					Namespace: namespace, Name: designateName.Name + suffix}, nadIPs)
			}
			for _, suffix := range []string{"-mdns", "-unbound"} {
				th.SimulateStatefulSetReplicaReadyWithPods(types.NamespacedName{
					Namespace: namespace, Name: designateName.Name + suffix}, nadIPs)
			}
			bind9SSName := types.NamespacedName{
				Namespace: namespace, Name: designateName.Name + "-backendbind9"}
			bind9SS := &appsv1.StatefulSet{}
			if k8sClient.Get(ctx, bind9SSName, bind9SS) == nil {
				th.SimulateStatefulSetReplicaReadyWithPods(bind9SSName, nadIPs)
			}
		}

		It("should move the finalizer from the old to the new secret on transport rotation", func() {
			oldSecretName := transportURLSecretName.Name
			newSecretName := "rabbitmq-secret-rotated"

			// Step 1: Get Designate to Ready
			Eventually(func(g Gomega) {
				simulateDesignateReady()
				d := GetDesignate(designateName)
				g.Expect(d.Status.Conditions.IsTrue(condition.ReadyCondition)).To(BeTrue())
				g.Expect(d.Status.TransportURLSecret).To(Equal(oldSecretName))
			}, 3*timeout, interval).Should(Succeed())

			// Step 2: Rotate transport URL
			newSecret := th.CreateSecret(
				types.NamespacedName{
					Namespace: namespace,
					Name:      newSecretName,
				},
				map[string][]byte{
					"transport_url": []byte("rabbit://rotated-user:rotated-pass@rabbitmq/fake"),
				},
			)
			DeferCleanup(k8sClient.Delete, ctx, newSecret)

			Eventually(func(g Gomega) {
				transport := infra.GetTransportURL(transportURLName)
				transport.Status.SecretName = newSecretName
				g.Expect(k8sClient.Status().Update(ctx, transport)).To(Succeed())
			}, timeout, interval).Should(Succeed())

			// Step 3: Verify finalizer on new secret
			Eventually(func(g Gomega) {
				secret := th.GetSecret(types.NamespacedName{
					Namespace: namespace,
					Name:      newSecretName,
				})
				g.Expect(secret.Finalizers).To(
					ContainElement(designate.TransportConsumerFinalizer))
			}, timeout, interval).Should(Succeed())

			// Step 4: Simulate ready after rotation
			Eventually(func(g Gomega) {
				simulateDesignateReady()
				d := GetDesignate(designateName)
				g.Expect(d.Status.Conditions.IsTrue(condition.ReadyCondition)).To(BeTrue())
			}, 3*timeout, interval).Should(Succeed())

			// Step 6: Verify finalizer removed from old secret
			Eventually(func(g Gomega) {
				simulateDesignateReady()
				secret := th.GetSecret(types.NamespacedName{
					Namespace: namespace,
					Name:      oldSecretName,
				})
				g.Expect(secret.Finalizers).NotTo(
					ContainElement(designate.TransportConsumerFinalizer))
				d := GetDesignate(designateName)
				g.Expect(d.Status.TransportURLSecret).To(Equal(newSecretName))
			}, 3*timeout, interval).Should(Succeed())
		})

		It("should hold the finalizer until the last sub-CR is ready", func() {
			newSecretName := "rabbitmq-secret-rotated"

			simulateDesignateReadyExceptUnbound := func() {
				keystone.SimulateKeystoneServiceReady(types.NamespacedName{
					Namespace: namespace, Name: "designate"})
				keystone.SimulateKeystoneEndpointReady(types.NamespacedName{
					Namespace: namespace, Name: "designate"})
				th.SimulateDeploymentReadyWithPods(types.NamespacedName{
					Namespace: namespace, Name: "designate-api"}, nadIPs)
				for _, suffix := range []string{"-central", "-worker", "-producer"} {
					th.SimulateDeploymentReadyWithPods(types.NamespacedName{
						Namespace: namespace, Name: designateName.Name + suffix}, nadIPs)
				}
				th.SimulateStatefulSetReplicaReadyWithPods(types.NamespacedName{
					Namespace: namespace, Name: designateName.Name + "-mdns"}, nadIPs)
				// Skip unbound intentionally
				bind9SSName := types.NamespacedName{
					Namespace: namespace, Name: designateName.Name + "-backendbind9"}
				bind9SS := &appsv1.StatefulSet{}
				if k8sClient.Get(ctx, bind9SSName, bind9SS) == nil {
					th.SimulateStatefulSetReplicaReadyWithPods(bind9SSName, nadIPs)
				}
			}

			// Rotate transport URL
			newSecret := th.CreateSecret(
				types.NamespacedName{
					Namespace: namespace,
					Name:      newSecretName,
				},
				map[string][]byte{
					"transport_url": []byte("rabbit://rotated-user:rotated-pass@rabbitmq/fake"),
				},
			)
			DeferCleanup(k8sClient.Delete, ctx, newSecret)

			Eventually(func(g Gomega) {
				transport := infra.GetTransportURL(transportURLName)
				transport.Status.SecretName = newSecretName
				g.Expect(k8sClient.Status().Update(ctx, transport)).To(Succeed())
			}, timeout, interval).Should(Succeed())

			Eventually(func(g Gomega) {
				secret := th.GetSecret(types.NamespacedName{
					Namespace: namespace,
					Name:      newSecretName,
				})
				g.Expect(secret.Finalizers).To(
					ContainElement(designate.TransportConsumerFinalizer))
			}, timeout, interval).Should(Succeed())

			// Simulate everything ready except unbound
			Eventually(func(_ Gomega) {
				simulateDesignateReadyExceptUnbound()
			}, 3*timeout, interval).Should(Succeed())

			// Finalizer should still be held (unbound not ready,
			// so AllSubConditionIsTrue is false)
			Consistently(func(g Gomega) {
				simulateDesignateReadyExceptUnbound()
				secret := th.GetSecret(transportURLSecretName)
				g.Expect(secret.Finalizers).To(
					ContainElement(designate.TransportConsumerFinalizer))
			}, timeout, interval).Should(Succeed())

			// Now simulate ALL sub-CRs ready including unbound
			Eventually(func(g Gomega) {
				simulateDesignateReady()
				secret := th.GetSecret(transportURLSecretName)
				g.Expect(secret.Finalizers).NotTo(
					ContainElement(designate.TransportConsumerFinalizer))
			}, 3*timeout, interval).Should(Succeed())
		})
	})
})

var _ = Describe("Designate webhook validation", func() {
	DescribeTable("rejects wrong topology for",
		func(serviceNameFunc func() (string, string)) {

			component, errorPath := serviceNameFunc()
			expectedErrorMessage := fmt.Sprintf("spec.%s.namespace: Invalid value: \"namespace\": Customizing namespace field is not supported", errorPath)
			name := fmt.Sprintf("designate-%s", uuid.New().String())

			designateName := types.NamespacedName{
				Namespace: namespace,
				Name:      name,
			}
			spec := GetDefaultDesignateSpec(1, 1, 1)
			// Reference topology
			if component != "top-level" {
				spec[component] = map[string]any{
					"topologyRef": map[string]any{
						"name":      "bar",
						"namespace": "foo",
					},
				}
			} else {
				spec["topologyRef"] = map[string]any{
					"name":      "bar",
					"namespace": "foo",
				}
			}
			raw := map[string]any{
				"apiVersion": "designate.openstack.org/v1beta1",
				"kind":       "Designate",
				"metadata": map[string]any{
					"name":      designateName.Name,
					"namespace": designateName.Namespace,
				},
				"spec": spec,
			}
			unstructuredObj := &unstructured.Unstructured{Object: raw}
			_, err := controllerutil.CreateOrPatch(
				th.Ctx, th.K8sClient, unstructuredObj, func() error { return nil })
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(
				ContainSubstring(expectedErrorMessage))
		},
		Entry("top-level topologyRef", func() (string, string) {
			return "top-level", "topologyRef"
		}),
		Entry("designateAPI topologyRef", func() (string, string) {
			component := "designateAPI"
			return component, fmt.Sprintf("%s.topologyRef", component)
		}),
		Entry("designateCentral topologyRef", func() (string, string) {
			component := "designateCentral"
			return component, fmt.Sprintf("%s.topologyRef", component)
		}),
		Entry("designateProducer topologyRef", func() (string, string) {
			component := "designateProducer"
			return component, fmt.Sprintf("%s.topologyRef", component)
		}),
		Entry("designateMdns topologyRef", func() (string, string) {
			component := "designateMdns"
			return component, fmt.Sprintf("%s.topologyRef", component)
		}),
		Entry("designateUnbound topologyRef", func() (string, string) {
			component := "designateUnbound"
			return component, fmt.Sprintf("%s.topologyRef", component)
		}),
		Entry("designateWorker topologyRef", func() (string, string) {
			component := "designateWorker"
			return component, fmt.Sprintf("%s.topologyRef", component)
		}),
	)
})
