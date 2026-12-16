package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/cli/common"
	"github.com/aircwo-systems/tarn/internal/engine"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/spf13/cobra"
)

const (
	kmsFlushPendingWindowDays = 7
	ecsFlushTargetPrefix      = "AmazonEC2ContainerServiceV20141113."
)

var cliHTTPClient = http.DefaultClient

type flushOptions struct {
	TagFilter, Group, AccountID            string
	DryRun, Storage, PruneLambdaContainers bool
}

type flushDockerClient interface {
	ContainerList(context.Context, client.ContainerListOptions) (client.ContainerListResult, error)
	ContainerRemove(context.Context, string, client.ContainerRemoveOptions) (client.ContainerRemoveResult, error)
	Close() error
}

var newFlushDockerClient = func() (flushDockerClient, error) { return client.New(client.FromEnv) }

type (
	ecsFlushCluster struct {
		Name        string            `json:"name"`
		Arn         string            `json:"arn"`
		ClusterName string            `json:"clusterName"`
		ClusterArn  string            `json:"clusterArn"`
		Tags        map[string]string `json:"tags"`
	}
	ecsWorkloadRef struct {
		Name              string            `json:"name"`
		Arn               string            `json:"arn"`
		Cluster           string            `json:"cluster"`
		ClusterName       string            `json:"clusterName"`
		ClusterArn        string            `json:"clusterArn"`
		TaskDefinition    string            `json:"taskDefinition"`
		TaskDefinitionArn string            `json:"taskDefinitionArn"`
		Tags              map[string]string `json:"tags"`
	}
	ecsFlushService struct {
		ecsWorkloadRef
		ServiceName string `json:"serviceName"`
		ServiceArn  string `json:"serviceArn"`
	}
	ecsFlushTask struct {
		ecsWorkloadRef
		TaskArn    string `json:"taskArn"`
		Status     string `json:"status"`
		LastStatus string `json:"lastStatus"`
		Group      string `json:"group"`
	}
	ecsFlushTaskDefinition struct {
		Name              string            `json:"name"`
		Arn               string            `json:"arn"`
		TaskDefinition    string            `json:"taskDefinition"`
		TaskDefinitionArn string            `json:"taskDefinitionArn"`
		Family            string            `json:"family"`
		Revision          int               `json:"revision"`
		Tags              map[string]string `json:"tags"`
	}
	ecsFlushOverview struct {
		Clusters        []ecsFlushCluster        `json:"clusters"`
		Services        []ecsFlushService        `json:"services"`
		Tasks           []ecsFlushTask           `json:"tasks"`
		TaskDefinitions []ecsFlushTaskDefinition `json:"taskDefinitions"`
	}
	flushGateway struct {
		APIID   string            `json:"apiId"`
		Name    string            `json:"name"`
		Tags    map[string]string `json:"tags"`
		Version string            `json:"version"`
	}
	flushNamed struct {
		Name string            `json:"name"`
		Arn  string            `json:"arn"`
		URL  string            `json:"url"`
		Tags map[string]string `json:"tags"`
	}
	flushSubscription struct {
		SubscriptionArn string `json:"subscriptionArn"`
		TopicArn        string `json:"topicArn"`
		TopicName       string `json:"topicName"`
		Protocol        string `json:"protocol"`
		Endpoint        string `json:"endpoint"`
	}
	flushMapping struct {
		UUID         string `json:"uuid"`
		QueueName    string `json:"queueName"`
		FunctionName string `json:"functionName"`
	}
	flushBucket struct {
		Name             string `json:"name"`
		Objects          int    `json:"objects"`
		TotalSize        int64  `json:"totalSize"`
		HasNotifications bool   `json:"hasNotifications"`
	}
	eventBridgeFlushTarget struct {
		ID  string `json:"id"`
		Arn string `json:"arn"`
	}
	eventBridgeFlushRule struct {
		Name         string                   `json:"name"`
		EventBusName string                   `json:"eventBusName"`
		Targets      []eventBridgeFlushTarget `json:"targets"`
	}
	eventBridgeFlushPipe struct {
		Name        string            `json:"name"`
		SourceTable string            `json:"sourceTable"`
		TargetBus   string            `json:"targetBus"`
		Tags        map[string]string `json:"tags"`
	}
	cognitoFlushPool struct {
		ID   string            `json:"id"`
		Name string            `json:"name"`
		Tags map[string]string `json:"tags"`
	}
	dynamodbFlushTable struct {
		Name      string `json:"name"`
		ItemCount int64  `json:"itemCount"`
	}
	kmsFlushKeyRef struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
		ID   string `json:"id"`
	}
	kmsFlushKey struct {
		ID          string            `json:"id"`
		Description string            `json:"description"`
		State       string            `json:"state"`
		Manager     string            `json:"manager"`
		Aliases     []string          `json:"aliases"`
		Tags        map[string]string `json:"tags"`
		UsedBy      []kmsFlushKeyRef  `json:"usedBy"`
	}
	flushOverview struct {
		Gateways            []flushGateway           `json:"gateways"`
		Functions           []flushNamed             `json:"functions"`
		Queues              []flushNamed             `json:"queues"`
		Topics              []flushNamed             `json:"topics"`
		Subscriptions       []flushSubscription      `json:"subscriptions"`
		Secrets             []flushNamed             `json:"secrets"`
		EventSourceMappings []flushMapping           `json:"eventSourceMappings"`
		EventBridgeRules    []eventBridgeFlushRule   `json:"eventBridgeRules"`
		EventBuses          []flushNamed             `json:"eventBuses"`
		EventBridgePipes    []eventBridgeFlushPipe   `json:"eventBridgePipes"`
		Buckets             []flushBucket            `json:"buckets"`
		StateMachines       []flushNamed             `json:"stateMachines"`
		CognitoPools        []cognitoFlushPool       `json:"cognitoPools"`
		DynamoDBTables      []dynamodbFlushTable     `json:"dynamodbTables"`
		KMSKeys             []kmsFlushKey            `json:"kmsKeys"`
		ECS                 *ecsFlushOverview        `json:"ecs,omitempty"`
		ECSClusters         []ecsFlushCluster        `json:"ecsClusters"`
		ECSServices         []ecsFlushService        `json:"ecsServices"`
		ECSTasks            []ecsFlushTask           `json:"ecsTasks"`
		ECSTaskDefinitions  []ecsFlushTaskDefinition `json:"ecsTaskDefinitions"`
	}
)

