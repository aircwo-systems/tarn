// Package awsproto holds shared HTTP JSON/XML/AMZ-target helpers for Tarn's API handlers.
package awsproto

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"strings"
)

const (
	ContentJSON    = "application/json"
	ContentAMZ10   = "application/x-amz-json-1.0"
	ContentAMZ11   = "application/x-amz-json-1.1"
	ContentXML     = "application/xml"
	ContentTextXML = "text/xml"
)

// WriteJSON writes a JSON response with status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	WriteTypedJSON(w, ContentJSON, status, v)
}

// WriteTypedJSON writes a JSON response with an explicit Content-Type.
func WriteTypedJSON(w http.ResponseWriter, contentType string, status int, v any) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteAMZError writes an AWS JSON-RPC error payload.
func WriteAMZError(w http.ResponseWriter, contentType string, status int, code, msg string) {
	w.Header().Set("X-Amzn-ErrorType", code)
	WriteTypedJSON(w, contentType, status, map[string]string{"__type": code, "message": msg})
}

// WriteXML writes an XML response preceded by the standard XML declaration.
func WriteXML(w http.ResponseWriter, contentType string, status int, v any) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(v)
}

// DecodeJSON decodes r.Body into dst, treating an empty body as a no-op.
func DecodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return nil
	}
	err := json.NewDecoder(r.Body).Decode(dst)
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// Op adapts a typed JSON-RPC method to a dispatch table entry.
func Op[S, I, O any](fn func(*S, *I) (O, error), decodeErr func(error) error) func(*S, []byte) (any, error) {
	return func(svc *S, body []byte) (any, error) {
		var in I
		if len(body) > 0 {
			if err := json.Unmarshal(body, &in); err != nil {
				if decodeErr != nil {
					return nil, decodeErr(err)
				}
				return nil, err
			}
		}
		return fn(svc, &in)
	}
}

// TargetAction strips prefix from X-Amz-Target.
func TargetAction(r *http.Request, prefix string) (string, bool) {
	target := strings.TrimSpace(r.Header.Get("X-Amz-Target"))
	if !strings.HasPrefix(target, prefix) {
		return "", false
	}
	return strings.TrimPrefix(target, prefix), true
}
