package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/account"
	adminhandler "github.com/aircwo-systems/tarn/internal/api/admin"
	apigatewayhandler "github.com/aircwo-systems/tarn/internal/api/apigateway"
	apigatewayv1handler "github.com/aircwo-systems/tarn/internal/api/apigatewayv1"
	"github.com/aircwo-systems/tarn/internal/api/awsproto"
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
	cognitosvc "github.com/aircwo-systems/tarn/internal/cognito"
	"github.com/aircwo-systems/tarn/internal/config"
	logssvc "github.com/aircwo-systems/tarn/internal/logs"
	"github.com/aircwo-systems/tarn/internal/reqlog"
	tracesvc "github.com/aircwo-systems/tarn/internal/trace"
)

// HandlerSet groups all per-account HTTP handlers.
type HandlerSet struct {
	APIGateway    *apigatewayhandler.Handler
	APIGatewayV1  *apigatewayv1handler.Handler
	Lambda        *lambdahandler.Handler
	S3            *s3handler.Handler
	SQS           *sqshandler.Handler
	SNS           *snshandler.Handler
	DynamoDB      *dynamodbhandler.Handler
	Secrets       *secretshandler.Handler
	EventSource   *eventsourcehandler.Handler
	EventBridge   *eventbridgehandler.Handler
	Pipes         *pipeshandler.Handler
	ECS           *ecshandler.Handler
	StepFunctions *stepfunctionshandler.Handler
	IAM           *iamhandler.Handler
	Cognito       *cognitohandler.Handler
	KMS           *kmshandler.Handler
	Admin         *adminhandler.Handler
	Logs          *logssvc.Service
}

// AccountBundle pairs a HandlerSet with the stoppable services it owns.
type AccountBundle struct {
	handlers *HandlerSet
	stop     func()
}

// NewAccountBundle assembles an AccountBundle from a HandlerSet and stop hook.
func NewAccountBundle(hs *HandlerSet, stop func()) *AccountBundle {
	return &AccountBundle{handlers: hs, stop: stop}
}

// Handlers returns the bundle's HandlerSet.
func (b *AccountBundle) Handlers() *HandlerSet { return b.handlers }

// HandlerRegistry lazily creates and caches per-account HandlerSets.
type HandlerRegistry struct {
	mu      sync.RWMutex
	bundles map[string]*AccountBundle
	factory func(accountID string) (*AccountBundle, error)

	metaMu    sync.RWMutex
	writeMu   sync.Mutex
	writes    sync.WaitGroup
	metas     map[string]*accountMeta
	baseDir   string
	defaultID string
	onRelease func(accountID string)
}

// NewHandlerRegistry creates a registry backed by factory.
func NewHandlerRegistry(factory func(accountID string) (*AccountBundle, error)) *HandlerRegistry {
	return &HandlerRegistry{bundles: make(map[string]*AccountBundle), factory: factory}
}

// PreInit eagerly initialises accountID and returns the bundle.
func (r *HandlerRegistry) PreInit(accountID string) (*AccountBundle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, ok := r.bundles[accountID]; ok {
		return b, nil
	}
	if r.IsArchived(accountID) {
		return nil, fmt.Errorf("account %s is archived", accountID)
	}
	b, err := r.factory(accountID)
	if err != nil {
		return nil, err
	}
	r.bundles[accountID] = b
	return b, nil
}

func (r *HandlerRegistry) get(accountID string) *HandlerSet {
	r.mu.RLock()
	b, ok := r.bundles[accountID]
	r.mu.RUnlock()
	if ok {
		return b.handlers
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, ok = r.bundles[accountID]; ok {
		return b.handlers
	}
	if r.IsArchived(accountID) {
		return nil
	}
	b, err := r.factory(accountID)
	if err != nil {
		log.Printf("[account] init failed for %s: %v", accountID, err)
		return nil
	}
	r.bundles[accountID] = b
	return b.handlers
}

func (r *HandlerRegistry) owners(match func(*HandlerSet) bool) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var ids []string
	for id, b := range r.bundles {
		if b.handlers != nil && match(b.handlers) {
			ids = append(ids, id)
		}
	}
	return ids
}

// StopAll stops all background workers across every registered account.
func (r *HandlerRegistry) StopAll() {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, b := range r.bundles {
		if b.stop != nil {
			b.stop()
		}
	}
	r.persistActivity()
}

// Server is the main Tarn API server.
type Server struct {
	cfg               *config.Config
	httpServer        *http.Server
	registry          *HandlerRegistry
	logsSvc           *logssvc.Service
	collector         *tracesvc.Collector
	traceStore        *tracesvc.Store
	datadog           *http.ServeMux
	ui                http.Handler
	conns             *Connections
	awsConnections    *AWSConnections
	ecsProxyTransport *http.Transport
	mux               *http.ServeMux
	cognitoIndex      *cognitosvc.Index
}

const serverWriteTimeout = 17 * time.Minute

// NewServer creates a new API server.
func NewServer(cfg *config.Config, registry *HandlerRegistry, logsSvc *logssvc.Service, collector *tracesvc.Collector) *Server {
	s := &Server{
		cfg: cfg, registry: registry, logsSvc: logsSvc, collector: collector,
		conns: NewConnections(), ecsProxyTransport: newECSProxyTransport(),
	}
	mux := http.NewServeMux()
	s.registerRoutes(mux)
	s.mux = mux
	s.datadog = s.newDatadogMux()
	s.httpServer = &http.Server{
		Addr:              fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler:           s.withLogging(mux),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       120 * time.Second,
	}
	return s
}

