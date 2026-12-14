//go:build !lite

package cli

import (
	"github.com/aircwo-systems/tarn/internal/cli/lambda"
	s3cli "github.com/aircwo-systems/tarn/internal/cli/s3"
	"github.com/aircwo-systems/tarn/internal/cli/secrets"
	"github.com/aircwo-systems/tarn/internal/cli/sns"
	"github.com/aircwo-systems/tarn/internal/cli/sqs"
	"github.com/aircwo-systems/tarn/internal/cli/stepfunctions"
	"github.com/spf13/cobra"
)

func NewRootCmd() *cobra.Command {
	root := newBaseRootCmd(`Tarn is a fully open-source AWS cloud emulator for local development and testing.
It provides high-fidelity emulation of AWS services including API Gateway, Lambda, and SQS.

Start the server:
  tarn start

Manage Lambda functions:
  tarn lambda create --name my-func --runtime nodejs20.x --handler index.handler --zip ./code.zip
  tarn lambda invoke --name my-func --payload '{"key": "value"}'
  tarn lambda list
  tarn lambda delete --name my-func

Manage SQS queues:
  tarn sqs create-queue --name my-queue
  tarn sqs send --queue my-queue --body "hello world"
  tarn sqs receive --queue my-queue
  tarn sqs list
  tarn sqs delete-queue --name my-queue

Manage SNS topics:
  tarn sns create-topic --name my-topic
  tarn sns subscribe --topic-arn arn:aws:sns:us-east-1:000000000000:my-topic --protocol sqs --endpoint arn:aws:sqs:us-east-1:000000000000:my-queue
  tarn sns publish --topic-arn arn:aws:sns:us-east-1:000000000000:my-topic --message "hello"
  tarn sns list-topics
  tarn sns delete-topic --topic-arn arn:aws:sns:us-east-1:000000000000:my-topic

Manage S3 buckets:
  tarn s3 mb --name my-bucket
  tarn s3 ls
  tarn s3 cp --bucket my-bucket --key file.txt --file ./file.txt
  tarn s3 get --bucket my-bucket --key file.txt
  tarn s3 rm --bucket my-bucket --key file.txt
  tarn s3 rb --name my-bucket

Manage Secrets Manager:
  tarn secrets create --name my-secret --value "password123"
  tarn secrets get --name my-secret
  tarn secrets list
  tarn secrets update --name my-secret --value "new-value"
  tarn secrets delete --name my-secret

Serve a running instance to LLM tooling over MCP:
  tarn mcp

Flush provisioned resources:
  tarn flush
  tarn flush --tag feature=r10
  tarn flush --tag r10 --dry-run
	tarn flush --storage`)

	root.AddCommand(
		lambda.NewLambdaCmd(), s3cli.NewS3Cmd(), sqs.NewSQSCmd(),
		sns.NewSNSCmd(), secrets.NewSecretsCmd(), stepfunctions.NewStepFunctionsCmd(),
	)
	pf := root.PersistentFlags()
	pf.Bool("ui", false, "Enable the built-in dashboard UI")
	pf.Bool("redis-viewer", false, "Enable the Redis viewer section and endpoints")
	pf.Bool("rv", false, "Shorthand alias for --redis-viewer")
	pf.String("ui-dir", "", "Path to built dashboard assets (default: ./ui/build)")
	return root
}
