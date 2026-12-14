package lambda

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	lambdasvc "github.com/aircwo-systems/tarn/internal/lambda"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
)

type s3Getter interface {
	GetObject(bucket, key string) (*types.Object, io.ReadCloser, error)
}

// Handler implements HTTP handlers for the Lambda API.
type Handler struct {
	svc        *lambdasvc.Service
	s3         s3Getter
	traceStore *tracesvc.Store
	collector  *tracesvc.Collector
}

// NewHandler creates a new Lambda API handler.
func NewHandler(svc *lambdasvc.Service, s3 s3Getter) *Handler { return &Handler{svc: svc, s3: s3} }

// SetTraceStore attaches a trace store so direct invocations are recorded.
func (h *Handler) SetTraceStore(ts *tracesvc.Store) { h.traceStore = ts }

// SetCollector attaches a trace collector so sub-spans during invocation are captured.
func (h *Handler) SetCollector(c *tracesvc.Collector) { h.collector = c }

// CreateFunction handles POST /2015-03-31/functions
func (h *Handler) CreateFunction(w http.ResponseWriter, r *http.Request) {
	var req createFunctionRequest
	if !decodeReq(w, r, &req, true) {
		return
	}
	if req.FunctionName == "" {
		writeInvalidParam(w, "FunctionName is required")
		return
	}
	image := req.PackageType == "Image" || (req.Code != nil && req.Code.ImageUri != "")
	if !image {
		if req.Runtime == "" || !types.ValidRuntime(req.Runtime) {
			writeInvalidParam(w, "A supported Runtime is required")
			return
		}
		if req.Handler == "" {
			writeInvalidParam(w, "Handler is required")
			return
		}
	}

	fn := &types.FunctionConfig{
		FunctionName: req.FunctionName, Runtime: types.Runtime(req.Runtime), Handler: req.Handler,
		Role: req.Role, Description: req.Description, Timeout: req.Timeout, MemorySize: req.MemorySize,
		Layers: req.Layers, Tags: req.Tags, DeadLetterConfig: req.DeadLetterConfig, KMSKeyArn: req.KMSKeyArn,
		PackageType: req.PackageType, ImageConfig: req.ImageConfig, Architectures: req.Architectures,
	}
	if req.Environment != nil {
		fn.Environment = req.Environment.Variables
	}
	var code []byte
	if req.Code != nil {
		fn.ImageURI = req.Code.ImageUri
		var ok bool
		if code, ok = h.resolveCode(w, *req.Code, "Code.ZipFile"); !ok {
			return
		}
	}

	result, err := h.svc.CreateFunction(r.Context(), fn, code)
	if err == nil && req.Publish {
		result, err = h.svc.PublishVersion(r.Context(), result.FunctionName, req.Description)
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toFunctionConfigResponse(result))
}

// GetFunction handles GET /2015-03-31/functions/{name}
func (h *Handler) GetFunction(w http.ResponseWriter, r *http.Request) {
	fn, ok := h.lookupFunction(w, r)
	if !ok {
		return
	}
	code := map[string]any{"RepositoryType": "S3"}
	if fn.PackageType == "Image" {
		code = map[string]any{"RepositoryType": "ECR", "ImageUri": fn.ImageURI, "ResolvedImageUri": fn.ResolvedImageURI}
	}
	writeJSON(w, http.StatusOK, map[string]any{"Configuration": toFunctionConfigResponse(fn), "Code": code, "Tags": fn.Tags})
}

// GetFunctionConfiguration handles GET /2015-03-31/functions/{name}/configuration.
func (h *Handler) GetFunctionConfiguration(w http.ResponseWriter, r *http.Request) {
	if fn, ok := h.lookupFunction(w, r); ok {
		writeJSON(w, http.StatusOK, toFunctionConfigResponse(fn))
	}
}

// ListVersionsByFunction handles GET /2015-03-31/functions/{name}/versions.
func (h *Handler) ListVersionsByFunction(w http.ResponseWriter, r *http.Request) {
	versions, err := h.svc.ListVersions(r.PathValue("name"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"Versions": toFunctionList(versions)})
}

