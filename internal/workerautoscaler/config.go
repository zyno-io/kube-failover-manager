package workerautoscaler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

const (
	PoolLabel    = "kfm.zyno.io/worker-pool"
	StartupTaint = "kfm.zyno.io/worker-startup"
	// These labels are written by KFM after provider and disk-boot verification.
	// NodeRestriction prevents a worker kubelet from publishing them.
	VerifiedInstanceLabel = "kfm.zyno.io.node-restriction.kubernetes.io/instance-id"
	VerifiedRegionLabel   = "kfm.zyno.io.node-restriction.kubernetes.io/region"
)

type Config struct {
	ClusterID    string `json:"clusterID"`
	MaxWorkers   int    `json:"maxWorkers"`
	MaxBooting   int    `json:"maxBooting"`
	PauseGrowth  bool   `json:"pauseGrowth"`
	PauseRemoval bool   `json:"pauseRemoval"`
	Pools        []Pool `json:"pools"`
}

type Pool struct {
	ID                       string              `json:"id"`
	Provider                 string              `json:"provider"`
	Region                   string              `json:"region"`
	Plan                     string              `json:"plan"`
	VPCID                    string              `json:"vpcID"`
	FirewallGroupID          string              `json:"firewallGroupID"`
	ISOID                    string              `json:"isoID"`
	PrivateCIDR              netip.Prefix        `json:"privateCIDR"`
	DisablePublicIPv4        bool                `json:"disablePublicIPv4,omitempty"`
	Min                      int                 `json:"min"`
	Max                      int                 `json:"max"`
	BootTimeoutSeconds       int                 `json:"bootTimeoutSeconds"`
	MinAgeSeconds            int                 `json:"minAgeSeconds"`
	WorkerConfigSHA256       string              `json:"workerConfigSHA256"`
	Capacity                 corev1.ResourceList `json:"capacity"`
	Allocatable              corev1.ResourceList `json:"allocatable"`
	Labels                   map[string]string   `json:"labels"`
	Taints                   []corev1.Taint      `json:"taints,omitempty"`
	InfrastructureDaemonSets []string            `json:"infrastructureDaemonSets"`
	CSI                      *CSIConfig          `json:"csi,omitempty"`
}

type CSIConfig struct {
	Driver        string `json:"driver"`
	TopologyKey   string `json:"topologyKey"`
	TopologyValue string `json:"topologyValue"`
	VolumeLimit   int32  `json:"volumeLimit"`
}

func (c Config) Validate() error {
	if len(validation.IsDNS1123Label(c.ClusterID)) != 0 || c.MaxWorkers < 1 || c.MaxWorkers > 256 ||
		c.MaxBooting < 1 || c.MaxBooting > c.MaxWorkers || len(c.Pools) == 0 {
		return fmt.Errorf("configure clusterID, maxWorkers (1–256), maxBooting and at least one pool")
	}
	seen := make(map[string]bool)
	minimum := 0
	for _, pool := range c.Pools {
		if err := pool.validate(c.MaxWorkers); err != nil {
			return fmt.Errorf("pool %q: %w", pool.ID, err)
		}
		if seen[pool.ID] {
			return fmt.Errorf("duplicate pool ID %q", pool.ID)
		}
		seen[pool.ID] = true
		minimum += pool.Min
	}
	if minimum > c.MaxWorkers {
		return fmt.Errorf("sum of pool minima exceeds maxWorkers")
	}
	return nil
}

func (p Pool) validate(clusterMax int) error {
	if len(validation.IsDNS1123Label(p.ID)) != 0 || len(p.ID) > 40 ||
		p.Provider == "" || p.Region == "" || p.Plan == "" || p.VPCID == "" ||
		p.FirewallGroupID == "" || p.ISOID == "" {
		return fmt.Errorf("configure a pool ID of at most 40 characters, provider, region, plan, VPC, firewall and ISO")
	}
	if !p.PrivateCIDR.IsValid() || !p.PrivateCIDR.Addr().IsPrivate() || !p.PrivateCIDR.Addr().Is4() ||
		p.PrivateCIDR != p.PrivateCIDR.Masked() || p.PrivateCIDR.Bits() < 8 {
		return fmt.Errorf("a canonical private IPv4 subnet is required")
	}
	if p.Min < 0 || p.Max < 1 || p.Min > p.Max || p.Max > clusterMax ||
		p.BootTimeoutSeconds < 60 || p.BootTimeoutSeconds > 7200 || p.MinAgeSeconds < 60 {
		return fmt.Errorf("invalid size bounds, boot timeout or minimum removal age")
	}
	sum, err := hex.DecodeString(p.WorkerConfigSHA256)
	if err != nil || len(sum) != sha256.Size || strings.ToLower(p.WorkerConfigSHA256) != p.WorkerConfigSHA256 {
		return fmt.Errorf("configure a lowercase SHA-256 digest for the rendered worker config")
	}
	if p.Provider == "vultr" && p.CSI != nil && len(validation.IsDNS1123Label(p.Region)) != 0 {
		return fmt.Errorf("configure a valid Vultr region for CSI registration")
	}
	return p.validateTemplate()
}

func (p Pool) validateTemplate() error {
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourceEphemeralStorage, corev1.ResourcePods} {
		if p.Allocatable.Name(name, resource.DecimalSI).Sign() <= 0 ||
			p.Capacity.Name(name, resource.DecimalSI).Cmp(*p.Allocatable.Name(name, resource.DecimalSI)) < 0 {
			return fmt.Errorf("positive measured %s allocatable and capacity are required", name)
		}
	}
	for key, value := range p.Labels {
		if key == PoolLabel || key == corev1.LabelHostname || key == VerifiedInstanceLabel || key == VerifiedRegionLabel ||
			len(validation.IsQualifiedName(key)) != 0 ||
			len(validation.IsValidLabelValue(value)) != 0 {
			return fmt.Errorf("invalid or reserved template label %q", key)
		}
	}
	for _, taint := range p.Taints {
		if taint.Key == StartupTaint || len(validation.IsQualifiedName(taint.Key)) != 0 ||
			len(validation.IsValidLabelValue(taint.Value)) != 0 ||
			(taint.Effect != corev1.TaintEffectNoSchedule && taint.Effect != corev1.TaintEffectPreferNoSchedule &&
				taint.Effect != corev1.TaintEffectNoExecute) {
			return fmt.Errorf("invalid or reserved steady-state taint %q", taint.Key)
		}
	}
	for _, name := range p.InfrastructureDaemonSets {
		namespace, daemon, found := strings.Cut(name, "/")
		if !found || len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Subdomain(daemon)) != 0 {
			return fmt.Errorf("infrastructure DaemonSet %q must be namespace/name", name)
		}
	}
	if p.CSI != nil && (p.CSI.Driver == "" || p.CSI.TopologyKey == "" ||
		p.CSI.TopologyValue == "" || p.CSI.VolumeLimit < 1 ||
		p.Labels[p.CSI.TopologyKey] != p.CSI.TopologyValue) {
		return fmt.Errorf("configure a CSI driver, template topology label and volume limit")
	}
	return nil
}

func (p Pool) revision() string {
	p.Min, p.Max, p.BootTimeoutSeconds, p.MinAgeSeconds = 0, 0, 0, 0
	data, _ := json.Marshal(p)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (p Pool) timeout() time.Duration { return time.Duration(p.BootTimeoutSeconds) * time.Second }
