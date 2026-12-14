package eventsource

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	eventsourcesvc "github.com/aircwo-systems/tarn/internal/eventsource"
	"github.com/aircwo-systems/tarn/pkg/types"
)

// Handler serves event source mapping REST endpoints.
type Handler struct{ svc *eventsourcesvc.Service }

// NewHandler creates a new event source mapping handler.
func NewHandler(svc *eventsourcesvc.Service) *Handler { return &Handler{svc: svc} }

type eventSourceMappingResponse struct {
	*types.EventSourceMapping
	FunctionResponseTypes []string `json:"FunctionResponseTypes"`
	Tags                  any      `json:"-"`
	SourceType            any      `json:"-"`
	SourceName            any      `json:"-"`
	QueueName             any      `json:"-"`
	LastStreamSequence    any      `json:"-"`
	LastModified          float64  `json:"LastModified"`
}

func validScalingConfig(sc *types.ScalingConfig) bool {
	return sc == nil || sc.MaximumConcurrency == 0 || (sc.MaximumConcurrency >= 2 && sc.MaximumConcurrency <= 1000)
}

func toResponse(m *types.EventSourceMapping) *eventSourceMappingResponse {
	if m == nil {
		return nil
	}
	return &eventSourceMappingResponse{
		EventSourceMapping:    m,
		FunctionResponseTypes: m.FunctionResponseTypes,
		LastModified:          float64(m.LastModified.UnixNano()) / 1e9,
	}
}

// Create handles POST /2015-03-31/event-source-mappings
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FunctionResponseTypes          []string              `json:"FunctionResponseTypes"`
		Tags                           map[string]string     `json:"Tags"`
		EventSourceArn                 string                `json:"EventSourceArn"`
		FunctionName                   string                `json:"FunctionName"`
		BatchSize                      int                   `json:"BatchSize"`
		MaximumBatchingWindowInSeconds int                   `json:"MaximumBatchingWindowInSeconds"`
		Enabled                        *bool                 `json:"Enabled"`
		FilterCriteria                 *types.FilterCriteria `json:"FilterCriteria,omitempty"`
		ScalingConfig                  *types.ScalingConfig  `json:"ScalingConfig,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidParameterValueException", "invalid JSON body")
		return
	}
	switch {
	case req.EventSourceArn == "":
		writeError(w, http.StatusBadRequest, "InvalidParameterValueException", "EventSourceArn is required")
		return
	case req.FunctionName == "":
		writeError(w, http.StatusBadRequest, "InvalidParameterValueException", "FunctionName is required")
		return
	case !validScalingConfig(req.ScalingConfig):
		writeError(w, http.StatusBadRequest, "InvalidParameterValueException", "ScalingConfig.MaximumConcurrency must be between 2 and 1000")
		return
	}
	enabled := req.Enabled == nil || *req.Enabled
	mapping, err := h.svc.CreateMapping(req.EventSourceArn, req.FunctionName, req.FunctionName, req.BatchSize, req.MaximumBatchingWindowInSeconds, enabled, req.FilterCriteria, req.ScalingConfig, eventsourcesvc.MappingOptions{FunctionResponseTypes: req.FunctionResponseTypes, Tags: req.Tags})
	if err != nil {
		writeError(w, http.StatusBadRequest, "InvalidParameterValueException", err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusCreated, toResponse(mapping))
}

// List handles GET /2015-03-31/event-source-mappings
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	mappings := h.svc.ListMappings(q.Get("EventSourceArn"), q.Get("FunctionName"))
	out := make([]*eventSourceMappingResponse, 0, len(mappings))
	for _, m := range mappings {
		out = append(out, toResponse(m))
	}
	awsproto.WriteJSON(w, http.StatusOK, map[string]any{"EventSourceMappings": out})
}

// Get handles GET /2015-03-31/event-source-mappings/{uuid}
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	uuid, ok := requireUUID(w, r)
	if !ok {
		return
	}
	mapping, err := h.svc.GetMapping(uuid)
	if err != nil {
		writeError(w, http.StatusNotFound, "ResourceNotFoundException", err.Error())
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, toResponse(mapping))
}

// Update handles PUT /2015-03-31/event-source-mappings/{uuid}
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	uuid, ok := requireUUID(w, r)
	if !ok {
		return
	}
	var req struct {
		FunctionResponseTypes          []string              `json:"FunctionResponseTypes"`
		FunctionName                   *string               `json:"FunctionName,omitempty"`
		BatchSize                      *int                  `json:"BatchSize,omitempty"`
		MaximumBatchingWindowInSeconds *int                  `json:"MaximumBatchingWindowInSeconds,omitempty"`
		Enabled                        *bool                 `json:"Enabled,omitempty"`
		FilterCriteria                 *types.FilterCriteria `json:"FilterCriteria,omitempty"`
		ScalingConfig                  *types.ScalingConfig  `json:"ScalingConfig,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidParameterValueException", "invalid JSON body")
		return
	}
	if !validScalingConfig(req.ScalingConfig) {
		writeError(w, http.StatusBadRequest, "InvalidParameterValueException", "ScalingConfig.MaximumConcurrency must be between 2 and 1000")
		return
	}
	mapping, err := h.svc.UpdateMapping(uuid, req.BatchSize, req.MaximumBatchingWindowInSeconds, req.Enabled, req.FunctionName, req.FilterCriteria, req.ScalingConfig, eventsourcesvc.MappingOptions{FunctionResponseTypes: req.FunctionResponseTypes})
	if err != nil {
		if errors.Is(err, eventsourcesvc.ErrInvalidBatchingConfig) {
			writeError(w, http.StatusBadRequest, "InvalidParameterValueException", err.Error())
		} else {
			writeError(w, http.StatusNotFound, "ResourceNotFoundException", err.Error())
		}
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, toResponse(mapping))
}

// Delete handles DELETE /2015-03-31/event-source-mappings/{uuid}
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	uuid, ok := requireUUID(w, r)
	if !ok {
		return
	}
	if err := h.svc.DeleteMapping(uuid); err != nil {
		writeError(w, http.StatusNotFound, "ResourceNotFoundException", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// Tags handles the shared Lambda tagging endpoints for event source mapping ARNs.
func (h *Handler) Tags(w http.ResponseWriter, r *http.Request) {
	arn := r.PathValue("resource")
	if r.Method == http.MethodGet {
		m, err := h.svc.GetMapping(arn[strings.LastIndex(arn, ":")+1:])
		if err != nil || m.EventSourceMappingArn != arn {
			writeError(w, http.StatusNotFound, "ResourceNotFoundException", "Mapping not found")
			return
		}
		tags := m.Tags
		if tags == nil {
			tags = map[string]string{}
		}
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{"Tags": tags})
		return
	}
	var req struct{ Tags map[string]string }
	if r.Method == http.MethodPost {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "InvalidParameterValueException", "invalid JSON body")
			return
		}
	}
	if err := h.svc.UpdateTags(arn, req.Tags, r.URL.Query()["tagKeys"]); err != nil {
		writeError(w, http.StatusNotFound, "ResourceNotFoundException", err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func requireUUID(w http.ResponseWriter, r *http.Request) (string, bool) {
	if uuid := r.PathValue("uuid"); uuid != "" {
		return uuid, true
	}
	writeError(w, http.StatusBadRequest, "InvalidParameterValueException", "UUID is required")
	return "", false
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	awsproto.WriteJSON(w, status, map[string]string{"__type": code, "Type": code, "Message": message})
}
