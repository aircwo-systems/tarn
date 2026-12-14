// Package kms serves the AWS KMS JSON 1.1 API (X-Amz-Target TrentService.*).
package kms

import (
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	kmssvc "github.com/aircwo-systems/tarn/internal/kms"
	"github.com/google/uuid"
)

const targetPrefix = "TrentService."

// IsKMSRequest reports whether r targets the KMS API.
func IsKMSRequest(r *http.Request) bool {
	_, ok := awsproto.TargetAction(r, targetPrefix)
	return ok
}

// Handler serves one account's KMS API.
type Handler struct{ svc *kmssvc.Service }

// NewHandler creates a KMS API handler.
func NewHandler(svc *kmssvc.Service) *Handler { return &Handler{svc: svc} }

type service = kmssvc.Service

func serErr(err error) error {
	return &kmssvc.Error{Code: "SerializationException", Message: err.Error()}
}

func op[I, O any](fn func(*service, *I) (O, error)) func(*service, []byte) (any, error) {
	return awsproto.Op(fn, serErr)
}

var operations = map[string]func(*service, []byte) (any, error){
	"CreateKey":                       op((*service).CreateKey),
	"DescribeKey":                     op((*service).DescribeKey),
	"ListKeys":                        op((*service).ListKeys),
	"UpdateKeyDescription":            op((*service).UpdateKeyDescription),
	"EnableKey":                       op((*service).EnableKey),
	"DisableKey":                      op((*service).DisableKey),
	"ScheduleKeyDeletion":             op((*service).ScheduleKeyDeletion),
	"CancelKeyDeletion":               op((*service).CancelKeyDeletion),
	"CreateAlias":                     op((*service).CreateAlias),
	"UpdateAlias":                     op((*service).UpdateAlias),
	"DeleteAlias":                     op((*service).DeleteAlias),
	"ListAliases":                     op((*service).ListAliases),
	"TagResource":                     op((*service).TagResource),
	"UntagResource":                   op((*service).UntagResource),
	"ListResourceTags":                op((*service).ListResourceTags),
	"GetKeyPolicy":                    op((*service).GetKeyPolicy),
	"PutKeyPolicy":                    op((*service).PutKeyPolicy),
	"ListKeyPolicies":                 op((*service).ListKeyPolicies),
	"GetKeyRotationStatus":            op((*service).GetKeyRotationStatus),
	"EnableKeyRotation":               op((*service).EnableKeyRotation),
	"DisableKeyRotation":              op((*service).DisableKeyRotation),
	"Encrypt":                         op((*service).Encrypt),
	"Decrypt":                         op((*service).Decrypt),
	"ReEncrypt":                       op((*service).ReEncrypt),
	"GenerateDataKey":                 op((*service).GenerateDataKey),
	"GenerateDataKeyWithoutPlaintext": op((*service).GenerateDataKeyWithoutPlaintext),
	"GenerateRandom":                  op((*service).GenerateRandom),
}

// Dispatch routes a JSON 1.1 request by its X-Amz-Target action.
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Amzn-Requestid", uuid.NewString())
	action, _ := awsproto.TargetAction(r, targetPrefix)
	fn, ok := operations[action]
	if !ok {
		log.Printf("[kms] unhandled action %s", action)
		writeError(w, kmssvc.NotImplemented(action))
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, serErr(err))
		return
	}
	out, err := fn(h.svc, body)
	if err != nil {
		writeError(w, err)
		return
	}
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusOK, out)
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	var ke *kmssvc.Error
	if !errors.As(err, &ke) {
		log.Printf("[kms] internal error: %v", err)
		ke, status = &kmssvc.Error{Code: "KMSInternalException", Message: err.Error()}, http.StatusInternalServerError
	}
	awsproto.WriteAMZError(w, awsproto.ContentAMZ11, status, ke.Code, ke.Message)
}