// PublishVersion handles POST /2015-03-31/functions/{name}/versions
func (h *Handler) PublishVersion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Description string `json:"Description,omitempty"`
	}
	if err := awsproto.DecodeJSON(r, &req); err != nil {
		writeInvalidParam(w, "Invalid request body")
		return
	}
	result, err := h.svc.PublishVersion(r.Context(), r.PathValue("name"), req.Description)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toFunctionConfigResponse(result))
}

// ListFunctions handles GET /2015-03-31/functions
func (h *Handler) ListFunctions(w http.ResponseWriter, _ *http.Request) {
	functions, err := h.svc.ListFunctions()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ServiceException", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"Functions": toFunctionList(functions)})
}

// DeleteFunction handles DELETE /2015-03-31/functions/{name}
func (h *Handler) DeleteFunction(w http.ResponseWriter, r *http.Request) {
	name, ok := funcRef(w, r)
	if !ok {
		return
	}
	writeNoContentOrErr(w, h.svc.DeleteFunction(r.Context(), name))
}

// UpdateFunctionCode handles PUT /2015-03-31/functions/{name}/code
func (h *Handler) UpdateFunctionCode(w http.ResponseWriter, r *http.Request) {
	name, ok := funcRef(w, r)
	if !ok {
		return
	}
	var req updateCodeRequest
	if !decodeReq(w, r, &req, false) {
		return
	}
	code, ok := h.resolveCode(w, req.codeInput, "ZipFile")
	if !ok {
		return
	}
	var (
		result *types.FunctionConfig
		err    error
	)
	if req.ImageUri != "" {
		result, err = h.svc.UpdateFunctionImage(r.Context(), name, req.ImageUri, req.Architectures)
	} else {
		result, err = h.svc.UpdateFunctionCode(r.Context(), name, code, req.Architectures)
	}
	if err == nil && req.Publish {
		result, err = h.svc.PublishVersion(r.Context(), name, "")
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toFunctionConfigResponse(result))
}

// UpdateFunctionConfiguration handles PUT /2015-03-31/functions/{name}/configuration
func (h *Handler) UpdateFunctionConfiguration(w http.ResponseWriter, r *http.Request) {
	name, ok := funcRef(w, r)
	if !ok {
		return
	}
	var update types.FunctionConfigUpdate
	if !decodeReq(w, r, &update, true) {
		return
	}
	if update.Runtime != "" && !types.ValidRuntime(update.Runtime) {
		writeInvalidParam(w, fmt.Sprintf("Unsupported runtime: %s", update.Runtime))
		return
	}
	result, err := h.svc.UpdateFunctionConfiguration(r.Context(), name, &update)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toFunctionConfigResponse(result))
}

