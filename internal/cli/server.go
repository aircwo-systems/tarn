package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/aircwo-systems/tarn/internal/api"
	adminhandler "github.com/aircwo-systems/tarn/internal/api/admin"
	apigatewayhandler "github.com/aircwo-systems/tarn/internal/api/apigateway"
	apigatewayv1handler "github.com/aircwo-systems/tarn/internal/api/apigatewayv1"
	cognitohandler "github.com/aircwo-systems/tarn/internal/api/cognito"
	dynamodbhandler "github.com/aircwo-systems/tarn/internal/api/dynamodb"
	ecshandler "github.com/aircwo-systems/tarn/internal/api/ecs"
	eventbridgehandler "github.com/aircwo-systems/tarn/internal/api/eventbridge"
	eventsourcehandler "github.com/aircwo-systems/tarn/internal/api/eventsource"
	iamhandler "github.com/aircwo-systems/tarn/internal/api/iam"
	kmshandler "github.com/aircwo-systems/tarn/internal/api/kms"
	lambdahandler "github.com/aircwo-systems/tarn/internal/api/lambda"
	pipeshandler "github.com/aircwo-systems/tarn/internal/api/pipes"
	s3handler "github.com/aircwo-systems/tarn/internal/api/s3"
	secretshandler "github.com/aircwo-systems/tarn/internal/api/secrets"
	snshandler "github.com/aircwo-systems/tarn/internal/api/sns"
	sqshandler "github.com/aircwo-systems/tarn/internal/api/sqs"
	stepfunctionshandler "github.com/aircwo-systems/tarn/internal/api/stepfunctions"
	"github.com/aircwo-systems/tarn/internal/apigateway"
	"github.com/aircwo-systems/tarn/internal/apigatewayv1"
	"github.com/aircwo-systems/tarn/internal/awsconnection"
	"github.com/aircwo-systems/tarn/internal/cli/common"
	"github.com/aircwo-systems/tarn/internal/cognito"
	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/aircwo-systems/tarn/internal/dynamodb"
	ecsservice "github.com/aircwo-systems/tarn/internal/ecs"
	"github.com/aircwo-systems/tarn/internal/engine"
	"github.com/aircwo-systems/tarn/internal/eventbridge"
	"github.com/aircwo-systems/tarn/internal/eventsource"
	"github.com/aircwo-systems/tarn/internal/infrastructure"
	"github.com/aircwo-systems/tarn/internal/kms"
	"github.com/aircwo-systems/tarn/internal/lambda"
	"github.com/aircwo-systems/tarn/internal/logs"
	"github.com/aircwo-systems/tarn/internal/pipes"
	"github.com/aircwo-systems/tarn/internal/redisviewer"
	s3store "github.com/aircwo-systems/tarn/internal/s3"
	"github.com/aircwo-systems/tarn/internal/secrets"
	"github.com/aircwo-systems/tarn/internal/secretsproxy"
	"github.com/aircwo-systems/tarn/internal/sns"
	"github.com/aircwo-systems/tarn/internal/sqs"
	stepfunctionssvc "github.com/aircwo-systems/tarn/internal/stepfunctions"
	"github.com/aircwo-systems/tarn/internal/trace"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