func (c ecsFlushCluster) name() string { return firstNonEmpty(c.Name, c.ClusterName) }
func (c ecsFlushCluster) ref() string {
	return firstNonEmpty(c.Arn, c.ClusterArn, c.Name, c.ClusterName)
}
func (w ecsWorkloadRef) clusterRef() string {
	return firstNonEmpty(w.Cluster, w.ClusterArn, w.ClusterName)
}
func (w ecsWorkloadRef) tdRef() string { return firstNonEmpty(w.TaskDefinition, w.TaskDefinitionArn) }
func (s ecsFlushService) name() string { return firstNonEmpty(s.Name, s.ServiceName) }
func (s ecsFlushService) ref() string {
	return firstNonEmpty(s.Arn, s.ServiceArn, s.Name, s.ServiceName)
}
func (t ecsFlushTask) name() string   { return firstNonEmpty(t.Name, t.Arn, t.TaskArn) }
func (t ecsFlushTask) ref() string    { return firstNonEmpty(t.Arn, t.TaskArn, t.Name) }
func (t ecsFlushTask) status() string { return firstNonEmpty(t.LastStatus, t.Status) }
func (td ecsFlushTaskDefinition) name() string {
	return firstNonEmpty(td.Name, td.Family, td.TaskDefinition, td.TaskDefinitionArn, td.Arn)
}
func (td ecsFlushTaskDefinition) ref() string {
	if r := firstNonEmpty(td.Arn, td.TaskDefinitionArn, td.TaskDefinition); r != "" {
		return r
	}
	if td.Family != "" && td.Revision > 0 {
		return fmt.Sprintf("%s:%d", td.Family, td.Revision)
	}
	return td.Family
}

func newFlushCmd() *cobra.Command {
	var opts flushOptions
	cmd := &cobra.Command{
		Use:   "flush",
		Short: "Delete provisioned resources from the current Tarn instance",
		Long: `Flush deletes provisioned API Gateways, Lambda functions, SQS queues, SNS topics, event source mappings,
EventBridge rules, buses and pipes, Step Functions state machines, ECS resources, Secrets Manager secrets and Cognito user pools
from the current Tarn instance. Customer managed KMS keys are scheduled for deletion (7 days) once nothing
left behind uses them.

Use --tag to scope deletion to a feature slice such as feature=r10.
Use --group to scope deletion to resources whose NAME matches a prefix/substring
(e.g. a Terraform name_prefix like cert-delete), independent of tags.
--tag and --group combine (a resource must match both when both are given).
Use --storage to also purge S3 bucket contents, delete buckets and delete DynamoDB tables.
Use --prune-lambda-containers to remove stopped Tarn Lambda Docker containers,
including leftovers from earlier server runs. This option cannot use --tag or
a non-default --account.`,
		Example: `  tarn flush
  tarn flush --storage
  tarn flush --tag feature=r10
  tarn flush --group cert-delete
  tarn flush --group multi-delete --storage
  tarn flush --prune-lambda-containers --dry-run
  tarn flush --tag r10 --dry-run`,
		RunE: func(cmd *cobra.Command, args []string) error { return runFlush(cmd, os.Stdout, opts) },
	}
	f := cmd.Flags()
	f.StringVar(&opts.TagFilter, "tag", "", "Filter resources by tag query, e.g. feature=r10 or r10")
	f.StringVar(&opts.Group, "group", "", "Filter resources by name prefix/substring, e.g. cert-delete")
	f.BoolVar(&opts.DryRun, "dry-run", false, "Print resources that would be deleted without deleting them")
	f.BoolVar(&opts.Storage, "storage", false, "Also flush S3 buckets and objects, and DynamoDB tables")
	f.BoolVar(&opts.PruneLambdaContainers, "prune-lambda-containers", false, "Also remove stopped Tarn Lambda Docker containers")
	f.StringVar(&opts.AccountID, "account", "", "12-digit account ID to flush (overrides TARN_ACCOUNT_ID)")
	return cmd
}

