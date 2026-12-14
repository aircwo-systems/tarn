package apigatewayv1

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	svc "github.com/aircwo-systems/tarn/internal/apigatewayv1"
)

func (h *Handler) PutRestAPI(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "BadRequestException", err.Error())
		return
	}
	api, err := h.svc.PutRestAPI(r.PathValue("restApiId"), r.URL.Query().Get("mode"), body)
	writeRes(w, http.StatusOK, api, err)
}

func (h *Handler) CreateAPIKey(w http.ResponseWriter, r *http.Request) {
	var in svc.CreateAPIKeyInput
	if readAccessRequest(w, r, &in) {
		v, err := h.svc.CreateAPIKey(in)
		writeAccessResult(w, http.StatusCreated, v, err)
	}
}

func (h *Handler) CreateUsagePlan(w http.ResponseWriter, r *http.Request) {
	var in svc.CreateUsagePlanInput
	if readAccessRequest(w, r, &in) {
		v, err := h.svc.CreateUsagePlan(in)
		writeAccessResult(w, http.StatusCreated, v, err)
	}
}

func (h *Handler) CreateUsagePlanKey(w http.ResponseWriter, r *http.Request) {
	var in svc.CreateUsagePlanKeyInput
	if readAccessRequest(w, r, &in) {
		v, err := h.svc.CreateUsagePlanKey(r.PathValue("id"), in)
		writeAccessResult(w, http.StatusCreated, v, err)
	}
}

func (h *Handler) UpdateAPIKey(w http.ResponseWriter, r *http.Request) {
	var in patchRequest
	if readAccessRequest(w, r, &in) {
		v, err := h.svc.UpdateAPIKey(r.PathValue("id"), in.PatchOperations)
		writeAccessResult(w, http.StatusOK, v, err)
	}
}

func (h *Handler) UpdateUsagePlan(w http.ResponseWriter, r *http.Request) {
	var in patchRequest
	if readAccessRequest(w, r, &in) {
		v, err := h.svc.UpdateUsagePlan(r.PathValue("id"), in.PatchOperations)
		writeAccessResult(w, http.StatusOK, v, err)
	}
}

func (h *Handler) GetAPIKey(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetAPIKey(r.PathValue("id"), includeAPIKeyValue(r))
	writeAccessResult(w, http.StatusOK, v, err)
}

func (h *Handler) GetUsagePlan(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetUsagePlan(r.PathValue("id"))
	writeAccessResult(w, http.StatusOK, v, err)
}

func (h *Handler) GetUsagePlanKey(w http.ResponseWriter, r *http.Request) {
	v, err := h.svc.GetUsagePlanKey(r.PathValue("id"), r.PathValue("keyId"))
	writeAccessResult(w, http.StatusOK, v, err)
}

func (h *Handler) ListAPIKeys(w http.ResponseWriter, r *http.Request) {
	if page, ok := readAccessPage(w, r); ok {
		v, err := h.svc.ListAPIKeys(svc.ListAPIKeysInput{PageOptions: page, IncludeValue: includeAPIKeyValue(r), NameQuery: r.URL.Query().Get("nameQuery")})
		writeAccessResult(w, http.StatusOK, v, err)
	}
}

func (h *Handler) ListUsagePlans(w http.ResponseWriter, r *http.Request) {
	if page, ok := readAccessPage(w, r); ok {
		v, err := h.svc.ListUsagePlans(page)
		writeAccessResult(w, http.StatusOK, v, err)
	}
}

func (h *Handler) ListUsagePlanKeys(w http.ResponseWriter, r *http.Request) {
	if page, ok := readAccessPage(w, r); ok {
		v, err := h.svc.ListUsagePlanKeys(r.PathValue("id"), page)
		writeAccessResult(w, http.StatusOK, v, err)
	}
}

func (h *Handler) DeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	writeAccessDelete(w, h.svc.DeleteAPIKey(r.PathValue("id")))
}

func (h *Handler) DeleteUsagePlan(w http.ResponseWriter, r *http.Request) {
	writeAccessDelete(w, h.svc.DeleteUsagePlan(r.PathValue("id")))
}

func (h *Handler) DeleteUsagePlanKey(w http.ResponseWriter, r *http.Request) {
	writeAccessDelete(w, h.svc.DeleteUsagePlanKey(r.PathValue("id"), r.PathValue("keyId")))
}

func (h *Handler) Tags(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tags map[string]string `json:"tags"`
	}
	if r.Method == http.MethodPut && !readAccessRequest(w, r, &in) {
		return
	}
	tags, err := h.svc.AccessTags(r.PathValue("resource"), r.Method, in.Tags, r.URL.Query()["tagKeys"])
	if err != nil {
		writeError(w, http.StatusNotFound, "NotFoundException", err.Error())
		return
	}
	if r.Method == http.MethodGet {
		awsproto.WriteJSON(w, http.StatusOK, map[string]any{"tags": tags})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) PatchRestAPI(w http.ResponseWriter, r *http.Request) {
	var req patchRequest
	if decode(w, r, &req) {
		api, err := h.svc.PatchRestAPI(r.PathValue("restApiId"), req.PatchOperations)
		writeRes(w, http.StatusOK, api, err)
	}
}

func (h *Handler) DeleteDeployment(w http.ResponseWriter, r *http.Request) {
	writeDel(w, http.StatusAccepted, h.svc.DeleteDeployment(r.PathValue("restApiId"), r.PathValue("deploymentId")))
}

func readAccessRequest(w http.ResponseWriter, r *http.Request, out any) bool {
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		writeError(w, http.StatusBadRequest, "BadRequestException", "Invalid JSON body")
		return false
	}
	return true
}

func includeAPIKeyValue(r *http.Request) bool {
	q := r.URL.Query()
	return q.Get("includeValue") == "true" || q.Get("includeValues") == "true"
}

func readAccessPage(w http.ResponseWriter, r *http.Request) (svc.PageOptions, bool) {
	q := r.URL.Query()
	page := svc.PageOptions{Position: q.Get("position")}
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil {
			writeError(w, http.StatusBadRequest, "BadRequestException", "Invalid limit")
			return svc.PageOptions{}, false
		}
		page.Limit = n
	}
	return page, true
}

func writeAccessResult(w http.ResponseWriter, status int, result any, err error) {
	if err != nil {
		writeAccessError(w, err)
		return
	}
	awsproto.WriteJSON(w, status, result)
}

func writeAccessDelete(w http.ResponseWriter, err error) {
	if err != nil {
		writeAccessError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func writeAccessError(w http.ResponseWriter, err error) {
	status, code := http.StatusBadRequest, "BadRequestException"
	switch {
	case errors.Is(err, svc.ErrAccessNotFound):
		status, code = http.StatusNotFound, "NotFoundException"
	case errors.Is(err, svc.ErrAPIKeyConflict):
		status, code = http.StatusConflict, "ConflictException"
	}
	writeError(w, status, code, err.Error())
}
