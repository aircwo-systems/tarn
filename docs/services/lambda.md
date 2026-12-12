# Lambda

Deploy and invoke serverless functions in Tarn.

<span class="status-badge status-partial">Partial Support</span> — Core Lambda APIs, layers, and SQS/DynamoDB Streams event source mappings

## Supported Operations

| Operation | Status | Notes |
|-----------|--------|-------|
| CreateFunction | Supported | Supports all runtimes (Node, Python, Go, etc.) |
| DeleteFunction | Supported | |
| GetFunction | Supported | |
| GetFunctionConfiguration | Supported | Names, ARNs, versions, and aliases |
| ListFunctions | Supported | |
| UpdateFunctionCode | Supported | |
| UpdateFunctionConfiguration | Supported | Timeout, memory, environment |
| Invoke | Supported | Sync and async, with payloads |
| PublishVersion | Supported | Durable snapshot of code, configuration, and prepared layers |
| ListVersionsByFunction | Supported | Includes $LATEST and published versions |
| CreateAlias | Supported | |
| GetAlias | Supported | |
| ListAliases | Supported | |
| UpdateAlias | Supported | |
| DeleteAlias | Supported | |
| AddPermission / GetPolicy / RemovePermission | Supported | Durable policy metadata; authorization is not enforced |
| PutFunctionConcurrency / GetFunctionConcurrency / DeleteFunctionConcurrency | Supported | Per-function reservations, including zero to pause execution |
| PublishLayerVersion | Supported | For shared code |
| GetLayerVersion | Supported | |
| ListLayerVersions | Supported | |
| TagResource | Supported | `POST /2017-03-31/tags/{arn}` (plus `2015-03-31` alias and legacy `POST /2015-03-31/functions/{name}/tags`) |
| UntagResource | Supported | `DELETE /2017-03-31/tags/{arn}?tagKeys=...` (plus `2015-03-31` alias and legacy route) |
| ListTags | Supported | `GET /2017-03-31/tags/{arn}` (plus `2015-03-31` alias and legacy route) |
| CreateEventSourceMapping | Supported | SQS queues and DynamoDB Streams |
| DeleteEventSourceMapping | Supported | |
| ListEventSourceMappings | Supported | |

## Features

### Container-Based Execution
Functions run in Docker containers using AWS Lambda base images and the Runtime Interface Emulator (RIE).

`CreateFunction` defaults `Architectures` to `["x86_64"]`, as AWS does. When Tarn itself runs on `arm64`, it warns at creation for both default and explicitly requested `x86_64` functions. On an arm64 Docker host, these functions run under emulation, which can make the runtime emulator unstable. Set `Architectures: ["arm64"]` for native execution and use arm64-compatible code, layers, and images.

Each execution container has a writable, executable 512 MB `/tmp` directory. Native tools such as Chromium can unpack and run binaries there.

Each function has a pool of containers rather than a single one, so concurrent invokes get an execution environment each. The first container of a function is a baseline kept warm between invocations; any further containers exist to absorb a burst and are released once the burst passes.

| Environment variable | Default | Effect |
|---|---|---|
| `TARN_LAMBDA_KEEPALIVE_MS` | `600000` | Idle time before the function's first container is removed |
| `TARN_LAMBDA_OVERFLOW_KEEPALIVE_MS` | `30000` | Idle time before the second and later containers are removed |
| `TARN_LAMBDA_MAX_CONCURRENCY` | `10` | Maximum containers per function; invokes beyond it wait for a free one |

Reaping runs on a 30-second scan, so a burst container is removed 30 to 60 seconds after it goes idle rather than after the full 10-minute keep-alive. The trade-off is deliberate — a burst of up to 10 JVM containers is several GB of memory. Set the overflow window to the full keep-alive to hold every container equally long:

```bash
export TARN_LAMBDA_OVERFLOW_KEEPALIVE_MS=600000
```

