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
	cognitohandler "github.com/aircwo-systems/tarn/internal/api/cognito"
	dynamodbhandler "github.com/aircwo-systems/tarn/internal/api/dynamodb"
	ecshandler "github.com/aircwo-systems/tarn/internal/api/ecs"
	eventbridgehandler "github.com/aircwo-systems/tarn/internal/api/eventbridge"
	eventsourcehandler "github.com/aircwo-systems/tarn/internal/api/eventsource"
	iamhandler "github.com/aircwo-systems/tarn/internal/api/iam"
	kmshandler "github.com/aircwo-systems/tarn/internal/api/kms"
	lambdahandler "github.com/aircwo-systems/tarn/internal/api/lambda"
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
	ECS           *ecshandler.Handler
	StepFunctions *stepfunctionshandler.Handler
	IAM           *iamhandler.Handler
	Cognito       *cognitohandler.Handler
	KMS           *kmshandler.Handler
	Admin         *adminhandler.Handler
	// Logs is this account's CloudWatch-style logs service. It is per-account so
	// log groups (e.g. /aws/lambda/<fn>) and the account's API request log do not
	// leak across accounts.
	Logs *logssvc.Service
}

// AccountBundle pairs a HandlerSet with the stoppable services it owns.
type AccountBundle struct {
	handlers *HandlerSet
	stop     func() // stops all background workers for this account
}

// NewAccountBundle assembles an AccountBundle from a pre-built HandlerSet and a
// stop function that halts all background workers for this account.
func NewAccountBundle(hs *HandlerSet, stop func()) *AccountBundle {
	return &AccountBundle{handlers: hs, stop: stop}
}

// Handlers returns the bundle's HandlerSet. It lets callers outside this package
// (e.g. the secrets proxy wiring) reach a specific account's services, such as
// its per-account logs.
func (b *AccountBundle) Handlers() *HandlerSet { return b.handlers }

// HandlerRegistry lazily creates and caches per-account HandlerSets.
type HandlerRegistry struct {
	mu      sync.RWMutex
	bundles map[string]*AccountBundle
	factory func(accountID string) (*AccountBundle, error)

	// Account lifecycle (see accounts.go). metaMu is taken after mu when both
	// are held.
	metaMu    sync.RWMutex
	writeMu   sync.Mutex     // serialises account.json writes
	writes    sync.WaitGroup // background activity writes in flight
	metas     map[string]*accountMeta
	baseDir   string
	defaultID string
	onRelease func(accountID string)
}

// NewHandlerRegistry creates a registry backed by factory.
func NewHandlerRegistry(factory func(accountID string) (*AccountBundle, error)) *HandlerRegistry {
	return &HandlerRegistry{
		bundles: make(map[string]*AccountBundle),
		factory: factory,
	}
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
	// An archived account is never loaded; callers reject its requests.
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

// owners returns the loaded accounts whose handlers satisfy match. Every
// persisted, non-archived account is loaded at startup, so this covers all
// accounts that hold data.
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
	// mux is the route table without the logging middleware, for requests
	// Tarn sends to itself in process (an API Gateway HTTP_PROXY integration
	// whose URL is Tarn's own listener).
	mux *http.ServeMux
	// cognitoIndex maps user pool and client IDs to accounts, for Cognito
	// calls that carry no SigV4 credentials.
	cognitoIndex *cognitosvc.Index
}

// NewServer creates a new API server.
// serverWriteTimeout must outlast the longest synchronous Lambda invoke
// (15 minute function timeout) plus a cold start of up to 60 seconds.
const serverWriteTimeout = 17 * time.Minute

func NewServer(cfg *config.Config, registry *HandlerRegistry, logsSvc *logssvc.Service, collector *tracesvc.Collector) *Server {
	s := &Server{
		cfg:               cfg,
		registry:          registry,
		logsSvc:           logsSvc,
		collector:         collector,
		conns:             NewConnections(),
		ecsProxyTransport: newECSProxyTransport(),
	}

	mux := http.NewServeMux()
	s.registerRoutes(mux)
	s.mux = mux
	s.datadog = s.newDatadogMux()

	s.httpServer = &http.Server{
		Addr:    fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler: s.withLogging(mux),
		// Only the headers are time-boxed: a whole-request ReadTimeout would
		// cut large S3 uploads on slow links.
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       120 * time.Second,
	}

	return s
}

// InProcessHandler routes a request Tarn sends to itself exactly as the
// listener would (owner API, archived-account guard, Datadog intake, AWS
// protocol dispatch, then the route table), but writes no request log line
// and records no account activity, so the request is not counted twice.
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

// rejectArchived answers 403 for a request made with an archived account's
// key, other than to the paths that restore it, and reports whether it did.
func (s *Server) rejectArchived(w http.ResponseWriter, r *http.Request, accountID string) bool {
	if accountID == s.cfg.AccountID || isAccountExemptPath(r.URL.Path) || !s.registry.IsArchived(accountID) {
		return false
	}
	writeAccountArchived(w, accountID)
	log.Printf("%s %s 403 (account %s archived)", r.Method, r.URL.Path, accountID)
	return true
}

// SetConnections replaces the connection tracker. The secrets proxy starts
// before the server, so the caller creates the tracker first and hands it over.
func (s *Server) SetConnections(c *Connections) {
	if c != nil {
		s.conns = c
	}
}