func runFlush(cmd *cobra.Command, out io.Writer, opts flushOptions) error {
	endpoint := common.Endpoint(cmd)
	accountID := opts.AccountID
	if accountID == "" {
		accountID = common.AccountID()
	}
	if opts.PruneLambdaContainers {
		if strings.TrimSpace(opts.TagFilter) != "" {
			return fmt.Errorf("--prune-lambda-containers cannot be combined with --tag: Docker containers have no function tags")
		}
		if accountID != "000000000000" {
			return fmt.Errorf("--prune-lambda-containers cannot be combined with a non-default account: legacy containers have no account label")
		}
	}
	if accountID != "000000000000" {
		saved := cliHTTPClient
		cliHTTPClient = &http.Client{Transport: &accountRoundTripper{base: http.DefaultTransport, accountID: accountID}}
		defer func() { cliHTTPClient = saved }()
	}

	overview, err := fetchFlushOverview(endpoint)
	if err != nil {
		return err
	}

	narrow := strings.TrimSpace(opts.TagFilter) != "" || strings.TrimSpace(opts.Group) != ""
	matchTagged := func(name string, tags map[string]string) bool {
		return matchesTagSelector(tags, opts.TagFilter) && matchesGroupName(name, opts.Group)
	}
	matchNamed := func(n flushNamed) bool { return matchTagged(n.Name, n.Tags) }
	matchName := func(name string) bool {
		return matchesBucketSelector(name, opts.TagFilter) && matchesGroupName(name, opts.Group)
	}

	gateways := filterSlice(overview.Gateways, func(g flushGateway) bool { return matchTagged(g.Name, g.Tags) })
	functions := filterSlice(overview.Functions, matchNamed)
	queues := filterSlice(overview.Queues, matchNamed)
	topics := filterSlice(overview.Topics, matchNamed)
	secrets := filterSlice(overview.Secrets, matchNamed)
	stateMachines := filterSlice(overview.StateMachines, matchNamed)
	cognitoPools := filterSlice(overview.CognitoPools, func(p cognitoFlushPool) bool { return matchTagged(p.Name, p.Tags) })

	subscriptions := filterSubscriptions(overview.Subscriptions, narrow, topics, queues, functions)
	mappings := filterEventSourceMappings(overview.EventSourceMappings, narrow, queues, functions, overview.Queues, overview.Functions)
	eventBuses := filterSlice(overview.EventBuses, func(b flushNamed) bool {
		return b.Name != "" && b.Name != "default" && (!narrow || matchNamed(b))
	})
	eventBridgeRules := filterEventBridgeRules(overview.EventBridgeRules, narrow, functions, queues, eventBuses)

	var notificationBuckets, buckets []flushBucket
	var dynamoTables []dynamodbFlushTable
	if opts.Storage {
		buckets = filterSlice(overview.Buckets, func(b flushBucket) bool { return matchName(b.Name) })
		dynamoTables = filterSlice(overview.DynamoDBTables, func(t dynamodbFlushTable) bool { return matchName(t.Name) })
	} else {
		notificationBuckets = filterSlice(overview.Buckets, func(b flushBucket) bool { return b.HasNotifications && matchName(b.Name) })
	}
	eventBridgePipes := filterEventBridgePipes(overview.EventBridgePipes, narrow, matchTagged, eventBuses, dynamoTables)

	flushedUsers := flushedKMSUsers{}
	for _, fn := range functions {
		flushedUsers.add("function", fn.Name, normalizeLambdaRef(fn.Name))
	}
	for _, s := range secrets {
		flushedUsers.add("secret", s.Name)
	}
	for _, q := range queues {
		flushedUsers.add("queue", q.Name)
	}
	for _, t := range topics {
		flushedUsers.add("topic", t.Name)
	}
	for _, tb := range dynamoTables {
		flushedUsers.add("table", tb.Name)
	}
	for _, p := range cognitoPools {
		flushedUsers.add("userpool", p.Name, p.ID)
	}
	kmsKeys := selectKMSFlushKeys(overview.KMSKeys, narrow, opts.TagFilter, opts.Group, flushedUsers)

	ecs := ecsFlushOverview{overview.ECSClusters, overview.ECSServices, overview.ECSTasks, overview.ECSTaskDefinitions}
	if overview.ECS != nil {
		ecs = *overview.ECS
	}
	ecsClusters, ecsServices, ecsTasks, ecsTaskDefs := selectECSFlushResources(ecs, narrow, opts.TagFilter, opts.Group)
	ecsClusters = filterSlice(ecsClusters, func(c ecsFlushCluster) bool {
		name := c.name()
		if name == "" {
			ref := c.ref()
			name = ref[strings.LastIndex(ref, "/")+1:]
		}
		return !strings.EqualFold(name, "default")
	})

	var docker flushDockerClient
	var lambdaContainers []container.Summary
	if opts.PruneLambdaContainers {
		if docker, err = newFlushDockerClient(); err != nil {
			return fmt.Errorf("connect to Docker for Lambda container pruning: %w", err)
		}
		defer docker.Close()
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		lambdaContainers, err = listStoppedLambdaContainers(ctx, docker, opts.Group)
		cancel()
		if err != nil {
			return err
		}
	}

	total := len(gateways) + len(functions) + len(queues) + len(topics) + len(subscriptions) +
		len(secrets) + len(mappings) + len(eventBridgeRules) + len(eventBuses) + len(eventBridgePipes) +
		len(notificationBuckets) + len(buckets) + len(stateMachines) +
		len(ecsClusters) + len(ecsServices) + len(ecsTasks) + len(ecsTaskDefs) +
		len(cognitoPools) + len(dynamoTables) + len(kmsKeys) + len(lambdaContainers)
	selectorDesc := flushSelectorDescription(opts)
	if total == 0 {
		if selectorDesc != "" {
			_, _ = fmt.Fprintf(out, "No resources matched %s\n", selectorDesc)
		} else {
			_, _ = fmt.Fprintln(out, "No resources found.")
		}
		return nil
	}

	_, _ = fmt.Fprintf(out, "Matched %d resources", total)
	if selectorDesc != "" {
		_, _ = fmt.Fprintf(out, " for %s", selectorDesc)
	}
	_, _ = fmt.Fprintln(out)

	nameOf := func(n flushNamed) string { return n.Name }
	for _, err := range []error{
		printSection(out, "API Gateways:", gateways, func(g flushGateway) string { return fmt.Sprintf("%s (%s)", g.Name, g.APIID) }),
		printSection(out, "Lambda Functions:", functions, nameOf),
		printSection(out, "SQS Queues:", queues, nameOf),
		printSection(out, "SNS Topics:", topics, nameOf),
		printSection(out, "SNS Subscriptions:", subscriptions, func(s flushSubscription) string {
			return fmt.Sprintf("%s (%s -> %s)", s.SubscriptionArn, s.Protocol, s.Endpoint)
		}),
		printSection(out, "Secrets:", secrets, nameOf),
		printSection(out, "Event Source Mappings:", mappings, func(m flushMapping) string { return fmt.Sprintf("%s (%s -> %s)", m.UUID, m.QueueName, m.FunctionName) }),
		printSection(out, "EventBridge Rules:", eventBridgeRules, func(r eventBridgeFlushRule) string {
			return fmt.Sprintf("%s (%d targets)", eventBridgeRuleLabel(r), len(r.Targets))
		}),
		printSection(out, "EventBridge Buses:", eventBuses, nameOf),
		printSection(out, "EventBridge Pipes:", eventBridgePipes, func(p eventBridgeFlushPipe) string {
			return fmt.Sprintf("%s (%s -> %s)", p.Name, firstNonEmpty(p.SourceTable, "stream"), firstNonEmpty(p.TargetBus, "default"))
		}),
		printSection(out, "S3 Trigger Configs:", notificationBuckets, func(b flushBucket) string { return b.Name }),
		printSection(out, "S3 Buckets:", buckets, func(b flushBucket) string {
			return fmt.Sprintf("%s (%d objects, %d bytes)", b.Name, b.Objects, b.TotalSize)
		}),
		printSection(out, "Step Functions State Machines:", stateMachines, nameOf),
		printSection(out, "ECS Clusters:", ecsClusters, func(c ecsFlushCluster) string { return c.name() }),
		printSection(out, "ECS Services:", ecsServices, func(s ecsFlushService) string { return s.name() }),
		printSection(out, "ECS Tasks:", ecsTasks, func(t ecsFlushTask) string { return t.ref() }),
		printSection(out, "ECS Task Definitions:", ecsTaskDefs, func(td ecsFlushTaskDefinition) string { return td.ref() }),
		printSection(out, "Cognito User Pools:", cognitoPools, func(p cognitoFlushPool) string { return fmt.Sprintf("%s (%s)", p.Name, p.ID) }),
		printSection(out, "DynamoDB Tables:", dynamoTables, func(t dynamodbFlushTable) string { return fmt.Sprintf("%s (%d items)", t.Name, t.ItemCount) }),
		printSection(out, fmt.Sprintf("KMS Keys (scheduled for deletion in %d days):", kmsFlushPendingWindowDays), kmsKeys, kmsKeyLabel),
		printSection(out, "Stopped Lambda Docker Containers:", lambdaContainers, func(c container.Summary) string { return fmt.Sprintf("%s (%s)", c.Names[0], c.ID[:min(12, len(c.ID))]) }),
	} {
		if err != nil {
			return err
		}
	}
	if opts.DryRun {
		_, _ = fmt.Fprintln(out, "Dry run only. No resources were deleted.")
		return nil
	}

	var failures int
	doEach := func(kind, verb, name string, err error, label string) {
		if err != nil {
			failures++
			_, _ = fmt.Fprintf(out, "Warning: failed to delete %s %s: %v\n", kind, name, err)
			return
		}
		_, _ = fmt.Fprintf(out, "%s: %s\n", verb, label)
	}
	snsMissing := []string{"notfound", "invalidparameter", "invalidparametervalue", "does not exist"}

	// Dependency order: orchestrators/ECS -> triggers/rules/buses -> APIs/messaging/secrets/pools -> Lambdas -> storage -> KMS -> Docker.
	for _, sm := range stateMachines {
		doEach("state machine", "Deleted State Machine", sm.Name, deleteStateMachine(endpoint, sm.Arn), sm.Name)
	}
	for _, t := range ecsTasks {
		if ref := t.ref(); ref != "" && !strings.EqualFold(t.status(), "STOPPED") {
			doEach("ECS task", "Stopped ECS Task", ref, callECSAction(endpoint, "StopTask", map[string]string{"Cluster": t.clusterRef(), "Task": ref, "Reason": "tarn flush"}), ref)
		}
	}
	for _, s := range ecsServices {
		if ref := s.ref(); ref != "" {
			doEach("ECS service", "Deleted ECS Service", ref, callECSAction(endpoint, "DeleteService", map[string]any{"Cluster": s.clusterRef(), "Service": ref, "Force": true}), ref)
		}
	}
	for _, td := range ecsTaskDefs {
		if ref := td.ref(); ref != "" {
			doEach("ECS task definition", "Deregistered ECS Task Definition", ref, callECSAction(endpoint, "DeregisterTaskDefinition", map[string]string{"TaskDefinition": ref}), ref)
		}
	}
	for _, c := range ecsClusters {
		if ref := c.ref(); ref != "" {
			doEach("ECS cluster", "Deleted ECS Cluster", ref, callECSAction(endpoint, "DeleteCluster", map[string]string{"Cluster": ref}), ref)
		}
	}
	for _, m := range mappings {
		doEach("trigger", "Deleted Trigger", m.UUID, flushDelete(endpoint+"/2015-03-31/event-source-mappings/"+m.UUID), fmt.Sprintf("%s (%s -> %s)", m.UUID, m.QueueName, m.FunctionName))
	}
	for _, p := range eventBridgePipes {
		doEach("eventbridge pipe", "Deleted EventBridge Pipe", p.Name, deleteEventBridgePipe(endpoint, p.Name), p.Name)
	}
	for _, r := range eventBridgeRules {
		if err := removeEventBridgeTargets(endpoint, r.EventBusName, r.Name, r.Targets); err != nil {
			doEach("eventbridge targets", "", r.Name, err, "")
			continue
		}
		req := map[string]any{"Name": r.Name}
		if r.EventBusName != "" {
			req["EventBusName"] = r.EventBusName
		}
		_, _, err := callFlushJSONAction(endpoint, "application/x-amz-json-1.1", "AWSEvents.DeleteRule", req)
		doEach("eventbridge rule", "Deleted EventBridge Rule", r.Name, err, eventBridgeRuleLabel(r))
	}
	for _, b := range eventBuses {
		_, _, err := callFlushJSONAction(endpoint, "application/x-amz-json-1.1", "AWSEvents.DeleteEventBus", map[string]any{"Name": b.Name})
		doEach("eventbridge bus", "Deleted EventBridge Bus", b.Name, err, b.Name)
	}
	for _, b := range notificationBuckets {
		doEach("s3 trigger", "Cleared S3 Trigger Config", b.Name, clearS3BucketNotifications(endpoint, b.Name), b.Name)
	}
	for _, g := range gateways {
		prefix := "/v2/apis/"
		if g.Version == "v1" {
			prefix = "/restapis/"
		}
		doEach("api gateway", "Deleted API Gateway", g.Name, flushDelete(endpoint+prefix+g.APIID), g.Name)
	}
	for _, s := range subscriptions {
		doEach("subscription", "Deleted Subscription", s.SubscriptionArn,
			flushForm(endpoint, url.Values{"Action": {"Unsubscribe"}, "SubscriptionArn": {s.SubscriptionArn}}, snsMissing...), s.SubscriptionArn)
	}
	for _, t := range topics {
		doEach("topic", "Deleted Topic", t.Name,
			flushForm(endpoint, url.Values{"Action": {"DeleteTopic"}, "TopicArn": {t.Arn}}, snsMissing...), t.Name)
	}
	for _, q := range queues {
		doEach("queue", "Deleted Queue", q.Name, deleteQueue(q.URL), q.Name)
	}
	for _, s := range secrets {
		_, _, err := callFlushJSONAction(endpoint, "application/x-amz-json-1.1", "secretsmanager.DeleteSecret", map[string]any{"SecretId": s.Name, "ForceDeleteWithoutRecovery": true})
		doEach("secret", "Deleted Secret", s.Name, err, s.Name)
	}
	for _, p := range cognitoPools {
		doEach("cognito user pool", "Deleted Cognito User Pool", p.Name, deleteCognitoPool(endpoint, p.ID), fmt.Sprintf("%s (%s)", p.Name, p.ID))
	}
	for _, fn := range functions {
		doEach("lambda", "Deleted Lambda", fn.Name, flushDelete(endpoint+"/2015-03-31/functions/"+fn.Name), fn.Name)
	}
	for _, b := range buckets {
		doEach("s3 bucket", "Deleted S3 Bucket", b.Name, flushS3Bucket(endpoint, b.Name), b.Name)
	}
	for _, tb := range dynamoTables {
		doEach("dynamodb table", "Deleted DynamoDB Table", tb.Name, deleteDynamoDBTable(endpoint, tb.Name), tb.Name)
	}
	for _, k := range kmsKeys {
		doEach("kms key", "Scheduled KMS Key Deletion", k.ID, scheduleKMSKeyDeletion(endpoint, k), kmsKeyLabel(k))
	}
	for _, c := range lambdaContainers {
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		_, err := docker.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{})
		cancel()
		if err != nil && cerrdefs.IsNotFound(err) {
			err = nil
		}
		doEach("Lambda Docker container", "Removed Lambda Docker Container", c.Names[0], err, c.Names[0])
	}

	if failures == 0 {
		_, _ = fmt.Fprintln(out, "Flush complete.")
		return nil
	}
	_, _ = fmt.Fprintf(out, "Flush completed with %d warning(s).\n", failures)
	return fmt.Errorf("flush completed with %d warning(s)", failures)
}