Containers Tarn started but did not clean up — after a crash, `kill -9`, or a closed terminal — are removed the next time it starts, including any left by a Tarn that had been running on a different port. Containers whose port still has a Tarn listening on it are left alone, so several instances can share one Docker daemon.

Each container mounts an immutable prepared deployment. Code and configuration updates take effect together. Running invocations finish using their acquired deployment, including when the function is updated or deleted. Idle containers for an old deployment are removed; busy ones retire after their invocation finishes. Published versions keep their deployment content independently of `$LATEST`.

Per-function reserved concurrency applies across `$LATEST` and published versions. Setting it to zero pauses execution. Synchronous requests at an exhausted reservation return `TooManyRequestsException`; accepted asynchronous jobs wait for capacity within the bounded acquisition window. `TARN_LAMBDA_MAX_CONCURRENCY` remains the local upper bound even when a larger reservation is requested. Removing the reservation restores the configured default.

Waiting invokes receive a notification when an environment becomes free. Acquisition, including cold-start image preparation and readiness, has a 60-second limit and respects request cancellation.

### Versions, aliases, and image deployments

Published versions, aliases, policies, and concurrency reservations survive a Tarn restart. Invoke accepts a function name or ARN with a version/alias suffix, or the `Qualifier` query parameter. An alias can be updated to another published version. API Gateway, event-source mappings, SNS, EventBridge, Step Functions, and Cognito triggers preserve the qualifier when invoking functions.

Image functions use `PackageType: "Image"` and `Code.ImageUri`; runtime and handler fields are optional. Tarn uses the image's execution defaults unless `ImageConfig` overrides its entrypoint, command, or working directory. The image must expose the Lambda invocation interface on port 8080. Deployments pin the resolved Docker image ID, so retagging an image cannot change an already-published function version. Update the function's image URI to deploy newly tagged content.

### Supported Runtimes
- Node.js (18, 20, 22, 24)
- Python (3.9, 3.10, 3.11, 3.12, 3.13)
- Go and Rust via `provided.al2023`
- Java (11, 17, 21)
- Ruby (3.2, 3.3)
- .NET (6, 8)

### Layers
Bundle shared code as layers for reuse across functions. Tarn exposes the AWS-compatible layer APIs, but there is not yet a native `tarn lambda publish-layer` command.

```bash
awslocal lambda publish-layer-version \
  --layer-name my-layer \
  --zip-file fileb://layer.zip \
  --compatible-runtimes nodejs20.x python3.11
```

Local layers merge into one read-only `/opt` directory in configured order. Later layers replace colliding files from earlier layers. Executable permissions and nested directories are preserved. Functions retain prepared layer content after a layer version is deleted; a new attachment must refer to an available version. Tarn's injected Secrets and DB proxies mount outside `/opt` so they also work with merged layers.

Function and layer names are validated before filesystem access. Invalid ZIPs and failed deployment preparation leave the last working function unchanged. Existing configuration JSON remains readable. Tarn stores durable function metadata under its `_tarn` field and prepared deployments under `lambda-deployments/`. Keep the `_tarn` block when manually editing configuration to retain versions, aliases, policies, and reservations. Metadata reads check file identity, size, and modification time, so direct configuration edits remain visible. Changes to a function's legacy `code/function.zip` are imported into a fresh immutable deployment on preparation.

### Chromium 119 on Node 20

Applications using `@sparticuz/chromium` 119 may check only its legacy `isRunningInAwsLambda()` helper before selecting a layer directory. That helper excludes Node 20. To enable this detection without changing the application, add the following variable to the function's existing environment:

```text
AWS_LAMBDA_JS_RUNTIME=nodejs
```

This library-specific workaround makes the legacy check return true alongside the Node 20 check. The actual Node 20 runtime and `AWS_EXECUTION_ENV` stay unchanged. Attach the Chromium layer with its files under `/opt/chromium` and select `x86_64` for the Chromium 119 browser binary.

