package workerautoscaler

import (
	"context"
	"errors"
	"maps"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ca "k8s.io/autoscaler/cluster-autoscaler/cloudprovider/externalgrpc/protos"
)

type cloudProvider struct {
	ca.UnimplementedCloudProviderServer
	controller *Controller
}

func (c *Controller) RegisterGRPC(server grpc.ServiceRegistrar) {
	ca.RegisterCloudProviderServer(server, &cloudProvider{controller: c})
}

func group(p Pool) *ca.NodeGroup {
	return &ca.NodeGroup{Id: p.ID, MinSize: int32(p.Min), MaxSize: int32(p.Max), Debug: p.Region + "/" + p.Plan}
}

func grpcError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errGroup):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, errLimit), errors.Is(err, errUnsafe):
		return status.Error(codes.FailedPrecondition, err.Error())
	default:
		return status.Error(codes.Unavailable, err.Error())
	}
}

func (s *cloudProvider) NodeGroups(context.Context, *ca.NodeGroupsRequest) (*ca.NodeGroupsResponse, error) {
	response := &ca.NodeGroupsResponse{}
	for _, p := range s.controller.config.Pools {
		response.NodeGroups = append(response.NodeGroups, group(p))
	}
	return response, nil
}

func (s *cloudProvider) NodeGroupForNode(ctx context.Context, request *ca.NodeGroupForNodeRequest) (*ca.NodeGroupForNodeResponse, error) {
	state, _, err := s.controller.state(ctx)
	if err != nil {
		return nil, grpcError(err)
	}
	target := request.GetNode()
	for _, m := range state.Machines {
		// CA uses a synthetic Node named after the provider ID while
		// an instance is booting and has yet to register.
		if m.InstanceID != "" && m.providerID() == target.GetProviderID() &&
			(m.Name == target.GetName() || m.providerID() == target.GetName()) {
			pool, err := s.controller.pool(m.Pool)
			if err != nil {
				return nil, grpcError(err)
			}
			return &ca.NodeGroupForNodeResponse{NodeGroup: group(pool)}, nil
		}
	}
	return &ca.NodeGroupForNodeResponse{NodeGroup: &ca.NodeGroup{}}, nil
}

func (s *cloudProvider) NodeGroupTargetSize(ctx context.Context, request *ca.NodeGroupTargetSizeRequest) (*ca.NodeGroupTargetSizeResponse, error) {
	if _, err := s.controller.pool(request.GetId()); err != nil {
		return nil, grpcError(err)
	}
	state, _, err := s.controller.state(ctx)
	if err != nil {
		return nil, grpcError(err)
	}
	return &ca.NodeGroupTargetSizeResponse{TargetSize: int32(state.target(request.GetId()))}, nil
}

func (s *cloudProvider) NodeGroupIncreaseSize(ctx context.Context, request *ca.NodeGroupIncreaseSizeRequest) (*ca.NodeGroupIncreaseSizeResponse, error) {
	err := s.controller.increase(ctx, request.GetId(), int(request.GetDelta()))
	return &ca.NodeGroupIncreaseSizeResponse{}, grpcError(err)
}

func (s *cloudProvider) NodeGroupDecreaseTargetSize(ctx context.Context, request *ca.NodeGroupDecreaseTargetSizeRequest) (*ca.NodeGroupDecreaseTargetSizeResponse, error) {
	err := s.controller.decrease(ctx, request.GetId(), -int(request.GetDelta()))
	return &ca.NodeGroupDecreaseTargetSizeResponse{}, grpcError(err)
}

func (s *cloudProvider) NodeGroupDeleteNodes(ctx context.Context, request *ca.NodeGroupDeleteNodesRequest) (*ca.NodeGroupDeleteNodesResponse, error) {
	if len(request.GetNodes()) != 1 {
		return nil, status.Error(codes.InvalidArgument, "KFM accepts one worker removal at a time")
	}
	node := request.GetNodes()[0]
	err := s.controller.remove(ctx, request.GetId(), nodeRef{Name: node.GetName(), ProviderID: node.GetProviderID()})
	return &ca.NodeGroupDeleteNodesResponse{}, grpcError(err)
}

func (s *cloudProvider) NodeGroupNodes(ctx context.Context, request *ca.NodeGroupNodesRequest) (*ca.NodeGroupNodesResponse, error) {
	if _, err := s.controller.pool(request.GetId()); err != nil {
		return nil, grpcError(err)
	}
	state, _, err := s.controller.state(ctx)
	if err != nil {
		return nil, grpcError(err)
	}
	response := &ca.NodeGroupNodesResponse{}
	for _, m := range state.Machines {
		if m.Pool != request.GetId() || m.InstanceID == "" {
			continue
		}
		instanceState := ca.InstanceStatus_instanceCreating
		switch m.Phase {
		case ready:
			instanceState = ca.InstanceStatus_instanceRunning
		case deleting, abandoning, removalQueued, abandonQueued:
			instanceState = ca.InstanceStatus_instanceDeleting
		}
		response.Instances = append(response.Instances, &ca.Instance{
			Id: m.providerID(), Status: &ca.InstanceStatus{InstanceState: instanceState},
		})
	}
	return response, nil
}

func (s *cloudProvider) NodeGroupTemplateNodeInfo(_ context.Context, request *ca.NodeGroupTemplateNodeInfoRequest) (*ca.NodeGroupTemplateNodeInfoResponse, error) {
	pool, err := s.controller.pool(request.GetId())
	if err != nil {
		return nil, grpcError(err)
	}
	name := "kfm-" + pool.ID + "-template"
	labels := map[string]string{PoolLabel: pool.ID, corev1.LabelHostname: name}
	maps.Copy(labels, pool.Labels)
	node := corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec:       corev1.NodeSpec{Taints: pool.Taints},
		Status: corev1.NodeStatus{
			Capacity: pool.Capacity, Allocatable: pool.Allocatable,
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
	data, err := node.Marshal()
	return &ca.NodeGroupTemplateNodeInfoResponse{NodeBytes: data}, grpcError(err)
}

func (s *cloudProvider) Refresh(ctx context.Context, _ *ca.RefreshRequest) (*ca.RefreshResponse, error) {
	_, _, err := s.controller.state(ctx)
	return &ca.RefreshResponse{}, grpcError(err)
}

func (*cloudProvider) Cleanup(context.Context, *ca.CleanupRequest) (*ca.CleanupResponse, error) {
	return &ca.CleanupResponse{}, nil
}

func (*cloudProvider) GPULabel(context.Context, *ca.GPULabelRequest) (*ca.GPULabelResponse, error) {
	return &ca.GPULabelResponse{}, nil
}

func (*cloudProvider) GetAvailableGPUTypes(context.Context, *ca.GetAvailableGPUTypesRequest) (*ca.GetAvailableGPUTypesResponse, error) {
	return &ca.GetAvailableGPUTypesResponse{}, nil
}
