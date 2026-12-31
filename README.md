# designate-operator
A Kubernetes Operator built using the [Operator Framework](https://github.com/operator-framework)
for Go. The Operator provides a way to easily install and manage an OpenStack
Designate installation on Kubernetes. This Operator was developed using
[RDO](https://www.rdoproject.org/) containers for openStack.

## Description
Designate is an Open Source DNS-as-a-Service implementation and a part of the
OpenStack ecosystem of services for running clouds. Designate is an OpenStack
service that allows users and operators to manage DNS records, names and
zones via a REST API and can configure existing DNS name servers to contain
those records. Designate can also be configured by an operator to integrate
with both the OpenStack Network Service (Neutron) and the Compute Service
(Nova) so that records are automatically created when floating IPs and compute
instances are created respectively, and uses the OpenStack Identity Service
(Keystone) for user management. Since there are a multitude of software
implementations of the DNS name server, Designate has a pluggable backend that
can be configured to manage many of them, most notably BIND9 and PowerDNS.

## BIND9 Service overrides

For the standard MetalLB deployment, set `loadBalancerIPs` in each pool in
`designate-multipool-config`. Each IPv4 or IPv6 address creates a `LoadBalancer`
Service with `designateext` as both the MetalLB address pool and shared IP key.
The addresses must come from the `designateext` MetalLB pool.

For custom annotations, labels, or Service settings, use `services` instead.
Each entry accepts the same `metadata` and `spec` fields as an entry in
`spec.designateBackendbind9.override.services`. Use `{}` to skip a replica.
The two formats can coexist in the same ConfigMap, but not in the same pool.
The operator checks for conflicting formats and invalid IP addresses during
reconciliation, not when Kubernetes accepts the ConfigMap.

Both lists start at replica zero **in each pool**. Missing entries and pools
without either field use the default ClusterIP Service settings. Entries
beyond `bindReplicas` are ignored until those replicas exist.

```yaml
data:
  pools: |
    - name: default
      bindReplicas: 2
      loadBalancerIPs:
        - 172.50.0.80
        - 172.50.0.81
      nsRecords:
        - hostname: ns1.example.org.
          priority: 1
    - name: east
      bindReplicas: 2
      nsRecords:
        - hostname: ns2.example.org.
          priority: 1
      services:
        - {}
        - metadata:
            annotations:
              metallb.io/address-pool: public
          spec:
            type: LoadBalancer
            externalTrafficPolicy: Local
```

When the operator creates the ConfigMap from the Designate CR, it copies the
CR's Service overrides into the `default` pool. It does not merge CR overrides
into an existing ConfigMap. If you already manage the ConfigMap, move any CR
overrides into the appropriate pools before upgrading.

## Getting Started
You’ll need a Kubernetes cluster to run against. You can use [KIND](https://sigs.k8s.io/kind) to get a local cluster for testing, or run against a remote cluster.
**Note:** Your controller will automatically use the current context in your kubeconfig file (i.e. whatever cluster `kubectl cluster-info` shows).

### Running on the cluster
1. Install Instances of Custom Resources:

```sh
kubectl apply -f config/samples/
```

2. Build and push your image to the location specified by `IMG`:

```sh
make docker-build docker-push IMG=<some-registry>/designate-operator:tag
```

3. Deploy the controller to the cluster with the image specified by `IMG`:

```sh
make deploy IMG=<some-registry>/designate-operator:tag
```

### Uninstall CRDs
To delete the CRDs from the cluster:

```sh
make uninstall
```

### Undeploy controller
UnDeploy the controller to the cluster:

```sh
make undeploy
```

## Contributing
See [CONTRIBUTING.md](CONTRIBUTING.md) for contribution guidelines and DCO information.

### How it works
This project aims to follow the Kubernetes [Operator pattern](https://kubernetes.io/docs/concepts/extend-kubernetes/operator/)

It uses [Controllers](https://kubernetes.io/docs/concepts/architecture/controller/)
which provides a reconcile function responsible for synchronizing resources untile the desired state is reached on the cluster

### Test It Out
1. Install the CRDs into the cluster:

```sh
make install
```

2. Run your controller (this will run in the foreground, so switch to a new terminal if you want to leave it running):

```sh
make run
```

**NOTE:** You can also run this in one step by running: `make install run`

### Modifying the API definitions
If you are editing the API definitions, generate the manifests such as CRs or CRDs using:

```sh
make manifests
```

**NOTE:** Run `make --help` for more information on all potential `make` targets

More information can be found via the [Kubebuilder Documentation](https://book.kubebuilder.io/introduction.html)

## License

Copyright 2022.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
