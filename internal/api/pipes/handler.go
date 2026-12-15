package pipes

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	pipessvc "github.com/aircwo-systems/tarn/internal/pipes"
	"github.com/aircwo-systems/tarn/pkg/types"
)

// Handler serves AWS EventBridge Pipes REST-JSON endpoints.
type Handler struct {
	svc *pipessvc.Service
}

func NewHandler(svc *pipessvc.Service) *Handler { return &Handler{svc: svc} }

type pipeMutationResponse struct {
	Arn              string  `json:"Arn"`
	CreationTime     float64 `json:"CreationTime"`
	CurrentState     string  `json:"CurrentState"`
	DesiredState     string  `json:"DesiredState"`
	LastModifiedTime float64 `json:"LastModifiedTime"`
	Name             string  `json:"Name"`
}

type pipeSummaryResponse struct {
	Arn              string  `json:"Arn"`
	CreationTime     float64 `json:"CreationTime"`
	CurrentState     string  `json:"CurrentState"`
	DesiredState     string  `json:"DesiredState"`
	Enrichment       string  `json:"Enrichment,omitempty"`
	LastModifiedTime float64 `json:"LastModifiedTime"`
	Name             string  `json:"Name"`
	Source           string  `json:"Source"`
	StateReason      string  `json:"StateReason,omitempty"`
	Target           string  `json:"Target"`
}

type pipeDescribeResponse struct {
	Arn                  string                          `json:"Arn"`
	CreationTime         float64                         `json:"CreationTime"`
	CurrentState         string                          `json:"CurrentState"`
	Description          string                          `json:"Description,omitempty"`
	DesiredState         string                          `json:"DesiredState"`
	Enrichment           string                          `json:"Enrichment,omitempty"`
	EnrichmentParameters *types.PipeEnrichmentParameters `json:"EnrichmentParameters,omitempty"`
	KmsKeyIdentifier     string                          `json:"KmsKeyIdentifier,omitempty"`
	LastModifiedTime     float64                         `json:"LastModifiedTime"`
	LogConfiguration     *types.PipeLogConfiguration     `json:"LogConfiguration,omitempty"`
	Name                 string                          `json:"Name"`
	RoleArn              string                          `json:"RoleArn,omitempty"`
	Source               string                          `json:"Source"`
	SourceParameters     *types.PipeSourceParameters     `json:"SourceParameters,omitempty"`
	StateReason          string                          `json:"StateReason,omitempty"`
	Tags                 map[string]string               `json:"Tags,omitempty"`
	Target               string                          `json:"Target"`
	TargetParameters     *types.PipeTargetParameters     `json:"TargetParameters,omitempty"`
}

func epochSec(t time.Time) float64 {
	return float64(t.UnixNano()) / 1e9
}

func toMutationResponse(p *types.Pipe) pipeMutationResponse {
	return pipeMutationResponse{
		Arn:              p.Arn,
		CreationTime:     epochSec(p.CreationTime),
		CurrentState:     p.CurrentState,
		DesiredState:     p.DesiredState,
		LastModifiedTime: epochSec(p.LastModifiedTime),
		Name:             p.Name,
	}
}

func toSummaryResponse(p *types.Pipe) pipeSummaryResponse {
	return pipeSummaryResponse{
		Arn:              p.Arn,
		CreationTime:     epochSec(p.CreationTime),
		CurrentState:     p.CurrentState,
		DesiredState:     p.DesiredState,
		Enrichment:       p.Enrichment,
		LastModifiedTime: epochSec(p.LastModifiedTime),
		Name:             p.Name,
		Source:           p.Source,
		StateReason:      p.StateReason,
		Target:           p.Target,
	}
}

func toDescribeResponse(p *types.Pipe) pipeDescribeResponse {
	return pipeDescribeResponse{
		Arn:                  p.Arn,
		CreationTime:         epochSec(p.CreationTime),
		CurrentState:         p.CurrentState,
		Description:          p.Description,
		DesiredState:         p.DesiredState,
		Enrichment:           p.Enrichment,
		EnrichmentParameters: p.EnrichmentParameters,
		KmsKeyIdentifier:     p.KmsKeyIdentifier,
		LastModifiedTime:     epochSec(p.LastModifiedTime),
		LogConfiguration:     p.LogConfiguration,
		Name:                 p.Name,
		RoleArn:              p.RoleArn,
		Source:               p.Source,
		SourceParameters:     p.SourceParameters,
		StateReason:          p.StateReason,
		Tags:                 p.Tags,
		Target:               p.Target,
		TargetParameters:     p.TargetParameters,
	}
}