// InProcessHandler routes an in-process request without logging or touching activity.
func (s *Server) InProcessHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAWSConnectionPath(r.URL.Path) {
			s.awsConnections.ServeHTTP(w, r)
			return
		}
		if s.rejectArchived(w, r, account.FromRequest(r, s.cfg.AccountID)) {
			return
		}
		if h, pattern := s.datadog.Handler(r); pattern != "" {
			h.ServeHTTP(w, r)
			return
		}
		if !s.dispatchProtocolRequest(w, r) {
			s.mux.ServeHTTP(w, r)
		}
	})
}

func (s *Server) rejectArchived(w http.ResponseWriter, r *http.Request, accountID string) bool {
	if accountID == s.cfg.AccountID || isAccountExemptPath(r.URL.Path) || !s.registry.IsArchived(accountID) {
		return false
	}
	writeAccountArchived(w, accountID)
	log.Printf("%s %s 403 (account %s archived)", r.Method, r.URL.Path, accountID)
	return true
}

// SetConnections replaces the connection tracker.
func (s *Server) SetConnections(c *Connections) {
	if c != nil {
		s.conns = c
	}
}

// SetAWSConnections installs the protected owner API independently of account routing.
func (s *Server) SetAWSConnections(a *AWSConnections) { s.awsConnections = a }

// SetCognitoIndex attaches the shared Cognito pool/client index.
func (s *Server) SetCognitoIndex(idx *cognitosvc.Index) { s.cognitoIndex = idx }

// SetTraceStore enables ingestion of traces from externally running services.
func (s *Server) SetTraceStore(store *tracesvc.Store) { s.traceStore = store }

func (s *Server) cognitoHS(r *http.Request) *HandlerSet {
	body, err := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err == nil {
		if acct, ok := cognitohandler.ResolveAccount(s.cognitoIndex, body, account.FromRequest(r, "") != ""); ok {
			if hs := s.registry.get(acct); hs != nil {
				return hs
			}
		}
	}
	return s.hs(r)
}

func (s *Server) dispatchCognito(w http.ResponseWriter, r *http.Request) {
	hs := s.cognitoHS(r)
	if hs == nil || hs.Cognito == nil {
		awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusInternalServerError, map[string]string{
			"__type": "InternalErrorException", "message": "Cognito is not configured for this account",
		})
		return
	}
	hs.Cognito.Dispatch(w, r)
}

func (s *Server) poolHS(poolID string) *HandlerSet {
	if acct, ok := s.cognitoIndex.AccountForPool(poolID); ok {
		return s.registry.get(acct)
	}
	return nil
}

func (s *Server) getObjectDispatch(w http.ResponseWriter, r *http.Request) {
	if poolID := r.PathValue("bucket"); cognitosvc.IsPoolID(poolID) {
		if hs := s.poolHS(poolID); hs != nil && hs.Cognito != nil && hs.Cognito.ServeWellKnown(w, poolID, r.PathValue("key")) {
			return
		}
	}
	s.hs(r).S3.Dispatch(w, r)
}

func (s *Server) dynamoHS(r *http.Request) *HandlerSet {
	hs := s.hs(r)
	if account.FromRequest(r, "") != "" {
		return hs
	}
	body, err := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return hs
	}
	names := dynamodbhandler.TableNames(r.Header.Get("X-Amz-Target"), body)
	if len(names) == 0 || (hs != nil && hs.DynamoDB != nil && hs.DynamoDB.HasTables(names)) {
		return hs
	}
	if owners := s.registry.owners(func(h *HandlerSet) bool { return h.DynamoDB != nil && h.DynamoDB.HasTables(names) }); len(owners) == 1 {
		if owner := s.registry.get(owners[0]); owner != nil {
			return owner
		}
	}
	return hs
}

func (s *Server) gatewayHS(r *http.Request, has func(*HandlerSet, string) bool) *HandlerSet {
	hs := s.hs(r)
	id := r.PathValue("apiId")
	if id == "" || account.FromRequest(r, "") != "" || (hs != nil && has(hs, id)) {
		return hs
	}
	if owners := s.registry.owners(func(h *HandlerSet) bool { return has(h, id) }); len(owners) == 1 {
		if owner := s.registry.get(owners[0]); owner != nil {
			reqlog.SetAccount(r.Context(), owners[0])
			return owner
		}
	}
	return hs
}

func hasRestAPI(h *HandlerSet, id string) bool {
	return h.APIGatewayV1 != nil && h.APIGatewayV1.HasAPI(id)
}
func hasHTTPAPI(h *HandlerSet, id string) bool {
	return h.APIGateway != nil && h.APIGateway.HasAPI(id)
}

func (s *Server) hs(r *http.Request) *HandlerSet {
	if hs := s.registry.get(account.FromRequest(r, s.cfg.AccountID)); hs != nil {
		return hs
	}
	return s.registry.get(s.cfg.AccountID)
}

type routeEntry[H any] struct {
	pattern string
	fn      func(H, http.ResponseWriter, *http.Request)
}

func bindRoutes[H any](mux *http.ServeMux, resolve func(*http.Request) H, routes []routeEntry[H]) {
	for _, rt := range routes {
		mux.HandleFunc(rt.pattern, func(w http.ResponseWriter, r *http.Request) { rt.fn(resolve(r), w, r) })
	}
}

var allHTTPMethods = [...]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodHead}
var mutatingMethods = [...]string{http.MethodGet, http.MethodPut, http.MethodPost, http.MethodDelete, http.MethodPatch}