func buildConfig(cmd *cobra.Command) (*config.Config, error) {
	cfg := config.Default()
	cfg.LoadFromEnv()
	cfg.Version = version
	common.ApplyAddressFlags(cmd, cfg)

	flags := cmd.Flags()
	applyBool := func(name, envKey string, dst *bool) {
		if flags.Changed(name) || (envKey != "" && os.Getenv(envKey) == "") {
			if v, err := flags.GetBool(name); err == nil {
				*dst = v
			}
		}
	}
	applyStr := func(name, envKey string, dst *string, allowEmpty bool) {
		if flags.Changed(name) || (envKey != "" && os.Getenv(envKey) == "") {
			if v, err := flags.GetString(name); err == nil && (allowEmpty || v != "") {
				*dst = v
			}
		}
	}

	if v, _ := flags.GetString("data-dir"); v != "" {
		cfg.DataDir = v
	}
	applyStr("region", "", &cfg.Region, false)
	applyBool("ui", "", &cfg.UIEnabled)
	for _, flag := range []string{"redis-viewer", "rv"} {
		if flags.Changed(flag) {
			if v, err := flags.GetBool(flag); err == nil {
				cfg.RedisViewerEnabled, cfg.RedisViewerExplicit = v, true
			}
		}
	}
	if v, _ := flags.GetString("ui-dir"); v != "" {
		cfg.UIDir = v
	}
	applyBool("persist", "TARN_PERSIST", &cfg.PersistenceEnabled)
	applyBool("expose-secrets-proxy", "TARN_EXPOSE_SECRETS_PROXY", &cfg.ExposeSecretsProxy)
	applyStr("secrets-proxy-host", "TARN_SECRETS_PROXY_HOST", &cfg.SecretsProxyHost, false)
	if flags.Changed("secrets-proxy-port") || os.Getenv("TARN_SECRETS_PROXY_PORT") == "" {
		if v, err := flags.GetInt("secrets-proxy-port"); err == nil && v > 0 {
			cfg.SecretsProxyPort = v
		}
	}
	applyStr("secrets-proxy-token", "TARN_SECRETS_PROXY_TOKEN", &cfg.SecretsProxySessionToken, false)
	applyBool("secrets-proxy-require-token", "TARN_SECRETS_PROXY_REQUIRE_TOKEN", &cfg.SecretsProxyRequireToken)
	applyStr("vault-key", "", &cfg.VaultKeyPath, true)

	if err := cfg.EnsureDataDir(); err != nil {
		return nil, fmt.Errorf("failed to create data directory: %w", err)
	}
	return cfg, nil
}

func writePIDFile(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644)
}

type sharedDeps struct {
	eng           *engine.Engine
	pool          *engine.WarmPool
	traceStore    *trace.Store
	collector     *trace.Collector
	infraSvc      *infrastructure.Service
	redisSvc      *redisviewer.Service
	vault         *secrets.Vault
	cognitoIndex  *cognito.Index
	localDispatch *apigateway.LocalDispatcher
}

