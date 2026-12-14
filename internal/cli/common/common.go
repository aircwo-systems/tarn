package common

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/spf13/cobra"
)

// AccountID returns the active account ID from TARN_ACCOUNT_ID, falling back to the default.
func AccountID() string {
	if v := os.Getenv("TARN_ACCOUNT_ID"); v != "" {
		return v
	}
	return "000000000000"
}

// SetAccountHeader injects a minimal SigV4-shaped Authorization header when TARN_ACCOUNT_ID is set.
func SetAccountHeader(req *http.Request) {
	if acct := os.Getenv("TARN_ACCOUNT_ID"); acct != "" {
		setAccountAuthorization(req, acct)
	}
}

// SetAccountHeaderForAccount injects the account Authorization header for an explicit 12-digit
// account, falling back to TARN_ACCOUNT_ID when account is empty.
func SetAccountHeaderForAccount(req *http.Request, account string) {
	if account == "" {
		SetAccountHeader(req)
		return
	}
	setAccountAuthorization(req, account)
}

func setAccountAuthorization(req *http.Request, acct string) {
	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/20000101/us-east-1/tarn/aws4_request, SignedHeaders=host, Signature=0",
		acct,
	))
}

// AccountFromARN extracts the 12-digit account ID from an AWS ARN, or "".
func AccountFromARN(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) < 5 || len(parts[4]) != 12 {
		return ""
	}
	for _, r := range parts[4] {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return parts[4]
}

// PostForm sends a form-encoded POST with the account Authorization header.
func PostForm(urlStr string, data url.Values) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, urlStr, strings.NewReader(data.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	SetAccountHeader(req)
	return http.DefaultClient.Do(req)
}

// ApplyAddressFlags copies --host and --port onto cfg only when explicitly passed.
func ApplyAddressFlags(cmd *cobra.Command, cfg *config.Config) {
	flags := cmd.Flags()
	if flags.Changed("host") {
		if v, err := flags.GetString("host"); err == nil && strings.TrimSpace(v) != "" {
			cfg.Host = strings.TrimSpace(v)
		}
	}
	if flags.Changed("port") {
		if v, err := flags.GetInt("port"); err == nil && v != 0 {
			cfg.Port = v
		}
	}
}

// Endpoint resolves the Tarn base URL for CLI client commands.
func Endpoint(cmd *cobra.Command) string {
	if v := os.Getenv("TARN_ENDPOINT"); v != "" {
		return v
	}
	cfg := config.Default()
	cfg.LoadFromEnv()
	ApplyAddressFlags(cmd, cfg)
	return cfg.Endpoint()
}

// ParseTagMap parses a comma-separated KEY=VALUE string into a tag map.
func ParseTagMap(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	tags := make(map[string]string)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		key, value, ok := strings.Cut(entry, "=")
		key = strings.TrimSpace(key)
		if !ok || key == "" {
			return nil, fmt.Errorf("invalid tag %q: expected KEY=VALUE", entry)
		}
		tags[key] = value
	}
	if len(tags) == 0 {
		return nil, nil
	}
	return tags, nil
}

// SortedKeys returns the keys of m in sorted order.
func SortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// ToSecretTags converts a string map into Secrets Manager tag entries.
func ToSecretTags(tags map[string]string) []types.SecretTag {
	if len(tags) == 0 {
		return nil
	}
	keys := SortedKeys(tags)
	out := make([]types.SecretTag, 0, len(keys))
	for _, k := range keys {
		out = append(out, types.SecretTag{Key: k, Value: tags[k]})
	}
	return out
}

// DoRequest sends an HTTP request with account auth and wraps connection errors.
func DoRequest(endpoint, method, urlStr, contentType string, body io.Reader, account string) (*http.Response, error) {
	req, err := http.NewRequest(method, urlStr, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	SetAccountHeaderForAccount(req, account)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to Tarn at %s: %w", endpoint, err)
	}
	return resp, nil
}

// Do sends an HTTP request, validates status against okStatuses (defaults to 200), and returns body+headers.
func Do(endpoint, method, urlStr, contentType string, body io.Reader, account string, okStatuses ...int) ([]byte, http.Header, error) {
	resp, err := DoRequest(endpoint, method, urlStr, contentType, body, account)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if len(okStatuses) == 0 {
		okStatuses = []int{http.StatusOK}
	}
	if !slices.Contains(okStatuses, resp.StatusCode) {
		return nil, resp.Header, fmt.Errorf("error (%d): %s", resp.StatusCode, string(data))
	}
	return data, resp.Header, nil
}

// PostFormXML posts an AWS Query form and optionally unmarshals the XML response into out.
func PostFormXML(endpoint, urlStr string, form url.Values, out any) error {
	resp, err := PostForm(urlStr, form)
	if err != nil {
		return fmt.Errorf("failed to connect to Tarn at %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("error (%d): %s", resp.StatusCode, string(body))
	}
	if out != nil {
		if err := xml.Unmarshal(body, out); err != nil {
			return fmt.Errorf("failed to parse response: %w", err)
		}
	}
	return nil
}

// PostJSONRPC sends an AWS JSON-RPC POST request and returns the decoded JSON map.
func PostJSONRPC(endpoint, contentType, target, account string, body any) (map[string]any, error) {
	jsonBody, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, endpoint+"/", bytes.NewReader(jsonBody))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Amz-Target", target)
	SetAccountHeaderForAccount(req, account)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to Tarn at %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, formatJSONRPCError(resp.StatusCode, respBody, contentType == "application/x-amz-json-1.0")
	}
	var result map[string]any
	if err := json.Unmarshal(respBody, &result); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}
	return result, nil
}

func formatJSONRPCError(status int, body []byte, includeType bool) error {
	var errResp map[string]any
	if json.Unmarshal(body, &errResp) == nil {
		msg := MapString(errResp, "message")
		if msg == "" {
			msg = MapString(errResp, "Message")
		}
		if includeType {
			if t := MapString(errResp, "__type"); t != "" {
				if msg != "" {
					return fmt.Errorf("%s: %s", t, msg)
				}
				return fmt.Errorf("%s", t)
			}
		}
		if msg != "" {
			return fmt.Errorf("%s", msg)
		}
	}
	return fmt.Errorf("error (%d): %s", status, string(body))
}

// MapString returns a string representation of m[key], or "" if missing/nil.
func MapString(m map[string]any, key string) string {
	if v, ok := m[key]; ok && v != nil {
		return fmt.Sprintf("%v", v)
	}
	return ""
}

// MarkRequired marks one or more flags as required on cmd.
func MarkRequired(cmd *cobra.Command, names ...string) {
	for _, n := range names {
		_ = cmd.MarkFlagRequired(n)
	}
}