func (s *Server) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /_tarn/health", s.healthHandler)
	mux.HandleFunc("POST /_tarn/telemetry/db", s.telemetryDBHandler)

	mux.HandleFunc("GET /_tarn/admin/accounts", s.listAccountsHandler)
	mux.HandleFunc("POST /_tarn/admin/accounts/{id}/archive", s.accountActionHandler(s.registry.Archive))
	mux.HandleFunc("POST /_tarn/admin/accounts/{id}/restore", s.accountActionHandler(s.registry.Restore))
	mux.HandleFunc("DELETE /_tarn/admin/accounts/{id}", s.accountActionHandler(s.registry.Delete))

	mux.HandleFunc("GET /_tarn/admin/connections", s.connectionsHandler)
	mux.HandleFunc("POST /_tarn/admin/mcp/heartbeat", s.mcpHeartbeatHandler)
	mux.HandleFunc("DELETE /_tarn/admin/mcp/sessions/{id}", s.mcpDisconnectHandler)

	bindRoutes(mux, func(r *http.Request) *adminhandler.Handler { return s.hs(r).Admin }, []routeEntry[*adminhandler.Handler]{
		{"GET /_tarn/admin/overview", (*adminhandler.Handler).Overview},
		{"GET /_tarn/admin/functions/{name}/environment", (*adminhandler.Handler).FunctionEnvironment},
		{"POST /_tarn/admin/functions/{name}/invoke", (*adminhandler.Handler).InvokeFunction},
		{"GET /_tarn/admin/secrets/{name}/value", (*adminhandler.Handler).SecretValue},
		{"GET /_tarn/admin/queues/{name}/messages", (*adminhandler.Handler).QueueMessages},
		{"POST /_tarn/admin/queues/{name}/send", (*adminhandler.Handler).SendQueueMessage},
		{"POST /_tarn/admin/queues/{name}/purge", (*adminhandler.Handler).PurgeQueue},
		{"DELETE /_tarn/admin/queues/{name}/messages/{id}", (*adminhandler.Handler).DeleteQueueMessage},
		{"POST /_tarn/admin/queues/{name}/redrive", (*adminhandler.Handler).RedriveQueueMessages},
		{"GET /_tarn/admin/dynamodb/tables/{name}", (*adminhandler.Handler).DynamoTableDetail},
		{"POST /_tarn/admin/dynamodb/tables/{name}/scan", (*adminhandler.Handler).DynamoScan},
		{"POST /_tarn/admin/dynamodb/tables/{name}/query", (*adminhandler.Handler).DynamoQuery},
		{"POST /_tarn/admin/dynamodb/tables/{name}/items/get", (*adminhandler.Handler).DynamoGetItem},
		{"PUT /_tarn/admin/dynamodb/tables/{name}/items", (*adminhandler.Handler).DynamoPutItem},
		{"PATCH /_tarn/admin/dynamodb/tables/{name}/items", (*adminhandler.Handler).DynamoUpdateItem},
		{"POST /_tarn/admin/dynamodb/tables/{name}/items/delete", (*adminhandler.Handler).DynamoDeleteItem},
		{"GET /_tarn/admin/dynamodb/tables/{name}/stream/records", (*adminhandler.Handler).DynamoStreamRecords},
		{"GET /_tarn/admin/redis/settings", (*adminhandler.Handler).RedisViewerSettings},
		{"PUT /_tarn/admin/redis/settings", (*adminhandler.Handler).SetRedisViewerSettings},
		{"GET /_tarn/admin/redis/targets/{id}", (*adminhandler.Handler).RedisTargetDetail},
		{"POST /_tarn/admin/redis/targets/{id}/scan", (*adminhandler.Handler).RedisScanKeys},
		{"POST /_tarn/admin/redis/targets/{id}/keys/get", (*adminhandler.Handler).RedisGetKey},
		{"PUT /_tarn/admin/redis/targets/{id}/keys", (*adminhandler.Handler).RedisSetKey},
		{"POST /_tarn/admin/redis/targets/{id}/keys/mutate", (*adminhandler.Handler).RedisMutateKey},
		{"POST /_tarn/admin/redis/targets/{id}/keys/delete", (*adminhandler.Handler).RedisDeleteKeys},
		{"POST /_tarn/admin/redis/targets/{id}/command", (*adminhandler.Handler).RedisExecCommand},
		{"GET /_tarn/admin/sqs/disruptor", (*adminhandler.Handler).ListDisruptorRules},
		{"PUT /_tarn/admin/sqs/disruptor", (*adminhandler.Handler).SetDisruptorRules},
		{"DELETE /_tarn/admin/sqs/disruptor", (*adminhandler.Handler).ClearDisruptorRules},
		{"POST /_tarn/admin/ecs/run-task", (*adminhandler.Handler).RunECSTask},
		{"POST /_tarn/admin/ecs/stop-task", (*adminhandler.Handler).StopECSTask},
		{"GET /_tarn/admin/ecs/task-definitions/{family}", (*adminhandler.Handler).ECSTaskDefinition},
		{"GET /_tarn/admin/ecs/environment", (*adminhandler.Handler).ECSEnvironment},
		{"POST /_tarn/admin/ecs/environment/reveal", (*adminhandler.Handler).ECSRevealEnvironment},
		{"GET /_tarn/admin/logs/groups", (*adminhandler.Handler).LogGroups},
		{"GET /_tarn/admin/logs/groups/{name...}", (*adminhandler.Handler).LogGroupDetail},
		{"GET /_tarn/admin/logs/events-all", (*adminhandler.Handler).AllLogEvents},
		{"GET /_tarn/admin/logs/summary", (*adminhandler.Handler).LogSummary},
		{"GET /_tarn/admin/logs/scan", (*adminhandler.Handler).ScanLogs},
		{"GET /_tarn/admin/logs/events/{name...}", (*adminhandler.Handler).LogEvents},
		{"DELETE /_tarn/admin/logs/events/{name...}", (*adminhandler.Handler).ClearLogGroup},
		{"POST /_tarn/admin/logs/prune", (*adminhandler.Handler).PruneLogs},
		{"GET /_tarn/admin/traces/for-log", (*adminhandler.Handler).TracesForLog},
		{"GET /_tarn/admin/traces", (*adminhandler.Handler).Traces},
		{"GET /_tarn/admin/infrastructure", (*adminhandler.Handler).Infrastructure},
		{"GET /_tarn/admin/infrastructure/services", (*adminhandler.Handler).ListUserServices},
		{"PUT /_tarn/admin/infrastructure/services", (*adminhandler.Handler).SetUserServices},
		{"GET /_tarn/admin/openapi/{apiId}", (*adminhandler.Handler).OpenAPI},
		{"POST /_tarn/admin/openapi/{apiId}/try", (*adminhandler.Handler).TryOperation},
		{"POST /_tarn/admin/chaos", (*adminhandler.Handler).RunChaos},
		{"POST /_tarn/admin/chaos/source", (*adminhandler.Handler).ScanChaosSource},
		{"POST /_tarn/admin/eventbridge/fire", (*adminhandler.Handler).FireEventBridgeRule},
		{"POST /_tarn/admin/eventbridge/race", (*adminhandler.Handler).RunEventBridgeRace},
	})

	cognitoRoute := func(serve func(*cognitohandler.Handler, http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			hs := s.poolHS(r.PathValue("poolId"))
			if hs == nil {
				hs = s.hs(r)
			}
			if hs != nil && hs.Cognito != nil {
				serve(hs.Cognito, w, r)
				return
			}
			http.NotFound(w, r)
		}
	}
	for _, rt := range []routeEntry[*cognitohandler.Handler]{
		{"GET /_tarn/admin/cognito/pools/{poolId}", (*cognitohandler.Handler).PoolDetail},
		{"GET /_tarn/admin/cognito/pools/{poolId}/codes", (*cognitohandler.Handler).PendingCodes},
		{"GET /_tarn/admin/cognito/pools/{poolId}/users/{username}/codes", (*cognitohandler.Handler).PendingCodes},
		{"POST /_tarn/admin/cognito/pools/{poolId}/users/{username}/{action}", (*cognitohandler.Handler).UserAction},
		{"GET /_tarn/admin/cognito/pools/{poolId}/clients/{clientId}/secret", (*cognitohandler.Handler).ClientSecret},
		{"POST /_tarn/admin/cognito/pools/{poolId}/tokens", (*cognitohandler.Handler).MintTokens},
	} {
		mux.HandleFunc(rt.pattern, cognitoRoute(rt.fn))
	}
	mux.HandleFunc("POST /_tarn/admin/cognito/decode", s.cognitoDecodeHandler)
	mux.HandleFunc("POST /_tarn/events", func(w http.ResponseWriter, r *http.Request) { s.hs(r).EventBridge.Dispatch(w, r) })

	s3Dispatch := func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) }
	for _, m := range [...]string{"GET", "PUT", "HEAD", "DELETE", "OPTIONS"} {
		mux.HandleFunc(m+" /_s3/{rest...}", s3Dispatch)
	}
	mux.HandleFunc("GET /{$}", s.getRootDispatch)
	for _, m := range [...]string{"GET", "PUT", "DELETE", "OPTIONS"} {
		mux.HandleFunc(m+" /{bucket}", s3Dispatch)
	}
	mux.HandleFunc("OPTIONS /{$}", func(w http.ResponseWriter, r *http.Request) {
		if cognitohandler.IsPreflight(r) {
			cognitohandler.Preflight(w, r)
			return
		}
		s.hs(r).S3.Dispatch(w, r)
	})

	// Lambda non-2015-03-31 routes must precede the generic S3 /{bucket}/{key...} patterns.
	bindRoutes(mux, func(r *http.Request) *lambdahandler.Handler { return s.hs(r).Lambda }, []routeEntry[*lambdahandler.Handler]{
		{"PUT /2017-10-31/functions/{name}/concurrency", (*lambdahandler.Handler).PutFunctionConcurrency},
		{"GET /2017-10-31/functions/{name}/concurrency", (*lambdahandler.Handler).GetFunctionConcurrency},
		{"DELETE /2017-10-31/functions/{name}/concurrency", (*lambdahandler.Handler).DeleteFunctionConcurrency},
		{"GET /2020-06-30/functions/{name}/code-signing-config", (*lambdahandler.Handler).GetFunctionCodeSigningConfig},
		{"DELETE /2020-06-30/functions/{name}/code-signing-config", (*lambdahandler.Handler).DeleteFunctionCodeSigningConfig},
	})
	lambdaNotFound := func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.NotFound(w, r) }
	for _, prefix := range [...]string{"2015-03-31", "2017-10-31", "2019-09-25", "2019-09-30", "2020-06-30", "2021-07-20", "2021-10-31", "2024-08-31"} {
		for _, m := range mutatingMethods {
			mux.HandleFunc(m+" /"+prefix+"/functions/{name}/{subpath...}", lambdaNotFound)
		}
	}

	mux.HandleFunc("GET /{bucket}/{key...}", s.getObjectDispatch)
	for _, m := range [...]string{"PUT", "DELETE", "POST", "OPTIONS"} {
		mux.HandleFunc(m+" /{bucket}/{key...}", s3Dispatch)
	}

	bindRoutes(mux, func(r *http.Request) *apigatewayv1handler.Handler { return s.hs(r).APIGatewayV1 }, []routeEntry[*apigatewayv1handler.Handler]{
		{"POST /apikeys", (*apigatewayv1handler.Handler).CreateAPIKey},
		{"GET /apikeys", (*apigatewayv1handler.Handler).ListAPIKeys},
		{"GET /apikeys/{id}", (*apigatewayv1handler.Handler).GetAPIKey},
		{"PATCH /apikeys/{id}", (*apigatewayv1handler.Handler).UpdateAPIKey},
		{"DELETE /apikeys/{id}", (*apigatewayv1handler.Handler).DeleteAPIKey},
		{"POST /usageplans", (*apigatewayv1handler.Handler).CreateUsagePlan},
		{"GET /usageplans", (*apigatewayv1handler.Handler).ListUsagePlans},
		{"GET /usageplans/{id}", (*apigatewayv1handler.Handler).GetUsagePlan},
		{"PATCH /usageplans/{id}", (*apigatewayv1handler.Handler).UpdateUsagePlan},
		{"DELETE /usageplans/{id}", (*apigatewayv1handler.Handler).DeleteUsagePlan},
		{"POST /usageplans/{id}/keys", (*apigatewayv1handler.Handler).CreateUsagePlanKey},
		{"GET /usageplans/{id}/keys", (*apigatewayv1handler.Handler).ListUsagePlanKeys},
		{"GET /usageplans/{id}/keys/{keyId}", (*apigatewayv1handler.Handler).GetUsagePlanKey},
		{"DELETE /usageplans/{id}/keys/{keyId}", (*apigatewayv1handler.Handler).DeleteUsagePlanKey},
		{"POST /restapis", (*apigatewayv1handler.Handler).CreateRestAPI},
		{"GET /restapis", (*apigatewayv1handler.Handler).ListRestAPIs},
		{"GET /restapis/{restApiId}", (*apigatewayv1handler.Handler).GetRestAPI},
		{"PUT /restapis/{restApiId}", (*apigatewayv1handler.Handler).PutRestAPI},
		{"PATCH /restapis/{restApiId}", (*apigatewayv1handler.Handler).PatchRestAPI},
		{"DELETE /restapis/{restApiId}", (*apigatewayv1handler.Handler).DeleteRestAPI},
		{"GET /restapis/{restApiId}/resources", (*apigatewayv1handler.Handler).ListResources},
		{"GET /restapis/{restApiId}/resources/{resourceId}", (*apigatewayv1handler.Handler).GetResource},
		{"POST /restapis/{restApiId}/resources/{parentId}", (*apigatewayv1handler.Handler).CreateResource},
		{"DELETE /restapis/{restApiId}/resources/{resourceId}", (*apigatewayv1handler.Handler).DeleteResource},
		{"PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}", (*apigatewayv1handler.Handler).PutMethod},
		{"GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}", (*apigatewayv1handler.Handler).GetMethod},
		{"PATCH /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}", (*apigatewayv1handler.Handler).PatchMethod},
		{"DELETE /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}", (*apigatewayv1handler.Handler).DeleteMethod},
		{"PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration", (*apigatewayv1handler.Handler).PutIntegration},
		{"PATCH /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration", (*apigatewayv1handler.Handler).PatchIntegration},
		{"GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration", (*apigatewayv1handler.Handler).GetIntegration},
		{"DELETE /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration", (*apigatewayv1handler.Handler).DeleteIntegration},
		{"PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/responses/{statusCode}", (*apigatewayv1handler.Handler).PutMethodResponse},
		{"GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/responses/{statusCode}", (*apigatewayv1handler.Handler).GetMethodResponse},
		{"PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration/responses/{statusCode}", (*apigatewayv1handler.Handler).PutIntegrationResponse},
		{"GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration/responses/{statusCode}", (*apigatewayv1handler.Handler).GetIntegrationResponse},
		{"POST /restapis/{restApiId}/deployments", (*apigatewayv1handler.Handler).CreateDeployment},
		{"GET /restapis/{restApiId}/deployments", (*apigatewayv1handler.Handler).ListDeployments},
		{"GET /restapis/{restApiId}/deployments/{deploymentId}", (*apigatewayv1handler.Handler).GetDeployment},
		{"DELETE /restapis/{restApiId}/deployments/{deploymentId}", (*apigatewayv1handler.Handler).DeleteDeployment},
		{"POST /restapis/{restApiId}/stages", (*apigatewayv1handler.Handler).CreateStage},
		{"GET /restapis/{restApiId}/stages", (*apigatewayv1handler.Handler).ListStages},
		{"GET /restapis/{restApiId}/stages/{stageName}", (*apigatewayv1handler.Handler).GetStage},
		{"DELETE /restapis/{restApiId}/stages/{stageName}", (*apigatewayv1handler.Handler).DeleteStage},
	})

	for _, m := range [...]string{"GET", "PUT", "DELETE"} {
		mux.HandleFunc(m+" /tags/{resource...}", s.sharedTags)
	}
	mux.HandleFunc("POST /tags/{resource}", s.sharedTags)
	mux.HandleFunc("POST /tags/{prefix}/{rest...}", s.sharedTags)

	bindRoutes(mux, func(r *http.Request) *pipeshandler.Handler { return s.hs(r).Pipes }, []routeEntry[*pipeshandler.Handler]{
		{"GET /v1/pipes", (*pipeshandler.Handler).ListPipes},
		{"POST /v1/pipes/{Name}", (*pipeshandler.Handler).CreatePipe},
		{"GET /v1/pipes/{Name}", (*pipeshandler.Handler).DescribePipe},
		{"PUT /v1/pipes/{Name}", (*pipeshandler.Handler).UpdatePipe},
		{"DELETE /v1/pipes/{Name}", (*pipeshandler.Handler).DeletePipe},
		{"POST /v1/pipes/{Name}/start", (*pipeshandler.Handler).StartPipe},
		{"POST /v1/pipes/{Name}/stop", (*pipeshandler.Handler).StopPipe},
	})

	bindRoutes(mux, func(r *http.Request) *apigatewayhandler.Handler { return s.hs(r).APIGateway }, []routeEntry[*apigatewayhandler.Handler]{
		{"POST /v2/apis", (*apigatewayhandler.Handler).CreateAPI},
		{"GET /v2/apis", (*apigatewayhandler.Handler).ListAPIs},
		{"GET /v2/apis/{apiId}", (*apigatewayhandler.Handler).GetAPI},
		{"PATCH /v2/apis/{apiId}", (*apigatewayhandler.Handler).UpdateAPI},
		{"DELETE /v2/apis/{apiId}", (*apigatewayhandler.Handler).DeleteAPI},
		{"DELETE /v2/apis/{apiId}/cors", (*apigatewayhandler.Handler).DeleteCORSConfiguration},
		{"POST /v2/apis/{apiId}/integrations", (*apigatewayhandler.Handler).CreateIntegration},
		{"GET /v2/apis/{apiId}/integrations", (*apigatewayhandler.Handler).ListIntegrations},
		{"GET /v2/apis/{apiId}/integrations/{integrationId}", (*apigatewayhandler.Handler).GetIntegration},
		{"PATCH /v2/apis/{apiId}/integrations/{integrationId}", (*apigatewayhandler.Handler).UpdateIntegration},
		{"DELETE /v2/apis/{apiId}/integrations/{integrationId}", (*apigatewayhandler.Handler).DeleteIntegration},
		{"POST /v2/apis/{apiId}/routes", (*apigatewayhandler.Handler).CreateRoute},
		{"GET /v2/apis/{apiId}/routes", (*apigatewayhandler.Handler).ListRoutes},
		{"GET /v2/apis/{apiId}/routes/{routeId}", (*apigatewayhandler.Handler).GetRoute},
		{"PATCH /v2/apis/{apiId}/routes/{routeId}", (*apigatewayhandler.Handler).UpdateRoute},
		{"DELETE /v2/apis/{apiId}/routes/{routeId}", (*apigatewayhandler.Handler).DeleteRoute},
		{"POST /v2/apis/{apiId}/stages", (*apigatewayhandler.Handler).CreateStage},
		{"GET /v2/apis/{apiId}/stages", (*apigatewayhandler.Handler).ListStages},
		{"GET /v2/apis/{apiId}/stages/{stageName}", (*apigatewayhandler.Handler).GetStage},
		{"PATCH /v2/apis/{apiId}/stages/{stageName}", (*apigatewayhandler.Handler).UpdateStage},
		{"DELETE /v2/apis/{apiId}/stages/{stageName}", (*apigatewayhandler.Handler).DeleteStage},
	})

	for _, m := range allHTTPMethods {
		mux.HandleFunc(m+" /_aws/execute-api/{apiId}/{stage}/{proxy...}", func(w http.ResponseWriter, r *http.Request) { s.gatewayHS(r, hasRestAPI).APIGatewayV1.Invoke(w, r) })
		mux.HandleFunc(m+" /_aws/execute-api/{apiId}/{stage}", func(w http.ResponseWriter, r *http.Request) { s.gatewayHS(r, hasRestAPI).APIGatewayV1.Invoke(w, r) })
		mux.HandleFunc(m+" /_apigateway/{apiId}/{stage}/{proxy...}", func(w http.ResponseWriter, r *http.Request) { s.gatewayHS(r, hasHTTPAPI).APIGateway.Invoke(w, r) })
		mux.HandleFunc(m+" /_apigateway/{apiId}/{stage}", func(w http.ResponseWriter, r *http.Request) { s.gatewayHS(r, hasHTTPAPI).APIGateway.Invoke(w, r) })
	}

	bindRoutes(mux, func(r *http.Request) *eventsourcehandler.Handler { return s.hs(r).EventSource }, []routeEntry[*eventsourcehandler.Handler]{
		{"POST /2015-03-31/event-source-mappings", (*eventsourcehandler.Handler).Create},
		{"GET /2015-03-31/event-source-mappings", (*eventsourcehandler.Handler).List},
		{"GET /2015-03-31/event-source-mappings/{uuid}", (*eventsourcehandler.Handler).Get},
		{"PUT /2015-03-31/event-source-mappings/{uuid}", (*eventsourcehandler.Handler).Update},
		{"DELETE /2015-03-31/event-source-mappings/{uuid}", (*eventsourcehandler.Handler).Delete},
	})

	bindRoutes(mux, func(r *http.Request) *lambdahandler.Handler { return s.hs(r).Lambda }, []routeEntry[*lambdahandler.Handler]{
		{"GET /2015-03-31/account-settings", (*lambdahandler.Handler).GetAccountSettings},
		{"POST /2015-03-31/functions", (*lambdahandler.Handler).CreateFunction},
		{"GET /2015-03-31/functions", (*lambdahandler.Handler).ListFunctions},
		{"GET /2015-03-31/functions/{name}/configuration", (*lambdahandler.Handler).GetFunctionConfiguration},
		{"GET /2015-03-31/functions/{name}/versions", (*lambdahandler.Handler).ListVersionsByFunction},
		{"POST /2015-03-31/functions/{name}/versions", (*lambdahandler.Handler).PublishVersion},
		{"GET /2015-03-31/functions/{name}", (*lambdahandler.Handler).GetFunction},
		{"DELETE /2015-03-31/functions/{name}", (*lambdahandler.Handler).DeleteFunction},
		{"PUT /2015-03-31/functions/{name}/code", (*lambdahandler.Handler).UpdateFunctionCode},
		{"PUT /2015-03-31/functions/{name}/configuration", (*lambdahandler.Handler).UpdateFunctionConfiguration},
		{"POST /2015-03-31/functions/{name}/invocations", (*lambdahandler.Handler).Invoke},
		{"POST /2015-03-31/functions/{name}/aliases", (*lambdahandler.Handler).CreateAlias},
		{"GET /2015-03-31/functions/{name}/aliases/{aliasName}", (*lambdahandler.Handler).GetAlias},
		{"GET /2015-03-31/functions/{name}/aliases", (*lambdahandler.Handler).ListAliases},
		{"PUT /2015-03-31/functions/{name}/aliases/{aliasName}", (*lambdahandler.Handler).UpdateAlias},
		{"DELETE /2015-03-31/functions/{name}/aliases/{aliasName}", (*lambdahandler.Handler).DeleteAlias},
		{"POST /2015-03-31/functions/{name}/policy", (*lambdahandler.Handler).AddPermission},
		{"GET /2015-03-31/functions/{name}/policy", (*lambdahandler.Handler).GetPolicy},
		{"DELETE /2015-03-31/functions/{name}/policy/{statementId}", (*lambdahandler.Handler).RemovePermission},
	})
	for _, prefix := range [...]string{"/2015-03-31/functions/{name}/tags", "/2015-03-31/tags/{resource...}", "/2017-03-31/tags/{resource...}"} {
		for _, m := range [...]string{"GET", "POST", "DELETE"} {
			mux.HandleFunc(m+" "+prefix, s.lambdaTags)
		}
	}
	for _, prefix := range [...]string{"/2018-10-31/layers", "/2015-03-31/layers"} {
		bindRoutes(mux, func(r *http.Request) *lambdahandler.Handler { return s.hs(r).Lambda }, []routeEntry[*lambdahandler.Handler]{
			{"POST " + prefix + "/{layerName}/versions", (*lambdahandler.Handler).PublishLayerVersion},
			{"GET " + prefix, (*lambdahandler.Handler).ListLayers},
			{"GET " + prefix + "/{layerName}/versions", (*lambdahandler.Handler).ListLayerVersions},
			{"GET " + prefix + "/{layerName}/versions/{version}", (*lambdahandler.Handler).GetLayerVersion},
			{"DELETE " + prefix + "/{layerName}/versions/{version}", (*lambdahandler.Handler).DeleteLayerVersion},
		})
	}

	mux.HandleFunc("POST /{account}/{queue}", s.postAccountDispatch)
	mux.HandleFunc("POST /", s.postRootDispatch)

	s.registerECSProxyRoutes(mux)
	s.registerUIRoutes(mux)
}