func filterSlice[T any](items []T, keep func(T) bool) []T {
	var out []T
	for _, item := range items {
		if keep(item) {
			out = append(out, item)
		}
	}
	return out
}

func nameSet(items []flushNamed) map[string]bool {
	s := make(map[string]bool, len(items))
	for _, item := range items {
		s[item.Name] = true
	}
	return s
}

func printSection[T any](out io.Writer, title string, items []T, label func(T) string) error {
	if len(items) == 0 {
		return nil
	}
	if _, err := fmt.Fprintln(out, title); err != nil {
		return err
	}
	for _, item := range items {
		if _, err := fmt.Fprintf(out, "  - %s\n", label(item)); err != nil {
			return err
		}
	}
	return nil
}

func listStoppedLambdaContainers(ctx context.Context, docker flushDockerClient, group string) ([]container.Summary, error) {
	all, err := docker.ContainerList(ctx, client.ContainerListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list Docker containers for Lambda pruning: %w", err)
	}
	var selected []container.Summary
	for _, c := range all.Items {
		if (c.State != "exited" && c.State != "dead" && c.State != "created") || !strings.HasPrefix(c.Image, "public.ecr.aws/lambda/") {
			continue
		}
		for _, name := range c.Names {
			if engine.LambdaContainerName.MatchString(name) && matchesGroupName(name, group) {
				c.Names = []string{name}
				selected = append(selected, c)
				break
			}
		}
	}
	return selected, nil
}