func initAccountBundle(acctCfg *config.Config, shared *sharedDeps) (*api.AccountBundle, error) {
	log.Printf("[account] initializing %s (data: %s)", acctCfg.AccountID, acctCfg.DataDir)
	if err := acctCfg.EnsureDataDir(); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}

	logsSvc := logs.NewService(acctCfg)
	lambdaStore := lambda.NewStore(acctCfg)
	ecsStore := ecsservice.NewStore(acctCfg)
	sqsSvc := sqs.NewService(acctCfg)
	secretsSvc := secrets.NewService(acctCfg)
	cognitoSvc := cognito.NewService(acctCfg, shared.cognitoIndex)
	kmsSvc := kms.NewService(acctCfg)
	dynamoSvc := dynamodb.NewService(acctCfg)
	s3Svc := s3store.NewService(acctCfg)

	if shared.vault != nil {
		secretsSvc.SetVault(shared.vault)
		cognitoSvc.SetVault(shared.vault)
		kmsSvc.SetVault(shared.vault)
	}

	lambdaSvc := lambda.NewService(acctCfg, lambdaStore, shared.eng, shared.pool, logsSvc)
	snsSvc := sns.NewService(acctCfg, sqsSvc, lambdaSvc)
	sqsSendFn := func(queueName, body string, attrs map[string]*types.MessageAttribute, groupId, dedupId string) (string, string, error) {
		msg, err := sqsSvc.SendMessage(queueName, body, 0, attrs, groupId, dedupId)
		if err != nil {
			return "", "", err
		}
		return msg.MessageId, msg.MD5OfBody, nil
	}
	gatewaySvc := apigateway.NewService(acctCfg, lambdaSvc, apigateway.SQSSendFunc(sqsSendFn))
	gatewayV1Svc := apigatewayv1.NewService(acctCfg, lambdaSvc, apigatewayv1.SQSSendFunc(sqsSendFn))
	esmSvc := eventsource.NewService(acctCfg, eventsource.NewStore(acctCfg), lambdaSvc, sqsSvc, dynamoSvc)
	eventbridgeSvc := eventbridge.NewService(acctCfg, eventbridge.NewStore(acctCfg), lambdaSvc)
	pipesSvc := pipes.NewService(acctCfg, pipes.NewStore(acctCfg), dynamoSvc, eventbridgeSvc, lambdaSvc)
	stepFunctionsSvc := stepfunctionssvc.NewService(acctCfg, stepfunctionssvc.NewStore(acctCfg), lambdaSvc)

	for _, s := range []struct {
		name string
		init func() error
	}{
		{"lambda", lambdaStore.Init}, {"ecs", ecsStore.Init}, {"sqs", sqsSvc.Init},
		{"secrets", secretsSvc.Init}, {"cognito", cognitoSvc.Init}, {"kms", kmsSvc.Init},
		{"dynamodb", dynamoSvc.Init}, {"sns", snsSvc.Init}, {"s3", s3Svc.Init},
		{"api gateway", gatewaySvc.Init}, {"api gateway v1", gatewayV1Svc.Init},
		{"eventsource", esmSvc.Init}, {"eventbridge", eventbridgeSvc.Init}, {"pipes", pipesSvc.Init}, {"stepfunctions", stepFunctionsSvc.Init},
	} {
		if err := s.init(); err != nil {
			return nil, fmt.Errorf("%s store: %w", s.name, err)
		}
	}

	lambdaSvc.ActivatePendingFunctions()
	ecsSvc := ecsservice.NewService(acctCfg, ecsStore)
	ecsRunner := ecsservice.NewRunner(acctCfg, ecsSvc, shared.eng, logsSvc)
	ecsRunner.SetTraceStore(shared.traceStore)
	ecsRunner.SetSecretsResolver(secretsSvc)
	ecsSvc.SetTaskDrainer(ecsRunner.DrainService)
	ecsHandler := ecshandler.NewHandler(ecsSvc)
	ecsHandler.SetTaskRunner(ecsRunner)

	cognitoSvc.SetTriggerInvoker(cognitoTriggerInvoker(lambdaSvc, shared.traceStore, shared.collector, acctCfg.AccountID))
	cognitoSvc.SetMessageEncrypter(kmsSvc.EncryptMessage)
	snsSvc.SetTraceStore(shared.traceStore)
	sqsSvc.SetTraceStore(shared.traceStore)
	gatewaySvc.SetTraceStore(shared.traceStore)
	gatewaySvc.SetCollector(shared.collector)
	gatewaySvc.SetLocalDispatcher(shared.localDispatch)
	gatewayV1Svc.SetTraceStore(shared.traceStore)
	gatewayV1Svc.SetCollector(shared.collector)
	gatewayV1Svc.SetHTTPProxy(gatewaySvc.ForwardProxyCall)
	esmSvc.SetTraceStore(shared.traceStore)
	esmSvc.SetCollector(shared.collector)
	eventbridgeSvc.SetTraceStore(shared.traceStore)
	eventbridgeSvc.SetCollector(shared.collector)
	eventbridgeSvc.SetTaskRunner(ecsRunner)
	eventbridgeSvc.SetSQSSender(sqsSvc)
	pipesSvc.SetSQSSender(sqsSvc)
	pipesSvc.SetLogsService(logsSvc)
	pipesSvc.SetTraceStore(shared.traceStore)
	pipesSvc.SetCollector(shared.collector)
	stepFunctionsSvc.SetECSTaskRunner(ecsRunner, ecsSvc)
	stepFunctionsSvc.SetTraceStore(shared.traceStore)

	s3Svc.SetQueueSender(func(arn, body string) error {
		prefix := fmt.Sprintf("arn:aws:sqs:%s:%s:", acctCfg.Region, acctCfg.AccountID)
		if !strings.HasPrefix(arn, prefix) {
			return fmt.Errorf("queue ARN must belong to this account and region")
		}
		_, err := sqsSvc.SendMessage(strings.TrimPrefix(arn, prefix), body, 0, nil, "", "")
		return err
	})
	s3Svc.SetEventCallback(func(eventName, bucket, key string, size int64, etag string) {
		notifCfg := s3Svc.GetBucketNotificationConfiguration(bucket)
		if notifCfg == nil {
			return
		}
		for _, lc := range notifCfg.LambdaConfigurations {
			if !matchesNotification(lc, eventName, key) {
				continue
			}
			corr := trace.NewCorrelationID()
			payload := buildS3EventPayload(eventName, bucket, key, size, etag, acctCfg.Region, corr)
			fnName := lc.LambdaFunctionName
			if err := lambdaSvc.Enqueue(fnName, func(ctx context.Context) {
				inv, start := shared.collector.Begin(), time.Now()
				out, err := lambdaSvc.Invoke(ctx, &types.InvokeInput{FunctionName: fnName, Payload: payload, InvocationType: "RequestResponse"})
				ms, status, spanStatus := time.Since(start).Milliseconds(), 200, "ok"
				if err != nil || (out != nil && out.FunctionError != "") {
					status, spanStatus = 500, "error"
				}
				inv.Finish(func(subSpans []trace.Span) {
					shared.traceStore.Add(&trace.Trace{
						ID: uuid.NewString()[:8], CorrelationID: corr, StartedAt: start, DurationMs: ms, Status: status,
						Spans: append([]trace.Span{
							{Kind: "s3", Name: bucket + "/" + key, Status: "ok", Meta: map[string]string{"event": eventName}},
							{Kind: "lambda", Name: fnName, DurationMs: ms, Status: spanStatus},
						}, subSpans...),
					})
				})
			}); err != nil {
				log.Printf("[s3] notification for %s/%s not delivered to %s: %v", bucket, key, fnName, err)
			}
		}
	})

	sqsSvc.Start()
	ecsRunner.Start()
	eventbridgeSvc.Start()
	pipesSvc.Start()
	esmSvc.Start()
	stepFunctionsSvc.Start()

	lh := lambdahandler.NewHandler(lambdaSvc, s3Svc)
	lh.SetTraceStore(shared.traceStore)
	lh.SetCollector(shared.collector)
	sh := secretshandler.NewHandler(acctCfg, secretsSvc)
	sh.SetCollector(shared.collector)

	adminHandler := adminhandler.NewHandler(
		acctCfg, gatewaySvc, gatewayV1Svc, lambdaSvc, logsSvc,
		sqsSvc, snsSvc, dynamoSvc, secretsSvc, shared.infraSvc,
		s3Svc, esmSvc, eventbridgeSvc, stepFunctionsSvc, shared.traceStore,
	)
	adminHandler.SetECSService(ecsSvc)
	adminHandler.SetCognitoService(cognitoSvc)
	adminHandler.SetKMSService(kmsSvc)
	adminHandler.SetPipesService(pipesSvc)
	adminHandler.SetECSTaskRunner(ecsRunner)
	adminHandler.SetRedisViewer(shared.redisSvc)

	hs := &api.HandlerSet{
		APIGateway: apigatewayhandler.NewHandler(gatewaySvc), APIGatewayV1: apigatewayv1handler.NewHandler(gatewayV1Svc),
		Lambda: lh, S3: s3handler.NewHandler(s3Svc), SQS: sqshandler.NewHandler(sqsSvc), SNS: snshandler.NewHandler(snsSvc),
		DynamoDB: dynamodbhandler.NewHandler(dynamoSvc), Secrets: sh, EventSource: eventsourcehandler.NewHandler(esmSvc),
		EventBridge: eventbridgehandler.NewHandler(eventbridgeSvc), Pipes: pipeshandler.NewHandler(pipesSvc), ECS: ecsHandler,
		StepFunctions: stepfunctionshandler.NewHandler(stepFunctionsSvc), IAM: iamhandler.NewHandler(acctCfg.AccountID),
		Cognito: cognitohandler.NewHandler(cognitoSvc), KMS: kmshandler.NewHandler(kmsSvc),
		Admin: adminHandler, Logs: logsSvc,
	}

	stop := func() {
		// Stop producers (ECS runner first to prevent reconcile), drain async Lambdas, then flush stores.
		ecsRunner.Stop()
		sqsSvc.Stop()
		esmSvc.Stop()
		pipesSvc.Stop()
		eventbridgeSvc.Stop()
		stepFunctionsSvc.Stop()
		lambdaSvc.Close()
		for _, c := range []interface{ Close() }{
			sqsSvc, snsSvc, dynamoSvc, secretsSvc, gatewaySvc, gatewayV1Svc,
			esmSvc, eventbridgeSvc, pipesSvc, stepFunctionsSvc, ecsSvc, cognitoSvc, kmsSvc,
		} {
			c.Close()
		}
	}
	return api.NewAccountBundle(hs, stop), nil
}