// Invoke handles POST /2015-03-31/functions/{name}/invocations
func (h *Handler) Invoke(w http.ResponseWriter, r *http.Request) {
	name, ok := funcRef(w, r)
	if !ok {
		return
	}
	payload, err := io.ReadAll(r.Body)
	if err != nil {
		writeInvalidParam(w, "Failed to read request body")
		return
	}
	input := &types.InvokeInput{
		FunctionName:   name,
		Payload:        payload,
		InvocationType: r.Header.Get("X-Amz-Invocation-Type"),
		LogType:        r.Header.Get("X-Amz-Log-Type"),
		ClientContext:  r.Header.Get("X-Amz-Client-Context"),
	}
	if input.InvocationType == "" {
		input.InvocationType = "RequestResponse"
	}
	if input.InvocationType != "RequestResponse" && input.InvocationType != "Event" && input.InvocationType != "DryRun" {
		writeInvalidParam(w, "Invalid invocation type")
		return
	}
	if input.LogType != "" && input.LogType != "None" && input.LogType != "Tail" {
		writeInvalidParam(w, "Invalid log type")
		return
	}

	correlationID := tracesvc.CorrelationIDFromHeaders(r.Header)
	if correlationID == "" {
		correlationID = tracesvc.CorrelationIDFromPayload(payload)
	}
	if correlationID == "" {
		correlationID = tracesvc.NewCorrelationID()
	}

	if input.InvocationType == "Event" {
		input.InvocationType = "RequestResponse"
		if err := h.svc.Enqueue(name, func(ctx context.Context) { h.invokeAndTrace(ctx, name, input, correlationID) }); err != nil {
			writeServiceError(w, err)
			return
		}
		setRequestID(w)
		w.WriteHeader(http.StatusAccepted)
		return
	}

	output, err := h.invokeAndTrace(r.Context(), name, input, correlationID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	for k, v := range map[string]string{
		"X-Amzn-RequestId":       output.RequestID,
		"X-Amz-Function-Error":   output.FunctionError,
		"X-Amz-Log-Result":       output.LogResult,
		"X-Amz-Executed-Version": output.ExecutedVersion,
	} {
		if v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Content-Type", awsproto.ContentJSON)
	setRequestID(w)
	w.WriteHeader(output.StatusCode)
	_, _ = w.Write(output.Payload)
}

func (h *Handler) invokeAndTrace(ctx context.Context, name string, input *types.InvokeInput, correlationID string) (*types.InvokeOutput, error) {
	inv := h.collector.Begin()
	start := time.Now()
	output, err := h.svc.Invoke(ctx, input)
	durationMs := time.Since(start).Milliseconds()

	status, spanStatus := 200, "ok"
	if err != nil {
		status, spanStatus = 500, "error"
	} else if output != nil && output.FunctionError != "" {
		spanStatus = "error"
	}
	inv.Finish(func(subSpans []tracesvc.Span) {
		if h.traceStore == nil {
			return
		}
		h.traceStore.Add(&tracesvc.Trace{
			ID: uuid.NewString()[:8], CorrelationID: correlationID, StartedAt: start, DurationMs: durationMs, Status: status,
			Spans: append([]tracesvc.Span{{Kind: "lambda", Name: name, DurationMs: durationMs, Status: spanStatus}}, subSpans...),
		})
	})
	return output, err
}

// PutFunctionConcurrency handles PUT /2017-10-31/functions/{name}/concurrency.
func (h *Handler) PutFunctionConcurrency(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ReservedConcurrentExecutions *int `json:"ReservedConcurrentExecutions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ReservedConcurrentExecutions == nil {
		writeInvalidParam(w, "ReservedConcurrentExecutions is required")
		return
	}
	if err := h.svc.PutFunctionConcurrency(r.PathValue("name"), *req.ReservedConcurrentExecutions); err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"ReservedConcurrentExecutions": *req.ReservedConcurrentExecutions})
}

// GetFunctionConcurrency handles GET /2017-10-31/functions/{name}/concurrency.
func (h *Handler) GetFunctionConcurrency(w http.ResponseWriter, r *http.Request) {
	value, err := h.svc.GetFunctionConcurrency(r.PathValue("name"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	resp := map[string]int{}
	if value != nil {
		resp["ReservedConcurrentExecutions"] = *value
	}
	writeJSON(w, http.StatusOK, resp)
}

// DeleteFunctionConcurrency handles DELETE /2017-10-31/functions/{name}/concurrency.
func (h *Handler) DeleteFunctionConcurrency(w http.ResponseWriter, r *http.Request) {
	writeNoContentOrErr(w, h.svc.DeleteFunctionConcurrency(r.PathValue("name")))
}

// GetFunctionCodeSigningConfig handles GET /2020-06-30/functions/{name}/code-signing-config.
func (h *Handler) GetFunctionCodeSigningConfig(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	fn, err := h.svc.GetFunction(name)
	if err != nil {
		writeError(w, http.StatusNotFound, "ResourceNotFoundException", "Function not found: "+name)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"CodeSigningConfigArn": "", "FunctionName": fn.FunctionName})
}

// DeleteFunctionCodeSigningConfig handles DELETE /2020-06-30/functions/{name}/code-signing-config.
func (h *Handler) DeleteFunctionCodeSigningConfig(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, err := h.svc.GetFunction(name); err != nil {
		writeError(w, http.StatusNotFound, "ResourceNotFoundException", "Function not found: "+name)
		return
	}
	writeNoContentOrErr(w, nil)
}

// CreateAlias handles POST /2015-03-31/functions/{name}/aliases
func (h *Handler) CreateAlias(w http.ResponseWriter, r *http.Request) {
	var req lambdasvc.Alias
	if !decodeReq(w, r, &req, false) {
		return
	}
	res, err := h.svc.CreateAlias(r.PathValue("name"), req)
	writeResult(w, http.StatusCreated, res, err)
}

// GetAlias handles GET /2015-03-31/functions/{name}/aliases/{aliasName}
func (h *Handler) GetAlias(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.GetAlias(r.PathValue("name"), r.PathValue("aliasName"))
	writeResult(w, http.StatusOK, res, err)
}

// ListAliases handles GET /2015-03-31/functions/{name}/aliases
func (h *Handler) ListAliases(w http.ResponseWriter, r *http.Request) {
	res, err := h.svc.ListAliases(r.PathValue("name"))
	writeResult(w, http.StatusOK, map[string]any{"Aliases": res}, err)
}

// UpdateAlias handles PUT /2015-03-31/functions/{name}/aliases/{aliasName}
func (h *Handler) UpdateAlias(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FunctionVersion *string `json:"FunctionVersion,omitempty"`
		Description     *string `json:"Description,omitempty"`
	}
	if !decodeReq(w, r, &req, false) {
		return
	}
	res, err := h.svc.UpdateAlias(r.PathValue("name"), r.PathValue("aliasName"), req.FunctionVersion, req.Description)
	writeResult(w, http.StatusOK, res, err)
}

// DeleteAlias handles DELETE /2015-03-31/functions/{name}/aliases/{aliasName}
func (h *Handler) DeleteAlias(w http.ResponseWriter, r *http.Request) {
	writeNoContentOrErr(w, h.svc.DeleteAlias(r.PathValue("name"), r.PathValue("aliasName")))
}

// AddPermission handles POST /2015-03-31/functions/{name}/policy
func (h *Handler) AddPermission(w http.ResponseWriter, r *http.Request) {
	var req struct {
		StatementID   string `json:"StatementId"`
		Action        string `json:"Action"`
		Principal     string `json:"Principal"`
		SourceARN     string `json:"SourceArn"`
		SourceAccount string `json:"SourceAccount"`
	}
	if !decodeReq(w, r, &req, false) {
		return
	}
	perm := lambdasvc.Permission{StatementID: req.StatementID, Action: req.Action, Principal: req.Principal, SourceARN: req.SourceARN, SourceAccount: req.SourceAccount}
	name := r.PathValue("name")
	fn, err := h.svc.GetFunction(name)
	if err == nil {
		err = h.svc.AddPermission(name, perm)
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	raw, _ := json.Marshal(permissionResponse(perm, fn.FunctionArn))
	writeJSON(w, http.StatusOK, map[string]string{"Statement": string(raw)})
}

// GetPolicy handles GET /2015-03-31/functions/{name}/policy
func (h *Handler) GetPolicy(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	fn, err := h.svc.GetFunction(name)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	permissions, err := h.svc.GetPolicy(name)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if len(permissions) == 0 {
		writeError(w, http.StatusNotFound, "ResourceNotFoundException", "The resource policy for the function does not exist.")
		return
	}
	statements := make([]map[string]any, 0, len(permissions))
	for _, p := range permissions {
		statements = append(statements, permissionResponse(p, fn.FunctionArn))
	}
	raw, _ := json.Marshal(map[string]any{"Version": "2012-10-17", "Id": "default", "Statement": statements})
	writeJSON(w, http.StatusOK, map[string]string{"Policy": string(raw), "RevisionId": "1"})
}

// RemovePermission handles DELETE /2015-03-31/functions/{name}/policy/{statementId}
func (h *Handler) RemovePermission(w http.ResponseWriter, r *http.Request) {
	writeNoContentOrErr(w, h.svc.RemovePermission(r.PathValue("name"), r.PathValue("statementId")))
}

// NotFound returns an AWS ResourceNotFoundException for unsupported sub-resources.
func (h *Handler) NotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, http.StatusNotFound, "ResourceNotFoundException", "Function not found: "+r.PathValue("name"))
}

// GetAccountSettings handles GET /2015-03-31/account-settings
func (h *Handler) GetAccountSettings(w http.ResponseWriter, _ *http.Request) {
	functions, _ := h.svc.ListFunctions()
	var totalCodeSize int64
	for _, fn := range functions {
		totalCodeSize += fn.CodeSize
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"AccountLimit": map[string]any{
			"TotalCodeSize": 80530636800, "CodeSizeUnzipped": 262144000, "CodeSizeZipped": 52428800,
			"ConcurrentExecutions": 1000, "UnreservedConcurrentExecutions": 1000,
		},
		"AccountUsage": map[string]any{"TotalCodeSize": totalCodeSize, "FunctionCount": len(functions)},
	})
}

func (h *Handler) tagTargetName(r *http.Request) string {
	name := r.PathValue("name")
	if name == "" {
		name = r.PathValue("resource")
	}
	if unescaped, err := url.PathUnescape(name); err == nil {
		name = unescaped
	}
	if base, _, err := lambdasvc.ParseFunctionReference(name, ""); err == nil {
		return base
	}
	return name
}

// ListTags handles GET .../functions/{name}/tags and GET .../tags/{resource}.
func (h *Handler) ListTags(w http.ResponseWriter, r *http.Request) {
	fn, err := h.svc.GetFunction(h.tagTargetName(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	tags := fn.Tags
	if tags == nil {
		tags = map[string]string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"Tags": tags})
}

// TagResource handles POST .../functions/{name}/tags and POST .../tags/{resource}.
func (h *Handler) TagResource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tags map[string]string `json:"Tags"`
	}
	if !decodeReq(w, r, &req, false) {
		return
	}
	writeNoContentOrErr(w, h.svc.TagResource(h.tagTargetName(r), req.Tags))
}

// UntagResource handles DELETE .../functions/{name}/tags and DELETE .../tags/{resource}.
func (h *Handler) UntagResource(w http.ResponseWriter, r *http.Request) {
	var keys []string
	for _, raw := range r.URL.Query()["tagKeys"] {
		for _, k := range strings.Split(raw, ",") {
			if k = strings.TrimSpace(k); k != "" {
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 {
		writeInvalidParam(w, "tagKeys parameter is required")
		return
	}
	writeNoContentOrErr(w, h.svc.UntagResource(h.tagTargetName(r), keys))
}

// --- Layer handlers ---

// PublishLayerVersion handles POST /2018-10-31/layers/{layerName}/versions
func (h *Handler) PublishLayerVersion(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Description        string     `json:"Description,omitempty"`
		CompatibleRuntimes []string   `json:"CompatibleRuntimes,omitempty"`
		Content            *codeInput `json:"Content,omitempty"`
	}
	if !decodeReq(w, r, &req, true) {
		return
	}
	var code []byte
	if req.Content != nil && req.Content.ZipFile != "" {
		var err error
		if code, err = base64.StdEncoding.DecodeString(req.Content.ZipFile); err != nil {
			writeInvalidParam(w, "Invalid base64 in Content.ZipFile")
			return
		}
	}
	if len(code) == 0 {
		writeInvalidParam(w, "Layer code is required")
		return
	}
	result, err := h.svc.PublishLayerVersion(r.PathValue("layerName"), req.Description, req.CompatibleRuntimes, code)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ServiceException", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, result)
}

// GetLayerVersion handles GET /2018-10-31/layers/{layerName}/versions/{version}
func (h *Handler) GetLayerVersion(w http.ResponseWriter, r *http.Request) {
	layer, version, ok := parseLayerVersion(w, r)
	if !ok {
		return
	}
	res, err := h.svc.GetLayerVersion(layer, version)
	writeResult(w, http.StatusOK, res, err)
}

// ListLayers handles GET /2018-10-31/layers
func (h *Handler) ListLayers(w http.ResponseWriter, _ *http.Request) {
	layers, err := h.svc.ListLayers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ServiceException", err.Error())
		return
	}
	if layers == nil {
		layers = []*types.LayerConfig{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"Layers": layers})
}

// ListLayerVersions handles GET /2018-10-31/layers/{layerName}/versions
func (h *Handler) ListLayerVersions(w http.ResponseWriter, r *http.Request) {
	versions, err := h.svc.ListLayerVersions(r.PathValue("layerName"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "ServiceException", err.Error())
		return
	}
	if versions == nil {
		versions = []*types.LayerConfig{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"LayerVersions": versions})
}

// DeleteLayerVersion handles DELETE /2018-10-31/layers/{layerName}/versions/{version}
func (h *Handler) DeleteLayerVersion(w http.ResponseWriter, r *http.Request) {
	if layer, version, ok := parseLayerVersion(w, r); ok {
		writeNoContentOrErr(w, h.svc.DeleteLayerVersion(layer, version))
	}
}

// --- Request/Response types & helpers ---

type createFunctionRequest struct {
	Architectures    []string                   `json:"Architectures,omitempty"`
	FunctionName     string                     `json:"FunctionName"`
	Runtime          string                     `json:"Runtime"`
	Handler          string                     `json:"Handler"`
	Role             string                     `json:"Role"`
	Description      string                     `json:"Description,omitempty"`
	Timeout          int                        `json:"Timeout,omitempty"`
	MemorySize       int                        `json:"MemorySize,omitempty"`
	Code             *codeInput                 `json:"Code,omitempty"`
	Environment      *types.EnvVars             `json:"Environment,omitempty"`
	Layers           []string                   `json:"Layers,omitempty"`
	Tags             map[string]string          `json:"Tags,omitempty"`
	DeadLetterConfig *types.DeadLetterConfig    `json:"DeadLetterConfig,omitempty"`
	KMSKeyArn        string                     `json:"KMSKeyArn,omitempty"`
	PackageType      string                     `json:"PackageType,omitempty"`
	ImageConfig      *types.FunctionImageConfig `json:"ImageConfig,omitempty"`
	Publish          bool                       `json:"Publish,omitempty"`
}

type codeInput struct {
	ZipFile  string `json:"ZipFile,omitempty"`
	S3Bucket string `json:"S3Bucket,omitempty"`
	S3Key    string `json:"S3Key,omitempty"`
	ImageUri string `json:"ImageUri,omitempty"`
}

type updateCodeRequest struct {
	Architectures []string `json:"Architectures,omitempty"`
	Publish       bool     `json:"Publish,omitempty"`
	codeInput
}

func (h *Handler) lookupFunction(w http.ResponseWriter, r *http.Request) (*types.FunctionConfig, bool) {
	name, ok := funcRef(w, r)
	if !ok {
		return nil, false
	}
	fn, err := h.svc.GetFunction(name)
	if err != nil {
		writeServiceError(w, err)
		return nil, false
	}
	if fn.LastUpdateStatus == "" {
		fn.LastUpdateStatus = types.LastUpdateStatusSuccessful
	}
	return fn, true
}

func (h *Handler) resolveCode(w http.ResponseWriter, in codeInput, zipField string) ([]byte, bool) {
	if in.ZipFile != "" {
		code, err := base64.StdEncoding.DecodeString(in.ZipFile)
		if err != nil {
			writeInvalidParam(w, "Invalid base64 in "+zipField)
			return nil, false
		}
		return code, true
	}
	if in.S3Bucket != "" && in.S3Key != "" {
		if h.s3 == nil {
			writeInvalidParam(w, "Failed to fetch code from S3: S3 service not available")
			return nil, false
		}
		_, rc, err := h.s3.GetObject(in.S3Bucket, in.S3Key)
		if err != nil {
			writeInvalidParam(w, "Failed to fetch code from S3: "+err.Error())
			return nil, false
		}
		defer rc.Close()
		code, err := io.ReadAll(rc)
		if err != nil {
			writeInvalidParam(w, "Failed to fetch code from S3: "+err.Error())
			return nil, false
		}
		return code, true
	}
	return nil, true
}

func toFunctionList(fns []*types.FunctionConfig) []map[string]any {
	out := make([]map[string]any, 0, len(fns))
	for _, fn := range fns {
		out = append(out, toFunctionConfigResponse(fn))
	}
	return out
}

func toFunctionConfigResponse(fn *types.FunctionConfig) map[string]any {
	if fn == nil {
		return map[string]any{}
	}
	pkg := fn.PackageType
	if pkg == "" {
		pkg = "Zip"
	}
	res := map[string]any{
		"Architectures": fn.Architectures, "FunctionName": fn.FunctionName, "FunctionArn": fn.FunctionArn,
		"Runtime": fn.Runtime, "Handler": fn.Handler, "Role": fn.Role, "Timeout": fn.Timeout,
		"MemorySize": fn.MemorySize, "State": fn.State, "CodeSha256": fn.CodeSHA256,
		"CodeSize": fn.CodeSize, "Version": fn.Version, "LastModified": fn.LastModified, "PackageType": pkg,
	}
	if fn.Description != "" {
		res["Description"] = fn.Description
	}
	if len(fn.Environment) > 0 {
		res["Environment"] = types.EnvVars{Variables: fn.Environment}
	}
	if len(fn.Tags) > 0 {
		res["Tags"] = fn.Tags
	}
	if fn.DeadLetterConfig != nil {
		res["DeadLetterConfig"] = fn.DeadLetterConfig
	}
	if fn.KMSKeyArn != "" {
		res["KMSKeyArn"] = fn.KMSKeyArn
	}
	if fn.LastUpdateStatus != "" {
		res["LastUpdateStatus"] = fn.LastUpdateStatus
	}
	if len(fn.Layers) > 0 {
		layers := make([]map[string]any, 0, len(fn.Layers))
		for _, arn := range fn.Layers {
			if arn = strings.TrimSpace(arn); arn != "" {
				layers = append(layers, map[string]any{"Arn": arn, "CodeSize": int64(0)})
			}
		}
		if len(layers) > 0 {
			res["Layers"] = layers
		}
	}
	if fn.ImageConfig != nil {
		res["ImageConfigResponse"] = map[string]any{"ImageConfig": fn.ImageConfig}
	}
	return res
}

func decodeReq(w http.ResponseWriter, r *http.Request, dst any, includeErr bool) bool {
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		msg := "Invalid request body"
		if includeErr {
			msg += ": " + err.Error()
		}
		writeInvalidParam(w, msg)
		return false
	}
	return true
}

func funcRef(w http.ResponseWriter, r *http.Request) (string, bool) {
	name, qualifier, err := lambdasvc.ParseFunctionReference(r.PathValue("name"), r.URL.Query().Get("Qualifier"))
	if err != nil {
		writeServiceError(w, err)
		return "", false
	}
	if qualifier != "" {
		name += ":" + qualifier
	}
	return name, true
}

func parseLayerVersion(w http.ResponseWriter, r *http.Request) (string, int64, bool) {
	version, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
	if err != nil {
		writeInvalidParam(w, "Invalid version number")
		return "", 0, false
	}
	return r.PathValue("layerName"), version, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	setRequestID(w)
	awsproto.WriteJSON(w, status, v)
}

func writeResult(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, status, v)
}

func writeNoContentOrErr(w http.ResponseWriter, err error) {
	if err != nil {
		writeServiceError(w, err)
		return
	}
	setRequestID(w)
	w.WriteHeader(http.StatusNoContent)
}

func writeInvalidParam(w http.ResponseWriter, msg string) {
	writeError(w, http.StatusBadRequest, "InvalidParameterValueException", msg)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	setRequestID(w)
	w.Header().Set("X-Amzn-ErrorType", code)
	errType := "User"
	if status >= 500 {
		errType = "Service"
	}
	awsproto.WriteJSON(w, status, map[string]string{
		"__type": code, "Type": errType, "Message": message, "message": message,
	})
}

func setRequestID(w http.ResponseWriter) {
	if w.Header().Get("X-Amzn-RequestId") == "" {
		w.Header().Set("X-Amzn-RequestId", uuid.NewString())
	}
}

func writeServiceError(w http.ResponseWriter, err error) {
	status, code := http.StatusInternalServerError, "ServiceException"
	switch {
	case errors.Is(err, lambdasvc.ErrInvalidParameter):
		status, code = http.StatusBadRequest, "InvalidParameterValueException"
	case errors.Is(err, lambdasvc.ErrResourceConflict):
		status, code = http.StatusConflict, "ResourceConflictException"
	case errors.Is(err, lambdasvc.ErrFunctionNotFound):
		status, code = http.StatusNotFound, "ResourceNotFoundException"
	case errors.Is(err, lambdasvc.ErrFunctionNotReady):
		status, code = http.StatusBadGateway, "ResourceNotReadyException"
	case errors.Is(err, lambdasvc.ErrTooManyRequests):
		status, code = http.StatusTooManyRequests, "TooManyRequestsException"
	}
	writeError(w, status, code, err.Error())
}

func permissionResponse(p lambdasvc.Permission, arn string) map[string]any {
	res := map[string]any{"Sid": p.StatementID, "Effect": "Allow", "Action": p.Action, "Resource": arn}
	if p.Principal != "" {
		res["Principal"] = map[string]string{"Service": p.Principal}
	}
	cond := map[string]any{}
	if p.SourceARN != "" {
		cond["ArnLike"] = map[string]string{"AWS:SourceArn": p.SourceARN}
	}
	if p.SourceAccount != "" {
		cond["StringEquals"] = map[string]string{"AWS:SourceAccount": p.SourceAccount}
	}
	if len(cond) > 0 {
		res["Condition"] = cond
	}
	return res
}