// SetAWSConnections installs the protected owner API independently of account routing.
func (s *Server) SetAWSConnections(a *AWSConnections) { s.awsConnections = a }

// SetCognitoIndex attaches the pool and client index shared by every
// account's Cognito service.
func (s *Server) SetCognitoIndex(idx *cognitosvc.Index) { s.cognitoIndex = idx }

// cognitoHS resolves the HandlerSet for a Cognito API request. Public Cognito
// operations are unsigned, so the account comes from the ClientId, access
// token or pool ID in the body when the index knows it.
func (s *Server) cognitoHS(r *http.Request) *HandlerSet {
	body, err := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err == nil {
		signed := account.FromRequest(r, "") != ""
		if acct, ok := cognitohandler.ResolveAccount(s.cognitoIndex, body, signed); ok {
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
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"__type":  "InternalErrorException",
			"message": "Cognito is not configured for this account",
		})
		return
	}
	hs.Cognito.Dispatch(w, r)
}

// poolHS resolves the HandlerSet that owns a user pool, for unsigned routes
// such as JWKS that name the pool in the path.
func (s *Server) poolHS(poolID string) *HandlerSet {
	if acct, ok := s.cognitoIndex.AccountForPool(poolID); ok {
		return s.registry.get(acct)
	}
	return nil
}

// getObjectDispatch serves GET /{bucket}/{key...}: the JWKS and discovery
// documents when the first segment is a known user pool ID (pool IDs contain
// an underscore, which bucket names cannot), otherwise S3.
func (s *Server) getObjectDispatch(w http.ResponseWriter, r *http.Request) {
	if poolID := r.PathValue("bucket"); cognitosvc.IsPoolID(poolID) {
		if hs := s.poolHS(poolID); hs != nil && hs.Cognito != nil && hs.Cognito.ServeWellKnown(w, poolID, r.PathValue("key")) {
			return
		}
	}
	s.hs(r).S3.Dispatch(w, r)
}

// cognitoAdminHS resolves the account for a dashboard Cognito route: the pool
// owner when the index knows the pool, otherwise the request's account.
func (s *Server) cognitoAdminHS(r *http.Request) *HandlerSet {
	if hs := s.poolHS(r.PathValue("poolId")); hs != nil {
		return hs
	}
	return s.hs(r)
}

// dynamoHS resolves the HandlerSet for a DynamoDB request. A 12-digit access
// key names the account. Any other key (such as "dummy" from a local client)
// goes to the default account unless the tables it names are missing there
// and exactly one other account holds them all, so a client need not copy the
// infrastructure's access key to reach its tables.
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
	owners := s.registry.owners(func(h *HandlerSet) bool {
		return h.DynamoDB != nil && h.DynamoDB.HasTables(names)
	})
	if len(owners) == 1 {
		if owner := s.registry.get(owners[0]); owner != nil {
			return owner
		}
	}
	return hs
}

