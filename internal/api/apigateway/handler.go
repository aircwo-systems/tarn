package apigateway

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	apisvc "github.com/aircwo-systems/tarn/internal/apigateway"
	"github.com/aircwo-systems/tarn/internal/cors"
	"github.com/aircwo-systems/tarn/pkg/types"
)

// Handler implements API Gateway v2 management and invoke endpoints.
type Handler struct{ svc *apisvc.Service }

// NewHandler creates a new API Gateway handler.
func NewHandler(svc *apisvc.Service) *Handler { return &Handler{svc: svc} }

// HasAPI reports whether this account holds the HTTP API with id.
func (h *Handler) HasAPI(id string) bool {
	_, err := h.svc.GetAPI(id)
	return err == nil
}

// CreateAPI handles POST /v2/apis.
func (h *Handler) CreateAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name                     string                `json:"name"`
		Description              string                `json:"description"`
		ProtocolType             string                `json:"protocolType"`
		RouteSelectionExpression string                `json:"routeSelectionExpression"`
		Tags                     map[string]string     `json:"tags"`
		CorsConfiguration        *types.APIGatewayCORS `json:"corsConfiguration"`
	}
	if !decode(w, r, &req) {
		return
	}
	api, err := h.svc.CreateAPI(req.Name, req.Description, req.ProtocolType, req.RouteSelectionExpression, req.Tags, req.CorsConfiguration)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BadRequestException", err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusCreated, api)
}

// ListAPIs handles GET /v2/apis.
func (h *Handler) ListAPIs(w http.ResponseWriter, r *http.Request) {
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"items": h.svc.ListAPIs()})
}

// GetAPI handles GET /v2/apis/{apiId}.
func (h *Handler) GetAPI(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetAPI(r.PathValue("apiId"))
	writeFound(w, v, err)
}

// UpdateAPI handles PATCH /v2/apis/{apiId}.
func (h *Handler) UpdateAPI(w http.ResponseWriter, r *http.Request) {
	var req apisvc.APIUpdateInput
	if decode(w, r, &req) {
		v, err := h.svc.UpdateAPI(r.PathValue("apiId"), req)
		writeRes(w, http.StatusOK, v, err)
	}
}

// DeleteAPI handles DELETE /v2/apis/{apiId}.
func (h *Handler) DeleteAPI(w http.ResponseWriter, r *http.Request) {
	writeDel(w, h.svc.DeleteAPI(r.PathValue("apiId")), true)
}

// DeleteCORSConfiguration handles DELETE /v2/apis/{apiId}/cors.
func (h *Handler) DeleteCORSConfiguration(w http.ResponseWriter, r *http.Request) {
	writeDel(w, h.svc.DeleteCORSConfiguration(r.PathValue("apiId")), true)
}

// CreateIntegration handles POST /v2/apis/{apiId}/integrations.
func (h *Handler) CreateIntegration(w http.ResponseWriter, r *http.Request) {
	var req apisvc.IntegrationCreateInput
	if decode(w, r, &req) {
		v, err := h.svc.CreateIntegration(r.PathValue("apiId"), req)
		writeRes(w, http.StatusCreated, v, err)
	}
}

// ListIntegrations handles GET /v2/apis/{apiId}/integrations.
func (h *Handler) ListIntegrations(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListIntegrations(r.PathValue("apiId"))
	writeFound(w, map[string]any{"items": items}, err)
}

// GetIntegration handles GET /v2/apis/{apiId}/integrations/{integrationId}.
func (h *Handler) GetIntegration(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetIntegration(r.PathValue("apiId"), r.PathValue("integrationId"))
	writeFound(w, v, err)
}

// UpdateIntegration handles PATCH /v2/apis/{apiId}/integrations/{integrationId}.
func (h *Handler) UpdateIntegration(w http.ResponseWriter, r *http.Request) {
	var req apisvc.IntegrationUpdateInput
	if decode(w, r, &req) {
		v, err := h.svc.UpdateIntegration(r.PathValue("apiId"), r.PathValue("integrationId"), req)
		writeRes(w, http.StatusOK, v, err)
	}
}

// DeleteIntegration handles DELETE /v2/apis/{apiId}/integrations/{integrationId}.
func (h *Handler) DeleteIntegration(w http.ResponseWriter, r *http.Request) {
	writeDel(w, h.svc.DeleteIntegration(r.PathValue("apiId"), r.PathValue("integrationId")), false)
}

// CreateRoute handles POST /v2/apis/{apiId}/routes.
func (h *Handler) CreateRoute(w http.ResponseWriter, r *http.Request) {
	var req apisvc.RouteCreateInput
	if decode(w, r, &req) {
		v, err := h.svc.CreateRoute(r.PathValue("apiId"), req)
		writeRes(w, http.StatusCreated, v, err)
	}
}

// ListRoutes handles GET /v2/apis/{apiId}/routes.
func (h *Handler) ListRoutes(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListRoutes(r.PathValue("apiId"))
	writeFound(w, map[string]any{"items": items}, err)
}

// GetRoute handles GET /v2/apis/{apiId}/routes/{routeId}.
func (h *Handler) GetRoute(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetRoute(r.PathValue("apiId"), r.PathValue("routeId"))
	writeFound(w, v, err)
}