func fetchFlushOverview(endpoint string) (*flushOverview, error) {
	body, _, err := flushHTTP(http.MethodGet, endpoint+"/_tarn/admin/overview", "", "", nil, http.StatusOK)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to Tarn at %s: %w", endpoint, err)
	}
	var overview flushOverview
	if err := json.Unmarshal(body, &overview); err != nil {
		return nil, fmt.Errorf("failed to parse overview response: %w", err)
	}
	return &overview, nil
}

func selectECSFlushResources(ecs ecsFlushOverview, narrow bool, query, group string) ([]ecsFlushCluster, []ecsFlushService, []ecsFlushTask, []ecsFlushTaskDefinition) {
	if !narrow {
		return ecs.Clusters, ecs.Services, ecs.Tasks, ecsFlushTaskDefinitions(ecs.TaskDefinitions, ecs.Services, ecs.Tasks)
	}
	cSel, sSel, tSel, tdSel := make([]bool, len(ecs.Clusters)), make([]bool, len(ecs.Services)), make([]bool, len(ecs.Tasks)), make([]bool, len(ecs.TaskDefinitions))
	cRefs, tdRefs, svcNames := ecsRefSet{}, ecsRefSet{}, map[string]bool{}

	for i, c := range ecs.Clusters {
		if matchesECSResource(query, group, c.Tags, c.name(), c.ref()) {
			cSel[i] = true
			cRefs.add(c.ref())
		}
	}
	for i, td := range ecs.TaskDefinitions {
		if matchesECSResource(query, group, td.Tags, td.name(), td.ref()) {
			tdSel[i] = true
			tdRefs.add(td.ref())
		}
	}
	for i, s := range ecs.Services {
		if matchesECSResource(query, group, s.Tags, s.name(), s.ref()) {
			sSel[i], svcNames[strings.ToLower(s.name())] = true, true
		}
	}
	for i, t := range ecs.Tasks {
		tSel[i] = matchesECSResource(query, group, t.Tags, t.name(), t.ref())
	}

	for changed := true; changed; {
		changed = false
		for i, s := range ecs.Services {
			if !sSel[i] && (cRefs.has(s.clusterRef()) || tdRefs.has(s.tdRef())) {
				sSel[i], svcNames[strings.ToLower(s.name())], changed = true, true, true
			}
			if sSel[i] {
				changed = cRefs.add(s.clusterRef()) || tdRefs.add(s.tdRef()) || changed
			}
		}
		for i, t := range ecs.Tasks {
			svcName := ""
			if strings.HasPrefix(strings.ToLower(t.Group), "service:") {
				svcName = strings.ToLower(t.Group[len("service:"):])
			}
			if !tSel[i] && (cRefs.has(t.clusterRef()) || tdRefs.has(t.tdRef()) || svcNames[svcName]) {
				tSel[i], changed = true, true
			}
			if tSel[i] {
				changed = cRefs.add(t.clusterRef()) || tdRefs.add(t.tdRef()) || changed
			}
		}
		for i, c := range ecs.Clusters {
			if !cSel[i] && cRefs.has(c.ref()) {
				cSel[i], changed = true, true
			}
		}
		for i, td := range ecs.TaskDefinitions {
			if !tdSel[i] && tdRefs.has(td.ref()) {
				tdSel[i], changed = true, true
			}
		}
	}

	selC, selS, selT, selTD := pickMarked(ecs.Clusters, cSel), pickMarked(ecs.Services, sSel), pickMarked(ecs.Tasks, tSel), pickMarked(ecs.TaskDefinitions, tdSel)
	return selC, selS, selT, ecsFlushTaskDefinitions(selTD, selS, selT)
}

func pickMarked[T any](items []T, mask []bool) []T {
	out := make([]T, 0, len(items))
	for i, item := range items {
		if mask[i] {
			out = append(out, item)
		}
	}
	return out
}

func matchesECSResource(query, group string, tags map[string]string, names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		return strings.TrimSpace(n) != "" && matchesGroupName(n, group) &&
			(query == "" || matchesTagSelector(tags, query) || matchesBucketSelector(n, query))
	})
}

