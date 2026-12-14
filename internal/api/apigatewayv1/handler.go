package apigatewayv1

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	svc "github.com/aircwo-systems/tarn/internal/apigatewayv1"
	"github.com/aircwo-systems/tarn/pkg/types"
)

// Handler implements the AWS API Gateway REST API (v1) management and invoke endpoints.
type Handler struct{ svc *svc.Service }

// NewHandler creates a new v1 handler.
func NewHandler(s *svc.Service) *Handler { return &Handler{svc: s} }

// HasAPI reports whether this account holds the REST API with id.
func (h *Handler) HasAPI(id string) bool {
	_, err := h.svc.GetAPI(id)
	return err == nil
}

// CreateRestAPI handles POST /restapis.
func (h *Handler) CreateRestAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		EndpointConfiguration *types.RestEndpointConfiguration `json:"endpointConfiguration"`
		Name                  string                           `json:"name"`
		Description           string                           `json:"description"`
		Tags                  map[string]string                `json:"tags"`
		Policy                string                           `json:"policy"`
	}
	if !decode(w, r, &req) {
		return
	}
	api, err := h.svc.CreateAPI(req.Name, req.Description, req.Tags, req.EndpointConfiguration)
	if err == nil && req.Policy != "" {
		api, err = h.svc.SetPolicy(api.ID, req.Policy)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, "BadRequestException", err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusCreated, api)
}

// ListRestAPIs handles GET /restapis.
func (h *Handler) ListRestAPIs(w http.ResponseWriter, _ *http.Request) {
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"item": h.svc.ListAPIs()})
}

// GetRestAPI handles GET /restapis/{restApiId}.
func (h *Handler) GetRestAPI(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetAPI(r.PathValue("restApiId"))
	writeFound(w, v, err)
}

// DeleteRestAPI handles DELETE /restapis/{restApiId}.
func (h *Handler) DeleteRestAPI(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.DeleteAPI(r.PathValue("restApiId")); err != nil {
		writeError(w, http.StatusNotFound, "NotFoundException", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CreateResource handles POST /restapis/{restApiId}/resources/{parentId}.
func (h *Handler) CreateResource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PathPart string `json:"pathPart"`
	}
	if decode(w, r, &req) {
		v, err := h.svc.CreateResource(r.PathValue("restApiId"), r.PathValue("parentId"), req.PathPart)
		writeRes(w, http.StatusCreated, v, err)
	}
}

// ListResources handles GET /restapis/{restApiId}/resources.
func (h *Handler) ListResources(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.ListResources(r.PathValue("restApiId"))
	writeFound(w, map[string]any{"item": v}, err)
}

// GetResource handles GET /restapis/{restApiId}/resources/{resourceId}.
func (h *Handler) GetResource(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetResource(r.PathValue("restApiId"), r.PathValue("resourceId"))
	writeFound(w, v, err)
}

// DeleteResource handles DELETE /restapis/{restApiId}/resources/{resourceId}.
func (h *Handler) DeleteResource(w http.ResponseWriter, r *http.Request) {
	writeDel(w, http.StatusNoContent, h.svc.DeleteResource(r.PathValue("restApiId"), r.PathValue("resourceId")))
}

// PutMethod handles PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}.
func (h *Handler) PutMethod(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AuthorizationType string          `json:"authorizationType"`
		RequestParameters map[string]bool `json:"requestParameters"`
		APIKeyRequired    bool            `json:"apiKeyRequired"`
	}
	if decode(w, r, &req) {
		v, err := h.svc.PutMethod(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"),
			req.AuthorizationType, req.RequestParameters, svc.MethodSettings{APIKeyRequired: req.APIKeyRequired})
		writeRes(w, http.StatusCreated, v, err)
	}
}

