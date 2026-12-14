package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/aircwo-systems/tarn/pkg/types"
)

const rieInvokePath = "/2015-03-31/functions/function/invocations"

type Invoker struct {
	client *http.Client
}

type RIEConnectionError struct {
	DialFailed bool
	err        error
}

func (e *RIEConnectionError) Error() string { return e.err.Error() }
func (e *RIEConnectionError) Unwrap() error { return e.err }

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func NewInvoker() *Invoker {
	return &Invoker{
		client: &http.Client{
			CheckRedirect: noRedirect,
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				IdleConnTimeout:     90 * time.Second,
				MaxIdleConnsPerHost: 10,
			},
		},
	}
}

func (inv *Invoker) WaitForReady(ctx context.Context, hostPort string) error {
	url := fmt.Sprintf("http://127.0.0.1:%s/", hostPort)
	probe := &http.Client{
		Timeout:       500 * time.Millisecond,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: noRedirect,
	}
	deadline := time.After(60 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		if resp, err := probe.Do(req); err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			log.Printf("[invoker] RIE accepting connections on port %s", hostPort)
			return nil
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf("container RIE not ready after 60s on port %s: %w", hostPort, lastErr)
		case <-ticker.C:
		}
	}
}

func (inv *Invoker) Invoke(ctx context.Context, hostPort string, input *types.InvokeInput) (*types.InvokeOutput, error) {
	payload := input.Payload
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%s%s", hostPort, rieInvokePath), bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if input.ClientContext != "" {
		req.Header.Set("X-Amz-Client-Context", input.ClientContext)
	}
	log.Printf("[invoker] invoking %s via RIE on port %s (%d bytes payload)", input.FunctionName, hostPort, len(payload))

	resp, err := inv.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var netErr *net.OpError
		return nil, &RIEConnectionError{
			DialFailed: errors.As(err, &netErr) && netErr.Op == "dial",
			err:        fmt.Errorf("RIE invocation failed: %w", err),
		}
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, &RIEConnectionError{err: fmt.Errorf("failed to read RIE response: %w", err)}
	}
	fnErr := resp.Header.Get("X-Amz-Function-Error")
	if resp.StatusCode != http.StatusOK || (fnErr == "" && len(bytes.TrimSpace(body)) == 0) {
		return nil, &RIEConnectionError{err: fmt.Errorf("incomplete RIE invocation response (HTTP %d, %d bytes)", resp.StatusCode, len(body))}
	}

	output := &types.InvokeOutput{StatusCode: 200, Payload: body, FunctionError: fnErr}
	if fnErr == "" && isRIEErrorResponse(body) {
		output.FunctionError = "Unhandled"
	}
	return output, nil
}

func isRIEErrorResponse(body []byte) bool {
	var env struct {
		ErrorType    string            `json:"errorType"`
		ErrorMessage *string           `json:"errorMessage"`
		Trace        []json.RawMessage `json:"trace"`
		StackTrace   []json.RawMessage `json:"stackTrace"`
	}
	return json.Unmarshal(body, &env) == nil && env.ErrorType != "" && env.ErrorMessage != nil && (env.Trace != nil || env.StackTrace != nil)
}