func ecsFlushTaskDefinitions(explicit []ecsFlushTaskDefinition, services []ecsFlushService, tasks []ecsFlushTask) []ecsFlushTaskDefinition {
	seen := map[string]bool{}
	var out []ecsFlushTaskDefinition
	add := func(td ecsFlushTaskDefinition) {
		if ref := td.ref(); ref != "" && !seen[strings.ToLower(ref)] {
			seen[strings.ToLower(ref)] = true
			out = append(out, td)
		}
	}
	for _, td := range explicit {
		add(td)
	}
	for _, s := range services {
		add(ecsFlushTaskDefinition{TaskDefinitionArn: s.tdRef()})
	}
	for _, t := range tasks {
		add(ecsFlushTaskDefinition{TaskDefinitionArn: t.tdRef()})
	}
	return out
}

type ecsRefSet map[string]bool

func (r ecsRefSet) add(ref string) bool {
	changed := false
	for _, k := range ecsRefKeys(ref) {
		if !r[k] {
			r[k], changed = true, true
		}
	}
	return changed
}

func (r ecsRefSet) has(ref string) bool {
	return slices.ContainsFunc(ecsRefKeys(ref), func(k string) bool { return r[k] })
}

func ecsRefKeys(ref string) []string {
	ref = strings.ToLower(strings.TrimSpace(ref))
	if ref == "" {
		return nil
	}
	if idx := strings.LastIndexByte(ref, '/'); idx >= 0 && idx+1 < len(ref) {
		return []string{ref, ref[idx+1:]}
	}
	return []string{ref}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func filterSubscriptions(items []flushSubscription, narrow bool, topics, queues, functions []flushNamed) []flushSubscription {
	if !narrow {
		return slices.Clone(items)
	}
	selTopics := nameSet(topics)
	for _, t := range topics {
		selTopics[t.Arn] = true
	}
	selQueues, selFns := nameSet(queues), nameSet(functions)
	return filterSlice(items, func(s flushSubscription) bool {
		return selTopics[s.TopicArn] || selTopics[s.TopicName] ||
			selQueues[queueNameFromEndpoint(s.Endpoint)] || selFns[normalizeLambdaRef(s.Endpoint)]
	})
}

func filterEventSourceMappings(items []flushMapping, narrow bool, queues, functions, allQueues, allFunctions []flushNamed) []flushMapping {
	if !narrow {
		return slices.Clone(items)
	}
	selQueues, selFns, existQueues, existFns := nameSet(queues), nameSet(functions), nameSet(allQueues), nameSet(allFunctions)
	for _, fn := range allFunctions {
		existFns[normalizeLambdaRef(fn.Name)] = true
	}
	return filterSlice(items, func(m flushMapping) bool {
		norm := normalizeLambdaRef(m.FunctionName)
		return selQueues[m.QueueName] || selFns[m.FunctionName] || selFns[norm] || !existQueues[m.QueueName] || !existFns[norm]
	})
}

func eventBridgeRuleLabel(r eventBridgeFlushRule) string {
	if r.EventBusName == "" || r.EventBusName == "default" {
		return r.Name
	}
	return r.EventBusName + "/" + r.Name
}

func filterEventBridgeRules(items []eventBridgeFlushRule, narrow bool, functions, queues, buses []flushNamed) []eventBridgeFlushRule {
	if !narrow {
		return slices.Clone(items)
	}
	fnNames, qNames, busNames := nameSet(functions), nameSet(queues), nameSet(buses)
	return filterSlice(items, func(r eventBridgeFlushRule) bool {
		if busNames[r.EventBusName] {
			return true
		}
		return slices.ContainsFunc(r.Targets, func(t eventBridgeFlushTarget) bool {
			if qName, ok := sqsQueueNameFromTargetARN(t.Arn); ok {
				return qNames[qName]
			}
			return fnNames[normalizeLambdaRef(t.Arn)]
		})
	})
}

type flushedKMSUsers map[string]bool

func (f flushedKMSUsers) add(kind string, names ...string) {
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" {
			f[strings.ToLower(kind+":"+name)] = true
		}
	}
}

func (f flushedKMSUsers) has(ref kmsFlushKeyRef) bool {
	return f[strings.ToLower(ref.Kind+":"+strings.TrimSpace(ref.Name))] ||
		(ref.ID != "" && f[strings.ToLower(ref.Kind+":"+strings.TrimSpace(ref.ID))])
}

func selectKMSFlushKeys(keys []kmsFlushKey, narrow bool, query, group string, flushed flushedKMSUsers) []kmsFlushKey {
	return filterSlice(keys, func(k kmsFlushKey) bool {
		if !strings.EqualFold(k.Manager, "CUSTOMER") || strings.EqualFold(k.State, "PendingDeletion") {
			return false
		}
		if slices.ContainsFunc(k.UsedBy, func(r kmsFlushKeyRef) bool { return !flushed.has(r) }) {
			return false
		}
		return !(narrow && len(k.UsedBy) == 0 && !matchesKMSKey(k, query, group))
	})
}

func matchesKMSKey(key kmsFlushKey, query, group string) bool {
	var names []string
	for _, name := range append(slices.Clone(key.Aliases), key.Description) {
		if name = strings.TrimSpace(strings.TrimPrefix(name, "alias/")); name != "" {
			names = append(names, name)
		}
	}
	if strings.TrimSpace(group) != "" && !slices.ContainsFunc(names, func(n string) bool { return matchesGroupName(n, group) }) {
		return false
	}
	if strings.TrimSpace(query) == "" || matchesTagSelector(key.Tags, query) {
		return true
	}
	return slices.ContainsFunc(names, func(n string) bool { return matchesBucketSelector(n, query) })
}

func kmsKeyLabel(k kmsFlushKey) string {
	if len(k.Aliases) > 0 {
		return fmt.Sprintf("%s (%s)", k.ID, strings.Join(k.Aliases, ", "))
	}
	return k.ID
}

func matchesBucketSelector(name, query string) bool {
	nameLower, norm := strings.ToLower(strings.TrimSpace(name)), strings.ToLower(strings.TrimSpace(query))
	if norm == "" || strings.Contains(nameLower, norm) {
		return true
	}
	key, val, ok := splitTagSelector(norm)
	return ok && ((key != "" && strings.Contains(nameLower, key)) || (val != "" && strings.Contains(nameLower, val)))
}