func startServer(cfg *config.Config) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if pidPath := cfg.PIDFilePath(); writePIDFile(pidPath) != nil {
		log.Printf("WARNING: could not write PID file %s", pidPath)
	} else {
		defer os.Remove(pidPath)
	}

	eng, err := engine.New(cfg)
	if err != nil {
		return fmt.Errorf("failed to initialize container engine: %w", err)
	}
	defer eng.Close()

	dockerPingErr := eng.Ping(ctx)
	if dockerPingErr != nil {
		log.Printf("WARNING: %v\nLambda functions requiring Docker will not work until Docker is available.", dockerPingErr)
	} else {
		if n, err := eng.SweepOrphanedLambdaContainers(ctx); err != nil {
			log.Printf("WARNING: could not sweep orphaned Lambda containers: %v", err)
		} else if n > 0 {
			log.Printf("[engine] removed %d orphaned Lambda container(s) from a Tarn that is no longer running", n)
		}
		if names, err := eng.SweepLegacyLambdaContainers(ctx); err != nil {
			log.Printf("WARNING: could not flush stopped Lambda containers: %v", err)
		} else if len(names) > 0 {
			log.Printf("[engine] flushed %d stopped Lambda container(s) left by an older Tarn version: %s", len(names), strings.Join(names, ", "))
		}
	}

	pool := engine.NewWarmPool(eng, cfg.LambdaKeepAliveMS, cfg.LambdaOverflowKeepAliveMS)
	pool.Start()

	traceStore := trace.OpenStore(cfg.DataDir)
	defer traceStore.Close()
	collector := trace.NewCollector()

	infraSvc := infrastructure.NewService(cfg.InfraProbeTargets, cfg.InfraProbeEnabled)
	if err := infraSvc.LoadUserTargets(filepath.Join(cfg.DataDir, "infra-services.json"), cfg.AccountID); err != nil {
		log.Printf("[infra] could not load registered services: %v", err)
	}
	infraSvc.Start(ctx)
	defer infraSvc.Stop()

	dockerProbe := infrastructure.ProbeResult{Name: "Docker", Kind: "docker", Host: "localhost", Status: "connected"}
	if dockerPingErr != nil {
		dockerProbe.Status, dockerProbe.Error = "unreachable", dockerPingErr.Error()
	}
	infraSvc.SetResult(dockerProbe)

	vault, err := loadServerVault(cfg)
	if err != nil {
		return err
	}
	if vault != nil {
		log.Printf("[vault] secrets encryption enabled (key: %s)", cfg.VaultKeyPath)
	}

	redisSvc := redisviewer.NewService(cfg.RedisViewerEnabled)
	if err := redisSvc.LoadState(filepath.Join(cfg.DataDir, "redis-viewer.json"), cfg.RedisViewerExplicit); err != nil {
		log.Printf("[redis-viewer] could not load state: %v", err)
	}

	shared := &sharedDeps{
		eng: eng, pool: pool, traceStore: traceStore, collector: collector,
		infraSvc: infraSvc, redisSvc: redisSvc, vault: vault,
		cognitoIndex: cognito.NewIndex(), localDispatch: apigateway.NewLocalDispatcher(cfg),
	}
	registry := api.NewHandlerRegistry(func(accountID string) (*api.AccountBundle, error) {
		return initAccountBundle(cfg.ForAccount(accountID), shared)
	})
	registry.ConfigureAccounts(cfg.DataDir, cfg.AccountID, func(accountID string) {
		if n := eng.EvictAccount(accountID); n > 0 {
			log.Printf("[account] removed %d Lambda container(s) for %s", n, accountID)
		}
	})

	defaultBundle, err := registry.PreInit(cfg.AccountID)
	if err != nil {
		return fmt.Errorf("failed to initialize default account: %w", err)
	}
	if err := preInitPersistedAccounts(cfg, registry); err != nil {
		return err
	}
	logsSvc := defaultBundle.Handlers().Logs

	conns := api.NewConnections()
	var secretsProxyServer *http.Server
	if cfg.ExposeSecretsProxy {
		logsSvc.CreateLogGroup("/tarn/secrets-proxy")
		addr, upstream, token := fmt.Sprintf("%s:%d", cfg.SecretsProxyHost, cfg.SecretsProxyPort), cfg.Endpoint(), cfg.SecretsProxySessionToken
		if token == "" {
			token = "local-dev-token"
		}
		secretsProxyServer = &http.Server{
			Addr: addr, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
			Handler: secretsproxy.NewHandler(secretsproxy.Options{
				UpstreamURL: upstream, SessionToken: token, RequireToken: cfg.SecretsProxyRequireToken,
				OnRequest: func(e secretsproxy.RequestEvent) {
					recordSecretsProxyTelemetry(logsSvc, traceStore, e)
					conns.RecordSecretsProxy(e)
				},
			}),
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("failed to start secrets proxy listener on %s: %w", addr, err)
		}
		go func() {
			log.Printf("[secrets-proxy] listening on %s, upstream: %s", addr, upstream)
			if err := secretsProxyServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Printf("[secrets-proxy] server error: %v", err)
			}
		}()
		defer func() {
			sctx, scancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer scancel()
			_ = secretsProxyServer.Shutdown(sctx)
		}()
	}

	server := api.NewServer(cfg, registry, logsSvc, collector)
	server.SetTraceStore(shared.traceStore)
	server.SetConnections(conns)
	server.SetCognitoIndex(shared.cognitoIndex)
	shared.localDispatch.SetHandler(server.InProcessHandler())
	awsConnections := api.NewAWSConnections(cfg, vault, nil)
	defer awsConnections.Close()
	server.SetAWSConnections(awsConnections)
	if available, reason := awsConnections.Availability(); available {
		fmt.Fprintln(os.Stderr, "[aws-connections] Run tarn vault unlock in another terminal to unlock AWS connections.")
	} else {
		log.Printf("[aws-connections] %s", reason)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-sigCh
		signal.Stop(sigCh)
		log.Println("\nShutting down Tarn...")
		sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer scancel()
		if secretsProxyServer != nil {
			if err := secretsProxyServer.Shutdown(sctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("[secrets-proxy] shutdown error: %v", err)
			}
		}
		_ = server.Shutdown(sctx)
		pool.Stop()
		cctx, ccancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer ccancel()
		eng.Cleanup(cctx)
		cancel()
	}()

	if err = server.Start(); errors.Is(err, http.ErrServerClosed) {
		<-shutdownDone
		return nil
	}
	return err
}

