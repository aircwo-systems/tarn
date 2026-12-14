package secrets

import (
	"encoding/base64"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	"github.com/aircwo-systems/tarn/internal/config"
	secretssvc "github.com/aircwo-systems/tarn/internal/secrets"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const defaultPolicy = `{
  "Version":"2012-10-17",
  "Statement":[
    {
      "Sid":"TarnDefaultSecretPolicy",
      "Effect":"Allow",
      "Principal":{"AWS":"*"},
      "Action":["secretsmanager:GetSecretValue","secretsmanager:DescribeSecret"],
      "Resource":"*"
    }
  ]
}`

// Handler handles Secrets Manager API requests using JSON-RPC style (X-Amz-Target header).
type Handler struct {
	cfg       *config.Config
	svc       *secretssvc.Service
	collector *tracesvc.Collector
}

// NewHandler creates a new Secrets Manager API handler.
func NewHandler(cfg *config.Config, svc *secretssvc.Service) *Handler {
	return &Handler{cfg: cfg, svc: svc}
}

// SetCollector attaches a trace collector so secrets fetches are recorded as sub-spans.
func (h *Handler) SetCollector(c *tracesvc.Collector) { h.collector = c }

// IsSecretsManagerRequest checks if a request targets the Secrets Manager service.
func IsSecretsManagerRequest(r *http.Request) bool {
	_, ok := awsproto.TargetAction(r, "secretsmanager.")
	return ok
}

type apiErr struct {
	status int
	code   string
	msg    string
}

func (e *apiErr) Error() string { return e.msg }

func invalidErr(msg string) error { return &apiErr{400, "InvalidParameterException", msg} }
func notFoundErr(err error) error { return &apiErr{404, "ResourceNotFoundException", err.Error()} }

type secretReq struct {
	Name                       string            `json:"Name"`
	Description                string            `json:"Description"`
	KmsKeyId                   *string           `json:"KmsKeyId"`
	SecretString               string            `json:"SecretString"`
	SecretBinary               string            `json:"SecretBinary"`
	Tags                       []types.SecretTag `json:"Tags"`
	SecretId                   string            `json:"SecretId"`
	VersionId                  string            `json:"VersionId"`
	VersionStage               string            `json:"VersionStage"`
	ForceDeleteWithoutRecovery bool              `json:"ForceDeleteWithoutRecovery"`
	TagKeys                    []string          `json:"TagKeys"`
}

func op(fn func(*Handler, *secretReq) (any, error)) func(*Handler, []byte) (any, error) {
	return awsproto.Op(fn, func(err error) error { return invalidErr(err.Error()) })
}

func decodeBinary(b64 string) ([]byte, error) {
	if b64 == "" {
		return nil, nil
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, invalidErr("Invalid SecretBinary encoding")
	}
	return data, nil
}

func secretMeta(s *types.Secret) map[string]any {
	return map[string]any{"ARN": s.ARN, "Name": s.Name, "VersionId": s.VersionId, "VersionStages": s.VersionStages}
}

var secretOps = map[string]func(*Handler, []byte) (any, error){
	"CreateSecret": op(func(h *Handler, req *secretReq) (any, error) {
		if req.Name == "" {
			return nil, invalidErr("Name is required")
		}
		bin, err := decodeBinary(req.SecretBinary)
		if err != nil {
			return nil, err
		}
		secret, err := h.svc.CreateSecret(req.Name, req.Description, req.SecretString, bin, req.Tags)
		if err != nil {
			if errors.Is(err, secretssvc.ErrSecretExists) {
				return nil, &apiErr{400, "ResourceExistsException", "The operation failed because the secret " + req.Name + " already exists."}
			}
			return nil, &apiErr{500, "InternalServiceError", err.Error()}
		}
		if req.KmsKeyId != nil && *req.KmsKeyId != "" {
			if err := h.svc.SetKmsKeyID(secret.ARN, *req.KmsKeyId); err != nil {
				return nil, &apiErr{500, "InternalServiceError", err.Error()}
			}
		}
		return secretMeta(secret), nil
	}),
	"GetSecretValue": op(func(h *Handler, req *secretReq) (any, error) {
		if req.SecretId == "" {
			return nil, invalidErr("SecretId is required")
		}
		start := time.Now()
		secret, err := h.svc.GetSecretValue(req.SecretId)
		if h.collector != nil {
			status := "ok"
			if err != nil {
				status = "error"
			}
			h.collector.RecordAnon("secrets", req.SecretId, time.Since(start).Milliseconds(), status, nil)
		}
		if err != nil {
			return nil, notFoundErr(err)
		}
		resp := secretMeta(secret)
		resp["CreatedDate"] = float64(secret.CreatedDate.Unix())
		if secret.SecretString != "" {
			resp["SecretString"] = secret.SecretString
		}
		if secret.SecretBinary != nil {
			resp["SecretBinary"] = base64.StdEncoding.EncodeToString(secret.SecretBinary)
		}
		return resp, nil
	}),
	"GetResourcePolicy": op(func(h *Handler, req *secretReq) (any, error) {
		if req.SecretId == "" {
			return nil, invalidErr("SecretId is required")
		}
		secret, err := h.svc.DescribeSecret(req.SecretId)
		if err != nil {
			return nil, &apiErr{400, "ResourceNotFoundException", err.Error()}
		}
		return map[string]any{"ARN": secret.ARN, "Name": secret.Name, "ResourcePolicy": defaultPolicy}, nil
	}),
	"DescribeSecret": op(func(h *Handler, req *secretReq) (any, error) {
		secret, err := h.svc.DescribeSecret(req.SecretId)
		if err != nil {
			return nil, notFoundErr(err)
		}
		resp := map[string]any{
			"ARN": secret.ARN, "Name": secret.Name, "Description": secret.Description,
			"VersionIdsToStages": map[string][]string{secret.VersionId: secret.VersionStages},
			"Tags":               secret.Tags,
			"CreatedDate":        float64(secret.CreatedDate.Unix()),
			"LastChangedDate":    float64(secret.LastChangedDate.Unix()),
			"LastAccessedDate":   float64(secret.LastAccessedDate.Unix()),
		}
		if secret.KmsKeyId != "" {
			resp["KmsKeyId"] = secret.KmsKeyId
		}
		return resp, nil
	}),
	"UpdateSecret": op(func(h *Handler, req *secretReq) (any, error) {
		bin, err := decodeBinary(req.SecretBinary)
		if err != nil {
			return nil, err
		}
		secret, err := h.svc.UpdateSecret(req.SecretId, req.SecretString, bin)
		if err != nil {
			return nil, notFoundErr(err)
		}
		if req.KmsKeyId != nil {
			if err := h.svc.SetKmsKeyID(secret.ARN, *req.KmsKeyId); err != nil {
				return nil, notFoundErr(err)
			}
		}
		return secretMeta(secret), nil
	}),
	"PutSecretValue": op(func(h *Handler, req *secretReq) (any, error) {
		bin, err := decodeBinary(req.SecretBinary)
		if err != nil {
			return nil, err
		}
		secret, err := h.svc.PutSecretValue(req.SecretId, req.SecretString, bin)
		if err != nil {
			return nil, notFoundErr(err)
		}
		return secretMeta(secret), nil
	}),
	"DeleteSecret": op(func(h *Handler, req *secretReq) (any, error) {
		secret, err := h.svc.DescribeSecret(req.SecretId)
		if err != nil {
			return nil, notFoundErr(err)
		}
		if err := h.svc.DeleteSecret(req.SecretId); err != nil {
			return nil, notFoundErr(err)
		}
		return map[string]any{"ARN": secret.ARN, "Name": secret.Name, "DeletionDate": float64(secret.LastChangedDate.Unix())}, nil
	}),
	"ListSecrets": func(h *Handler, _ []byte) (any, error) {
		list := h.svc.ListSecrets()
		out := make([]map[string]any, 0, len(list))
		for _, s := range list {
			entry := map[string]any{
				"ARN": s.ARN, "Name": s.Name, "Description": s.Description,
				"CreatedDate": float64(s.CreatedDate.Unix()), "LastChangedDate": float64(s.LastChangedDate.Unix()),
				"Tags": s.Tags,
			}
			if s.KmsKeyId != "" {
				entry["KmsKeyId"] = s.KmsKeyId
			}
			out = append(out, entry)
		}
		return map[string]any{"SecretList": out}, nil
	},
	"TagResource": op(func(h *Handler, req *secretReq) (any, error) {
		if err := h.svc.TagResource(req.SecretId, req.Tags); err != nil {
			return nil, notFoundErr(err)
		}
		return map[string]any{}, nil
	}),
	"UntagResource": op(func(h *Handler, req *secretReq) (any, error) {
		if err := h.svc.UntagResource(req.SecretId, req.TagKeys); err != nil {
			return nil, notFoundErr(err)
		}
		return map[string]any{}, nil
	}),
}

// Dispatch routes the request based on X-Amz-Target header.
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	target := r.Header.Get("X-Amz-Target")
	action, _ := awsproto.TargetAction(r, "secretsmanager.")
	fn, ok := secretOps[action]
	if !ok {
		log.Printf("[secretsmanager] unhandled action (returning empty OK): %s", target)
		awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusOK, map[string]any{})
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, 400, "InvalidParameterException", err.Error())
		return
	}
	out, err := fn(h, body)
	if err != nil {
		var ae *apiErr
		if errors.As(err, &ae) {
			writeError(w, ae.status, ae.code, ae.msg)
			return
		}
		writeError(w, 500, "InternalServiceError", err.Error())
		return
	}
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusOK, out)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, status, map[string]string{"__type": code, "Message": message})
}