func (s *Server) cognitoDecodeHandler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	var req struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(body, &req)
	token := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Token), "Bearer "))
	hs := s.poolHS(cognitosvc.PoolIDFromToken(token))
	if hs == nil {
		hs = s.hs(r)
	}
	if hs == nil || hs.Cognito == nil {
		http.NotFound(w, r)
		return
	}
	hs.Cognito.DecodeToken(w, r)
}

// Start begins listening for requests.
func (s *Server) Start() error {
	log.Printf("Tarn API server listening on %s", s.httpServer.Addr)
	return s.httpServer.ListenAndServe()
}

// Shutdown gracefully stops the server and all per-account background workers.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.httpServer.Shutdown(ctx)
	s.ecsProxyTransport.CloseIdleConnections()
	s.registry.StopAll()
	return err
}

func (s *Server) postAccountDispatch(w http.ResponseWriter, r *http.Request) {
	hs := s.hs(r)
	q := r.URL.Query()
	if strings.HasPrefix(r.URL.Path, "/_s3/") || q.Has("uploads") || q.Has("uploadId") || q.Has("delete") {
		hs.S3.Dispatch(w, r)
		return
	}
	hs.SQS.Dispatch(w, r)
}

func (s *Server) getRootDispatch(w http.ResponseWriter, r *http.Request) {
	if s.ui != nil && wantsHTML(r) {
		s.ui.ServeHTTP(w, r)
		return
	}
	s.hs(r).S3.Dispatch(w, r)
}