func loadServerVault(cfg *config.Config) (*secrets.Vault, error) {
	if cfg.VaultKeyPath == "" {
		return nil, nil
	}
	requiresVault, err := awsconnection.RequiresVault(cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("cannot inspect the AWS connection store: %w", err)
	}
	if requiresVault {
		if _, err := os.Stat(cfg.VaultKeyPath); err != nil {
			return nil, fmt.Errorf("AWS connections exist but their Vault key is unavailable; restore the original key at %s", cfg.VaultKeyPath)
		}
	}
	vault, err := secrets.LoadOrCreateVault(cfg.VaultKeyPath)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize vault: %w", err)
	}
	return vault, nil
}

func preInitPersistedAccounts(cfg *config.Config, registry *api.HandlerRegistry) error {
	entries, err := os.ReadDir(filepath.Join(cfg.DataDir, "accounts"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("list persisted accounts: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !validAccountDirectoryName(name) || name == cfg.AccountID || registry.IsArchived(name) {
			continue
		}
		if _, err := registry.PreInit(name); err != nil {
			return fmt.Errorf("failed to initialize account %s: %w", name, err)
		}
	}
	return nil
}

func validAccountDirectoryName(name string) bool {
	if len(name) != 12 {
		return false
	}
	for _, r := range name {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func recordSecretsProxyTelemetry(logsSvc *logs.Service, traceStore *trace.Store, event secretsproxy.RequestEvent) {
	startedAt := event.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now().UTC()
	}
	statusCode := event.StatusCode
	if statusCode == 0 {
		statusCode = http.StatusOK
	}
	secretID := event.SecretID
	if secretID == "" {
		secretID = "(missing secretId)"
	}

	if logsSvc != nil {
		level := logs.LevelINFO
		if statusCode >= 500 {
			level = logs.LevelERROR
		} else if statusCode >= 400 {
			level = logs.LevelWARN
		}
		fnName := event.FunctionName
		if fnName == "" {
			fnName = "unknown-local"
		}
		msg := fmt.Sprintf("GET /secretsmanager/get status=%d duration=%dms secretId=%s function=%s tokenValid=%t",
			statusCode, event.DurationMs, secretID, fnName, event.TokenValid)
		if event.CallerName != "" {
			msg += " caller=" + event.CallerName
		}
		if event.Error != "" {
			msg += " error=" + event.Error
		}
		logsSvc.PutLogEvents("/tarn/secrets-proxy", "requests", []logs.LogEvent{
			{Timestamp: startedAt, Message: msg, Level: level, Source: logs.SourceAPI},
		})
	}

	if traceStore != nil {
		spanStatus := trace.StatusForHTTP(statusCode)
		spanMeta := map[string]string{"source": event.Source}
		if event.FunctionName != "" {
			spanMeta["functionName"] = event.FunctionName
		}
		spans := []trace.Span{
			{Kind: "cache_extension", Name: "secrets-proxy", DurationMs: event.DurationMs, Status: spanStatus, Meta: spanMeta},
			{Kind: "secrets", Name: secretID, DurationMs: event.DurationMs, Status: spanStatus},
		}
		if event.FunctionName != "" {
			spans = append([]trace.Span{{Kind: "lambda", Name: event.FunctionName, DurationMs: event.DurationMs, Status: spanStatus, Meta: map[string]string{"source": "secrets-proxy"}}}, spans...)
		} else if event.CallerName != "" {
			meta := map[string]string{"sourceKind": event.CallerKind}
			for k, v := range map[string]string{"userAgent": event.UserAgent, "origin": event.Origin, "clientIp": event.ClientIP} {
				if v != "" {
					meta[k] = v
				}
			}
			spans = append([]trace.Span{{Kind: "external", Name: event.CallerName, Status: spanStatus, Meta: meta}}, spans...)
		}
		traceStore.Add(&trace.Trace{
			ID: uuid.NewString()[:8], StartedAt: startedAt, DurationMs: event.DurationMs,
			Status: statusCode, Method: http.MethodGet, Path: "/secretsmanager/get?secretId=" + url.QueryEscape(secretID), Spans: spans,
		})
	}
}

func matchesNotification(lc types.S3LambdaNotification, eventName, key string) bool {
	if !slices.ContainsFunc(lc.Events, func(e types.S3EventName) bool { return matchEventPattern(string(e), eventName) }) {
		return false
	}
	return (lc.FilterPrefix == "" || strings.HasPrefix(key, lc.FilterPrefix)) &&
		(lc.FilterSuffix == "" || strings.HasSuffix(key, lc.FilterSuffix))
}

func matchEventPattern(pattern, eventName string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return false
	}
	if p == "*" {
		return true
	}
	if prefix, ok := strings.CutSuffix(p, "*"); ok {
		return strings.HasPrefix(eventName, prefix)
	}
	return p == eventName
}

func buildS3EventPayload(eventName, bucket, key string, size int64, etag, region, correlationID string) []byte {
	data, _ := json.Marshal(map[string]any{
		"correlationId": correlationID,
		"Records": []any{map[string]any{
			"eventVersion": "2.1", "eventSource": "aws:s3", "awsRegion": region,
			"eventTime": time.Now().UTC().Format(time.RFC3339), "eventName": eventName, "correlationId": correlationID,
			"s3": map[string]any{
				"bucket": map[string]any{"name": bucket, "arn": "arn:aws:s3:::" + bucket},
				"object": map[string]any{"key": key, "size": size, "eTag": etag},
			},
		}},
	})
	return data
}

func displayHost(host string) string {
	if host == "" || host == "0.0.0.0" || host == "::" {
		return "localhost"
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		return "localhost"
	}
	return host
}
