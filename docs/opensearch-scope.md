# OpenSearch Service scope

Research date: 2026-11-22. This is a proposed scope. Tarn has no OpenSearch code today, and this note changes no code.

## Recommendation

Emulate Amazon OpenSearch Service managed domains with the 2021-01-01 configuration API. Back each domain with a real `opensearchproject/opensearch` container started through Tarn's existing Docker engine. Give each domain a stable endpoint served by a Tarn-owned listener that proxies to the container. Do not write a search engine in Go. Defer OpenSearch Serverless, OpenSearch Ingestion and the managed integrations.

The query DSL, analyzers, aggregations, mappings and `_bulk` semantics are the product. Any reimplementation would diverge on the first real search, and clients would notice. Moto implements the control plane only, with no data plane at all ([Moto OpenSearch](https://docs.getmoto.org/en/latest/docs/services/opensearch.html)). LocalStack runs one real cluster per domain by default ([LocalStack OpenSearch](https://docs.localstack.cloud/aws/services/opensearch/)). Tarn should take the LocalStack approach because it already runs Lambda and ECS containers.

Planned work is 12 to 19 engineering days through the dashboard phase. TLS endpoints, version upgrades and Elasticsearch engines are extra.

Be clear about who benefits. The one known consumer makes no configuration API calls in its local flow, and its services run in compose containers Tarn does not start. Until TLS lands, it gains account ownership, the dashboard and request logs, and keeps its current client profile. Projects that create or read domains with Terraform or the SDK gain the most.

## Open questions

These have recommended defaults so the work can start without blocking.

1. **Managed domains or Serverless first?** Default to managed domains. The one known consumer reads a managed domain in its deployed environments. Serverless is a different service with its own signing name, collections and policies.
2. **Is TLS in scope for the first release?** Default to no. The reference consumer's production client hardcodes `https://`, so running that client unchanged needs TLS. Its local profile already speaks plain HTTP. Decide whether running the production client path is a goal before ordering phase 5.
3. **Which host port range do domain listeners use?** Default to a configurable range that avoids LocalStack's external service port range, so both can run side by side during migration. The commonly cited default is 4510 to 4559. Confirm it on [LocalStack's networking page](https://docs.localstack.cloud/aws/customization/networking/external-port-range/) before picking numbers.
4. **Start containers eagerly at boot or on first request?** Default to eager start in phase 3 and add idle stop later. An idle OpenSearch JVM holds its heap, so idle stop matters once people run more than one domain.

## Who needs this and what Tarn adds

The reference consumer is a Java microservice stack that Tarn uses as a real-world test target, and it runs OpenSearch locally today. Its compose file starts `public.ecr.aws/opensearchproject/opensearch:1.3.13` on port 9200 with `plugins.security.disabled: true` and a 512 MiB heap. A curl container then creates the search index. Tarn's generated stack for the same project keeps that container, lowers the heap to 256 MiB and registers `http://host:9200/_cluster/health` as an infrastructure probe.

The search service has two client configurations. The `IT` and `localstack` profiles connect over plain HTTP to `url:port` with no signing. The deployed profiles build `"https://" + url + ":" + port` and sign every request with SigV4 for service `es` through `AWSRequestSigningApacheInterceptor`. Bulk ingestion signs the same way. Five Terraform environments read the domain with `data "aws_opensearch_domain"` and pass `.endpoint` to the backend services.

So docker-compose OpenSearch already works for that team. Tarn adds four things on top:

- Infrastructure code that creates or reads domains runs unchanged. Terraform's `aws_opensearch_domain` resource and data source, CDK and SDK calls all resolve against Tarn. The reference consumer only reads domains from its deployed Terraform environments. Nothing in its local setup calls the configuration API.
- Signed clients work. A client that signs with `es` reaches the domain without a separate local profile. Running the consumer's deployed profile as-is also needs TLS, which is phase 5.
- Domains belong to an account. Archive stops them, delete removes their data, and the dashboard lists their indices and request logs.
- Lambda and ECS containers that Tarn starts reach the domain through the same endpoint rewriting Tarn already does for other services. Compose containers Tarn does not start must be configured with `host.docker.internal:<port>` themselves.

If none of those matter to a project, a compose service is the cheaper answer. This scope does not try to replace that.

## AWS compatibility requirement

AWS is the behavioral reference for the configuration API. The same SDK and Terraform calls must work against AWS and Tarn after changing endpoint and credentials. Match paths, request and response fields, status transitions and error codes. For the data plane, the reference is the OpenSearch version the domain runs. Tarn proxies it and does not reinterpret requests.

No live AWS comparison has been done for this scope. Fixtures should record region, SDK or provider version, engine version and observation date.

### Configuration API contract

The API is REST with JSON bodies, signed with SigV4 service name `es`. AWS serves it at `es.<region>.amazonaws.com` ([configuration API guide](https://docs.aws.amazon.com/opensearch-service/latest/developerguide/configuration-api.html)).

| Operation | Method and path | Phase |
|---|---|---|
| CreateDomain | `POST /2021-01-01/opensearch/domain` | 1 |
| DescribeDomain | `GET /2021-01-01/opensearch/domain/{DomainName}` | 1 |
| DescribeDomains | `POST /2021-01-01/opensearch/domain-info` | 1 |
| DeleteDomain | `DELETE /2021-01-01/opensearch/domain/{DomainName}` | 1 |
| DescribeDomainConfig | `GET /2021-01-01/opensearch/domain/{DomainName}/config` | 1 |
| UpdateDomainConfig | `POST /2021-01-01/opensearch/domain/{DomainName}/config` | 1 |
| ListDomainNames | `GET /2021-01-01/domain`, optional `engineType` | 1 |
| ListVersions | `GET /2021-01-01/opensearch/versions` | 1 |
| GetCompatibleVersions | `GET /2021-01-01/opensearch/compatibleVersions?domainName=` | 1 |
| AddTags | `POST /2021-01-01/tags` | 1 |
| ListTags | `GET /2021-01-01/tags/?arn=` | 1 |
| RemoveTags | `POST /2021-01-01/tags-removal` | 1 |
| UpgradeDomain | `POST /2021-01-01/opensearch/upgradeDomain` | 5 |
| GetUpgradeStatus | `GET /2021-01-01/opensearch/upgradeDomain/{DomainName}/status` | 5 |

Paths come from the per-operation pages of the [API reference](https://docs.aws.amazon.com/opensearch-service/latest/APIReference/API_Operations.html). GetUpgradeStatus comes from [its own page](https://docs.aws.amazon.com/opensearch-service/latest/APIReference/API_GetUpgradeStatus.html). `StepStatus` is one of IN_PROGRESS, SUCCEEDED, SUCCEEDED_WITH_ISSUES or FAILED, and `UpgradeStep` one of PRE_UPGRADE_CHECK, SNAPSHOT or UPGRADE. The full API has roughly 85 actions plus about 23 for OpenSearch Ingestion. That count is a hand tally, so recheck it before quoting it. Phase 1 covers the 12 above, which match Moto's implemented set plus ListVersions.

Validation rules from [CreateDomain](https://docs.aws.amazon.com/opensearch-service/latest/APIReference/API_CreateDomain.html):

- `DomainName` is the only required field. It is 3 to 28 characters and matches `[a-z][a-z0-9\-]+`.
- `EngineVersion` matches `^Elasticsearch_[0-9]{1}\.[0-9]{1,2}$|^OpenSearch_[0-9]{1,2}\.[0-9]{1,2}$`.
- ARNs look like `arn:aws:es:us-east-1:123456789012:domain/my-domain`. `DomainId` looks like `123456789012/my-domain` ([DomainStatus](https://docs.aws.amazon.com/opensearch-service/latest/APIReference/API_DomainStatus.html)).

Error status codes are unusual and must match. `ResourceNotFoundException` returns **409**, not 404, on DescribeDomain, DeleteDomain, UpdateDomainConfig, GetCompatibleVersions and ListTags. `ResourceAlreadyExistsException`, `LimitExceededException`, `DisabledOperationException` and `InvalidTypeException` are also 409. `ValidationException` and `BaseException` are 400, and `InternalException` is 500.

### Domain status and the Terraform waiters

`DomainStatus.Endpoint` is described only as the domain-specific endpoint for index, search and upload requests. AWS examples show a bare hostname such as `search-amazonrocks-....us-east-1.es.amazonaws.com` with no scheme ([DescribeDomains](https://docs.aws.amazon.com/opensearch-service/latest/APIReference/API_DescribeDomains.html)). Clients add the scheme themselves. `Endpoints` is a map used for VPC domains, with keys such as `vpc`. `DomainProcessingStatus` takes the values Creating, Active, Modifying, UpgradingEngineVersion, UpdatingServiceSoftware, Isolated and Deleting.

The Terraform provider's `aws_opensearch_domain` resource drives the state machine. From [domain.go](https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/main/internal/service/opensearch/domain.go) and [wait.go](https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/main/internal/service/opensearch/wait.go):

- Create calls DescribeDomain to check for duplicates and then CreateDomain with tags inline. It then polls DescribeDomain until `!Processing && (Endpoint != nil || Endpoints != nil)`.
- Read calls DescribeDomain and DescribeDomainConfig. For a non-VPC domain it reads `Endpoint` and fails if `Endpoints` is set. When `VPCOptions` is present it reads `Endpoints["vpc"]` and fails if `Endpoint` or `EndpointV2` is set. Tarn must fill exactly one of them. If a user sends `VPCOptions`, Tarn either reports the endpoint under `Endpoints["vpc"]` or rejects the request. It must not echo the options and keep `Endpoint`.
- Update calls UpdateDomainConfig and waits for `!Processing`. A changed `engine_version` calls UpgradeDomain and polls GetUpgradeStatus until `StepStatus == Succeeded` on the `UPGRADE` step.
- Delete calls DeleteDomain, ignores `ResourceNotFoundException`, and waits until DescribeDomain is not found. It then requires DescribeDomainConfig to return not found three times in a row.
- Plan time calls GetCompatibleVersions when `engine_version` changes. If the call fails, Terraform logs it and does not force replacement.
- Create and update retry on a list of `ValidationException` messages, such as role propagation and "A change/update is in progress". Tarn never needs to send them.

The create and delete waiters start with a fixed 10 minute delay before their first poll, `tfresource.WithDelay(10*time.Minute)` in `wait.go`. The update waiter waits 1 minute. Tarn cannot shorten that. `terraform apply` of a new domain against Tarn will take at least 10 minutes however fast the container starts. This is a cost of using the resource, not a Tarn defect, and the service guide should say so. The data source the consumer uses has no waiter. [domain_data_source.go](https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/main/internal/service/opensearch/domain_data_source.go) calls DescribeDomain and DescribeDomainConfig and applies the same VPC and non-VPC endpoint checks. Phase 1 therefore covers it.

Proposed Tarn transitions:

1. CreateDomain stores the record and returns `Processing: true`, `Created: false`, `DomainProcessingStatus: Creating` and no endpoint.
2. When the container reports `_cluster/health` yellow or green, set `Processing: false`, `Created: true`, `Active` and `Endpoint`.
3. UpdateDomainConfig stores the new config and returns `Processing: false` straight away, unless the change needs a container restart.
4. DeleteDomain returns the final status with `Deleted: true`, removes the record, and stops the container. Later Describe and DescribeDomainConfig calls return 409 `ResourceNotFoundException`.

Terraform writes many config fields back to state even when they are empty, including `instance_type`, `zone_awareness_enabled` and `dedicated_master_type`. It also strips two default `advanced_options` values unless the user set them. Tarn should echo stored config with AWS defaults filled in. The real test is that `terraform plan` shows no changes straight after `apply`. Which defaults AWS fills in for an omitted `ClusterConfig` or `EngineVersion` is not established here and needs a fixture.

## Data plane design

The data plane is the hard part. Four constraints decide the design.

**The endpoint is a hostname.** Clients prepend `https://` or, like the reference consumer, `https://` plus a separately configured port. A path-prefixed endpoint such as `localhost:4566/opensearch/eu-west-2/my-domain` breaks every client that treats the value as a host.

**Tarn's root paths are taken.** `GET|PUT|POST|DELETE /{bucket}/{key...}` and `/{bucket}` belong to S3 in [server.go](../internal/api/server.go). `/{index}/_search`, `/{index}/_doc/{id}` and `/_bulk` all match those patterns. Data-plane traffic cannot share Tarn's main port by path.

**`*.localhost` does not resolve everywhere.** S3 virtual-host routing in [handler.go](../internal/api/s3/handler.go) accepts `{bucket}.localhost`. That works from browsers and curl, which special-case `.localhost`. Inside a container it points at the container itself. Other resolvers, the JVM on macOS among them, may not resolve it at all. That last point was not tested for this scope. LocalStack works around this with a public DNS name that resolves to 127.0.0.1. Tarn has no such name and no DNS server.

**Data-plane calls often carry no SigV4.** Without an access key, `s.hs(r)` resolves to the default account. Cognito and DynamoDB already solve this with owner lookups, `cognitoIndex` and `dynamoHS`. OpenSearch would need the same.

### Proposed design

Give each domain its own host port from a configurable range and have Tarn listen on it. Store the port in the domain record so it survives restarts. Report `Endpoint` as `localhost:<port>`. AWS never includes a port, but LocalStack's port strategy does the same thing ([LocalStack OpenSearch](https://docs.localstack.cloud/aws/services/opensearch/)). Clients that build `https://` plus the endpoint accept it.

Clients that append their own port do not. The reference consumer builds `"https://" + url + ":" + port`, so passing it `localhost:4601` produces `https://localhost:4601:443`. Such clients must take the host and the port from separate settings locally, as that consumer's local profile already does. No endpoint format fixes this short of binding port 443, which needs root on most hosts. State it as a limitation in the service guide.

The listener reverse-proxies to the container's published port. That one choice settles most of the constraints:

- The port identifies the account and domain, so unsigned requests route correctly without an owner index.
- The endpoint stays stable when Tarn recreates the container on a new ephemeral port.
- Tarn can answer 503 with a clear message while the domain is still creating, log requests to the owning account and add TLS later on the same listener.
- No route collides with S3.

Tarn accepts SigV4-signed requests and does not verify the signature, which matches its existing no-IAM-enforcement rule. It strips `Authorization` before forwarding. With the security plugin disabled, OpenSearch is expected to ignore the header anyway, but a fixture should confirm that.

Lambda and ECS containers cannot reach `localhost:<port>`. Tarn already rewrites PostgreSQL URLs in Lambda environments through `dbURLRewrites` and `rewritePostgresURL` in [container.go](../internal/engine/container.go). Add the same rewrite for values containing a known domain endpoint, turning it into `host.docker.internal:<port>`. Apply it to ECS task environments as well. Application config that fetches the endpoint at runtime from DescribeDomain inside a container still gets `localhost`. Document that as a limitation, or offer a config switch that reports `host.docker.internal` instead.

The ECS proxy transport in [ecsproxy.go](../internal/api/ecsproxy.go) sets a 10 second `ResponseHeaderTimeout`. That is too short for large `_bulk` requests and slow aggregations, so the OpenSearch listener needs its own transport with a longer or configurable timeout.

A path alias on the main port, `/_tarn/opensearch/{account}/{domain}/...`, serves the dashboard. It is not advertised as the domain endpoint.

### Alternatives rejected

- **A search engine written in Go, for example on Bleve.** Too large, and it would never match OpenSearch behavior.
- **One shared container per account with prefixed index names.** It breaks `_cat/indices`, cluster settings and per-domain engine versions. LocalStack offers a shared mode and its docs advise against it.
- **Host-header routing on the main port as the default.** The resolution problem above makes it fail for JVM clients and containers. It could be an opt-in later.
- **Publishing the container port directly as the endpoint.** Simpler, but the port changes when Tarn recreates the container. Tarn would lose request logs, startup errors and the TLS option.

### External backend mode

A domain can also point at a cluster Tarn does not manage, such as the reference consumer's compose container. Tarn still serves the control plane and the domain listener, and proxies to the configured URL. LocalStack offers the same thing as `OPENSEARCH_CUSTOM_BACKEND`. Configure it through Tarn settings or an admin API, not by overloading `DomainEndpointOptions.CustomEndpoint`, because that field means something else on AWS. This mode lets a project adopt the control plane before Tarn manages containers, so it ships in phase 2.

## Managed containers

The OpenSearch facts in this section come from a summarized read of the [OpenSearch Docker guide](https://docs.opensearch.org/latest/install-and-configure/install-opensearch/docker/), not a verbatim one. Recheck them during phase 3.

Run the image from `public.ecr.aws/opensearchproject/opensearch`, which the reference consumer already uses, rather than Docker Hub. Settings:

- `discovery.type=single-node`
- `DISABLE_SECURITY_PLUGIN=true` and `DISABLE_INSTALL_DEMO_CONFIG=true`. This also avoids the custom admin password that 2.12 and later require when the security plugin is on ([OpenSearch Docker guide](https://docs.opensearch.org/latest/install-and-configure/install-opensearch/docker/)).
- `OPENSEARCH_JAVA_OPTS` with a heap from Tarn config. Default to 512 MiB, the reference consumer's compose default.
- A named Docker volume per domain for `/usr/share/opensearch/data`.

The OpenSearch guide asks Linux hosts to set `vm.max_map_count=262144`. The reference compose stack runs on macOS without changing it. Whether single-node mode enforces the check on Linux needs a test. If it does, Tarn should report the host setting as the cause.

Map `EngineVersion` through a pinned table such as `OpenSearch_1.3` to the latest published 1.3 patch tag. ListVersions returns that table and nothing else. Reject versions outside it with `ValidationException`. `Elasticsearch_7.10` could map to an Apache-licensed Elasticsearch 7.10 image in phase 5. The `elasticsearch-oss:7.10.2` image name is from memory and needs checking. Reject other Elasticsearch versions.

[task.go](../internal/engine/task.go) already starts arbitrary images through `TaskContainerSpec`, with published ports, fixed host ports, labels, memory limits and the `host.docker.internal` host entry. Reuse it rather than extending the Lambda path. Label containers with `tarn.managed=opensearch`, account, domain and Tarn port, as Lambda containers are labelled, and sweep orphans at startup the same way.

Lifecycle rules:

- **Tarn starts.** Start containers for existing domains. Report `Processing: true` until each is healthy.
- **Tarn stops.** Stop containers and keep volumes.
- **Account archived.** Stop the account's containers.
- **Account deleted.** Remove containers and volumes.

Both archive and delete call `unload` in [accounts.go](../internal/api/accounts.go), which stops the account bundle and then calls `onRelease`. [server.go](../internal/cli/server.go) wires `onRelease` to evict the account's Lambda containers. Stopping OpenSearch containers fits there or in the bundle's stop function. `onRelease` cannot tell archive from delete, though, and `Delete` otherwise only removes the account directory. Volume removal needs a delete-specific hook, or a reason argument on `onRelease`.
- **Docker unavailable.** CreateDomain fails at once with a clear error. Leaving the domain in `Processing` would hold Terraform for its full 120 minute create timeout. This is a deliberate local exception.
- **Limits.** Cap managed domains per instance through config and return `LimitExceededException` past the cap. Each domain is a JVM with its own heap.

## Local exceptions

These differ from AWS on purpose. Document them in the service guide.

- No IAM, resource-based access policy or fine-grained access control enforcement. Store `AccessPolicies` and `AdvancedSecurityOptions` and return them, but do not enforce them. Basic-auth master users are not checked.
- Plain HTTP until phase 5.
- AWS limits some cluster APIs on managed domains. `_cluster/settings` accepts only listed properties in the flat form, and `_cat/nodeattrs` is unsupported ([supported operations](https://docs.aws.amazon.com/opensearch-service/latest/developerguide/supported-operations.html)). Tarn forwards everything.
- Instance types, node counts, EBS sizes and zone awareness are stored and echoed. They do not change the single-node container.
- Domains become active as soon as the container is healthy, much faster than AWS. Terraform's own 10 minute delay still applies.

## Repository findings

| Area | Current evidence | Gap |
|---|---|---|
| Control-plane routing | [server.go](../internal/api/server.go) registers literal versioned paths such as Lambda's `/2015-03-31/functions/...` ahead of the S3 catch-alls. | Register the `/2021-01-01/` routes the same way. `dispatchProtocolRequest` runs `ParseForm` on any unmatched POST to detect SNS. JSON bodies are safe, but add a routing test. |
| Data-plane routing | S3 owns `/{bucket}` and `/{bucket}/{key...}` for every method. Virtual hosts accept `*.localhost` only. | Data plane needs its own listeners. See the data plane design. |
| Account resolution | `s.hs(r)` uses the SigV4 access key. Cognito and DynamoDB use owner indexes. | Per-domain ports carry the account. The control plane can keep using `s.hs(r)`. |
| Containers | [task.go](../internal/engine/task.go) runs arbitrary images with ports, labels, memory and host entries. [container.go](../internal/engine/container.go) sweeps orphaned Lambda containers by label. | Add an OpenSearch label family, a sweep, volume handling and health polling. |
| Reverse proxy | [ecsproxy.go](../internal/api/ecsproxy.go) uses `httputil.ReverseProxy` with a 10 second header timeout. | Copy the pattern with a longer timeout and a per-domain listener. |
| Container reachability | Lambda gets `AWS_ENDPOINT_URL=http://host.docker.internal:<port>`. `rewritePostgresURL` rewrites database URLs. | Add a domain endpoint rewrite for Lambda and ECS environments. |
| TLS | [config.go](../internal/config/config.go) has a host and port only. Tarn serves no TLS. | Phase 5, if the open question says so. |
| Persistence | Services persist JSON snapshots through [flusher.go](../internal/persist/flusher.go). Account archive and delete share `unload` and `onRelease`. | Domain records fit the snapshot pattern. Index data lives in Docker volumes and needs a delete-only cleanup hook. |
| Service list | `healthHandler` returns a hardcoded service list. | Add `opensearch`. |
| Dashboard | Each service has a section in `ui/src/lib/components/sections/`. [dynamodb-section.svelte](../ui/src/lib/components/sections/dynamodb-section.svelte) is the closest precedent. | New section with domains, status, indices, mappings and a query console. |
| Infrastructure probes | [user_targets.go](../internal/infrastructure/user_targets.go) registers external services. The reference consumer registers OpenSearch this way today. | Managed domains should show up as infrastructure nodes without manual registration. |

## Phases and rough effort

Estimates are engineering days for one developer who knows Tarn, including review and tests. They are planning judgments, not measured.

| Phase | Work | Days |
|---|---|---|
| 0. Fixtures | Terraform resource and data source, AWS SDK v3 `@aws-sdk/client-opensearch`, `@opensearch-project/opensearch` with its SigV4 signer, and a Java `RestHighLevelClient` with the `es` interceptor like the reference consumer uses. Add them under [compatibility-test](../compatibility-test). | 1 to 2 |
| 1. Control plane | Store, the 12 phase 1 operations, validation, 409 errors, status transitions with a fake backend that becomes healthy at once, tags, ListVersions table. Pass criterion is Terraform apply then a clean plan. | 3 to 5 |
| 2. Data plane | Per-domain listeners, port allocation and persistence, proxy transport, SigV4 tolerance, request logs, external backend mode. | 2 to 3 |
| 3. Managed containers | Image table, container lifecycle through `task.go`, volumes, health-driven status, startup reconcile, orphan sweep, archive and delete hooks, Docker-absent errors, domain cap, Lambda and ECS endpoint rewrite. | 4 to 6 |
| 4. Dashboard | Domain list and detail, `_cat/indices`, mappings, document browser, query console, overview counts, infrastructure nodes. | 2 to 3 |
| 5. Optional | TLS on domain listeners with a generated local CA, 2 to 4. UpgradeDomain and GetUpgradeStatus by recreating the container on the same volume, 1 to 2. `Elasticsearch_7.10`, 1 to 2. The legacy 2015-01-01 Elasticsearch API, 1 to 2, after confirming it still exists. | 5 to 10 |

Phases 0 to 4 total 12 to 19 days. Phase 1 can ship alone for projects that only need Terraform to apply. Phases 1 and 2 together let the reference consumer attach its existing compose cluster as a domain. It gets ownership, the dashboard and request logs, but its application config does not change.

Version upgrades need a check that a 1.x data volume opens under 2.x. TLS means users import a local CA into each runtime's trust store, which for Java means a keystore step. Budget documentation time for that.

## Out of scope

- **OpenSearch Serverless.** Separate `aoss` service with collections, encryption, network and data access policies. Its protocol was not researched here. The container backend could be reused later.
- **OpenSearch Ingestion pipelines, Firehose delivery and CloudWatch Logs subscriptions to OpenSearch.** DynamoDB Streams to a Lambda that writes to a domain already works once the Lambda can reach the endpoint.
- **OpenSearch Dashboards.** Users can run it themselves against the domain endpoint.
- **Fine-grained access control enforcement**, VPC endpoints, packages, cross-cluster connections, automated snapshots, Auto-Tune, blue/green deployment behavior and service software updates.

## Documentation to update when this ships

- New `docs/services/opensearch.md` with supported operations, endpoint format, local exceptions and the Terraform 10 minute delay.
- A row in [docs/services/index.md](services/index.md).
- [ROADMAP.md](../ROADMAP.md).
