package api

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	ecssvc "github.com/aircwo-systems/tarn/internal/ecs"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const (
	ecsProxyDialTimeout           = 2 * time.Second
	ecsProxyResponseHeaderTimeout = 10 * time.Second
	ecsProxySlowLookup            = time.Second
)

func newECSProxyTransport() *http.Transport {
	return &http.Transport{
		DialContext:           (&net.Dialer{Timeout: ecsProxyDialTimeout, KeepAlive: 30 * time.Second}).DialContext,
		ResponseHeaderTimeout: ecsProxyResponseHeaderTimeout,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConns:          100,
	}
}

func (s *Server) registerECSProxyRoutes(mux *http.ServeMux) {
	for _, m := range allHTTPMethods {
		mux.HandleFunc(m+" /_ecs/{account}/{cluster}/{service}/{rest...}", s.ecsProxyHandler)
		mux.HandleFunc(m+" /_ecs/{account}/{cluster}/{service}", s.ecsProxyRedirect)
	}
}

func (s *Server) ecsProxyRedirect(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Path + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusTemporaryRedirect)
}

var ecsProxyRoundRobin sync.Map

func (s *Server) ecsProxyHandler(w http.ResponseWriter, r *http.Request) {
	lookupStart := time.Now()
	account, clusterRef, serviceName, rest := r.PathValue("account"), r.PathValue("cluster"), r.PathValue("service"), r.PathValue("rest")
	if !validAccountID(account) {
		http.Error(w, "unknown account: "+account, http.StatusNotFound)
		return
	}
	hs := s.registry.get(account)
	if hs == nil || hs.ECS == nil {
		http.Error(w, "ECS is not configured for account "+account, http.StatusNotFound)
		return
	}
	ecsSvc := hs.ECS.Service()
	cluster, err := ecsSvc.ResolveCluster(clusterRef)
	if err != nil {
		http.Error(w, "cluster not found: "+clusterRef, http.StatusNotFound)
		return
	}
	desc, err := ecsSvc.DescribeServices(&types.DescribeServicesInput{Cluster: cluster.ClusterArn, Services: []string{serviceName}})
	if err != nil || desc == nil || len(desc.Services) == 0 {
		http.Error(w, "service not found: "+serviceName, http.StatusNotFound)
		return
	}

	hostPort, ok := pickTaskHostPort(ecsSvc, cluster.ClusterArn, serviceName, account+"/"+clusterRef+"/"+serviceName)
	prefix := fmt.Sprintf("/_ecs/%s/%s/%s", account, clusterRef, serviceName)
	if lookupTime := time.Since(lookupStart); lookupTime >= ecsProxySlowLookup {
		log.Printf("[ecsproxy] %s %s task lookup took %s (published port found: %t)", r.Method, prefix, lookupTime, ok)
	}
	if !ok {
		http.Error(w, "no running task with a published port for service "+serviceName, http.StatusServiceUnavailable)
		return
	}

	target := fmt.Sprintf("127.0.0.1:%d", hostPort)
	forwardStart := time.Now()
	(&httputil.ReverseProxy{
		Transport: s.ecsProxyTransport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("[ecsproxy] %s %s upstream %s failed after %s: %v", r.Method, prefix, target, time.Since(forwardStart), err)
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				http.Error(w, "ECS upstream timed out", http.StatusGatewayTimeout)
				return
			}
			http.Error(w, "ECS upstream unavailable", http.StatusBadGateway)
		},
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", target, target
			if !strings.HasPrefix(rest, "/") {
				rest = "/" + rest
			}
			pr.Out.URL.Path, pr.Out.URL.RawPath, pr.Out.URL.RawQuery = rest, "", pr.In.URL.RawQuery
			pr.SetXForwarded()
			pr.Out.Header.Set("X-Forwarded-Prefix", prefix)
		},
	}).ServeHTTP(w, r)
}

func pickTaskHostPort(ecsSvc *ecssvc.Service, clusterArn, serviceName, routeKey string) (int, bool) {
	listed, err := ecsSvc.ListTasks(&types.ListTasksInput{Cluster: clusterArn, ServiceName: serviceName})
	if err != nil || listed == nil || len(listed.TaskArns) == 0 {
		return 0, false
	}
	described, err := ecsSvc.DescribeTasks(&types.DescribeTasksInput{Cluster: clusterArn, Tasks: listed.TaskArns})
	if err != nil || described == nil {
		return 0, false
	}
	var candidates []int
	for _, task := range described.Tasks {
		if task.LastStatus == types.TaskStatusRunning {
			if port, ok := firstBoundPort(ecsSvc, task); ok {
				candidates = append(candidates, port)
			}
		}
	}
	if len(candidates) == 0 {
		return 0, false
	}
	sort.Ints(candidates)
	counter, _ := ecsProxyRoundRobin.LoadOrStore(routeKey, new(uint64))
	idx := atomic.AddUint64(counter.(*uint64), 1) - 1
	return candidates[int(idx%uint64(len(candidates)))], true
}

func firstBoundPort(ecsSvc *ecssvc.Service, task types.Task) (int, bool) {
	essential := essentialContainerNames(ecsSvc, task.TaskDefinitionArn)
	for _, c := range task.Containers {
		if essential != nil && !essential[c.Name] {
			continue
		}
		for _, nb := range c.NetworkBindings {
			if nb.HostPort != 0 {
				return nb.HostPort, true
			}
		}
	}
	return 0, false
}

func essentialContainerNames(ecsSvc *ecssvc.Service, taskDefinitionArn string) map[string]bool {
	desc, err := ecsSvc.DescribeTaskDefinition(taskDefinitionArn, nil)
	if err != nil || desc == nil || desc.TaskDefinition == nil {
		return nil
	}
	names := make(map[string]bool, len(desc.TaskDefinition.ContainerDefinitions))
	for _, cd := range desc.TaskDefinition.ContainerDefinitions {
		if cd.Essential == nil || *cd.Essential {
			names[cd.Name] = true
		}
	}
	return names
}
