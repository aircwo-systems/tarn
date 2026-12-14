// Package ecs implements the AWS JSON 1.1 protocol surface for ECS on top of
// the control-plane service in internal/ecs and types.TaskRunner.
package ecs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	ecssvc "github.com/aircwo-systems/tarn/internal/ecs"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const servicePrefix = "AmazonEC2ContainerServiceV20141113."

// Handler dispatches ECS JSON protocol requests.
type Handler struct {
	svc    *ecssvc.Service
	runner types.TaskRunner
}

func NewHandler(svc *ecssvc.Service) *Handler { return &Handler{svc: svc} }

// SetTaskRunner wires the task runner used for RunTask/StopTask.
func (h *Handler) SetTaskRunner(runner types.TaskRunner) { h.runner = runner }

// Service exposes the underlying control-plane service.
func (h *Handler) Service() *ecssvc.Service { return h.svc }

// IsECSRequest reports whether r targets the ECS JSON protocol.
func IsECSRequest(r *http.Request) bool {
	_, ok := awsproto.TargetAction(r, servicePrefix)
	return ok
}

type ecsOpFunc func(*Handler, context.Context, []byte) (any, error)

func op[I, O any](fn func(*Handler, context.Context, *I) (O, error)) ecsOpFunc {
	return func(h *Handler, ctx context.Context, body []byte) (any, error) {
		var in I
		if len(body) > 0 {
			if err := json.Unmarshal(body, &in); err != nil {
				return nil, &ecssvc.ServiceError{Code: "ValidationException", Message: err.Error(), HTTPStatus: http.StatusBadRequest}
			}
		}
		return fn(h, ctx, &in)
	}
}

func svcOp[I, O any](fn func(*ecssvc.Service, *I) (O, error)) ecsOpFunc {
	return op(func(h *Handler, _ context.Context, in *I) (O, error) { return fn(h.svc, in) })
}

var noRunnerErr = &ecssvc.ServiceError{
	Code: "ServerException", Message: "ECS task runner is not configured", HTTPStatus: http.StatusInternalServerError,
}

type deleteClusterOutput struct {
	Cluster *types.Cluster `json:"Cluster"`
}

var ecsOps = map[string]ecsOpFunc{
	"CreateCluster":          svcOp((*ecssvc.Service).CreateCluster),
	"ListClusters":           svcOp((*ecssvc.Service).ListClusters),
	"DescribeClusters":       svcOp((*ecssvc.Service).DescribeClusters),
	"RegisterTaskDefinition": svcOp((*ecssvc.Service).RegisterTaskDefinition),
	"ListTaskDefinitions":    svcOp((*ecssvc.Service).ListTaskDefinitions),
	"ListTasks":              svcOp((*ecssvc.Service).ListTasks),
	"DescribeTasks":          svcOp((*ecssvc.Service).DescribeTasks),
	"CreateService":          svcOp((*ecssvc.Service).CreateService),
	"UpdateService":          svcOp((*ecssvc.Service).UpdateService),
	"DeleteService":          svcOp((*ecssvc.Service).DeleteService),
	"ListServices":           svcOp((*ecssvc.Service).ListServices),
	"DescribeServices":       svcOp((*ecssvc.Service).DescribeServices),
	"TagResource":            svcOp((*ecssvc.Service).TagResource),
	"UntagResource":          svcOp((*ecssvc.Service).UntagResource),
	"ListTagsForResource":    svcOp((*ecssvc.Service).ListTagsForResource),
	"DeleteCluster": op(func(h *Handler, _ context.Context, in *struct{ Cluster string }) (deleteClusterOutput, error) {
		c, err := h.svc.DeleteCluster(in.Cluster)
		return deleteClusterOutput{Cluster: c}, err
	}),
	"DescribeTaskDefinition": op(func(h *Handler, _ context.Context, in *types.DescribeTaskDefinitionInput) (*types.DescribeTaskDefinitionOutput, error) {
		return h.svc.DescribeTaskDefinition(in.TaskDefinition, in.Include)
	}),
	"DeregisterTaskDefinition": op(func(h *Handler, _ context.Context, in *struct{ TaskDefinition string }) (*types.DescribeTaskDefinitionOutput, error) {
		return h.svc.DeregisterTaskDefinition(in.TaskDefinition)
	}),
	"RunTask": op(func(h *Handler, ctx context.Context, in *types.RunTaskInput) (*types.RunTaskOutput, error) {
		if h.runner == nil {
			return nil, noRunnerErr
		}
		return h.runner.RunTask(ctx, in)
	}),
	"StopTask": op(func(h *Handler, ctx context.Context, in *types.StopTaskInput) (types.StopTaskOutput, error) {
		if h.runner == nil {
			return types.StopTaskOutput{}, noRunnerErr
		}
		if err := h.runner.StopTask(ctx, in.Cluster, in.Task, in.Reason); err != nil {
			return types.StopTaskOutput{}, err
		}
		task, err := h.svc.GetTask(in.Task)
		return types.StopTaskOutput{Task: task}, err
	}),
}

// Dispatch routes one ECS JSON protocol request.
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	action, ok := awsproto.TargetAction(r, servicePrefix)
	if !ok {
		writeError(w, http.StatusBadRequest, "ValidationException", "Invalid X-Amz-Target for ECS")
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "ValidationException", "Failed to read request body")
		return
	}
	fn, ok := ecsOps[action]
	if !ok {
		log.Printf("[ecs] unhandled action: %s", action)
		writeError(w, http.StatusBadRequest, "InvalidAction", fmt.Sprintf("Unsupported ECS action: %s", action))
		return
	}
	out, err := fn(h, r.Context(), body)
	if err != nil {
		if se, ok := err.(*ecssvc.ServiceError); ok {
			writeError(w, se.StatusCode(), se.Code, se.Message)
			return
		}
		writeError(w, http.StatusInternalServerError, "InternalException", err.Error())
		return
	}
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusOK, ecsWireBody(out))
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, status, map[string]string{
		"__type":  code,
		"message": message,
	})
}