// UpdateRoute handles PATCH /v2/apis/{apiId}/routes/{routeId}.
func (h *Handler) UpdateRoute(w http.ResponseWriter, r *http.Request) {
	var req apisvc.RouteUpdateInput
	if decode(w, r, &req) {
		v, err := h.svc.UpdateRoute(r.PathValue("apiId"), r.PathValue("routeId"), req)
		writeRes(w, http.StatusOK, v, err)
	}
}

// DeleteRoute handles DELETE /v2/apis/{apiId}/routes/{routeId}.
func (h *Handler) DeleteRoute(w http.ResponseWriter, r *http.Request) {
	writeDel(w, h.svc.DeleteRoute(r.PathValue("apiId"), r.PathValue("routeId")), true)
}

// CreateStage handles POST /v2/apis/{apiId}/stages.
func (h *Handler) CreateStage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StageName   string `json:"stageName"`
		Description string `json:"description"`
	}
	if !decode(w, r, &req) {
		return
	}
	stage, err := h.svc.CreateStage(r.PathValue("apiId"), req.StageName, req.Description)
	switch {
	case err == nil:
		awsproto.WriteJSON(w, http.StatusCreated, stage)
	case errors.Is(err, apisvc.ErrStageNotFound):
		writeError(w, http.StatusNotFound, "NotFoundException", err.Error())
	case errors.Is(err, apisvc.ErrStageConflict):
		writeError(w, http.StatusConflict, "ConflictException", err.Error())
	default:
		writeError(w, http.StatusBadRequest, "BadRequestException", err.Error())
	}
}

// DeleteStage handles DELETE /v2/apis/{apiId}/stages/{stageName}.
func (h *Handler) DeleteStage(w http.ResponseWriter, r *http.Request) {
	writeDel(w, h.svc.DeleteStage(r.PathValue("apiId"), r.PathValue("stageName")), true)
}

// ListStages handles GET /v2/apis/{apiId}/stages.
func (h *Handler) ListStages(w http.ResponseWriter, r *http.Request) {
	items, err := h.svc.ListStages(r.PathValue("apiId"))
	writeFound(w, map[string]any{"items": items}, err)
}

// GetStage handles GET /v2/apis/{apiId}/stages/{stageName}.
func (h *Handler) GetStage(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetStage(r.PathValue("apiId"), r.PathValue("stageName"))
	writeFound(w, v, err)
}

// UpdateStage handles PATCH /v2/apis/{apiId}/stages/{stageName}.
func (h *Handler) UpdateStage(w http.ResponseWriter, r *http.Request) {
	var req apisvc.StageUpdateInput
	if decode(w, r, &req) {
		v, err := h.svc.UpdateStage(r.PathValue("apiId"), r.PathValue("stageName"), req)
		writeRes(w, http.StatusOK, v, err)
	}
}

// Invoke handles /_apigateway/{apiId}/{stage}/{proxy...}.
func (h *Handler) Invoke(w http.ResponseWriter, r *http.Request) {
	apiID, stage := r.PathValue("apiId"), r.PathValue("stage")
	path := "/" + r.PathValue("proxy")

	policy := h.svc.CORSPolicy(apiID)
	if corsReq, ok := cors.FromHTTP(r.Method, r.Header); policy != nil && ok {
		if corsReq.Preflight {
			if _, err := h.svc.GetStage(apiID, stage); err != nil {
				writeError(w, http.StatusNotFound, "NotFoundException", err.Error())
				return
			}
			if policy.AllowsPreflight(corsReq) {
				maps.Copy(w.Header(), policy.ResponseHeaders(corsReq))
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if policy.AllowsOrigin(corsReq.Origin) {
			maps.Copy(w.Header(), policy.ResponseHeaders(corsReq))
		}
	}

	body, err := io.ReadAll(io.LimitReader(r.Body, apisvc.MaxPayloadBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "BadRequestException", "failed to read request body")
		return
	}
	if len(body) > apisvc.MaxPayloadBytes {
		awsproto.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"message": apisvc.RequestTooLargeMessage})
		return
	}

	out, err := h.svc.Invoke(r.Context(), &apisvc.InvokeInput{
		APIID: apiID, Stage: stage, Method: r.Method, Path: path,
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

	for key, values := range out.Headers {
		if policy != nil && cors.IsCORSHeader(key) {
			continue
		}
		w.Header()[key] = values
	}
	w.WriteHeader(out.StatusCode)
	if len(out.Body) > 0 {
		_, _ = w.Write(out.Body)
	}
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
		if strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, "NotFoundException", err.Error())
		} else {
			writeError(w, http.StatusBadRequest, "BadRequestException", err.Error())
		}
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

func writeDel(w http.ResponseWriter, err error, alwaysNotFound bool) {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if alwaysNotFound || strings.Contains(err.Error(), "not found") {
		writeError(w, http.StatusNotFound, "NotFoundException", err.Error())
		return
	}
	writeError(w, http.StatusBadRequest, "BadRequestException", err.Error())
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("X-Amzn-ErrorType", code)
	awsproto.WriteJSON(w, status, map[string]string{"__type": code, "Message": message})
}