Path selection and executable temporary files have been verified. Full PDF rendering remains unverified on an ARM Docker host: the x86_64 Chromium browser crashed under QEMU with `uncaught target signal 11`. This setting does not resolve cross-architecture browser failures.

### Event Source Mappings
Automatically invoke Lambda from SQS queues and DynamoDB Streams.

Standard SQS mappings support up to 10,000 records per invocation. Set
`MaximumBatchingWindowInSeconds` to 1 through 300 for batch sizes above 10.
FIFO mappings support up to 10 records. The 6 MiB invocation payload limit
includes the message bodies and event metadata.

Set the SQS visibility timeout to cover the Lambda timeout and the batching
window. AWS recommends six times the Lambda timeout plus the batching window.
[AWS SQS event source mapping configuration](https://docs.aws.amazon.com/lambda/latest/dg/services-sqs-configure.html)

```bash
awslocal lambda create-event-source-mapping \
  --event-source-arn arn:aws:sqs:us-east-1:000000000000:my-queue \
  --function-name my-processor \
  --batch-size 1000 \
  --maximum-batching-window-in-seconds 1

awslocal lambda create-event-source-mapping \
  --event-source-arn arn:aws:dynamodb:us-east-1:000000000000:table/my-table/stream/2026-03-30T00:00:00.000 \
  --function-name my-stream-processor \
  --starting-position TRIM_HORIZON
```

### Environment Variables & Secrets
Pass secrets to functions via the Lambda extension. Setting one of the extension's variables (or adding its layer) turns it on for the function; see [Secrets Cache Extension](#secrets-cache-extension).

```bash
tarn lambda create \
  --name my-function \
  --runtime nodejs20.x \
  --handler index.handler \
  --zip function.zip \
  --env DB_SECRET=my-secret \
  --env PARAMETERS_SECRETS_EXTENSION_HTTP_PORT=2773
```

Inside your function:
```javascript
const secret = await fetch(
  'http://localhost:2773/secretsmanager/get?secretId=my-secret',
  { headers: { 'X-Aws-Parameters-Secrets-Token': process.env.AWS_SESSION_TOKEN } }
).then(r => r.json())
```

## Examples

### Create and Invoke (AWS SDK)

<div class="example-block">
<div class="lang">JavaScript</div>

```javascript
import { LambdaClient, CreateFunctionCommand, InvokeCommand } from "@aws-sdk/client-lambda";
import fs from "fs";

const lambda = new LambdaClient({
  endpoint: "http://127.0.0.1:4566",
  region: "us-east-1",
  credentials: { accessKeyId: "test", secretAccessKey: "test" }
});

// Create function
const createRes = await lambda.send(new CreateFunctionCommand({
  FunctionName: "my-function",
  Role: "arn:aws:iam::000000000000:role/lambda-role",
  Code: { ZipFile: fs.readFileSync("function.zip") },
  Handler: "index.handler",
  Runtime: "nodejs20.x"
}));

console.log("Created:", createRes.FunctionArn);

// Invoke
const invokeRes = await lambda.send(new InvokeCommand({
  FunctionName: "my-function",
  Payload: JSON.stringify({ hello: "world" })
}));

const result = JSON.parse(invokeRes.Payload);
console.log("Result:", result);
```
</div>

### Deploy from the CLI

::: code-group

```bash [Tarn]
tarn lambda create \
  --name my-function \
  --runtime nodejs20.x \
  --handler index.handler \
  --zip ./function.zip

tarn lambda invoke \
  --name my-function \
  --payload '{"hello":"world"}'
```

```bash [AWS CLI]
awslocal lambda create-function \
  --function-name my-function \
  --runtime nodejs20.x \
  --handler index.handler \
  --role arn:aws:iam::000000000000:role/lambda-role \
  --zip-file fileb://function.zip

awslocal lambda invoke \
  --function-name my-function \
  response.json
```

:::

### Using Terraform

<div class="example-block">
<div class="lang">HCL</div>

```hcl
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}

provider "aws" {
  region                      = "us-east-1"
  access_key                  = "test"
  secret_key                  = "test"
  skip_credentials_validation = true
  skip_metadata_api_check     = true
  skip_requesting_account_id  = true

  endpoints {
    lambda = "http://127.0.0.1:4566"
    sqs    = "http://127.0.0.1:4566"
    iam    = "http://127.0.0.1:4566"
  }
}

resource "aws_lambda_function" "example" {
  function_name = "my-function"
  role         = aws_iam_role.lambda.arn
  handler      = "index.handler"
  runtime      = "nodejs20.x"
  filename     = "function.zip"
}

resource "aws_iam_role" "lambda" {
  name = "lambda-role"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Action = "sts:AssumeRole"
      Effect = "Allow"
      Principal = { Service = "lambda.amazonaws.com" }
    }]
  })
}

resource "aws_sqs_queue" "events" {
  name = "lambda-events"
}

resource "aws_lambda_event_source_mapping" "sqs" {
  event_source_arn  = aws_sqs_queue.events.arn
  function_name     = aws_lambda_function.example.arn
  batch_size        = 10
}
```
</div>

DynamoDB stream mappings use the same `aws_lambda_event_source_mapping` resource with a DynamoDB stream ARN.

## Runtimes

Runtime images are pulled automatically on first function creation.

| Runtime | Image |
|---------|-------|
| `nodejs18.x` | `public.ecr.aws/lambda/nodejs:18` |
| `nodejs20.x` | `public.ecr.aws/lambda/nodejs:20` |
| `nodejs22.x` | `public.ecr.aws/lambda/nodejs:22` |
| `nodejs24.x` | `public.ecr.aws/lambda/nodejs:24` |
| `python3.9` — `python3.13` | `public.ecr.aws/lambda/python:*` |
| `provided.al2023` (Go, Rust) | `public.ecr.aws/lambda/provided:al2023` |
| `java11`, `java17`, `java21` | `public.ecr.aws/lambda/java:*` |
| `dotnet6`, `dotnet8` | `public.ecr.aws/lambda/dotnet:*` |
| `ruby3.2`, `ruby3.3` | `public.ecr.aws/lambda/ruby:*` |

## Secrets Cache Extension

Tarn injects a lightweight Parameters/Secrets extension into Lambda containers that use it. This matches the AWS extension API and allows `localhost:2773` lookups without any SDK changes.

A function gets the extension when any of these holds, as on AWS where only functions with the layer can reach it:

- it has the `AWS-Parameters-and-Secrets-Lambda-Extension` layer (the ARN is recognised; the layer itself isn't downloaded)
- it sets one of the extension's variables, such as `PARAMETERS_SECRETS_EXTENSION_HTTP_PORT`, `SECRETS_MANAGER_TTL` or `SSM_PARAMETER_STORE_TTL`
- Tarn was started with `--expose-secrets-proxy`, which injects it into every function

Other functions run without the extra process.

- A small proxy binary is built for Linux and mounted into Lambda containers
- The proxy listens on port `2773` inside the container
- Requests are forwarded to the host Tarn Secrets Manager endpoint

| Method | Path | Description |
|--------|------|-------------|
| `GET` | `/secretsmanager/get?secretId={id}` | Get secret value |
| `GET` | `/systemsmanager/parameters/get?name={name}` | SSM parameters (not yet implemented) |

## Known Limitations

- Function timeout maximum: 900 seconds (15 minutes)
- Memory: 128MB - 10GB in 1MB increments (full range supported)
- No Lambda@Edge (CloudFront integration)
- No weighted alias routing or account-wide concurrency quota enforcement
- Resource policies are stored for tooling; IAM authorization is not enforced
- Asynchronous retry and dead-letter policies are not emulated; acquisition waits are bounded
- `KMSKeyArn` is stored and returned, but environment variables are not encrypted with it

## See Also

- [Event Source Mappings](/services/sqs#event-source-mappings)
- [Secrets Manager Integration](/services/secrets-manager)