// CreatePipe handles POST /v1/pipes/{Name}
func (h *Handler) CreatePipe(w http.ResponseWriter, r *http.Request) {
	var in pipessvc.CreatePipeInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "ValidationException", "invalid JSON body")
		return
	}
	in.Name = r.PathValue("Name")
	pipe, err := h.svc.CreatePipe(in)
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, toMutationResponse(pipe))
}

// DescribePipe handles GET /v1/pipes/{Name}
func (h *Handler) DescribePipe(w http.ResponseWriter, r *http.Request) {
	pipe, err := h.svc.DescribePipe(r.PathValue("Name"))
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, toDescribeResponse(pipe))
}

// UpdatePipe handles PUT /v1/pipes/{Name}
func (h *Handler) UpdatePipe(w http.ResponseWriter, r *http.Request) {
	var in pipessvc.UpdatePipeInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "ValidationException", "invalid JSON body")
		return
	}
	in.Name = r.PathValue("Name")
	pipe, err := h.svc.UpdatePipe(in)
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, toMutationResponse(pipe))
}

// DeletePipe handles DELETE /v1/pipes/{Name}
func (h *Handler) DeletePipe(w http.ResponseWriter, r *http.Request) {
	pipe, err := h.svc.DeletePipe(r.PathValue("Name"))
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, toMutationResponse(pipe))
}

// ListPipes handles GET /v1/pipes
func (h *Handler) ListPipes(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var limit int
	if raw := q.Get("Limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			writeError(w, http.StatusBadRequest, "ValidationException", "Limit must be a positive integer")
			return
		}
		limit = n
	}
	list, next, err := h.svc.ListPipes(pipessvc.ListPipesFilter{
		NamePrefix:   q.Get("NamePrefix"),
		DesiredState: q.Get("DesiredState"),
		CurrentState: q.Get("CurrentState"),
		SourcePrefix: q.Get("SourcePrefix"),
		TargetPrefix: q.Get("TargetPrefix"),
		Limit:        limit,
		NextToken:    q.Get("NextToken"),
	})
	if err != nil {
		writeSvcError(w, err)
		return
	}
	out := make([]pipeSummaryResponse, 0, len(list))
	for _, p := range list {
		out = append(out, toSummaryResponse(p))
	}
	resp := map[string]any{"Pipes": out}
	if next != "" {
		resp["NextToken"] = next
	}
	awsproto.WriteJSON(w, http.StatusOK, resp)
}

// StartPipe handles POST /v1/pipes/{Name}/start
func (h *Handler) StartPipe(w http.ResponseWriter, r *http.Request) {
	pipe, err := h.svc.StartPipe(r.PathValue("Name"))
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, toMutationResponse(pipe))
}

// StopPipe handles POST /v1/pipes/{Name}/stop
func (h *Handler) StopPipe(w http.ResponseWriter, r *http.Request) {
	pipe, err := h.svc.StopPipe(r.PathValue("Name"))
	if err != nil {
		writeSvcError(w, err)
		return
	}
	awsproto.WriteJSON(w, http.StatusOK, toMutationResponse(pipe))
}

// Tags handles GET / POST / DELETE /tags/{resourceArn} for Pipe ARNs.
func (h *Handler) Tags(w http.ResponseWriter, r *http.Request) {
	rawARN := r.PathValue("resource")
	if rawARN == "" && r.PathValue("prefix") != "" {
		rawARN = r.PathValue("prefix") + "/" + r.PathValue("rest")
	}
	arn, err := url.PathUnescape(rawARN)
	if err != nil {
		arn = rawARN
	}
	arn = strings.TrimSpace(arn)

	switch r.Method {
	case http.MethodGet:
		tags, err := h.svc.ListTagsForResource(arn)
		if err != nil {
			writeSvcError(w, err)
			return
		}
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{"tags": tags})
	case http.MethodPost:
		var req struct {
			Tags map[string]string `json:"tags"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "ValidationException", "invalid JSON body")
			return
		}
		if err := h.svc.TagResource(arn, req.Tags); err != nil {
			writeSvcError(w, err)
			return
		}
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{})
	case http.MethodDelete:
		if err := h.svc.UntagResource(arn, r.URL.Query()["tagKeys"]); err != nil {
			writeSvcError(w, err)
			return
		}
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func writeSvcError(w http.ResponseWriter, err error) {
	var se *pipessvc.ServiceError
	if errors.As(err, &se) {
		writeError(w, se.HTTPStatus, se.Code, se.Message)
		return
	}
	writeError(w, http.StatusInternalServerError, "InternalException", err.Error())
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("x-amzn-errortype", code)
	awsproto.WriteJSON(w, status, map[string]string{
		"__type":  code,
		"message": message,
		"Message": message,
	})
}