// gatewayHS resolves the account for an API Gateway invoke URL. API IDs are
// unique across accounts, as in AWS, so a call with no 12-digit access key (a
// browser, or a service without AWS credentials) reaches the account that owns
// the API when the request's own account does not hold it.
func (s *Server) gatewayHS(r *http.Request, has func(*HandlerSet, string) bool) *HandlerSet {
	hs := s.hs(r)
	id := r.PathValue("apiId")
	if id == "" || account.FromRequest(r, "") != "" || (hs != nil && has(hs, id)) {
		return hs
	}
	owners := s.registry.owners(func(h *HandlerSet) bool { return has(h, id) })
	if len(owners) == 1 {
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

// hs resolves the per-account HandlerSet for the incoming request.
func (s *Server) hs(r *http.Request) *HandlerSet {
	accountID := account.FromRequest(r, s.cfg.AccountID)
	hs := s.registry.get(accountID)
	if hs == nil {
		// Factory failed; fall back to the default account. Archived accounts
		// never reach here: withLogging rejects their requests first.
		return s.registry.get(s.cfg.AccountID)
	}
	return hs
}

// SetTraceStore enables ingestion of traces from externally running services.
func (s *Server) SetTraceStore(store *tracesvc.Store) { s.traceStore = store }

func (s *Server) registerRoutes(mux *http.ServeMux) {
	// Health check (global)
	mux.HandleFunc("GET /_tarn/health", s.healthHandler)
	// Telemetry — called by in-container proxies to report observability spans
	mux.HandleFunc("POST /_tarn/telemetry/db", s.telemetryDBHandler)

	// Admin routes — account-resolved so the dashboard always falls back to
	// the default account (no SigV4 from the browser), but API callers with
	// a 12-digit AKID get their own account's view.
	// Account lifecycle — global, not account-resolved.
	mux.HandleFunc("GET /_tarn/admin/accounts", s.listAccountsHandler)
	mux.HandleFunc("POST /_tarn/admin/accounts/{id}/archive", s.accountActionHandler(s.registry.Archive))
	mux.HandleFunc("POST /_tarn/admin/accounts/{id}/restore", s.accountActionHandler(s.registry.Restore))
	mux.HandleFunc("DELETE /_tarn/admin/accounts/{id}", s.accountActionHandler(s.registry.Delete))

	// Connections — global: the secrets proxy and MCP servers are per-instance.
	mux.HandleFunc("GET /_tarn/admin/connections", s.connectionsHandler)
	mux.HandleFunc("POST /_tarn/admin/mcp/heartbeat", s.mcpHeartbeatHandler)
	mux.HandleFunc("DELETE /_tarn/admin/mcp/sessions/{id}", s.mcpDisconnectHandler)

	mux.HandleFunc("GET /_tarn/admin/overview", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.Overview(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/functions/{name}/environment", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.FunctionEnvironment(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/functions/{name}/invoke", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.InvokeFunction(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/secrets/{name}/value", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.SecretValue(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/queues/{name}/messages", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.QueueMessages(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/queues/{name}/send", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.SendQueueMessage(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/queues/{name}/purge", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.PurgeQueue(w, r)
	})
	mux.HandleFunc("DELETE /_tarn/admin/queues/{name}/messages/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DeleteQueueMessage(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/queues/{name}/redrive", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedriveQueueMessages(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/dynamodb/tables/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DynamoTableDetail(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/dynamodb/tables/{name}/scan", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DynamoScan(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/dynamodb/tables/{name}/query", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DynamoQuery(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/dynamodb/tables/{name}/items/get", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DynamoGetItem(w, r)
	})
	mux.HandleFunc("PUT /_tarn/admin/dynamodb/tables/{name}/items", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DynamoPutItem(w, r)
	})
	mux.HandleFunc("PATCH /_tarn/admin/dynamodb/tables/{name}/items", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DynamoUpdateItem(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/dynamodb/tables/{name}/items/delete", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DynamoDeleteItem(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/dynamodb/tables/{name}/stream/records", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.DynamoStreamRecords(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/redis/settings", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedisViewerSettings(w, r)
	})
	mux.HandleFunc("PUT /_tarn/admin/redis/settings", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.SetRedisViewerSettings(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/redis/targets/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedisTargetDetail(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/redis/targets/{id}/scan", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedisScanKeys(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/redis/targets/{id}/keys/get", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedisGetKey(w, r)
	})
	mux.HandleFunc("PUT /_tarn/admin/redis/targets/{id}/keys", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedisSetKey(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/redis/targets/{id}/keys/mutate", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedisMutateKey(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/redis/targets/{id}/keys/delete", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedisDeleteKeys(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/redis/targets/{id}/command", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RedisExecCommand(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/sqs/disruptor", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ListDisruptorRules(w, r)
	})
	mux.HandleFunc("PUT /_tarn/admin/sqs/disruptor", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.SetDisruptorRules(w, r)
	})
	mux.HandleFunc("DELETE /_tarn/admin/sqs/disruptor", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ClearDisruptorRules(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/ecs/run-task", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RunECSTask(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/ecs/stop-task", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.StopECSTask(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/ecs/task-definitions/{family}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ECSTaskDefinition(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/ecs/environment", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ECSEnvironment(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/ecs/environment/reveal", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ECSRevealEnvironment(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/logs/groups", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.LogGroups(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/logs/groups/{name...}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.LogGroupDetail(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/logs/events-all", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.AllLogEvents(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/logs/summary", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.LogSummary(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/logs/scan", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ScanLogs(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/logs/events/{name...}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.LogEvents(w, r)
	})
	mux.HandleFunc("DELETE /_tarn/admin/logs/events/{name...}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ClearLogGroup(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/logs/prune", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.PruneLogs(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/traces/for-log", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.TracesForLog(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/traces", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.Traces(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/infrastructure", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.Infrastructure(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/infrastructure/services", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ListUserServices(w, r)
	})
	mux.HandleFunc("PUT /_tarn/admin/infrastructure/services", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.SetUserServices(w, r)
	})
	mux.HandleFunc("GET /_tarn/admin/openapi/{apiId}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.OpenAPI(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/openapi/{apiId}/try", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.TryOperation(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/chaos", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RunChaos(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/chaos/source", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.ScanChaosSource(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/eventbridge/fire", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.FireEventBridgeRule(w, r)
	})
	mux.HandleFunc("POST /_tarn/admin/eventbridge/race", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Admin.RunEventBridgeRace(w, r)
	})
	// Cognito dashboard routes resolve the pool's owner through the index, so
	// they work whichever account the dashboard has selected.
	cognitoRoute := func(serve func(*cognitohandler.Handler, http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if hs := s.cognitoAdminHS(r); hs != nil && hs.Cognito != nil {
				serve(hs.Cognito, w, r)
				return
			}
			http.NotFound(w, r)
		}
	}
	mux.HandleFunc("GET /_tarn/admin/cognito/pools/{poolId}", cognitoRoute((*cognitohandler.Handler).PoolDetail))
	mux.HandleFunc("GET /_tarn/admin/cognito/pools/{poolId}/codes", cognitoRoute((*cognitohandler.Handler).PendingCodes))
	mux.HandleFunc("GET /_tarn/admin/cognito/pools/{poolId}/users/{username}/codes", cognitoRoute((*cognitohandler.Handler).PendingCodes))
	mux.HandleFunc("POST /_tarn/admin/cognito/pools/{poolId}/users/{username}/{action}", cognitoRoute((*cognitohandler.Handler).UserAction))
	mux.HandleFunc("GET /_tarn/admin/cognito/pools/{poolId}/clients/{clientId}/secret", cognitoRoute((*cognitohandler.Handler).ClientSecret))
	mux.HandleFunc("POST /_tarn/admin/cognito/pools/{poolId}/tokens", cognitoRoute((*cognitohandler.Handler).MintTokens))
	mux.HandleFunc("POST /_tarn/admin/cognito/decode", func(w http.ResponseWriter, r *http.Request) {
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
	})
	// EventBridge JSON protocol endpoint used by dashboard and tooling to avoid
	// colliding with UI app-server root routes.
	mux.HandleFunc("POST /_tarn/events", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).EventBridge.Dispatch(w, r)
	})

	// S3 API — path-style REST XML protocol
	// POST is handled via postAccountDispatch to avoid conflict with SQS POST /{account}/{queue...}
	mux.HandleFunc("GET /_s3/{rest...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("PUT /_s3/{rest...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("HEAD /_s3/{rest...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("DELETE /_s3/{rest...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("OPTIONS /_s3/{rest...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	// Root GET is shared between S3 ListBuckets and the optional dashboard UI.
	mux.HandleFunc("GET /{$}", s.getRootDispatch)
	// Compatibility surface for AWS SDK clients using path-style S3 URLs.
	mux.HandleFunc("GET /{bucket}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("PUT /{bucket}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("DELETE /{bucket}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	// CORS preflights for browser uploads and downloads. OPTIONS / covers
	// virtual-hosted buckets ({bucket}.localhost), whose path has no bucket.
	// Browser calls to JSON-protocol APIs such as Cognito post to the root, so
	// their preflights land here too; they ask to send X-Amz-Target, which S3
	// preflights never do.
	mux.HandleFunc("OPTIONS /{$}", func(w http.ResponseWriter, r *http.Request) {
		if cognitohandler.IsPreflight(r) {
			cognitohandler.Preflight(w, r)
			return
		}
		s.hs(r).S3.Dispatch(w, r)
	})
	mux.HandleFunc("OPTIONS /{bucket}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	// Lambda 2017-10-31 concurrency endpoints — must be registered before the
	// generic S3 /{bucket}/{key...} patterns.
	mux.HandleFunc("PUT /2017-10-31/functions/{name}/concurrency", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Lambda.PutFunctionConcurrency(w, r)
	})
	mux.HandleFunc("GET /2017-10-31/functions/{name}/concurrency", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.GetFunctionConcurrency(w, r) })
	mux.HandleFunc("DELETE /2017-10-31/functions/{name}/concurrency", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Lambda.DeleteFunctionConcurrency(w, r)
	})
	// Lambda 2020-06-30 code signing config — read by TF provider v6 on every
	// aws_lambda_function refresh.
	mux.HandleFunc("GET /2020-06-30/functions/{name}/code-signing-config", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Lambda.GetFunctionCodeSigningConfig(w, r)
	})
	mux.HandleFunc("DELETE /2020-06-30/functions/{name}/code-signing-config", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).Lambda.DeleteFunctionCodeSigningConfig(w, r)
	})
	// Unemulated function sub-resources under other Lambda API date prefixes
	// answer with a JSON ResourceNotFoundException instead of falling through
	// to S3's XML NoSuchBucket, which SDKs cannot decode.
	for _, prefix := range [...]string{"2017-10-31", "2019-09-25", "2019-09-30", "2020-06-30", "2021-07-20", "2021-10-31", "2024-08-31"} {
		for _, method := range [...]string{
			http.MethodGet, http.MethodPut, http.MethodPost,
			http.MethodDelete, http.MethodPatch,
		} {
			mux.HandleFunc(method+" /"+prefix+"/functions/{name}/{subpath...}", func(w http.ResponseWriter, r *http.Request) {
				s.hs(r).Lambda.NotFound(w, r)
			})
		}
	}

	// Object-level S3 operations: /{bucket}/{key...}
	mux.HandleFunc("GET /{bucket}/{key...}", s.getObjectDispatch)
	mux.HandleFunc("PUT /{bucket}/{key...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("DELETE /{bucket}/{key...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("POST /{bucket}/{key...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })
	mux.HandleFunc("OPTIONS /{bucket}/{key...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).S3.Dispatch(w, r) })

	mux.HandleFunc("PUT /restapis/{restApiId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.PutRestAPI(w, r) })
	mux.HandleFunc("POST /apikeys", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.CreateAPIKey(w, r) })
	mux.HandleFunc("GET /apikeys", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.ListAPIKeys(w, r) })
	mux.HandleFunc("GET /apikeys/{id}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetAPIKey(w, r) })
	mux.HandleFunc("PATCH /apikeys/{id}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.UpdateAPIKey(w, r) })
	mux.HandleFunc("DELETE /apikeys/{id}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteAPIKey(w, r) })
	mux.HandleFunc("POST /usageplans", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.CreateUsagePlan(w, r) })
	mux.HandleFunc("GET /usageplans", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.ListUsagePlans(w, r) })
	mux.HandleFunc("GET /usageplans/{id}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetUsagePlan(w, r) })
	mux.HandleFunc("PATCH /usageplans/{id}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.UpdateUsagePlan(w, r) })
	mux.HandleFunc("DELETE /usageplans/{id}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteUsagePlan(w, r) })
	mux.HandleFunc("POST /usageplans/{id}/keys", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.CreateUsagePlanKey(w, r) })
	mux.HandleFunc("GET /usageplans/{id}/keys", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.ListUsagePlanKeys(w, r) })
	mux.HandleFunc("GET /usageplans/{id}/keys/{keyId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetUsagePlanKey(w, r) })
	mux.HandleFunc("DELETE /usageplans/{id}/keys/{keyId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteUsagePlanKey(w, r) })
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		mux.HandleFunc(method+" /tags/{resource...}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.Tags(w, r) })
	}

	mux.HandleFunc("PATCH /restapis/{restApiId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.PatchRestAPI(w, r) })
	mux.HandleFunc("DELETE /restapis/{restApiId}/deployments/{deploymentId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteDeployment(w, r) })
	// API Gateway v1 (REST API) — AWS-compatible management endpoints
	mux.HandleFunc("POST /restapis", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.CreateRestAPI(w, r) })
	mux.HandleFunc("GET /restapis", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.ListRestAPIs(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetRestAPI(w, r) })
	mux.HandleFunc("DELETE /restapis/{restApiId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteRestAPI(w, r) })

	mux.HandleFunc("GET /restapis/{restApiId}/resources", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.ListResources(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/resources/{resourceId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetResource(w, r) })
	mux.HandleFunc("POST /restapis/{restApiId}/resources/{parentId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.CreateResource(w, r) })
	mux.HandleFunc("DELETE /restapis/{restApiId}/resources/{resourceId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteResource(w, r) })

	mux.HandleFunc("PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.PutMethod(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetMethod(w, r) })
	mux.HandleFunc("PATCH /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.PatchMethod(w, r) })
	mux.HandleFunc("DELETE /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteMethod(w, r) })

	mux.HandleFunc("PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.PutIntegration(w, r) })
	mux.HandleFunc("PATCH /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.PatchIntegration(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetIntegration(w, r) })
	mux.HandleFunc("DELETE /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteIntegration(w, r) })

	mux.HandleFunc("PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/responses/{statusCode}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.PutMethodResponse(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/responses/{statusCode}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetMethodResponse(w, r) })

	mux.HandleFunc("PUT /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration/responses/{statusCode}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.PutIntegrationResponse(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/resources/{resourceId}/methods/{httpMethod}/integration/responses/{statusCode}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetIntegrationResponse(w, r) })

	mux.HandleFunc("POST /restapis/{restApiId}/deployments", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.CreateDeployment(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/deployments", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.ListDeployments(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/deployments/{deploymentId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetDeployment(w, r) })

	mux.HandleFunc("POST /restapis/{restApiId}/stages", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.CreateStage(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/stages", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.ListStages(w, r) })
	mux.HandleFunc("GET /restapis/{restApiId}/stages/{stageName}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.GetStage(w, r) })
	mux.HandleFunc("DELETE /restapis/{restApiId}/stages/{stageName}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGatewayV1.DeleteStage(w, r) })

	// API Gateway v1 invoke surface
	for _, method := range [...]string{
		http.MethodGet, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodHead,
	} {
		m := method
		mux.HandleFunc(m+" /_aws/execute-api/{apiId}/{stage}/{proxy...}", func(w http.ResponseWriter, r *http.Request) { s.gatewayHS(r, hasRestAPI).APIGatewayV1.Invoke(w, r) })
		mux.HandleFunc(m+" /_aws/execute-api/{apiId}/{stage}", func(w http.ResponseWriter, r *http.Request) { s.gatewayHS(r, hasRestAPI).APIGatewayV1.Invoke(w, r) })
	}

	// API Gateway v2 API — AWS-compatible endpoints
	mux.HandleFunc("POST /v2/apis", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.CreateAPI(w, r) })
	mux.HandleFunc("GET /v2/apis", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.ListAPIs(w, r) })
	mux.HandleFunc("GET /v2/apis/{apiId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.GetAPI(w, r) })
	mux.HandleFunc("PATCH /v2/apis/{apiId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.UpdateAPI(w, r) })
	mux.HandleFunc("DELETE /v2/apis/{apiId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.DeleteAPI(w, r) })
	mux.HandleFunc("DELETE /v2/apis/{apiId}/cors", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.DeleteCORSConfiguration(w, r) })

	mux.HandleFunc("POST /v2/apis/{apiId}/integrations", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.CreateIntegration(w, r) })
	mux.HandleFunc("GET /v2/apis/{apiId}/integrations", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.ListIntegrations(w, r) })
	mux.HandleFunc("GET /v2/apis/{apiId}/integrations/{integrationId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.GetIntegration(w, r) })
	mux.HandleFunc("PATCH /v2/apis/{apiId}/integrations/{integrationId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.UpdateIntegration(w, r) })
	mux.HandleFunc("DELETE /v2/apis/{apiId}/integrations/{integrationId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.DeleteIntegration(w, r) })

	mux.HandleFunc("POST /v2/apis/{apiId}/routes", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.CreateRoute(w, r) })
	mux.HandleFunc("GET /v2/apis/{apiId}/routes", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.ListRoutes(w, r) })
	mux.HandleFunc("GET /v2/apis/{apiId}/routes/{routeId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.GetRoute(w, r) })
	mux.HandleFunc("PATCH /v2/apis/{apiId}/routes/{routeId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.UpdateRoute(w, r) })
	mux.HandleFunc("DELETE /v2/apis/{apiId}/routes/{routeId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.DeleteRoute(w, r) })

	mux.HandleFunc("POST /v2/apis/{apiId}/stages", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.CreateStage(w, r) })
	mux.HandleFunc("GET /v2/apis/{apiId}/stages", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.ListStages(w, r) })
	mux.HandleFunc("GET /v2/apis/{apiId}/stages/{stageName}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.GetStage(w, r) })
	mux.HandleFunc("PATCH /v2/apis/{apiId}/stages/{stageName}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).APIGateway.UpdateStage(w, r) })
	mux.HandleFunc("DELETE /v2/apis/{apiId}/stages/{stageName}", func(w http.ResponseWriter, r *http.Request) {
		s.hs(r).APIGateway.DeleteStage(w, r)
	})

	// API Gateway invoke surface
	for _, method := range [...]string{
		http.MethodGet, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodHead,
	} {
		m := method
		mux.HandleFunc(m+" /_apigateway/{apiId}/{stage}/{proxy...}", func(w http.ResponseWriter, r *http.Request) { s.gatewayHS(r, hasHTTPAPI).APIGateway.Invoke(w, r) })
		mux.HandleFunc(m+" /_apigateway/{apiId}/{stage}", func(w http.ResponseWriter, r *http.Request) { s.gatewayHS(r, hasHTTPAPI).APIGateway.Invoke(w, r) })
	}

	// Event Source Mapping API
	mux.HandleFunc("POST /2015-03-31/event-source-mappings", func(w http.ResponseWriter, r *http.Request) { s.hs(r).EventSource.Create(w, r) })
	mux.HandleFunc("GET /2015-03-31/event-source-mappings", func(w http.ResponseWriter, r *http.Request) { s.hs(r).EventSource.List(w, r) })
	mux.HandleFunc("GET /2015-03-31/event-source-mappings/{uuid}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).EventSource.Get(w, r) })
	mux.HandleFunc("PUT /2015-03-31/event-source-mappings/{uuid}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).EventSource.Update(w, r) })
	mux.HandleFunc("DELETE /2015-03-31/event-source-mappings/{uuid}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).EventSource.Delete(w, r) })

	// Lambda API — AWS-compatible endpoints
	mux.HandleFunc("GET /2015-03-31/account-settings", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.GetAccountSettings(w, r) })
	mux.HandleFunc("POST /2015-03-31/functions", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.CreateFunction(w, r) })
	mux.HandleFunc("GET /2015-03-31/functions", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.ListFunctions(w, r) })
	mux.HandleFunc("GET /2015-03-31/functions/{name}/configuration", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.GetFunctionConfiguration(w, r) })
	mux.HandleFunc("GET /2015-03-31/functions/{name}/versions", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.ListVersionsByFunction(w, r) })
	mux.HandleFunc("POST /2015-03-31/functions/{name}/versions", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.PublishVersion(w, r) })
	mux.HandleFunc("GET /2015-03-31/functions/{name}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.GetFunction(w, r) })
	mux.HandleFunc("DELETE /2015-03-31/functions/{name}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.DeleteFunction(w, r) })
	mux.HandleFunc("PUT /2015-03-31/functions/{name}/code", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.UpdateFunctionCode(w, r) })
	mux.HandleFunc("PUT /2015-03-31/functions/{name}/configuration", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.UpdateFunctionConfiguration(w, r) })
	mux.HandleFunc("POST /2015-03-31/functions/{name}/invocations", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.Invoke(w, r) })
	// Aliases
	mux.HandleFunc("POST /2015-03-31/functions/{name}/aliases", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.CreateAlias(w, r) })
	mux.HandleFunc("GET /2015-03-31/functions/{name}/aliases/{aliasName}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.GetAlias(w, r) })
	mux.HandleFunc("GET /2015-03-31/functions/{name}/aliases", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.ListAliases(w, r) })
	mux.HandleFunc("PUT /2015-03-31/functions/{name}/aliases/{aliasName}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.UpdateAlias(w, r) })
	mux.HandleFunc("DELETE /2015-03-31/functions/{name}/aliases/{aliasName}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.DeleteAlias(w, r) })
	// Tags — legacy Tarn routes plus the AWS-standard TagResource/ListTags/
	// UntagResource routes (POST/GET/DELETE /2017-03-31/tags/{resource} and
	// the /2015-03-31/tags/{resource} alias some SDKs still emit). The
	// {resource} segment is the function ARN; handlers resolve it to the
	// bare function name.
	for _, prefix := range []string{"/2015-03-31/functions/{name}/tags", "/2015-03-31/tags/{resource...}", "/2017-03-31/tags/{resource...}"} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			mux.HandleFunc(method+" "+prefix, s.lambdaTags)
		}
	}
	// Resource policy compatibility (Terraform aws_lambda_permission)
	mux.HandleFunc("POST /2015-03-31/functions/{name}/policy", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.AddPermission(w, r) })
	mux.HandleFunc("GET /2015-03-31/functions/{name}/policy", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.GetPolicy(w, r) })
	mux.HandleFunc("DELETE /2015-03-31/functions/{name}/policy/{statementId}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.RemovePermission(w, r) })
	// Layers use a different API version from functions. Retain the old routes
	// as aliases for existing Tarn clients.
	for _, prefix := range []string{"/2018-10-31/layers", "/2015-03-31/layers"} {
		mux.HandleFunc("POST "+prefix+"/{layerName}/versions", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.PublishLayerVersion(w, r) })
		mux.HandleFunc("GET "+prefix, func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.ListLayers(w, r) })
		mux.HandleFunc("GET "+prefix+"/{layerName}/versions", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.ListLayerVersions(w, r) })
		mux.HandleFunc("GET "+prefix+"/{layerName}/versions/{version}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.GetLayerVersion(w, r) })
		mux.HandleFunc("DELETE "+prefix+"/{layerName}/versions/{version}", func(w http.ResponseWriter, r *http.Request) { s.hs(r).Lambda.DeleteLayerVersion(w, r) })
	}

	// Catch-all for Lambda function sub-resources we don't emulate.
	for _, method := range [...]string{
		http.MethodGet, http.MethodPut, http.MethodPost,
		http.MethodDelete, http.MethodPatch,
	} {
		m := method
		mux.HandleFunc(m+" /2015-03-31/functions/{name}/{subpath...}", func(w http.ResponseWriter, r *http.Request) {
			s.hs(r).Lambda.NotFound(w, r)
		})
	}

	// SQS API — POST /{accountId}/{queueName} and POST /
	mux.HandleFunc("POST /{account}/{queue}", s.postAccountDispatch)
	mux.HandleFunc("POST /", s.postRootDispatch)

	// ECS service reverse proxy — stable URLs for containers that would
	// otherwise only be reachable on an ephemeral 127.0.0.1 host port.
	s.registerECSProxyRoutes(mux)

	// Optional dashboard UI (SPA fallback for GET requests only)
	s.registerUIRoutes(mux)
}

// Start begins listening for requests.
func (s *Server) Start() error {
	log.Printf("Tarn API server listening on %s", s.httpServer.Addr)
	return s.httpServer.ListenAndServe()
}

// Shutdown gracefully stops the server and all per-account background workers.
// In-flight requests drain first so their writes land before each account's
// stop hook persists final state.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.httpServer.Shutdown(ctx)
	s.ecsProxyTransport.CloseIdleConnections()
	s.registry.StopAll()
	return err
}

// postAccountDispatch routes POST /{account}/{queue} between S3 and SQS.
func (s *Server) postAccountDispatch(w http.ResponseWriter, r *http.Request) {
	hs := s.hs(r)
	if strings.HasPrefix(r.URL.Path, "/_s3/") {
		hs.S3.Dispatch(w, r)
		return
	}
	q := r.URL.Query()
	if q.Has("uploads") || q.Has("uploadId") || q.Has("delete") {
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

func (s *Server) lambdaTags(w http.ResponseWriter, r *http.Request) {
	hs := s.hs(r)
	if strings.Contains(r.PathValue("resource"), ":event-source-mapping:") {
		hs.EventSource.Tags(w, r)
		return
	}
	switch r.Method {
	case "GET":
		hs.Lambda.ListTags(w, r)
	case "POST":
		hs.Lambda.TagResource(w, r)
	case "DELETE":
		hs.Lambda.UntagResource(w, r)
	}
}

// postRootDispatch routes AWS protocol calls on POST /.
func (s *Server) postRootDispatch(w http.ResponseWriter, r *http.Request) {
	if cognitohandler.IsCognitoRequest(r) {
		s.dispatchCognito(w, r)
		return
	}
	hs := s.hs(r)
	if secretshandler.IsSecretsManagerRequest(r) {
		hs.Secrets.Dispatch(w, r)
		return
	}
	if dynamodbhandler.IsDynamoDBRequest(r) {
		s.dynamoHS(r).DynamoDB.Dispatch(w, r)
		return
	}
	if strings.HasPrefix(r.Header.Get("X-Amz-Target"), "Logs_20140328.") {
		hs.Logs.DispatchAWS(w, r)
		return
	}
	if strings.HasPrefix(r.Header.Get("X-Amz-Target"), "AWSEvents.") {
		hs.EventBridge.Dispatch(w, r)
		return
	}
	if strings.HasPrefix(r.Header.Get("X-Amz-Target"), "AWSStepFunctions.") {
		hs.StepFunctions.Dispatch(w, r)
		return
	}
	if strings.HasPrefix(r.Header.Get("X-Amz-Target"), "AmazonSQS.") {
		hs.SQS.Dispatch(w, r)
		return
	}
	if ecshandler.IsECSRequest(r) {
		if hs.ECS == nil {
			writeECSUnconfigured(w)
			return
		}
		hs.ECS.Dispatch(w, r)
		return
	}
	if iamhandler.IsIAMRequest(r) {
		hs.IAM.Dispatch(w, r)
		return
	}
	if err := r.ParseForm(); err == nil {
		if snshandler.IsSNSRequest(r) || snshandler.IsSNSAction(r.FormValue("Action")) {
			hs.SNS.Dispatch(w, r)
			return
		}
	}
	hs.SQS.Dispatch(w, r)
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

func (s *Server) healthHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, `{"status":"running","services":["apigateway","apigatewayv2","lambda","s3","sqs","sns","dynamodb","secretsmanager","eventsource","eventbridge","ecs","stepfunctions","cognito-idp","kms"]}`)
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Owner APIs never enter AWS protocol dispatch or request telemetry. In
		// particular, adding X-Amz-Target must not bypass owner authentication.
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
		// Handlers add request-specific fields (an API Gateway proxy's
		// upstream, say) to this request's one /tarn/api line.
		ctx, fields := reqlog.WithFields(r.Context())
		r = r.WithContext(ctx)
		if h, pattern := s.datadog.Handler(r); pattern != "" {
			h.ServeHTTP(wrapped, r)
			log.Printf("%s %s %d %s", r.Method, r.URL.Path, wrapped.status, time.Since(start))
			return
		}
		// AWS JSON/query protocol clients may send service requests on non-root
		// paths when custom endpoints include path components. Route these early
		// by protocol headers/params so EventBridge (and peers) still work.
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
			// Only AWS API calls count as activity: the dashboard polls with
			// the selected account's key, which must not keep it from going stale.
			s.registry.Touch(accountID)
			// Record the request in the resolved account's own log so request
			// logs stay account-specific; fall back to the server-level logs
			// service if the account has none.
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

// isPassThroughPath reports paths whose request bodies belong to a user's
// backend: the ECS proxy and HTTP API invoke URLs. (REST API invoke URLs are
// routed below, before any form parsing.)
func isPassThroughPath(p string) bool {
	return strings.HasPrefix(p, "/_ecs/") || strings.HasPrefix(p, "/_apigateway/")
}

// isAccountExemptPath reports paths served even for an archived account's
// key: health, and the account endpoints needed to restore it.
func isAccountExemptPath(p string) bool {
	return p == "/_tarn/health" || strings.HasPrefix(p, "/_tarn/admin/accounts")
}

func wantsHTML(r *http.Request) bool {
	accept := strings.ToLower(strings.TrimSpace(r.Header.Get("Accept")))
	return strings.Contains(accept, "text/html")
}

// writeECSUnconfigured reports that no ECS handler exists for the resolved
// account, rather than letting a nil *ecshandler.Handler panic. HandlerSet.ECS
// is nil until the account bundle constructs one.
func writeECSUnconfigured(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/x-amz-json-1.1")
	w.WriteHeader(http.StatusInternalServerError)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"__type":  "ServerException",
		"message": "ECS is not configured for this account",
	})
}

// dispatchProtocolRequest routes AWS protocol requests based on headers/query
// independent of URL path. Returns true when a request was dispatched.
func (s *Server) dispatchProtocolRequest(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if isPassThroughPath(r.URL.Path) {
		// The ECS reverse proxy and API Gateway invoke routes own these
		// subtrees and must see the request untouched: r.ParseForm() below
		// would drain a form-encoded body before it reaches the backend, and
		// a request that happens to carry AWS protocol headers/params must
		// not get hijacked into SNS/DynamoDB/etc.
		return false
	}

	if cognitohandler.IsCognitoRequest(r) {
		s.dispatchCognito(w, r)
		return true
	}

	hs := s.hs(r)

	if secretshandler.IsSecretsManagerRequest(r) {
		hs.Secrets.Dispatch(w, r)
		return true
	}
	if dynamodbhandler.IsDynamoDBRequest(r) {
		s.dynamoHS(r).DynamoDB.Dispatch(w, r)
		return true
	}

	target := strings.TrimSpace(r.Header.Get("X-Amz-Target"))
	if strings.HasPrefix(target, "Logs_20140328.") {
		hs.Logs.DispatchAWS(w, r)
		return true
	}
	if strings.HasPrefix(target, "AWSEvents.") {
		hs.EventBridge.Dispatch(w, r)
		return true
	}
	if strings.HasPrefix(target, "AWSStepFunctions.") {
		hs.StepFunctions.Dispatch(w, r)
		return true
	}
	if strings.HasPrefix(target, "AmazonSQS.") {
		hs.SQS.Dispatch(w, r)
		return true
	}
	if kmshandler.IsKMSRequest(r) {
		hs.KMS.Dispatch(w, r)
		return true
	}

	if iamhandler.IsIAMRequest(r) {
		hs.IAM.Dispatch(w, r)
		return true
	}
	if ecshandler.IsECSRequest(r) {
		if hs.ECS == nil {
			writeECSUnconfigured(w)
			return true
		}
		hs.ECS.Dispatch(w, r)
		return true
	}

	// LocalStack-compatible REST invoke URL used by existing Terraform outputs.
	// Handle this before the management mux, whose resource patterns overlap it.
	if strings.HasPrefix(r.URL.Path, "/restapis/") {
		parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/restapis/"), "/", 4)
		if len(parts) >= 3 && parts[2] == "_user_request_" {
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

	if err := r.ParseForm(); err == nil && (snshandler.IsSNSRequest(r) || snshandler.IsSNSAction(r.FormValue("Action"))) {
		hs.SNS.Dispatch(w, r)
		return true
	}

	return false
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// Flush delegates to the underlying ResponseWriter if it implements http.Flusher.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack delegates to the underlying ResponseWriter if it implements
// http.Hijacker. Without this, httputil.ReverseProxy's WebSocket upgrade
// path (used by the /_ecs/ proxy in ecsproxy.go) fails outright:
// handleUpgradeResponse type-asserts the ResponseWriter it's given directly
// against http.Hijacker, and every request passes through this wrapper via
// withLogging before reaching the proxy.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("underlying ResponseWriter does not support hijacking")
	}
	return hj.Hijack()
}
