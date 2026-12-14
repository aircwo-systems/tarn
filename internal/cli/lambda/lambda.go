package lambda

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/aircwo-systems/tarn/internal/cli/common"
	"github.com/spf13/cobra"
)

// NewLambdaCmd creates the `tarn lambda` command group.
func NewLambdaCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "lambda",
		Short: "Manage Lambda functions",
		Long:  "Create, invoke, list, and delete Lambda functions on your local Tarn instance.",
	}
	cmd.AddCommand(newCreateCmd(), newInvokeCmd(), newListCmd(), newDeleteCmd())
	return cmd
}

func newCreateCmd() *cobra.Command {
	var (
		name, runtime, handler, role, zipFile, tags string
		timeout, memorySize                         int
		envVars                                     []string
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new Lambda function",
		Example: `  tarn lambda create --name my-func --runtime nodejs20.x --handler index.handler --zip ./code.zip
  tarn lambda create --name hello --runtime python3.12 --handler lambda_function.lambda_handler --zip ./hello.zip`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			reqBody := map[string]any{
				"FunctionName": name,
				"Runtime":      runtime,
				"Handler":      handler,
				"Role":         role,
			}
			if timeout > 0 {
				reqBody["Timeout"] = timeout
			}
			if memorySize > 0 {
				reqBody["MemorySize"] = memorySize
			}
			if len(envVars) > 0 {
				vars, err := parseEnvFlags(envVars)
				if err != nil {
					return err
				}
				reqBody["Environment"] = map[string]any{"Variables": vars}
			}
			if strings.TrimSpace(tags) != "" {
				parsed, err := common.ParseTagMap(tags)
				if err != nil {
					return err
				}
				if len(parsed) > 0 {
					reqBody["Tags"] = parsed
				}
			}
			if zipFile != "" {
				data, err := os.ReadFile(zipFile)
				if err != nil {
					return fmt.Errorf("failed to read zip file: %w", err)
				}
				reqBody["Code"] = map[string]string{"ZipFile": base64.StdEncoding.EncodeToString(data)}
			}

			body, _ := json.Marshal(reqBody)
			respBody, _, err := common.Do(ep, http.MethodPost, ep+"/2015-03-31/functions", "application/json", bytes.NewReader(body), "", http.StatusCreated)
			if err != nil {
				return err
			}
			fmt.Printf("Function %s created successfully\n", name)
			var result map[string]any
			_ = json.Unmarshal(respBody, &result)
			if arn, ok := result["FunctionArn"]; ok {
				fmt.Printf("ARN: %s\n", arn)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&name, "name", "", "Function name (required)")
	f.StringVar(&runtime, "runtime", "", "Runtime (e.g., nodejs20.x, python3.12)")
	f.StringVar(&handler, "handler", "", "Handler (e.g., index.handler)")
	f.StringVar(&role, "role", "arn:aws:iam::000000000000:role/lambda-role", "Execution role ARN")
	f.StringVar(&zipFile, "zip", "", "Path to deployment package (zip file)")
	f.IntVar(&timeout, "timeout", 0, "Function timeout in seconds")
	f.IntVar(&memorySize, "memory", 0, "Function memory in MB")
	f.StringArrayVar(&envVars, "env", nil, "Environment variable in KEY=VALUE form (repeatable)")
	f.StringVar(&tags, "tags", "", "Comma-separated tags in KEY=VALUE form")
	common.MarkRequired(cmd, "name", "runtime", "handler")
	return cmd
}

func parseEnvFlags(values []string) (map[string]string, error) {
	vars := make(map[string]string, len(values))
	for _, entry := range values {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("invalid --env value %q: expected KEY=VALUE", entry)
		}
		vars[strings.TrimSpace(key)] = value
	}
	return vars, nil
}

func newInvokeCmd() *cobra.Command {
	var name, payload string
	cmd := &cobra.Command{
		Use:   "invoke",
		Short: "Invoke a Lambda function",
		Example: `  tarn lambda invoke --name my-func
  tarn lambda invoke --name my-func --payload '{"key": "value"}'`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			if payload == "" {
				payload = "{}"
			}
			resp, err := common.DoRequest(ep, http.MethodPost, fmt.Sprintf("%s/2015-03-31/functions/%s/invocations", ep, name), "application/json", strings.NewReader(payload), "")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			respBody, _ := io.ReadAll(resp.Body)
			if fnErr := resp.Header.Get("X-Amz-Function-Error"); fnErr != "" {
				fmt.Printf("Function Error: %s\n", fnErr)
			}
			fmt.Println(string(respBody))
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Function name (required)")
	cmd.Flags().StringVar(&payload, "payload", "", "JSON payload to send to the function")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List all Lambda functions",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			resp, err := common.DoRequest(ep, http.MethodGet, ep+"/2015-03-31/functions", "", nil, "")
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			var result struct {
				Functions []struct {
					FunctionName string `json:"FunctionName"`
					Runtime      string `json:"Runtime"`
					Handler      string `json:"Handler"`
					MemorySize   int    `json:"MemorySize"`
					Timeout      int    `json:"Timeout"`
					State        string `json:"State"`
				} `json:"Functions"`
			}
			if err := json.Unmarshal(body, &result); err != nil {
				return fmt.Errorf("failed to parse response: %w", err)
			}
			if len(result.Functions) == 0 {
				fmt.Println("No functions found.")
				return nil
			}
			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tRUNTIME\tHANDLER\tMEMORY\tTIMEOUT\tSTATE")
			for _, fn := range result.Functions {
				fmt.Fprintf(w, "%s\t%s\t%s\t%dMB\t%ds\t%s\n",
					fn.FunctionName, fn.Runtime, fn.Handler, fn.MemorySize, fn.Timeout, fn.State)
			}
			w.Flush()
			return nil
		},
	}
}

func newDeleteCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:     "delete",
		Short:   "Delete a Lambda function",
		Example: `  tarn lambda delete --name my-func`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			if _, _, err := common.Do(ep, http.MethodDelete, fmt.Sprintf("%s/2015-03-31/functions/%s", ep, name), "", nil, "", http.StatusNoContent); err != nil {
				return err
			}
			fmt.Printf("Function %s deleted\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Function name (required)")
	common.MarkRequired(cmd, "name")
	return cmd
}
