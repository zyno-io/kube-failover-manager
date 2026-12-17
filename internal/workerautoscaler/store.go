package workerautoscaler

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	coreclient "k8s.io/client-go/kubernetes/typed/core/v1"
)

type phase string

const (
	queued        phase = "Queued"
	creating      phase = "Creating"
	booting       phase = "Booting"
	admitting     phase = "Admitting"
	ready         phase = "Ready"
	deleting      phase = "Deleting"
	abandoning    phase = "AbandoningUnregistered"
	removalQueued phase = "RemovalQueued"
	abandonQueued phase = "AbandonQueued"
)

type Machine struct {
	ID            string    `json:"id"`
	Provider      string    `json:"provider"`
	Pool          string    `json:"pool"`
	Revision      string    `json:"revision"`
	Name          string    `json:"name"`
	InstanceID    string    `json:"instanceID,omitempty"`
	ConfigApplied bool      `json:"configApplied,omitempty"`
	Bootstrap     Bootstrap `json:"bootstrap,omitzero"`
	BootID        string    `json:"preDetachBootID,omitempty"`
	NodeUID       types.UID `json:"nodeUID,omitempty"`
	Phase         phase     `json:"phase"`
	Since         time.Time `json:"since"`
	Reason        string    `json:"reason,omitempty"`
}

// Bootstrap is a bounded record for the current machine request. Key material
// is kept outside the inventory.
type Bootstrap struct {
	Address      string    `json:"address"`
	Expires      time.Time `json:"expires"`
	UserDataHash string    `json:"userDataHash"`
	RetryAfter   time.Time `json:"retryAfter,omitzero"`
	Fingerprint  string    `json:"fingerprint,omitempty"`
	Revoked      bool      `json:"revoked,omitempty"`
}

func (m Machine) bootstrapPending() bool {
	return m.Bootstrap.UserDataHash != "" && !m.Bootstrap.Revoked
}

func (m Machine) providerID() string { return m.Provider + "://" + m.InstanceID }

func (m Machine) removalStarted() bool { return m.Phase == deleting || m.Phase == abandoning }

func (m Machine) removing() bool {
	return m.removalStarted() || m.Phase == removalQueued || m.Phase == abandonQueued
}

type State struct {
	ClusterID string    `json:"clusterID"`
	Machines  []Machine `json:"machines"`
}

func (s *State) target(pool string) int {
	count := 0
	for _, machine := range s.Machines {
		if machine.Pool == pool && !machine.removing() {
			count++
		}
	}
	return count
}

type Store interface {
	Read(context.Context) (State, string, error)
	Save(context.Context, State, string) error
}

// ConfigMapStore requires a provisioned inventory. A missing ledger must never
// be interpreted as empty after a controller has created workers.
type ConfigMapStore struct {
	Client coreclient.ConfigMapInterface
	Name   string
}

func (s ConfigMapStore) Read(ctx context.Context) (State, string, error) {
	var state State
	cm, err := s.Client.Get(ctx, s.Name, metav1.GetOptions{})
	if err != nil {
		return state, "", err
	}
	if err := json.Unmarshal([]byte(cm.Data["inventory.json"]), &state); err != nil {
		return state, "", fmt.Errorf("decode worker inventory: %w", err)
	}
	return state, cm.ResourceVersion, nil
}

func (s ConfigMapStore) Save(ctx context.Context, state State, version string) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	cm, err := s.Client.Get(ctx, s.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if cm.ResourceVersion != version {
		return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, s.Name, fmt.Errorf("worker inventory changed"))
	}
	cm.Data["inventory.json"] = string(data)
	_, err = s.Client.Update(ctx, cm, metav1.UpdateOptions{})
	return err
}
