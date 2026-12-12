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

// rieInvokePath is the endpoint the AWS RIE exposes for invoking functions.
const rieInvokePath = "/2015-03-31/functions/function/invocations"

// Invoker handles sending payloads to Lambda containers via the RIE.
type Invoker struct {
	client *http.Client
}

// RIEConnectionError means the invocation failed to reach the RIE or did not
// get a valid response. A dial failure happened before sending the event.
type RIEConnectionError struct {
	DialFailed bool
	err        error
}

func (e *RIEConnectionError) Error() string { return e.err.Error() }
func (e *RIEConnectionError) Unwrap() error { return e.err }

// NewInvoker creates an Invoker with appropriate timeout settings.
func NewInvoker() *Invoker {
	return &Invoker{
		client: &http.Client{
			// Following redirects could send the same event to another endpoint.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			// Per-request timeouts are set via context, not here.
			// This transport timeout covers connection setup only.
			Transport: &http.Transport{
				DialContext: (&net.Dialer{
					Timeout: 5 * time.Second,
				}).DialContext,
				ResponseHeaderTimeout: 0, // no limit — Lambda can run up to 15 min
				IdleConnTimeout:       90 * time.Second,
				MaxIdleConnsPerHost:   10,
			},
		},
	}
}

// WaitForReady polls the container's RIE until it answers an HTTP request.
// The AWS RIE queues invocation requests until the runtime is initialized, so
// any HTTP response is sufficient. A bare TCP connect is not: Docker's
// published port accepts connections and then closes them (EOF) while nothing
// is listening in the container yet, which would let the first real invoke
// fail without ever reaching the RIE.
func (inv *Invoker) WaitForReady(ctx context.Context, hostPort string) error {
	url := fmt.Sprintf("http://127.0.0.1:%s/", hostPort)
	probe := &http.Client{
		Timeout:       500 * time.Millisecond,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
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
		resp, err := probe.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			log.Printf("[invoker] RIE accepting connections on port %s", hostPort)
			return nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf("container RIE not ready after 60s on port %s: %w", hostPort, lastErr)
		case <-ticker.C:
		}
	}
}

// Invoke sends an event payload to the container's RIE and returns the response.
// The context should carry the function timeout deadline.
func (inv *Invoker) Invoke(ctx context.Context, hostPort string, input *types.InvokeInput) (*types.InvokeOutput, error) {
	url := fmt.Sprintf("http://127.0.0.1:%s%s", hostPort, rieInvokePath)

	payload := input.Payload
	if len(payload) == 0 {
		payload = []byte("{}")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if input.ClientContext != "" {
		// The RIE hands this to the runtime as Lambda-Runtime-Client-Context.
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

	output := &types.InvokeOutput{
		StatusCode: 200,
		Payload:    body,
	}

	// Honor an explicit error flag when available. Some RIE versions return
	// runtime exceptions as JSON without any error header.
	if fnErr != "" {
		output.FunctionError = fnErr
	} else if isRIEErrorResponse(body) {
		output.FunctionError = "Unhandled"
	}

	return output, nil
}

// isRIEErrorResponse recognizes runtime exception envelopes. Require a trace
// array as well as the error fields so ordinary results containing errorType
// and errorMessage remain successful. Node uses trace; Python uses stackTrace.
// RIE does not otherwise distinguish these envelopes from successful payloads.
func isRIEErrorResponse(body []byte) bool {
	var envelope struct {
		ErrorType    string            `json:"errorType"`
		ErrorMessage *string           `json:"errorMessage"`
		Trace        []json.RawMessage `json:"trace"`
		StackTrace   []json.RawMessage `json:"stackTrace"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return false
	}
	return envelope.ErrorType != "" && envelope.ErrorMessage != nil && (envelope.Trace != nil || envelope.StackTrace != nil)
}