func splitTagSelector(query string) (key, value string, ok bool) {
	query = strings.TrimSpace(query)
	for _, sep := range []string{":", "="} {
		if k, v, found := strings.Cut(query, sep); found {
			key, value = strings.TrimSpace(k), strings.TrimSpace(v)
			return key, value, key != "" || value != ""
		}
	}
	return "", "", false
}

func matchesGroupName(name, group string) bool {
	group = strings.TrimSpace(strings.ToLower(group))
	return group == "" || strings.Contains(strings.ToLower(name), group)
}

func flushSelectorDescription(opts flushOptions) string {
	var parts []string
	if strings.TrimSpace(opts.TagFilter) != "" {
		parts = append(parts, fmt.Sprintf("tag filter %q", opts.TagFilter))
	}
	if strings.TrimSpace(opts.Group) != "" {
		parts = append(parts, fmt.Sprintf("group %q", opts.Group))
	}
	return strings.Join(parts, " and ")
}

func matchesTagSelector(tags map[string]string, query string) bool {
	norm := strings.TrimSpace(strings.ToLower(query))
	if norm == "" {
		return true
	}
	if len(tags) == 0 {
		return false
	}
	if keyQuery, valQuery, ok := splitTagSelector(norm); ok {
		for k, v := range tags {
			if (keyQuery == "" || strings.Contains(strings.ToLower(k), keyQuery)) &&
				(valQuery == "" || strings.Contains(strings.ToLower(v), valQuery)) {
				return true
			}
		}
		return false
	}
	for k, v := range tags {
		kl, vl := strings.ToLower(k), strings.ToLower(v)
		if strings.Contains(kl, norm) || strings.Contains(vl, norm) || strings.Contains(kl+":"+vl, norm) {
			return true
		}
	}
	return false
}

func sqsQueueNameFromTargetARN(arn string) (string, bool) {
	parts := strings.SplitN(strings.TrimSpace(arn), ":", 6)
	if len(parts) != 6 || parts[0] != "arn" || parts[2] != "sqs" || parts[5] == "" {
		return "", false
	}
	return parts[5], true
}

func normalizeLambdaRef(ref string) string {
	ref = strings.TrimSpace(ref)
	if !strings.HasPrefix(ref, "arn:") {
		return ref
	}
	if _, rest, ok := strings.Cut(ref, ":function:"); ok {
		if name, _, _ := strings.Cut(rest, ":"); name != "" {
			return name
		}
	}
	return ref
}

func queueNameFromEndpoint(ep string) string {
	ep = strings.TrimSpace(ep)
	if strings.HasPrefix(ep, "arn:aws:sqs:") {
		if idx := strings.LastIndexByte(ep, ':'); idx >= 0 {
			return ep[idx+1:]
		}
	}
	if idx := strings.LastIndexByte(ep, '/'); idx >= 0 && idx+1 < len(ep) {
		return ep[idx+1:]
	}
	return ep
}

