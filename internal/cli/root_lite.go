//go:build lite

package cli

import "github.com/spf13/cobra"

func NewRootCmd() *cobra.Command {
	return newBaseRootCmd(`Tarn is a fully open-source AWS cloud emulator for local development and testing.
It provides high-fidelity emulation of AWS services including API Gateway, Lambda, and SQS.

Start the server:
  tarn start`)
}
