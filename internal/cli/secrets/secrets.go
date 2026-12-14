package secrets

import (
	"fmt"
	"os"

	"github.com/aircwo-systems/tarn/internal/cli/common"
	"github.com/aircwo-systems/tarn/internal/secretsproxy"
	"github.com/spf13/cobra"
)

// NewSecretsCmd creates the `tarn secrets` command group.
func NewSecretsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secrets",
		Short: "Manage Secrets Manager secrets",
		Long:  "Create, get, update, list, and delete secrets on your local Tarn instance.",
	}
	cmd.AddCommand(newCreateCmd(), newGetCmd(), newListCmd(), newDeleteCmd(), newUpdateCmd(), newProxyCmd())
	return cmd
}

func secretsRequest(cmd *cobra.Command, action string, body any) (map[string]any, error) {
	return common.PostJSONRPC(common.Endpoint(cmd), "application/x-amz-json-1.1", "secretsmanager."+action, "", body)
}

func printSecretMutation(label string, result map[string]any) {
	fmt.Printf("Secret %s:\n  Name: %s\n  ARN:  %s\n", label, result["Name"], result["ARN"])
	if vid, ok := result["VersionId"]; ok {
		fmt.Printf("  VersionId: %s\n", vid)
	}
}

func newCreateCmd() *cobra.Command {
	var name, value, description, tags string
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new secret",
		Example: `  tarn secrets create --name my-secret --value "password123"
  tarn secrets create --name db-creds --value '{"user":"admin","pass":"secret"}' --description "Database credentials"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			body := map[string]any{"Name": name, "SecretString": value}
			if description != "" {
				body["Description"] = description
			}
			if tags != "" {
				tagMap, err := common.ParseTagMap(tags)
				if err != nil {
					return err
				}
				if len(tagMap) > 0 {
					body["Tags"] = common.ToSecretTags(tagMap)
				}
			}
			result, err := secretsRequest(cmd, "CreateSecret", body)
			if err != nil {
				return err
			}
			printSecretMutation("created", result)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&name, "name", "", "Secret name (required)")
	f.StringVar(&value, "value", "", "Secret value (required)")
	f.StringVar(&description, "description", "", "Secret description")
	f.StringVar(&tags, "tags", "", "Comma-separated tags in KEY=VALUE form")
	common.MarkRequired(cmd, "name", "value")
	return cmd
}

func newGetCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:   "get",
		Short: "Get a secret's value",
		Example: `  tarn secrets get --name my-secret
  tarn secrets get --name arn:aws:secretsmanager:us-east-1:000000000000:secret:my-secret-abc123`,
		RunE: func(cmd *cobra.Command, args []string) error {
			result, err := secretsRequest(cmd, "GetSecretValue", map[string]string{"SecretId": name})
			if err != nil {
				return err
			}
			fmt.Printf("Name:         %s\nARN:          %s\n", result["Name"], result["ARN"])
			if v, ok := result["SecretString"]; ok && v != nil {
				fmt.Printf("SecretString: %s\n", v)
			}
			if v, ok := result["SecretBinary"]; ok && v != nil {
				fmt.Printf("SecretBinary: %s\n", v)
			}
			fmt.Printf("VersionId:    %s\n", result["VersionId"])
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Secret name or ARN (required)")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newUpdateCmd() *cobra.Command {
	var name, value string
	cmd := &cobra.Command{
		Use:     "update",
		Short:   "Update a secret's value",
		Example: `  tarn secrets update --name my-secret --value "new-password"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			result, err := secretsRequest(cmd, "PutSecretValue", map[string]string{"SecretId": name, "SecretString": value})
			if err != nil {
				return err
			}
			printSecretMutation("updated", result)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Secret name or ARN (required)")
	cmd.Flags().StringVar(&value, "value", "", "New secret value (required)")
	common.MarkRequired(cmd, "name", "value")
	return cmd
}

func newDeleteCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:     "delete",
		Short:   "Delete a secret",
		Example: `  tarn secrets delete --name my-secret`,
		RunE: func(cmd *cobra.Command, args []string) error {
			result, err := secretsRequest(cmd, "DeleteSecret", map[string]any{
				"SecretId": name, "ForceDeleteWithoutRecovery": true,
			})
			if err != nil {
				return err
			}
			fmt.Printf("Secret deleted:\n  Name: %s\n  ARN:  %s\n", result["Name"], result["ARN"])
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Secret name or ARN (required)")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List all secrets",
		Example: `  tarn secrets list`,
		RunE: func(cmd *cobra.Command, args []string) error {
			result, err := secretsRequest(cmd, "ListSecrets", map[string]string{})
			if err != nil {
				return err
			}
			list, _ := result["SecretList"].([]any)
			if len(list) == 0 {
				fmt.Println("No secrets found.")
				return nil
			}
			fmt.Printf("%-30s %-60s %s\n%-30s %-60s %s\n", "NAME", "ARN", "DESCRIPTION", "----", "---", "-----------")
			for _, item := range list {
				s, ok := item.(map[string]any)
				if !ok {
					continue
				}
				desc := common.MapString(s, "Description")
				if len(desc) > 40 {
					desc = desc[:37] + "..."
				}
				fmt.Printf("%-30s %-60s %s\n", common.MapString(s, "Name"), common.MapString(s, "ARN"), desc)
			}
			fmt.Printf("\nTotal: %d secret(s)\n", len(list))
			return nil
		},
	}
}

func newProxyCmd() *cobra.Command {
	var (
		listenHost, upstream, sessionToken string
		port                               int
		requireToken                       bool
	)
	cmd := &cobra.Command{
		Use:   "proxy",
		Short: "Run a local Secrets Cache Extension-compatible proxy",
		Long: `Starts a local HTTP endpoint compatible with the AWS Parameters and Secrets
Lambda Extension API so non-Tarn local lambdas can fetch secrets through
localhost:2773.`,
		Example: `  tarn secrets proxy
  tarn secrets proxy --port 2773 --session-token local-dev-token
  tarn secrets proxy --upstream http://localhost:4566`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if upstream == "" {
				upstream = common.Endpoint(cmd)
			}
			if sessionToken == "" {
				sessionToken = os.Getenv("AWS_SESSION_TOKEN")
			}
			if sessionToken == "" {
				sessionToken = "local-dev-token"
			}
			addr := fmt.Sprintf("%s:%d", listenHost, port)
			fmt.Fprintf(cmd.OutOrStdout(), "Starting secrets extension proxy on http://%s\nUpstream Tarn endpoint: %s\nSet local lambda env: PARAMETERS_SECRETS_EXTENSION_HTTP_PORT=%d AWS_SESSION_TOKEN=%s\n",
				addr, upstream, port, sessionToken)
			return secretsproxy.ListenAndServe(addr, secretsproxy.Options{
				UpstreamURL: upstream, SessionToken: sessionToken, RequireToken: requireToken,
			})
		},
	}
	f := cmd.Flags()
	f.StringVar(&listenHost, "listen-host", "127.0.0.1", "Host interface to bind (default localhost-only)")
	f.IntVar(&port, "port", 2773, "Port for the extension-compatible endpoint")
	f.StringVar(&upstream, "upstream", "", "Upstream Tarn endpoint (default derived from TARN_ENDPOINT or root host/port)")
	f.StringVar(&sessionToken, "session-token", "", "Expected value for X-Aws-Parameters-Secrets-Token (default AWS_SESSION_TOKEN or local-dev-token)")
	f.BoolVar(&requireToken, "require-token", true, "Require X-Aws-Parameters-Secrets-Token validation")
	return cmd
}
