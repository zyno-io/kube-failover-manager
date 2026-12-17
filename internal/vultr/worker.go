package vultr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"time"

	worker "github.com/zyno-io/k8s-failover-manager/internal/workerautoscaler"
)

const apiURL = "https://api.vultr.com/v2"

var (
	instanceIDPattern = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	errNotFound       = errors.New("resource not found in Vultr")
)

type WorkerClient struct {
	baseURL    string
	token      string
	clusterTag string
	http       *http.Client
}

func NewWorkerClient(token, cluster string) *WorkerClient {
	return &WorkerClient{
		baseURL: apiURL, token: token, clusterTag: "kfm-cluster-" + cluster,
		http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

func (c *WorkerClient) request(ctx context.Context, method, path string, input, result any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	var payload io.Reader
	if input != nil {
		payload = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, payload)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("call Vultr (%s): %w", method, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if method == http.MethodPost && path == "/instances" &&
		(response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden) {
		return fmt.Errorf("%w: Vultr HTTP %d", worker.ErrCreateRejected, response.StatusCode)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("call Vultr (%s): HTTP %d", method, response.StatusCode)
	}
	if result != nil {
		return json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(result)
	}
	return nil
}

type instance struct {
	ID              string   `json:"id"`
	Hostname        string   `json:"hostname"`
	Label           string   `json:"label"`
	Region          string   `json:"region"`
	Plan            string   `json:"plan"`
	FirewallGroupID string   `json:"firewall_group_id"`
	Status          string   `json:"status"`
	PowerStatus     string   `json:"power_status"`
	ServerStatus    string   `json:"server_status"`
	Tags            []string `json:"tags"`
}

type pageMeta struct {
	Links struct {
		Next string `json:"next"`
	} `json:"links"`
}

func list[T any](ctx context.Context, c *WorkerClient, path string, filters url.Values, key string) ([]T, error) {
	if filters == nil {
		filters = make(url.Values)
	}
	filters.Set("per_page", "100")
	var items []T
	seen := make(map[string]bool)
	for {
		var page map[string]json.RawMessage
		err := c.request(ctx, http.MethodGet, path+"?"+filters.Encode(), nil, &page)
		if err != nil {
			return nil, err
		}
		var batch []T
		var meta *pageMeta
		if json.Unmarshal(page[key], &batch) != nil || batch == nil ||
			json.Unmarshal(page["meta"], &meta) != nil || meta == nil {
			return nil, fmt.Errorf("incomplete Vultr inventory response for %s", path)
		}
		items = append(items, batch...)
		next := meta.Links.Next
		if next == "" {
			return items, nil
		}
		if seen[next] {
			return nil, fmt.Errorf("repeated Vultr inventory cursor for %s", path)
		}
		seen[next] = true
		filters.Set("cursor", next)
	}
}

func (c *WorkerClient) Create(ctx context.Context, p worker.Pool, m worker.Machine) (string, error) {
	var result struct {
		Instance instance `json:"instance"`
	}
	request := struct {
		Region            string   `json:"region"`
		Plan              string   `json:"plan"`
		Label             string   `json:"label"`
		Hostname          string   `json:"hostname"`
		Tags              []string `json:"tags"`
		ISOID             string   `json:"iso_id"`
		FirewallGroupID   string   `json:"firewall_group_id"`
		AttachVPC         []string `json:"attach_vpc"`
		ActivationEmail   bool     `json:"activation_email"`
		DisablePublicIPv4 bool     `json:"disable_public_ipv4,omitempty"`
		EnableIPv6        bool     `json:"enable_ipv6,omitempty"`
	}{
		Region: p.Region, Plan: p.Plan, Label: m.Name, Hostname: m.Name, ISOID: p.ISOID,
		FirewallGroupID: p.FirewallGroupID, AttachVPC: []string{p.VPCID},
		Tags:              []string{c.clusterTag, "kfm-worker", "kfm-request-" + m.ID},
		DisablePublicIPv4: p.DisablePublicIPv4, EnableIPv6: p.DisablePublicIPv4,
	}
	if err := c.request(ctx, http.MethodPost, "/instances", request, &result); err != nil {
		return "", err
	}
	if !instanceIDPattern.MatchString(result.Instance.ID) {
		return "", fmt.Errorf("no valid instance ID in Vultr create response")
	}
	return result.Instance.ID, nil
}

func (c *WorkerClient) Lookup(ctx context.Context, p worker.Pool, m worker.Machine) (*worker.Instance, error) {
	var found instance
	if m.InstanceID != "" {
		if !instanceIDPattern.MatchString(m.InstanceID) {
			return nil, fmt.Errorf("invalid stored Vultr instance ID")
		}
		var result struct {
			Instance instance `json:"instance"`
		}
		err := c.request(ctx, http.MethodGet, "/instances/"+m.InstanceID, nil, &result)
		if errors.Is(err, errNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		found = result.Instance
		if found.ID != m.InstanceID {
			return nil, fmt.Errorf("unexpected instance ID in Vultr response")
		}
	} else {
		instances, err := list[instance](ctx, c, "/instances", url.Values{"label": {m.Name}}, "instances")
		if err != nil {
			return nil, err
		}
		for _, candidate := range instances {
			if candidate.Label != m.Name {
				continue
			}
			if found.ID != "" {
				return nil, fmt.Errorf("multiple Vultr instances match machine request")
			}
			found = candidate
		}
		if found.ID == "" {
			return nil, nil
		}
	}
	if !instanceIDPattern.MatchString(found.ID) || found.Label != m.Name || found.Hostname != m.Name ||
		found.Plan != p.Plan || found.Region != p.Region || found.FirewallGroupID != p.FirewallGroupID ||
		!slices.Contains(found.Tags, c.clusterTag) || !slices.Contains(found.Tags, "kfm-worker") ||
		!slices.Contains(found.Tags, "kfm-request-"+m.ID) {
		return nil, fmt.Errorf("instance returned by Vultr does not match its worker request and pool profile")
	}
	result := &worker.Instance{
		ID: found.ID, Active: found.Status == "active" && found.PowerStatus == "running" && found.ServerStatus == "ok",
	}
	if !result.Active {
		return result, nil
	}
	address, err := c.workerVPCAddress(ctx, p, found.ID)
	if err != nil {
		return nil, err
	}
	result.Address = address
	return result, nil
}

func (c *WorkerClient) workerVPCAddress(ctx context.Context, p worker.Pool, instanceID string) (netip.Addr, error) {
	type network struct {
		ID      string `json:"id"`
		Address string `json:"ip_address"`
	}
	networks, err := list[network](ctx, c, "/instances/"+instanceID+"/vpcs", nil, "vpcs")
	if err != nil {
		return netip.Addr{}, err
	}
	if p.DisablePublicIPv4 && len(networks) != 1 {
		return netip.Addr{}, fmt.Errorf("private Vultr worker must have exactly one VPC attachment")
	}
	var address netip.Addr
	for _, network := range networks {
		if network.ID != p.VPCID {
			continue
		}
		ip, err := netip.ParseAddr(network.Address)
		if err != nil || !p.PrivateCIDR.Contains(ip) || address.IsValid() {
			return netip.Addr{}, fmt.Errorf("invalid or ambiguous private address on worker VPC")
		}
		address = ip
	}
	return address, nil
}

func (c *WorkerClient) BootMediaAttached(ctx context.Context, p worker.Pool, m worker.Machine) (bool, error) {
	var result struct {
		ISO *struct {
			State string `json:"state"`
			ID    string `json:"iso_id"`
		} `json:"iso_status"`
	}
	if err := c.request(ctx, http.MethodGet, "/instances/"+m.InstanceID+"/iso", nil, &result); err != nil {
		return false, err
	}
	if result.ISO == nil {
		return false, fmt.Errorf("missing Vultr ISO status")
	}
	switch result.ISO.State {
	case "ready":
		if result.ISO.ID == "" {
			return false, nil
		}
		fallthrough
	case "attached", "isomounted":
		if result.ISO.ID != p.ISOID {
			return false, fmt.Errorf("attached Vultr ISO does not match the pool profile")
		}
		return true, nil
	case "none", "detached", "isounmounted":
		if result.ISO.ID == "" {
			return false, nil
		}
	}
	return false, fmt.Errorf("boot ISO is transitioning or its status is unknown")
}

func (c *WorkerClient) DetachBootMedia(ctx context.Context, m worker.Machine) error {
	return c.request(ctx, http.MethodPost, "/instances/"+m.InstanceID+"/iso/detach", nil, nil)
}

func (c *WorkerClient) VolumesAttached(ctx context.Context, m worker.Machine) (bool, error) {
	type block struct {
		InstanceID string `json:"attached_to_instance"`
	}
	blocks, err := list[block](ctx, c, "/blocks", nil, "blocks")
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(blocks, func(b block) bool { return b.InstanceID == m.InstanceID }), nil
}

func (c *WorkerClient) Delete(ctx context.Context, m worker.Machine) error {
	err := c.request(ctx, http.MethodDelete, "/instances/"+m.InstanceID, nil, nil)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}