func (s *Server) sharedTags(w http.ResponseWriter, r *http.Request) {
	hs := s.hs(r)
	res := r.PathValue("resource")
	if res == "" && r.PathValue("prefix") != "" {
		res = r.PathValue("prefix") + "/" + r.PathValue("rest")
	}
	if strings.Contains(res, ":pipes:") || strings.Contains(res, "%3Apipes%3A") || strings.Contains(res, "%3apipes%3a") {
		if hs.Pipes == nil {
			http.NotFound(w, r)
			return
		}
		hs.Pipes.Tags(w, r)
		return
	}
	hs.APIGatewayV1.Tags(w, r)
}

func (s *Server) lambdaTags(w http.ResponseWriter, r *http.Request) {
	hs := s.hs(r)
	if strings.Contains(r.PathValue("resource"), ":event-source-mapping:") {
		hs.EventSource.Tags(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		hs.Lambda.ListTags(w, r)
	case http.MethodPost:
		hs.Lambda.TagResource(w, r)
	case http.MethodDelete:
		hs.Lambda.UntagResource(w, r)
	}
}

func (s *Server) postRootDispatch(w http.ResponseWriter, r *http.Request) {
	if !s.dispatchProtocolRequest(w, r) {
		s.hs(r).SQS.Dispatch(w, r)
	}
}

func (s *Server) telemetryDBHandler(w http.ResponseWriter, r *http.Request) {
	if s.collector == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var req struct {
		Name       string `json:"name"`
		DurationMs int64  `json:"durationMs"`
		Status     string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if req.Status == "" {
		req.Status = "ok"
	}
	s.collector.RecordAnon("postgres", req.Name, req.DurationMs, req.Status, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", awsproto.ContentJSON)
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `{"status":"running","services":["apigateway","apigatewayv2","lambda","s3","sqs","sns","dynamodb","secretsmanager","eventsource","eventbridge","pipes","ecs","stepfunctions","cognito-idp","kms"]}`)
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAWSConnectionPath(r.URL.Path) {
			s.awsConnections.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		accountID := account.FromRequest(r, s.cfg.AccountID)
		if s.rejectArchived(w, r, accountID) {
			return
		}
		wrapped := &statusWriter{ResponseWriter: w, status: 200}
		ctx, fields := reqlog.WithFields(r.Context())
		r = r.WithContext(ctx)
		if h, pattern := s.datadog.Handler(r); pattern != "" {
			h.ServeHTTP(wrapped, r)
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, wrapped.status, time.Since(start))
			return
		}
		if !s.dispatchProtocolRequest(wrapped, r) {
			next.ServeHTTP(wrapped, r)
		}
		duration := time.Since(start)
		target := strings.TrimSpace(r.Header.Get("X-Amz-Target"))
		extra := fields.String()
		if target != "" {
			log.Printf("%s %s %d %s target=%s%s", r.Method, r.URL.Path, wrapped.status, duration, target, extra)
		} else {
			log.Printf("%s %s %d %s%s", r.Method, r.URL.Path, wrapped.status, duration, extra)
		}
		if !strings.HasPrefix(r.URL.Path, "/_tarn/") {
			s.registry.Touch(accountID)
			logsSvc := s.logsSvc
			hs := s.hs(r)
			if served := fields.Account(); served != "" {
				hs = s.registry.get(served)
			}
			if hs != nil && hs.Logs != nil {
				logsSvc = hs.Logs
			}
			if logsSvc != nil {
				logsSvc.LogAPIRequestWithFields(r.Method, r.URL.Path, wrapped.status, duration, target, extra)
			}
		}
	})
}

