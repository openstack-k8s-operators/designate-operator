/*
Copyright 2025.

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

package designate

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"text/template"

	designatev1 "github.com/openstack-k8s-operators/designate-operator/api/v1beta1"
	"github.com/openstack-k8s-operators/lib-common/modules/common/service"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
)

func TestParsePoolServiceOverrides(t *testing.T) {
	pools, err := ParsePoolConfigs(`- name: default
  loadBalancerIPs: [192.0.2.1, "2001:db8::2"]
- name: custom
  services:
    - metadata:
        annotations:
          metallb.universe.tf/address-pool: custom
      spec:
        type: LoadBalancer`)
	if err != nil {
		t.Fatal(err)
	}
	if len(pools) != 2 || len(pools[0].Services) != 2 || len(pools[1].Services) != 1 {
		t.Fatalf("unexpected services: %+v", pools)
	}
	for index, ip := range []string{"192.0.2.1", "2001:db8::2"} {
		override := pools[0].Services[index]
		if override.Spec == nil || override.Spec.Type != corev1.ServiceTypeLoadBalancer ||
			override.EmbeddedLabelsAnnotations == nil || override.Annotations[service.MetalLBLoadBalancerIPs] != ip ||
			override.Annotations[service.MetalLBAddressPoolAnnotation] != "designateext" ||
			override.Annotations[service.MetalLBAllowSharedIPAnnotation] != "designateext" {
			t.Errorf("unexpected override for %s: %+v", ip, override)
		}
	}
	custom := pools[1].Services[0]
	if custom.EmbeddedLabelsAnnotations == nil || len(custom.Annotations) != 1 || custom.Annotations[service.MetalLBAddressPoolAnnotation] != "custom" {
		t.Errorf("unexpected custom annotations: %+v", custom)
	}
}

func TestParseInvalidPoolServices(t *testing.T) {
	for _, test := range []struct {
		data string
		want error
	}{
		{"loadBalancerIPs: [192.0.2.1]\n  services: [{}]", errConflictingServices},
		{"loadBalancerIPs: []\n  services: []", errConflictingServices},
		{"loadBalancerIPs: [192.0.2.1, bad]", errInvalidLoadBalancerIP},
		{"loadBalancerIPs: ['fe80::1%eth0']", errInvalidLoadBalancerIP},
		{"loadBalancerIPs: ['']", errInvalidLoadBalancerIP},
	} {
		_, err := ParsePoolConfigs("- name: default\n  " + test.data)
		if !errors.Is(err, test.want) {
			t.Errorf("%s: got %v, want %v", test.data, err, test.want)
		}
	}
}

func TestValidateMultipoolConfig(t *testing.T) {
	tests := []struct {
		name    string
		config  *MultipoolConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid config with default pool",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						Description:  "Default Pool",
						BindReplicas: 2,
						NSRecords: []designatev1.DesignateNSRecord{
							{Hostname: "ns1.example.org.", Priority: 1},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "valid config with multiple pools",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						Description:  "Default Pool",
						BindReplicas: 2,
					},
					{
						Name:         "pool1",
						Description:  "Pool 1",
						BindReplicas: 3,
					},
				},
			},
			wantErr: false,
		},
		{
			name: "missing default pool",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "pool1",
						BindReplicas: 2,
					},
				},
			},
			wantErr: true,
			errMsg:  "default pool must be present",
		},
		{
			name: "empty pools",
			config: &MultipoolConfig{
				Pools: []PoolConfig{},
			},
			wantErr: true,
			errMsg:  "at least one pool must be defined",
		},
		{
			name: "duplicate pool names",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						BindReplicas: 2,
					},
					{
						Name:         "default",
						BindReplicas: 3,
					},
				},
			},
			wantErr: true,
			errMsg:  "duplicate pool name",
		},
		{
			name: "zero bind replicas",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						BindReplicas: 0,
					},
				},
			},
			wantErr: true,
			errMsg:  "invalid bindReplicas",
		},
		{
			name: "negative bind replicas",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						BindReplicas: -1,
					},
				},
			},
			wantErr: true,
			errMsg:  "invalid bindReplicas",
		},
		{
			name: "empty pool name",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "",
						BindReplicas: 2,
					},
				},
			},
			wantErr: true,
			errMsg:  "has empty name",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateMultipoolConfig(tt.config, "")
			if (err != nil) != tt.wantErr {
				t.Errorf("validateMultipoolConfig() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil && tt.errMsg != "" {
				if !strings.Contains(err.Error(), tt.errMsg) {
					t.Errorf("validateMultipoolConfig() error = %v, want error containing %v", err, tt.errMsg)
				}
			}
		})
	}
}

func TestValidateMultipoolConfigAZMode(t *testing.T) {
	tests := []struct {
		name    string
		config  *MultipoolConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid AZ config with views on all pools",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						BindReplicas: 2,
						View:         "default",
						NSRecords: []designatev1.DesignateNSRecord{
							{Hostname: "ns1.example.org.", Priority: 1},
						},
					},
					{
						Name:         "pool1",
						BindReplicas: 2,
						View:         "az1-view",
						NSRecords: []designatev1.DesignateNSRecord{
							{Hostname: "ns2.example.org.", Priority: 1},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "multiple pools sharing same view is valid",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						BindReplicas: 2,
						View:         "shared-view",
						NSRecords: []designatev1.DesignateNSRecord{
							{Hostname: "ns1.example.org.", Priority: 1},
						},
					},
					{
						Name:         "pool1",
						BindReplicas: 2,
						View:         "shared-view",
						NSRecords: []designatev1.DesignateNSRecord{
							{Hostname: "ns2.example.org.", Priority: 1},
						},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "reject pool missing view in AZ mode",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						BindReplicas: 2,
						View:         "default",
						NSRecords: []designatev1.DesignateNSRecord{
							{Hostname: "ns1.example.org.", Priority: 1},
						},
					},
					{
						Name:         "pool1",
						BindReplicas: 2,
						NSRecords: []designatev1.DesignateNSRecord{
							{Hostname: "ns2.example.org.", Priority: 1},
						},
					},
				},
			},
			wantErr: true,
			errMsg:  "pool missing view in AZ-aware mode",
		},
		{
			name: "reject default pool missing view in AZ mode",
			config: &MultipoolConfig{
				Pools: []PoolConfig{
					{
						Name:         "default",
						BindReplicas: 2,
						NSRecords: []designatev1.DesignateNSRecord{
							{Hostname: "ns1.example.org.", Priority: 1},
						},
					},
				},
			},
			wantErr: true,
			errMsg:  "pool missing view in AZ-aware mode: pool default",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateMultipoolConfig(tt.config, designatev1.AZModeEnabled)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateMultipoolConfig() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if err != nil && tt.errMsg != "" {
				if !strings.Contains(err.Error(), tt.errMsg) {
					t.Errorf("validateMultipoolConfig() error = %v, want error containing %v", err, tt.errMsg)
				}
			}
		})
	}
}

func TestGenerateDefaultPool(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
	}
	masterHosts := []string{"192.168.1.20", "192.168.1.21"}
	nsRecords := []designatev1.DesignateNSRecord{
		{Hostname: "ns1.example.org.", Priority: 1},
		{Hostname: "ns2.example.org.", Priority: 2},
	}

	pool, err := generateDefaultPool(bindMap, masterHosts, nsRecords, []ExternalBind{}, []string{})
	if err != nil {
		t.Fatalf("generateDefaultPool() error = %v", err)
	}

	if pool.Name != "default" {
		t.Errorf("expected pool name 'default', got %s", pool.Name)
	}

	if pool.Description != "Default BIND Pool" {
		t.Errorf("expected description 'Default BIND Pool', got %s", pool.Description)
	}

	if len(pool.Nameservers) != 2 {
		t.Errorf("expected 2 nameservers, got %d", len(pool.Nameservers))
	}

	if len(pool.Targets) != 2 {
		t.Errorf("expected 2 targets, got %d", len(pool.Targets))
	}

	if len(pool.NSRecords) != 2 {
		t.Errorf("expected 2 NS records, got %d", len(pool.NSRecords))
	}

	if pool.Nameservers[0].Host != "192.168.1.10" {
		t.Errorf("expected first nameserver host '192.168.1.10', got %s", pool.Nameservers[0].Host)
	}

	if pool.Targets[0].Options.RNDCKeyFile != "/etc/designate/rndc-keys/rndc-key-0" {
		t.Errorf("expected RNDC key file '/etc/designate/rndc-keys/rndc-key-0', got %s", pool.Targets[0].Options.RNDCKeyFile)
	}

	if len(pool.Targets[0].Masters) != 2 {
		t.Errorf("expected 2 masters in first target, got %d", len(pool.Targets[0].Masters))
	}
}

func TestGenerateMultiplePools(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
		"bind_address_2": "192.168.1.12",
		"bind_address_3": "192.168.1.13",
	}
	masterHosts := []string{"192.168.1.20"}

	multipoolConfig := &MultipoolConfig{
		Pools: []PoolConfig{
			{
				Name:         "default",
				Description:  "Default Pool",
				BindReplicas: 2,
				Attributes:   map[string]string{"zone": "az1"},
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns1.example.org.", Priority: 1},
				},
			},
			{
				Name:         "pool1",
				Description:  "Pool 1",
				BindReplicas: 2,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns2.example.org.", Priority: 1},
				},
			},
		},
	}

	pools, err := generateMultiplePools(bindMap, masterHosts, multipoolConfig, nil)
	if err != nil {
		t.Fatalf("generateMultiplePools() error = %v", err)
	}

	if len(pools) != 2 {
		t.Fatalf("expected 2 pools, got %d", len(pools))
	}

	if pools[0].Name != "default" {
		t.Errorf("expected first pool name 'default', got %s", pools[0].Name)
	}

	if pools[1].Name != "pool1" {
		t.Errorf("expected second pool name 'pool1', got %s", pools[1].Name)
	}

	if len(pools[0].Nameservers) != 2 {
		t.Errorf("expected 2 nameservers in default pool, got %d", len(pools[0].Nameservers))
	}

	if len(pools[1].Nameservers) != 2 {
		t.Errorf("expected 2 nameservers in pool1, got %d", len(pools[1].Nameservers))
	}

	if pools[0].Nameservers[0].Host != "192.168.1.10" {
		t.Errorf("expected first nameserver in default pool to be '192.168.1.10', got %s", pools[0].Nameservers[0].Host)
	}

	if pools[1].Nameservers[0].Host != "192.168.1.12" {
		t.Errorf("expected first nameserver in pool1 to be '192.168.1.12', got %s", pools[1].Nameservers[0].Host)
	}

	if pools[0].Attributes["zone"] != "az1" {
		t.Errorf("expected attribute 'zone' to be 'az1', got %s", pools[0].Attributes["zone"])
	}

	if pools[0].NSRecords[0].Hostname != "ns1.example.org." {
		t.Errorf("expected NS record hostname 'ns1.example.org.', got %s", pools[0].NSRecords[0].Hostname)
	}

	if pools[1].NSRecords[0].Hostname != "ns2.example.org." {
		t.Errorf("expected NS record hostname 'ns2.example.org.', got %s", pools[1].NSRecords[0].Hostname)
	}

	if pools[0].Targets[0].Options.RNDCKeyFile != "/etc/designate/rndc-keys/rndc-key-0" {
		t.Errorf("expected RNDC key file '/etc/designate/rndc-keys/rndc-key-0', got %s", pools[0].Targets[0].Options.RNDCKeyFile)
	}

	if pools[1].Targets[0].Options.RNDCKeyFile != "/etc/designate/rndc-keys/rndc-key-2" {
		t.Errorf("expected RNDC key file '/etc/designate/rndc-keys/rndc-key-2', got %s", pools[1].Targets[0].Options.RNDCKeyFile)
	}
}

func TestMultipoolRequiresNSRecordsPerPool(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
	}
	masterHosts := []string{"192.168.1.20"}

	// Test that multipool mode requires NS records for each pool
	multipoolConfigMissingNS := &MultipoolConfig{
		Pools: []PoolConfig{
			{
				Name:         "default",
				Description:  "Default Pool",
				BindReplicas: 1,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns1.example.org.", Priority: 1},
				},
			},
			{
				Name:         "pool1",
				Description:  "Pool 1",
				BindReplicas: 1,
				// Missing NS records - should cause error
			},
		},
	}

	_, err := generateMultiplePools(bindMap, masterHosts, multipoolConfigMissingNS, nil)
	if err == nil {
		t.Fatal("expected error when pool is missing NS records in multipool mode, got nil")
	}

	expectedErrMsg := "pool missing NS records in multipool mode"
	if !strings.Contains(err.Error(), expectedErrMsg) {
		t.Errorf("expected error message to contain '%s', got: %s", expectedErrMsg, err.Error())
	}
}

func TestSinglePoolModeUsesCRNSRecords(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
	}
	masterHosts := []string{"192.168.1.20"}

	crNSRecords := []designatev1.DesignateNSRecord{
		{Hostname: "ns-cr-single.example.org.", Priority: 1},
		{Hostname: "ns2-cr-single.example.org.", Priority: 2},
	}

	// In single-pool mode, generateDefaultPool should use CR NS records
	pool, err := generateDefaultPool(bindMap, masterHosts, crNSRecords, []ExternalBind{}, []string{})
	if err != nil {
		t.Fatalf("generateDefaultPool() error = %v", err)
	}

	if pool.Name != "default" {
		t.Errorf("expected pool name 'default', got %s", pool.Name)
	}

	if len(pool.NSRecords) != 2 {
		t.Fatalf("expected 2 NS records from CR, got %d", len(pool.NSRecords))
	}

	if pool.NSRecords[0].Hostname != "ns-cr-single.example.org." {
		t.Errorf("expected single-pool mode to use CR NS record 'ns-cr-single.example.org.', got %s", pool.NSRecords[0].Hostname)
	}

	if pool.NSRecords[1].Hostname != "ns2-cr-single.example.org." {
		t.Errorf("expected single-pool mode to use CR NS record 'ns2-cr-single.example.org.', got %s", pool.NSRecords[1].Hostname)
	}
}

func TestCreateExternalTargetAndNameserver(t *testing.T) {
	masters := []Master{{Host: "192.168.1.20", Port: MdnsMasterPort}}

	tests := []struct {
		name            string
		bindInfo        ExternalBind
		description     string
		wantHost        string
		wantPort        int
		wantRndcHost    string
		wantRndcPort    int
		wantRndcKeyFile string
	}{
		{
			name: "minimal external bind with defaults",
			bindInfo: ExternalBind{
				Name:     "bind9-external",
				Address:  "192.168.100.50",
				Port:     DNSPort,
				RndcHost: "192.168.100.50",
				RndcPort: RNDCPort,
				RndcFile: "default-rndc-0",
			},
			description:     "External BIND9 Server 0 (bind9-external)",
			wantHost:        "192.168.100.50",
			wantPort:        DNSPort,
			wantRndcHost:    "192.168.100.50",
			wantRndcPort:    RNDCPort,
			wantRndcKeyFile: "/etc/designate/rndc-keys/default-rndc-0",
		},
		{
			name: "custom ports and separate rndc host",
			bindInfo: ExternalBind{
				Name:     "bind9-primary",
				Address:  "192.168.1.10",
				Port:     5353,
				RndcHost: "10.0.0.99",
				RndcPort: 1953,
				RndcFile: "default-rndc-1",
			},
			description:     "External BIND9 Server 1 (bind9-primary)",
			wantHost:        "192.168.1.10",
			wantPort:        5353,
			wantRndcHost:    "10.0.0.99",
			wantRndcPort:    1953,
			wantRndcKeyFile: "/etc/designate/rndc-keys/default-rndc-1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target, nameserver := createExternalTargetAndNameserver(tt.bindInfo, masters, tt.description)

			if target.Type != "bind9" {
				t.Errorf("expected target type 'bind9', got %s", target.Type)
			}
			if target.Description != tt.description {
				t.Errorf("expected description %q, got %q", tt.description, target.Description)
			}
			if target.TSIGKeyID != "" {
				t.Errorf("expected empty TSIGKeyID for external target, got %q", target.TSIGKeyID)
			}
			if len(target.Masters) != 1 {
				t.Fatalf("expected 1 master, got %d", len(target.Masters))
			}
			if target.Masters[0].Host != "192.168.1.20" {
				t.Errorf("expected master host '192.168.1.20', got %s", target.Masters[0].Host)
			}
			if target.Masters[0].Port != MdnsMasterPort {
				t.Errorf("expected master port %d, got %d", MdnsMasterPort, target.Masters[0].Port)
			}
			if target.Options.Host != tt.wantHost {
				t.Errorf("expected options host %q, got %q", tt.wantHost, target.Options.Host)
			}
			if target.Options.Port != tt.wantPort {
				t.Errorf("expected options port %d, got %d", tt.wantPort, target.Options.Port)
			}
			if target.Options.RNDCHost != tt.wantRndcHost {
				t.Errorf("expected RNDC host %q, got %q", tt.wantRndcHost, target.Options.RNDCHost)
			}
			if target.Options.RNDCPort != tt.wantRndcPort {
				t.Errorf("expected RNDC port %d, got %d", tt.wantRndcPort, target.Options.RNDCPort)
			}
			if target.Options.RNDCKeyFile != tt.wantRndcKeyFile {
				t.Errorf("expected RNDC key file %q, got %q", tt.wantRndcKeyFile, target.Options.RNDCKeyFile)
			}
			if target.Options.View != "" {
				t.Errorf("expected empty view for external target, got %q", target.Options.View)
			}

			if nameserver.Host != tt.wantHost {
				t.Errorf("expected nameserver host %q, got %q", tt.wantHost, nameserver.Host)
			}
			if nameserver.Port != tt.wantPort {
				t.Errorf("expected nameserver port %d, got %d", tt.wantPort, nameserver.Port)
			}
			if nameserver.TSIGKeyID != "" {
				t.Errorf("expected empty TSIGKeyID for external nameserver, got %q", nameserver.TSIGKeyID)
			}
		})
	}
}

func TestGenerateDefaultPoolWithExternalBinds(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
	}
	masterHosts := []string{"192.168.1.20", "192.168.1.21"}
	nsRecords := []designatev1.DesignateNSRecord{
		{Hostname: "ns1.example.org.", Priority: 1},
	}
	externalBinds := []ExternalBind{
		{
			Name:     "bind9-external",
			Address:  "192.168.100.50",
			Port:     DNSPort,
			RndcHost: "192.168.100.50",
			RndcPort: RNDCPort,
			RndcFile: "default-rndc-0",
		},
	}

	pool, err := generateDefaultPool(bindMap, masterHosts, nsRecords, externalBinds, []string{})
	if err != nil {
		t.Fatalf("generateDefaultPool() error = %v", err)
	}

	if len(pool.Targets) != 3 {
		t.Fatalf("expected 3 targets (2 internal + 1 external), got %d", len(pool.Targets))
	}
	if len(pool.Nameservers) != 3 {
		t.Fatalf("expected 3 nameservers (2 internal + 1 external), got %d", len(pool.Nameservers))
	}

	internalTarget := pool.Targets[0]
	if internalTarget.Options.Host != "192.168.1.10" {
		t.Errorf("expected first internal target host '192.168.1.10', got %s", internalTarget.Options.Host)
	}
	if internalTarget.Options.RNDCKeyFile != "/etc/designate/rndc-keys/rndc-key-0" {
		t.Errorf("expected internal RNDC key file '/etc/designate/rndc-keys/rndc-key-0', got %s", internalTarget.Options.RNDCKeyFile)
	}

	externalTarget := pool.Targets[2]
	if externalTarget.Description != "External BIND9 Server 0 (bind9-external)" {
		t.Errorf("expected external target description 'External BIND9 Server 0 (bind9-external)', got %s", externalTarget.Description)
	}
	if externalTarget.Options.Host != "192.168.100.50" {
		t.Errorf("expected external target host '192.168.100.50', got %s", externalTarget.Options.Host)
	}
	if externalTarget.Options.RNDCHost != "192.168.100.50" {
		t.Errorf("expected external RNDC host '192.168.100.50', got %s", externalTarget.Options.RNDCHost)
	}
	if externalTarget.Options.RNDCKeyFile != "/etc/designate/rndc-keys/default-rndc-0" {
		t.Errorf("expected external RNDC key file '/etc/designate/rndc-keys/default-rndc-0', got %s", externalTarget.Options.RNDCKeyFile)
	}
	if len(externalTarget.Masters) != 2 {
		t.Errorf("expected 2 masters on external target, got %d", len(externalTarget.Masters))
	}

	externalNameserver := pool.Nameservers[2]
	if externalNameserver.Host != "192.168.100.50" {
		t.Errorf("expected external nameserver host '192.168.100.50', got %s", externalNameserver.Host)
	}
	if externalNameserver.Port != DNSPort {
		t.Errorf("expected external nameserver port %d, got %d", DNSPort, externalNameserver.Port)
	}
}

func TestGenerateDefaultPoolWithMultipleExternalBinds(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
	}
	masterHosts := []string{"192.168.1.20"}
	nsRecords := []designatev1.DesignateNSRecord{
		{Hostname: "ns1.example.org.", Priority: 1},
	}
	externalBinds := []ExternalBind{
		{
			Name:     "bind9-external-1",
			Address:  "192.168.100.50",
			Port:     DNSPort,
			RndcHost: "192.168.100.50",
			RndcPort: RNDCPort,
			RndcFile: "default-rndc-0",
		},
		{
			Name:     "bind9-external-2",
			Address:  "192.168.100.51",
			Port:     5353,
			RndcHost: "10.0.0.99",
			RndcPort: 1953,
			RndcFile: "default-rndc-1",
		},
	}

	pool, err := generateDefaultPool(bindMap, masterHosts, nsRecords, externalBinds, []string{})
	if err != nil {
		t.Fatalf("generateDefaultPool() error = %v", err)
	}

	if len(pool.Targets) != 3 {
		t.Fatalf("expected 3 targets (1 internal + 2 external), got %d", len(pool.Targets))
	}

	firstExternal := pool.Targets[1]
	if firstExternal.Description != "External BIND9 Server 0 (bind9-external-1)" {
		t.Errorf("expected first external description 'External BIND9 Server 0 (bind9-external-1)', got %s", firstExternal.Description)
	}
	if firstExternal.Options.Host != "192.168.100.50" {
		t.Errorf("expected first external host '192.168.100.50', got %s", firstExternal.Options.Host)
	}

	secondExternal := pool.Targets[2]
	if secondExternal.Description != "External BIND9 Server 1 (bind9-external-2)" {
		t.Errorf("expected second external description 'External BIND9 Server 1 (bind9-external-2)', got %s", secondExternal.Description)
	}
	if secondExternal.Options.Host != "192.168.100.51" {
		t.Errorf("expected second external host '192.168.100.51', got %s", secondExternal.Options.Host)
	}
	if secondExternal.Options.Port != 5353 {
		t.Errorf("expected second external port 5353, got %d", secondExternal.Options.Port)
	}
	if secondExternal.Options.RNDCHost != "10.0.0.99" {
		t.Errorf("expected second external RNDC host '10.0.0.99', got %s", secondExternal.Options.RNDCHost)
	}
	if secondExternal.Options.RNDCPort != 1953 {
		t.Errorf("expected second external RNDC port 1953, got %d", secondExternal.Options.RNDCPort)
	}
	if secondExternal.Options.RNDCKeyFile != "/etc/designate/rndc-keys/default-rndc-1" {
		t.Errorf("expected second external RNDC key file '/etc/designate/rndc-keys/default-rndc-1', got %s", secondExternal.Options.RNDCKeyFile)
	}
}

func TestGenerateDefaultPoolWithExternalBindsFromYAML(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
	}
	masterHosts := []string{"192.168.1.20"}
	nsRecords := []designatev1.DesignateNSRecord{
		{Hostname: "ns1.example.org.", Priority: 1},
	}

	externalBindsYAML := `
- name: bind9-external
  address: 192.168.100.50
  rndcsecret: c2VjcmV0MTIz
`
	parsedBinds, err := ReadExternalBinds([]byte(externalBindsYAML))
	if err != nil {
		t.Fatalf("ReadExternalBinds() error = %v", err)
	}
	parsedBinds[0].RndcFile = "default-rndc-0"

	pool, err := generateDefaultPool(bindMap, masterHosts, nsRecords, parsedBinds, []string{})
	if err != nil {
		t.Fatalf("generateDefaultPool() error = %v", err)
	}

	if len(pool.Targets) != 2 {
		t.Fatalf("expected 2 targets (1 internal + 1 external), got %d", len(pool.Targets))
	}

	externalTarget := pool.Targets[1]
	if externalTarget.Options.Host != "192.168.100.50" {
		t.Errorf("expected external target host '192.168.100.50', got %s", externalTarget.Options.Host)
	}
	if externalTarget.Options.Port != DNSPort {
		t.Errorf("expected external target port %d, got %d", DNSPort, externalTarget.Options.Port)
	}
	if externalTarget.Options.RNDCHost != "192.168.100.50" {
		t.Errorf("expected external RNDC host defaulted to address, got %s", externalTarget.Options.RNDCHost)
	}
	if externalTarget.Options.RNDCPort != RNDCPort {
		t.Errorf("expected external RNDC port %d, got %d", RNDCPort, externalTarget.Options.RNDCPort)
	}
}

func TestGenerateMultiplePoolsWithView(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
		"bind_address_2": "192.168.1.12",
		"bind_address_3": "192.168.1.13",
	}
	masterHosts := []string{"192.168.1.20"}

	multipoolConfig := &MultipoolConfig{
		Pools: []PoolConfig{
			{
				Name:         "default",
				Description:  "Default Pool",
				BindReplicas: 2,
				View:         "az1-view",
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns1.example.org.", Priority: 1},
				},
			},
			{
				Name:         "pool1",
				Description:  "Pool 1",
				BindReplicas: 2,
				View:         "az2-view",
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns2.example.org.", Priority: 1},
				},
			},
		},
	}

	pools, err := generateMultiplePools(bindMap, masterHosts, multipoolConfig, nil)
	if err != nil {
		t.Fatalf("generateMultiplePools() error = %v", err)
	}

	if len(pools) != 2 {
		t.Fatalf("expected 2 pools, got %d", len(pools))
	}

	// Verify view is set in Options for default pool
	for _, target := range pools[0].Targets {
		if target.Options.View != "az1-view" {
			t.Errorf("expected default pool target options view 'az1-view', got '%s'", target.Options.View)
		}
	}

	// Verify view is set in Options for pool1
	for _, target := range pools[1].Targets {
		if target.Options.View != "az2-view" {
			t.Errorf("expected pool1 target options view 'az2-view', got '%s'", target.Options.View)
		}
	}
}

func TestGenerateMultiplePoolsViewOmittedWhenEmpty(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
	}
	masterHosts := []string{"192.168.1.20"}

	multipoolConfig := &MultipoolConfig{
		Pools: []PoolConfig{
			{
				Name:         "default",
				Description:  "Default Pool",
				BindReplicas: 1,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns1.example.org.", Priority: 1},
				},
			},
			{
				Name:         "pool1",
				Description:  "Pool 1",
				BindReplicas: 1,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns2.example.org.", Priority: 1},
				},
			},
		},
	}

	pools, err := generateMultiplePools(bindMap, masterHosts, multipoolConfig, nil)
	if err != nil {
		t.Fatalf("generateMultiplePools() error = %v", err)
	}

	// When view is not set, Options.View should be empty
	for _, pool := range pools {
		for _, target := range pool.Targets {
			if target.Options.View != "" {
				t.Errorf("expected empty view when not set, got '%s' in pool %s", target.Options.View, pool.Name)
			}
		}
	}

	// TSIGKeyID should also be empty when not set
	for _, pool := range pools {
		for _, target := range pool.Targets {
			if target.TSIGKeyID != "" {
				t.Errorf("expected empty TSIGKeyID when not set, got '%s' in pool %s", target.TSIGKeyID, pool.Name)
			}
		}
		for _, ns := range pool.Nameservers {
			if ns.TSIGKeyID != "" {
				t.Errorf("expected empty TSIGKeyID on nameserver when not set, got '%s' in pool %s", ns.TSIGKeyID, pool.Name)
			}
		}
	}
}

func TestValidateMultipoolConfigAZModeDisabled(t *testing.T) {
	// When AZ mode is disabled or empty, view validation should be skipped
	configWithoutViews := &MultipoolConfig{
		Pools: []PoolConfig{
			{
				Name:         "default",
				BindReplicas: 2,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns1.example.org.", Priority: 1},
				},
			},
			{
				Name:         "pool1",
				BindReplicas: 2,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns2.example.org.", Priority: 1},
				},
			},
		},
	}

	tests := []struct {
		name    string
		azMode  designatev1.DesignateAZMode
		wantErr bool
	}{
		{
			name:    "empty string (default) skips view validation",
			azMode:  "",
			wantErr: false,
		},
		{
			name:    "explicit Disabled skips view validation",
			azMode:  designatev1.AZModeDisabled,
			wantErr: false,
		},
		{
			name:    "Enabled requires views",
			azMode:  designatev1.AZModeEnabled,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateMultipoolConfig(configWithoutViews, tt.azMode)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateMultipoolConfig() with azMode=%q error = %v, wantErr %v", tt.azMode, err, tt.wantErr)
			}
		})
	}
}

func TestTemplateRenderingWithView(t *testing.T) {
	pools := []Pool{
		{
			Name:        "default",
			Description: "Default Pool",
			Attributes:  map[string]string{"zone": "az1"},
			NSRecords: []designatev1.DesignateNSRecord{
				{Hostname: "ns1.example.org.", Priority: 1},
			},
			Nameservers: []Nameserver{
				{Host: "192.168.1.10", Port: 53},
			},
			Targets: []Target{
				{
					Type:        "bind9",
					Description: "BIND9 Server",
					Masters:     []Master{{Host: "192.168.1.20", Port: 5354}},
					Options: Options{
						Host:        "192.168.1.10",
						Port:        53,
						RNDCHost:    "192.168.1.10",
						RNDCPort:    953,
						RNDCKeyFile: "/etc/designate/rndc-keys/rndc-key-0",
						View:        "az1-view",
					},
				},
			},
		},
	}

	tmpl, err := template.ParseFiles("../../templates/designatepoolmanager/config/pools.yaml.tmpl")
	if err != nil {
		t.Fatalf("failed to parse template: %v", err)
	}

	var buf strings.Builder
	err = tmpl.Execute(&buf, pools)
	if err != nil {
		t.Fatalf("failed to execute template: %v", err)
	}

	output := buf.String()

	if !strings.Contains(output, "view: az1-view") {
		t.Errorf("expected rendered output to contain 'view: az1-view', got:\n%s", output)
	}
}

func TestTemplateRenderingWithTSIGKeyID(t *testing.T) {
	pools := []Pool{
		{
			Name:        "default",
			Description: "Default Pool",
			Attributes:  map[string]string{},
			NSRecords: []designatev1.DesignateNSRecord{
				{Hostname: "ns1.example.org.", Priority: 1},
			},
			Nameservers: []Nameserver{
				{Host: "192.168.1.10", Port: 53, TSIGKeyID: "abc-123-tsig-key"},
			},
			Targets: []Target{
				{
					Type:        "bind9",
					Description: "BIND9 Server",
					TSIGKeyID:   "abc-123-tsig-key",
					Masters:     []Master{{Host: "192.168.1.20", Port: 5354}},
					Options: Options{
						Host:        "192.168.1.10",
						Port:        53,
						RNDCHost:    "192.168.1.10",
						RNDCPort:    953,
						RNDCKeyFile: "/etc/designate/rndc-keys/rndc-key-0",
					},
				},
			},
		},
	}

	tmpl, err := template.ParseFiles("../../templates/designatepoolmanager/config/pools.yaml.tmpl")
	if err != nil {
		t.Fatalf("failed to parse template: %v", err)
	}

	var buf strings.Builder
	err = tmpl.Execute(&buf, pools)
	if err != nil {
		t.Fatalf("failed to execute template: %v", err)
	}

	output := buf.String()

	if !strings.Contains(output, "tsigkey_id: abc-123-tsig-key") {
		t.Errorf("expected rendered output to contain 'tsigkey_id: abc-123-tsig-key', got:\n%s", output)
	}

	// tsigkey_id should appear in both nameservers and targets sections
	if strings.Count(output, "tsigkey_id: abc-123-tsig-key") < 2 {
		t.Errorf("expected tsigkey_id to appear in both nameserver and target, got:\n%s", output)
	}
}

func TestTemplateRenderingOmitsEmptyViewAndTSIG(t *testing.T) {
	pools := []Pool{
		{
			Name:        "default",
			Description: "Default Pool",
			Attributes:  map[string]string{},
			NSRecords: []designatev1.DesignateNSRecord{
				{Hostname: "ns1.example.org.", Priority: 1},
			},
			Nameservers: []Nameserver{
				{Host: "192.168.1.10", Port: 53},
			},
			Targets: []Target{
				{
					Type:        "bind9",
					Description: "BIND9 Server",
					Masters:     []Master{{Host: "192.168.1.20", Port: 5354}},
					Options: Options{
						Host:        "192.168.1.10",
						Port:        53,
						RNDCHost:    "192.168.1.10",
						RNDCPort:    953,
						RNDCKeyFile: "/etc/designate/rndc-keys/rndc-key-0",
					},
				},
			},
		},
	}

	tmpl, err := template.ParseFiles("../../templates/designatepoolmanager/config/pools.yaml.tmpl")
	if err != nil {
		t.Fatalf("failed to parse template: %v", err)
	}

	var buf strings.Builder
	err = tmpl.Execute(&buf, pools)
	if err != nil {
		t.Fatalf("failed to execute template: %v", err)
	}

	output := buf.String()

	if strings.Contains(output, "view:") {
		t.Errorf("expected rendered output to NOT contain 'view:' when view is empty, got:\n%s", output)
	}

	if strings.Contains(output, "tsigkey_id:") {
		t.Errorf("expected rendered output to NOT contain 'tsigkey_id:' when TSIGKeyID is empty, got:\n%s", output)
	}
}

func TestGenerateMultiplePoolsWithTSIGKeyIDs(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
		"bind_address_2": "192.168.1.12",
		"bind_address_3": "192.168.1.13",
	}
	masterHosts := []string{"192.168.1.20"}

	multipoolConfig := &MultipoolConfig{
		AZAwareMode: designatev1.AZModeEnabled,
		Pools: []PoolConfig{
			{
				Name:         "default",
				Description:  "Default Pool",
				BindReplicas: 2,
				View:         "default-view",
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns1.example.org.", Priority: 1},
				},
			},
			{
				Name:         "pool1",
				Description:  "Pool 1",
				BindReplicas: 2,
				View:         "az1-view",
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns2.example.org.", Priority: 1},
				},
			},
		},
	}

	tsigKeyIDs := map[string]string{
		"default": "aaaaaaaa-1111-2222-3333-444444444444",
		"pool1":   "bbbbbbbb-1111-2222-3333-444444444444",
	}

	pools, err := generateMultiplePools(bindMap, masterHosts, multipoolConfig, tsigKeyIDs)
	if err != nil {
		t.Fatalf("generateMultiplePools() error = %v", err)
	}

	if len(pools) != 2 {
		t.Fatalf("expected 2 pools, got %d", len(pools))
	}

	// Verify tsigkey_id is set on default pool targets and nameservers
	for _, target := range pools[0].Targets {
		if target.TSIGKeyID != "aaaaaaaa-1111-2222-3333-444444444444" {
			t.Errorf("expected default pool target TSIGKeyID 'aaaaaaaa-...', got '%s'", target.TSIGKeyID)
		}
	}
	for _, ns := range pools[0].Nameservers {
		if ns.TSIGKeyID != "aaaaaaaa-1111-2222-3333-444444444444" {
			t.Errorf("expected default pool nameserver TSIGKeyID 'aaaaaaaa-...', got '%s'", ns.TSIGKeyID)
		}
	}

	// Verify tsigkey_id is set on pool1 targets and nameservers
	for _, target := range pools[1].Targets {
		if target.TSIGKeyID != "bbbbbbbb-1111-2222-3333-444444444444" {
			t.Errorf("expected pool1 target TSIGKeyID 'bbbbbbbb-...', got '%s'", target.TSIGKeyID)
		}
	}
	for _, ns := range pools[1].Nameservers {
		if ns.TSIGKeyID != "bbbbbbbb-1111-2222-3333-444444444444" {
			t.Errorf("expected pool1 nameserver TSIGKeyID 'bbbbbbbb-...', got '%s'", ns.TSIGKeyID)
		}
	}
}

func TestGenerateMultiplePoolsPartialTSIGKeyIDs(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
	}
	masterHosts := []string{"192.168.1.20"}

	multipoolConfig := &MultipoolConfig{
		Pools: []PoolConfig{
			{
				Name:         "default",
				Description:  "Default Pool",
				BindReplicas: 1,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns1.example.org.", Priority: 1},
				},
			},
			{
				Name:         "pool1",
				Description:  "Pool 1",
				BindReplicas: 1,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns2.example.org.", Priority: 1},
				},
			},
		},
	}

	// Only default has a tsigkey_id (pool1 not yet registered)
	tsigKeyIDs := map[string]string{
		"default": "aaaaaaaa-1111-2222-3333-444444444444",
	}

	pools, err := generateMultiplePools(bindMap, masterHosts, multipoolConfig, tsigKeyIDs)
	if err != nil {
		t.Fatalf("generateMultiplePools() error = %v", err)
	}

	// Default pool should have tsigkey_id
	for _, target := range pools[0].Targets {
		if target.TSIGKeyID != "aaaaaaaa-1111-2222-3333-444444444444" {
			t.Errorf("expected default pool target TSIGKeyID set, got '%s'", target.TSIGKeyID)
		}
	}

	// Pool1 should have empty tsigkey_id (not yet in mapping)
	for _, target := range pools[1].Targets {
		if target.TSIGKeyID != "" {
			t.Errorf("expected pool1 target TSIGKeyID empty when not in mapping, got '%s'", target.TSIGKeyID)
		}
	}
}

func TestTemplateRenderingWithPerPoolTSIGKeyIDs(t *testing.T) {
	pools := []Pool{
		{
			Name:        "default",
			Description: "Default Pool",
			Attributes:  map[string]string{},
			NSRecords: []designatev1.DesignateNSRecord{
				{Hostname: "ns1.example.org.", Priority: 1},
			},
			Nameservers: []Nameserver{
				{Host: "192.168.1.10", Port: 53, TSIGKeyID: "default-key-uuid"},
			},
			Targets: []Target{
				{
					Type:        "bind9",
					Description: "BIND9 Server",
					TSIGKeyID:   "default-key-uuid",
					Masters:     []Master{{Host: "192.168.1.20", Port: 5354}},
					Options: Options{
						Host:        "192.168.1.10",
						Port:        53,
						RNDCHost:    "192.168.1.10",
						RNDCPort:    953,
						RNDCKeyFile: "/etc/designate/rndc-keys/rndc-key-0",
						View:        "default-view",
					},
				},
			},
		},
		{
			Name:        "pool1",
			Description: "Pool 1",
			Attributes:  map[string]string{"az": "1"},
			NSRecords: []designatev1.DesignateNSRecord{
				{Hostname: "ns2.example.org.", Priority: 1},
			},
			Nameservers: []Nameserver{
				{Host: "192.168.1.11", Port: 53, TSIGKeyID: "pool1-key-uuid"},
			},
			Targets: []Target{
				{
					Type:        "bind9",
					Description: "BIND9 Server",
					TSIGKeyID:   "pool1-key-uuid",
					Masters:     []Master{{Host: "192.168.1.20", Port: 5354}},
					Options: Options{
						Host:        "192.168.1.11",
						Port:        53,
						RNDCHost:    "192.168.1.11",
						RNDCPort:    953,
						RNDCKeyFile: "/etc/designate/rndc-keys/rndc-key-1",
						View:        "az1-view",
					},
				},
			},
		},
	}

	tmpl, err := template.ParseFiles("../../templates/designatepoolmanager/config/pools.yaml.tmpl")
	if err != nil {
		t.Fatalf("failed to parse template: %v", err)
	}

	var buf strings.Builder
	err = tmpl.Execute(&buf, pools)
	if err != nil {
		t.Fatalf("failed to execute template: %v", err)
	}

	output := buf.String()

	// Both pools should have tsigkey_id rendered
	if !strings.Contains(output, "tsigkey_id: default-key-uuid") {
		t.Errorf("expected rendered output to contain 'tsigkey_id: default-key-uuid', got:\n%s", output)
	}
	if !strings.Contains(output, "tsigkey_id: pool1-key-uuid") {
		t.Errorf("expected rendered output to contain 'tsigkey_id: pool1-key-uuid', got:\n%s", output)
	}

	// Both pools should have view rendered
	if !strings.Contains(output, "view: default-view") {
		t.Errorf("expected rendered output to contain 'view: default-view', got:\n%s", output)
	}
	if !strings.Contains(output, "view: az1-view") {
		t.Errorf("expected rendered output to contain 'view: az1-view', got:\n%s", output)
	}

	// tsigkey_id should appear in both nameservers and targets for each pool (4 total)
	if strings.Count(output, "tsigkey_id:") < 4 {
		t.Errorf("expected at least 4 tsigkey_id entries (nameserver+target for 2 pools), got %d in:\n%s",
			strings.Count(output, "tsigkey_id:"), output)
	}
}

func TestMultipoolTSIGYamlCompatibility(t *testing.T) {
	t.Setenv("OPERATOR_TEMPLATES", filepath.Join("..", "..", "templates"))
	for _, mode := range []designatev1.DesignateAZMode{"", designatev1.AZModeDisabled, designatev1.AZModeEnabled} {
		t.Run(string(mode), func(t *testing.T) {
			config := &MultipoolConfig{AZAwareMode: mode, Pools: []PoolConfig{
				{Name: "default", BindReplicas: 1, NSRecords: []designatev1.DesignateNSRecord{{Hostname: "ns1.example.org.", Priority: 1}}},
				{Name: "pool1", BindReplicas: 1, NSRecords: []designatev1.DesignateNSRecord{{Hostname: "ns2.example.org.", Priority: 1}}},
			}}
			ids := map[string]string{"pool1": "11111111-1111-1111-1111-111111111111"}
			if mode == designatev1.AZModeEnabled {
				ids[DefaultPoolName] = "22222222-2222-2222-2222-222222222222"
			}
			output, _, err := GeneratePoolsYamlDataAndHash(map[string]string{"bind_address_0": "192.0.2.1", "bind_address_1": "192.0.2.2"}, map[string]string{"mdns_address_0": "192.0.2.3"}, nil, config, nil, nil, ids)
			if err != nil {
				t.Fatal(err)
			}
			var pools []Pool
			if err := yaml.Unmarshal([]byte(output), &pools); err != nil {
				t.Fatal(err)
			}
			for _, pool := range pools {
				for _, target := range pool.Targets {
					if target.TSIGKeyID != ids[pool.Name] {
						t.Fatalf("pool %s lost its target TSIG identity", pool.Name)
					}
				}
				for _, ns := range pool.Nameservers {
					expected := ""
					if mode == designatev1.AZModeEnabled {
						expected = ids[pool.Name]
					}
					if ns.TSIGKeyID != expected {
						t.Fatalf("pool %s has incompatible nameserver TSIG field: %q", pool.Name, ns.TSIGKeyID)
					}
				}
			}
			expectedFields := 1
			if mode == designatev1.AZModeEnabled {
				expectedFields = 4
			}
			if strings.Count(output, "tsigkey_id:") != expectedFields {
				t.Fatalf("unexpected TSIG fields in rendered pools.yaml:\n%s", output)
			}
		})
	}
}

func TestAppendExternalTargetsPerPool(t *testing.T) {
	bindMap := map[string]string{
		"bind_address_0": "192.168.1.10",
		"bind_address_1": "192.168.1.11",
	}
	masterHosts := []string{"192.168.1.20"}
	multipoolConfig := &MultipoolConfig{
		Pools: []PoolConfig{
			{
				Name:         DefaultPoolName,
				BindReplicas: 1,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns1.example.org.", Priority: 1},
				},
			},
			{
				Name:         "pool1",
				BindReplicas: 1,
				NSRecords: []designatev1.DesignateNSRecord{
					{Hostname: "ns2.example.org.", Priority: 1},
				},
			},
		},
	}
	externalBinds := map[string][]ExternalBind{
		DefaultPoolName: {
			{
				Name:     "bind9-external",
				Address:  "192.168.100.50",
				Port:     DNSPort,
				RndcHost: "192.168.100.50",
				RndcPort: RNDCPort,
				RndcFile: "default-rndc-0",
			},
		},
	}
	externalMasterServiceIPs := map[string][]string{
		DefaultPoolName: {"192.168.100.10"},
	}

	pools, err := generateMultiplePools(bindMap, masterHosts, multipoolConfig, nil)
	if err != nil {
		t.Fatalf("generateMultiplePools() error = %v", err)
	}
	appendExternalTargets(pools, masterHosts, externalBinds, externalMasterServiceIPs)

	if len(pools[0].Targets) != 2 {
		t.Fatalf("expected one internal and one external target in default pool, got %d", len(pools[0].Targets))
	}
	externalTarget := pools[0].Targets[1]
	if externalTarget.Description != "External BIND9 Server 0 (bind9-external)" {
		t.Errorf("unexpected external target description %q", externalTarget.Description)
	}
	if externalTarget.Options.Host != "192.168.100.50" {
		t.Errorf("unexpected external target host %q", externalTarget.Options.Host)
	}
	if len(externalTarget.Masters) != 1 || externalTarget.Masters[0].Host != "192.168.100.10" {
		t.Errorf("expected external master service IP, got %+v", externalTarget.Masters)
	}

	if len(pools[1].Targets) != 1 {
		t.Fatalf("expected no external targets in pool1, got %d", len(pools[1].Targets))
	}
}