// GetMethod handles GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}.
func (h *Handler) GetMethod(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetMethod(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"))
	writeFound(w, v, err)
}

// DeleteMethod handles DELETE /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}.
func (h *Handler) DeleteMethod(w http.ResponseWriter, r *http.Request) {
	writeDel(w, http.StatusNoContent, h.svc.DeleteMethod(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod")))
}

// PatchMethod handles PATCH /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}.
func (h *Handler) PatchMethod(w http.ResponseWriter, r *http.Request) {
	var req patchRequest
	if decode(w, r, &req) {
		v, err := h.svc.PatchMethod(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"), req.PatchOperations)
		writeRes(w, http.StatusOK, v, err)
	}
}

// PutIntegration handles PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration.
func (h *Handler) PutIntegration(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Type              string            `json:"type"`
		HTTPMethod        string            `json:"httpMethod"`
		URI               string            `json:"uri"`
		RequestParameters map[string]string `json:"requestParameters"`
		RequestTemplates  map[string]string `json:"requestTemplates"`
		ConnectionType    string            `json:"connectionType"`
		TimeoutInMillis   int               `json:"timeoutInMillis"`
	}
	if decode(w, r, &req) {
		v, err := h.svc.PutIntegration(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"),
			req.Type, req.HTTPMethod, req.URI, req.RequestParameters, req.RequestTemplates,
			svc.IntegrationSettings{ConnectionType: req.ConnectionType, TimeoutInMillis: req.TimeoutInMillis})
		writeRes(w, http.StatusCreated, v, err)
	}
}

// PatchIntegration handles PATCH /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration.
func (h *Handler) PatchIntegration(w http.ResponseWriter, r *http.Request) {
	var req patchRequest
	if decode(w, r, &req) {
		v, err := h.svc.PatchIntegration(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"), req.PatchOperations)
		writeRes(w, http.StatusOK, v, err)
	}
}

// GetIntegration handles GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration.
func (h *Handler) GetIntegration(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetIntegration(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"))
	writeFound(w, v, err)
}

// DeleteIntegration handles DELETE /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration.
func (h *Handler) DeleteIntegration(w http.ResponseWriter, r *http.Request) {
	writeDel(w, http.StatusNoContent, h.svc.DeleteIntegration(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod")))
}

// PutMethodResponse handles PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/responses/{statusCode}.
func (h *Handler) PutMethodResponse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ResponseModels     map[string]string `json:"responseModels"`
		ResponseParameters map[string]bool   `json:"responseParameters"`
	}
	if decode(w, r, &req) {
		v, err := h.svc.PutMethodResponse(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"), r.PathValue("statusCode"), req.ResponseModels, req.ResponseParameters)
		writeRes(w, http.StatusCreated, v, err)
	}
}

// GetMethodResponse handles GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/responses/{statusCode}.
func (h *Handler) GetMethodResponse(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetMethodResponse(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"), r.PathValue("statusCode"))
	writeFound(w, v, err)
}

// PutIntegrationResponse handles PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration/responses/{statusCode}.
func (h *Handler) PutIntegrationResponse(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SelectionPattern   string            `json:"selectionPattern"`
		ResponseTemplates  map[string]string `json:"responseTemplates"`
		ResponseParameters map[string]string `json:"responseParameters"`
	}
	if decode(w, r, &req) {
		v, err := h.svc.PutIntegrationResponse(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"), r.PathValue("statusCode"), req.SelectionPattern, req.ResponseTemplates, req.ResponseParameters)
		writeRes(w, http.StatusCreated, v, err)
	}
}

// GetIntegrationResponse handles GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration/responses/{statusCode}.
func (h *Handler) GetIntegrationResponse(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetIntegrationResponse(r.PathValue("restApiId"), r.PathValue("resourceId"), r.PathValue("httpMethod"), r.PathValue("statusCode"))
	writeFound(w, v, err)
}

// CreateDeployment handles POST /restapis/{restApiId}/deployments.
func (h *Handler) CreateDeployment(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StageName   string `json:"stageName"`
		Description string `json:"description"`
	}
	if decode(w, r, &req) {
		v, err := h.svc.CreateDeployment(r.PathValue("restApiId"), req.Description, req.StageName)
		writeRes(w, http.StatusCreated, v, err)
	}
}

// ListDeployments handles GET /restapis/{restApiId}/deployments.
func (h *Handler) ListDeployments(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.ListDeployments(r.PathValue("restApiId"))
	writeFound(w, map[string]any{"item": v}, err)
}

// GetDeployment handles GET /restapis/{restApiId}/deployments/{deploymentId}.
func (h *Handler) GetDeployment(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetDeployment(r.PathValue("restApiId"), r.PathValue("deploymentId"))
	writeFound(w, v, err)
}

// CreateStage handles POST /restapis/{restApiId}/stages.
func (h *Handler) CreateStage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tags         map[string]string `json:"tags"`
		StageName    string            `json:"stageName"`
		DeploymentId string            `json:"deploymentId"`
		Description  string            `json:"description"`
	}
	if decode(w, r, &req) {
		v, err := h.svc.CreateStage(r.PathValue("restApiId"), req.StageName, req.DeploymentId, req.Description, req.Tags)
		writeRes(w, http.StatusCreated, v, err)
	}
}

// ListStages handles GET /restapis/{restApiId}/stages.
func (h *Handler) ListStages(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.ListStages(r.PathValue("restApiId"))
	writeFound(w, map[string]any{"item": v}, err)
}

// GetStage handles GET /restapis/{restApiId}/stages/{stageName}.
func (h *Handler) GetStage(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetStage(r.PathValue("restApiId"), r.PathValue("stageName"))
	writeFound(w, v, err)
}

// DeleteStage handles DELETE /restapis/{restApiId}/stages/{stageName}.
func (h *Handler) DeleteStage(w http.ResponseWriter, r *http.Request) {
	writeDel(w, http.StatusNoContent, h.svc.DeleteStage(r.PathValue("restApiId"), r.PathValue("stageName")))
}

// Invoke handles /_aws/execute-api/{apiId}/{stage}/{proxy...}.
func (h *Handler) Invoke(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BadRequestException", "failed to read request body")
		return
	}
	out, err := h.svc.Invoke(r.Context(), &svc.InvokeInput{
		APIID: r.PathValue("apiId"), Stage: r.PathValue("stage"), Method: r.Method, Path: "/" + r.PathValue("proxy"),
		RawQuery: r.URL.RawQuery, Query: r.URL.Query(), Headers: r.Header, RemoteAddr: r.RemoteAddr, Body: body,
	})
	if err != nil {
		status, code := http.StatusInternalServerError, "InternalFailure"
		if strings.Contains(err.Error(), "not found") {
			status, code = http.StatusNotFound, "NotFoundException"
		}
		writeError(w, status, code, err.Error())
		return
	}
	maps.Copy(w.Header(), out.Headers)
	w.WriteHeader(out.StatusCode)
	if len(out.Body) > 0 {
		_, _ = w.Write(out.Body)
	}
}

type patchRequest struct {
	PatchOperations []svc.PatchOp `json:"patchOperations"`
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	if err := awsproto.DecodeJSON(r, dst); err != nil {
		writeError(w, http.StatusBadRequest, "BadRequestException", fmt.Errorf("invalid request body: %w", err).Error())
		return false
	}
	return true
}

func writeRes(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		s, code := errorStatus(err)
		writeError(w, s, code, err.Error())
		return
	}
	awsproto.WriteJSON(w, status, v)
}

func writeFound(w http.ResponseWriter, v any, err error) {
	if err != nil {
		writeError(w, http.StatusNotFound, "NotFoundException", err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, v)
}

func writeDel(w http.ResponseWriter, status int, err error) {
	if err != nil {
		s, code := errorStatus(err)
		writeError(w, s, code, err.Error())
		return
	}
	w.WriteHeader(status)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	awsproto.WriteJSON(w, status, map[string]string{"__type": code, "message": message})
}

func errorStatus(err error) (int, string) {
	if err == nil {
		return http.StatusOK, "OK"
	}
	if strings.Contains(err.Error(), "not found") {
		return http.StatusNotFound, "NotFoundException"
	}
	return http.StatusBadRequest, "BadRequestException"
}