func flushHTTP(method, urlStr, contentType, target string, body io.Reader, okStatus int) ([]byte, int, error) {
	req, err := http.NewRequest(method, urlStr, body)
	if err != nil {
		return nil, 0, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if target != "" {
		req.Header.Set("X-Amz-Target", target)
	}
	resp, err := cliHTTPClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != okStatus {
		return respBody, resp.StatusCode, fmt.Errorf("error (%d): %s", resp.StatusCode, string(respBody))
	}
	return respBody, resp.StatusCode, nil
}

func flushDelete(urlStr string) error {
	_, _, err := flushHTTP(http.MethodDelete, urlStr, "", "", nil, http.StatusNoContent)
	return err
}

func deleteEventBridgePipe(endpoint, name string) error {
	_, status, err := flushHTTP(http.MethodDelete, endpoint+"/v1/pipes/"+url.PathEscape(name), "", "", nil, http.StatusOK)
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

func filterEventBridgePipes(
	pipes []eventBridgeFlushPipe,
	narrow bool,
	match func(name string, tags map[string]string) bool,
	buses []flushNamed,
	tables []dynamodbFlushTable,
) []eventBridgeFlushPipe {
	if !narrow {
		return pipes
	}
	busSet := nameSet(buses)
	tableSet := make(map[string]bool, len(tables))
	for _, t := range tables {
		tableSet[t.Name] = true
	}
	return filterSlice(pipes, func(p eventBridgeFlushPipe) bool {
		return match(p.Name, p.Tags) || (p.TargetBus != "" && busSet[p.TargetBus]) || (p.SourceTable != "" && tableSet[p.SourceTable])
	})
}

func flushErrorMentions(body []byte, markers ...string) bool {
	msg := strings.ToLower(string(body))
	return slices.ContainsFunc(markers, func(m string) bool { return strings.Contains(msg, m) })
}

func isIgnorableStatus(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusNotFound
}

func flushForm(urlStr string, form url.Values, ignoreMarkers ...string) error {
	body, status, err := flushHTTP(http.MethodPost, urlStr, "application/x-www-form-urlencoded", "", strings.NewReader(form.Encode()), http.StatusOK)
	if err != nil && isIgnorableStatus(status) && flushErrorMentions(body, ignoreMarkers...) {
		return nil
	}
	return err
}

func callFlushJSONAction(endpoint, contentType, target string, input any) ([]byte, int, error) {
	body, err := json.Marshal(input)
	if err != nil {
		return nil, 0, err
	}
	return flushHTTP(http.MethodPost, endpoint+"/", contentType, target, bytes.NewReader(body), http.StatusOK)
}

func deleteQueue(queueURL string) error {
	body, status, err := flushHTTP(http.MethodPost, queueURL, "application/x-www-form-urlencoded", "",
		strings.NewReader(url.Values{"Action": {"DeleteQueue"}, "QueueUrl": {queueURL}}.Encode()), http.StatusOK)
	if err != nil && status == http.StatusBadRequest && flushErrorMentions(body, "aws.simplequeueservice.nonexistentqueue", "queuedoesnotexist") {
		return nil
	}
	return err
}

func removeEventBridgeTargets(endpoint, busName, ruleName string, targets []eventBridgeFlushTarget) error {
	var ids []string
	for _, t := range targets {
		if strings.TrimSpace(t.ID) != "" {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	req := map[string]any{"Rule": ruleName, "Ids": ids}
	if busName != "" {
		req["EventBusName"] = busName
	}
	_, _, err := callFlushJSONAction(endpoint, "application/x-amz-json-1.1", "AWSEvents.RemoveTargets", req)
	return err
}

func deleteStateMachine(endpoint, arn string) error {
	body, status, err := callFlushJSONAction(endpoint, "application/x-amz-json-1.0", "AWSStepFunctions.DeleteStateMachine", map[string]any{"stateMachineArn": arn})
	if err != nil && isIgnorableStatus(status) && flushErrorMentions(body, "statemachinedoesnotexist", "notfound", "does not exist", "not found") {
		return nil
	}
	return err
}

func callECSAction(endpoint, action string, input any) error {
	body, status, err := callFlushJSONAction(endpoint, "application/x-amz-json-1.1", ecsFlushTargetPrefix+action, input)
	if err != nil && isIgnorableStatus(status) && flushErrorMentions(body, "not found", "does not exist", "resourcenotfound", "clusternotfound", "servicenotfound", "tasknotfound") {
		return nil
	}
	return err
}

func deleteWithProtectionRetry(endpoint, ct, deleteTarget, updateTarget string, deleteIn, updateIn any, protectMarker string) error {
	body, _, err := callFlushJSONAction(endpoint, ct, deleteTarget, deleteIn)
	if err == nil || flushErrorMentions(body, "resourcenotfound") {
		return nil
	}
	if !flushErrorMentions(body, protectMarker) {
		return err
	}
	if _, _, err := callFlushJSONAction(endpoint, ct, updateTarget, updateIn); err != nil {
		return fmt.Errorf("disable deletion protection: %w", err)
	}
	_, _, err = callFlushJSONAction(endpoint, ct, deleteTarget, deleteIn)
	return err
}

func deleteCognitoPool(endpoint, poolID string) error {
	return deleteWithProtectionRetry(endpoint, "application/x-amz-json-1.1",
		"AWSCognitoIdentityProviderService.DeleteUserPool", "AWSCognitoIdentityProviderService.UpdateUserPool",
		map[string]string{"UserPoolId": poolID}, map[string]string{"UserPoolId": poolID, "DeletionProtection": "INACTIVE"},
		"deletion protection")
}

func deleteDynamoDBTable(endpoint, table string) error {
	return deleteWithProtectionRetry(endpoint, "application/x-amz-json-1.0",
		"DynamoDB_20120810.DeleteTable", "DynamoDB_20120810.UpdateTable",
		map[string]string{"TableName": table}, map[string]any{"TableName": table, "DeletionProtectionEnabled": false},
		"protected against deletion")
}

func scheduleKMSKeyDeletion(endpoint string, key kmsFlushKey) error {
	for _, alias := range key.Aliases {
		if !strings.HasPrefix(alias, "alias/") {
			alias = "alias/" + alias
		}
		body, _, err := callFlushJSONAction(endpoint, "application/x-amz-json-1.1", "TrentService.DeleteAlias", map[string]string{"AliasName": alias})
		if err != nil && !flushErrorMentions(body, "notfound") {
			return fmt.Errorf("delete alias %s: %w", alias, err)
		}
	}
	body, _, err := callFlushJSONAction(endpoint, "application/x-amz-json-1.1", "TrentService.ScheduleKeyDeletion", map[string]any{
		"KeyId": key.ID, "PendingWindowInDays": kmsFlushPendingWindowDays,
	})
	if err != nil && flushErrorMentions(body, "notfound", "pending deletion") {
		return nil
	}
	return err
}

func flushS3Bucket(endpoint, bucket string) error {
	if err := clearS3BucketNotifications(endpoint, bucket); err != nil {
		return err
	}
	escaped := url.PathEscape(bucket)
	var keys []string
	for token := ""; ; {
		q := url.Values{"max-keys": {"1000"}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		body, status, err := flushHTTP(http.MethodGet, endpoint+"/_s3/"+escaped+"?"+q.Encode(), "", "", nil, http.StatusOK)
		if err != nil {
			return fmt.Errorf("list bucket objects error (%d): %s", status, string(body))
		}
		var page struct {
			XMLName               xml.Name `xml:"ListBucketResult"`
			IsTruncated           bool     `xml:"IsTruncated"`
			NextContinuationToken string   `xml:"NextContinuationToken"`
			Contents              []struct {
				Key string `xml:"Key"`
			} `xml:"Contents"`
		}
		if err := xml.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("parse bucket object list: %w", err)
		}
		for _, item := range page.Contents {
			keys = append(keys, item.Key)
		}
		if !page.IsTruncated || strings.TrimSpace(page.NextContinuationToken) == "" {
			break
		}
		token = page.NextContinuationToken
	}
	for start := 0; start < len(keys); start += 1000 {
		batch := keys[start:min(start+1000, len(keys))]
		type delObj struct {
			Key string `xml:"Key"`
		}
		reqBody := struct {
			XMLName xml.Name `xml:"Delete"`
			Objects []delObj `xml:"Object"`
		}{Objects: make([]delObj, len(batch))}
		for i, k := range batch {
			reqBody.Objects[i] = delObj{Key: k}
		}
		payload, err := xml.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal delete objects request: %w", err)
		}
		if body, status, err := flushHTTP(http.MethodPost, endpoint+"/_s3/"+escaped+"?delete", "application/xml", "", bytes.NewReader(payload), http.StatusOK); err != nil {
			return fmt.Errorf("delete bucket objects error (%d): %s", status, string(body))
		}
	}
	if body, status, err := flushHTTP(http.MethodDelete, endpoint+"/_s3/"+escaped, "", "", nil, http.StatusNoContent); err != nil {
		return fmt.Errorf("delete bucket error (%d): %s", status, string(body))
	}
	return nil
}

func clearS3BucketNotifications(endpoint, bucket string) error {
	body, status, err := flushHTTP(http.MethodPut, endpoint+"/_s3/"+url.PathEscape(bucket)+"?notification",
		"application/xml", "", strings.NewReader(`<NotificationConfiguration/>`), http.StatusOK)
	if err == nil || (isIgnorableStatus(status) && flushErrorMentions(body, "nosuchbucket", "notfound", "does not exist")) {
		return nil
	}
	return fmt.Errorf("clear bucket notification error (%d): %s", status, string(body))
}

type accountRoundTripper struct {
	base      http.RoundTripper
	accountID string
}

func (t *accountRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	common.SetAccountHeaderForAccount(req, t.accountID)
	return t.base.RoundTrip(req)
}
