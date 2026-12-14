package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/aircwo-systems/tarn/internal/cli/common"
	mcpcli "github.com/aircwo-systems/tarn/internal/cli/mcp"
	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/spf13/cobra"
)

var version = "0.1.0-dev"

func newBaseRootCmd(long string) *cobra.Command {
	root := &cobra.Command{
		Use:   "tarn",
		Short: "Tarn — open-source AWS emulator",
		Long:  long,
	}
	root.AddCommand(
		newStartCmd(), newStopCmd(), newStatusCmd(), newFlushCmd(),
		newVersionCmd(), newUpdateCmd(), newVaultCmd(), mcpcli.NewMCPCmd(version),
	)
	pf := root.PersistentFlags()
	pf.String("host", "0.0.0.0", "API server bind address")
	pf.Int("port", 4566, "API server port")
	pf.String("data-dir", "", "Data directory (default: ~/.tarn/data)")
	pf.String("region", "us-east-1", "Emulated AWS region")
	pf.Bool("persist", true, "Persist non-Lambda service configuration across Tarn sessions")
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the Tarn version and check for updates",
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Printf("tarn %s\n", version)
			return runVersionUpdateCheck(cmd, os.Stdout, version)
		},
	}
}

func newStopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop a running Tarn server",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg := config.Default()
			cfg.LoadFromEnv()
			if v, err := cmd.Flags().GetString("data-dir"); err == nil && strings.TrimSpace(v) != "" {
				cfg.DataDir = strings.TrimSpace(v)
			}
			data, err := os.ReadFile(cfg.PIDFilePath())
			if err != nil {
				if os.IsNotExist(err) {
					return fmt.Errorf("tarn does not appear to be running (no PID file at %s)", cfg.PIDFilePath())
				}
				return fmt.Errorf("read PID file: %w", err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				return fmt.Errorf("invalid PID file contents: %w", err)
			}
			proc, err := os.FindProcess(pid)
			if err != nil {
				return fmt.Errorf("process %d not found: %w", pid, err)
			}
			if err := proc.Signal(syscall.SIGTERM); err != nil {
				return fmt.Errorf("failed to stop tarn (pid %d): %w", pid, err)
			}
			fmt.Fprintf(os.Stderr, "Stopping tarn (pid %d)...\n", pid)
			return nil
		},
	}
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show the status of a running Tarn server",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg := config.Default()
			cfg.LoadFromEnv()
			common.ApplyAddressFlags(cmd, cfg)
			if v, err := cmd.Flags().GetString("data-dir"); err == nil && strings.TrimSpace(v) != "" {
				cfg.DataDir = strings.TrimSpace(v)
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, cfg.Endpoint()+"/_tarn/health", nil)
			if err != nil {
				return err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				fmt.Printf("tarn: not running\nEndpoint: %s\n", cfg.Endpoint())
				return nil
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			var health struct {
				Status   string   `json:"status"`
				Services []string `json:"services"`
			}
			_ = json.Unmarshal(body, &health)
			if health.Status == "" {
				health.Status = "running"
			}
			fmt.Printf("tarn: %s\nEndpoint: %s\n", health.Status, cfg.Endpoint())
			if len(health.Services) > 0 {
				fmt.Printf("Services: %s\n", strings.Join(health.Services, ", "))
			}
			if pidData, err := os.ReadFile(cfg.PIDFilePath()); err == nil {
				fmt.Printf("PID:      %s\n", strings.TrimSpace(string(pidData)))
			}
			return nil
		},
	}
}

func newStartCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "start",
		Short: "Start the Tarn API server",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := buildConfig(cmd)
			if err != nil {
				return err
			}
			maybePrintUpdateNotice(os.Stderr, cfg.DataDir, version)
			fmt.Fprintf(os.Stderr, "\n  _____\n |_   _|_ _ _ __ _ __\n   | |/ _' | '__| '_ \\\n   | | (_| | |  | | | |\n   |_|\\__,_|_|  |_| |_|\n\n")
			fmt.Fprintf(os.Stderr, "Version:  %s\nRegion:   %s\nEndpoint: %s\nData Dir: %s\nServices: apigateway, apigatewayv2, lambda, s3, sqs, sns, dynamodb, secretsmanager, eventbridge\n",
				version, cfg.Region, cfg.Endpoint(), cfg.DataDir)
			if cfg.UIEnabled {
				fmt.Fprintf(os.Stderr, "Dashboard: http://%s:%d/\nUI Dir:    %s\n", displayHost(cfg.Host), cfg.Port, cfg.UIDir)
			}
			if cfg.VaultKeyPath != "" {
				fmt.Fprintf(os.Stderr, "Vault:     %s\n", cfg.VaultKeyPath)
			}
			if cfg.ExposeSecretsProxy {
				fmt.Fprintf(os.Stderr, "Secrets Proxy: http://%s:%d\n", displayHost(cfg.SecretsProxyHost), cfg.SecretsProxyPort)
			}
			fmt.Fprintln(os.Stderr)
			return startServer(cfg)
		},
	}
	f := cmd.Flags()
	f.Bool("expose-secrets-proxy", false, "Run a local secrets extension-compatible proxy alongside the API server")
	f.String("secrets-proxy-host", "127.0.0.1", "Host interface for the local secrets proxy")
	f.Int("secrets-proxy-port", 2773, "Port for the local secrets proxy")
	f.String("secrets-proxy-token", "", "Expected X-Aws-Parameters-Secrets-Token value (defaults to TARN_SECRETS_PROXY_TOKEN or local-dev-token)")
	f.Bool("secrets-proxy-require-token", true, "Require X-Aws-Parameters-Secrets-Token validation in the local secrets proxy")
	f.String("vault-key", "", "Path to AES-256 key file for encrypting secrets at rest (default: ~/.tarn/vault.key)")
	return cmd
}