func isPassThroughPath(p string) bool {
	return strings.HasPrefix(p, "/_ecs/") || strings.HasPrefix(p, "/_apigateway/")
}

func isAccountExemptPath(p string) bool {
	return p == "/_tarn/health" || strings.HasPrefix(p, "/_tarn/admin/accounts")
}

func wantsHTML(r *http.Request) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(r.Header.Get("Accept"))), "text/html")
}

func writeECSUnconfigured(w http.ResponseWriter) {
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ11, http.StatusInternalServerError, map[string]string{
		"__type": "ServerException", "message": "ECS is not configured for this account",
	})
}

func (s *Server) dispatchProtocolRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || isPassThroughPath(r.URL.Path) {
		return false
	}
	if cognitohandler.IsCognitoRequest(r) {
		s.dispatchCognito(w, r)
		return true
	}
	hs := s.hs(r)
	target := strings.TrimSpace(r.Header.Get("X-Amz-Target"))
	switch {
	case secretshandler.IsSecretsManagerRequest(r):
		hs.Secrets.Dispatch(w, r)
	case dynamodbhandler.IsDynamoDBRequest(r):
		s.dynamoHS(r).DynamoDB.Dispatch(w, r)
	case strings.HasPrefix(target, "Logs_20140328."):
		hs.Logs.DispatchAWS(w, r)
	case strings.HasPrefix(target, "AWSEvents."):
		hs.EventBridge.Dispatch(w, r)
	case strings.HasPrefix(target, "AWSStepFunctions."):
		hs.StepFunctions.Dispatch(w, r)
	case strings.HasPrefix(target, "AmazonSQS."):
		hs.SQS.Dispatch(w, r)
	case kmshandler.IsKMSRequest(r):
		hs.KMS.Dispatch(w, r)
	case iamhandler.IsIAMRequest(r):
		hs.IAM.Dispatch(w, r)
	case ecshandler.IsECSRequest(r):
		if hs.ECS == nil {
			writeECSUnconfigured(w)
		} else {
			hs.ECS.Dispatch(w, r)
		}
	default:
		if rest, ok := strings.CutPrefix(r.URL.Path, "/restapis/"); ok {
			if parts := strings.SplitN(rest, "/", 4); len(parts) >= 3 && parts[2] == "_user_request_" {
				r.SetPathValue("apiId", parts[0])
				r.SetPathValue("stage", parts[1])
				if len(parts) == 4 {
					r.SetPathValue("proxy", parts[3])
				}
				s.gatewayHS(r, hasRestAPI).APIGatewayV1.Invoke(w, r)
				return true
			}
		}
		if strings.HasPrefix(r.URL.Path, "/_tarn/") || strings.TrimSpace(r.URL.Path) == "/_tarn" {
			return false
		}
		if r.ParseForm() == nil && (snshandler.IsSNSRequest(r) || snshandler.IsSNSAction(r.FormValue("Action"))) {
			hs.SNS.Dispatch(w, r)
			return true
		}
		return false
	}
	return true
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("underlying ResponseWriter does not support hijacking")
	}
	return hj.Hijack()
}
