// Command tarn-load drives sustained load against a running Tarn instance.
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	accountID = "000000000000"
	region    = "us-east-1"
	prefix    = "tarn-load-"
)

var (
	endpoint    string
	duration    time.Duration
	concurrency int
	esmMessages int
	snsPublish  int
	httpClient  = &http.Client{Timeout: 16 * time.Minute}
	attrRe      = regexp.MustCompile(`<Name>(\w+)</Name>\s*<Value>(\d+)</Value>`)
)

func main() {
	scenario := flag.String("scenario", "all", "invoke, esm, sns, dynamodb or all")
	flag.StringVar(&endpoint, "endpoint", "http://127.0.0.1:4566", "Tarn endpoint")
	flag.DurationVar(&duration, "duration", 20*time.Second, "how long the invoke and dynamodb scenarios run")
	flag.IntVar(&concurrency, "concurrency", 8, "concurrent clients for the invoke and dynamodb scenarios")
	flag.IntVar(&esmMessages, "esm-messages", 300, "messages sent to the SQS event source mapping")
	flag.IntVar(&snsPublish, "sns-publishes", 20, "publishes to the SNS topic with three Lambda subscribers")
	flag.Parse()

	scenarios := map[string]func() error{"invoke": runInvoke, "esm": runESM, "sns": runSNS, "dynamodb": runDynamoDB}
	order := []string{"invoke", "esm", "sns", "dynamodb"}
	if *scenario != "all" {
		if _, ok := scenarios[*scenario]; !ok {
			log.Fatalf("unknown scenario %q", *scenario)
		}
		order = []string{*scenario}
	}
	failed := false
	for _, name := range order {
		fmt.Printf("== %s\n", name)
		if err := scenarios[name](); err != nil {
			fmt.Printf("   FAILED: %v\n", err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}

func runInvoke() error {
	fn := prefix + "echo"
	if err := createFunction(fn, `exports.handler = async (e) => ({ ok: true, n: e.n });`); err != nil {
		return err
	}
	defer deleteFunction(fn)
	if _, err := invoke(fn, `{"n":0}`); err != nil {
		return err
	}
	runFor(duration, concurrency, func(i int) error {
		_, err := invoke(fn, fmt.Sprintf(`{"n":%d}`, i))
		return err
	}).print("invoke")
	return nil
}

func runESM() error {
	fn, queue := prefix+"consumer", prefix+"esm"
	if err := createFunction(fn, `exports.handler = async (e) => ({ n: e.Records.length });`); err != nil {
		return err
	}
	defer deleteFunction(fn)
	if _, err := invoke(fn, `{"Records":[]}`); err != nil {
		return err
	}
	if _, err := postForm("sqs", "CreateQueue", url.Values{"QueueName": {queue}}); err != nil {
		return err
	}
	defer func() { _, _ = postForm("sqs", "DeleteQueue", url.Values{"QueueUrl": {queueURL(queue)}}) }()

	for sent := 0; sent < esmMessages; sent += 10 {
		form := url.Values{"QueueUrl": {queueURL(queue)}}
		for j := 1; j <= 10 && sent+j <= esmMessages; j++ {
			form.Set(fmt.Sprintf("SendMessageBatchRequestEntry.%d.Id", j), strconv.Itoa(j))
			form.Set(fmt.Sprintf("SendMessageBatchRequestEntry.%d.MessageBody", j), fmt.Sprintf(`{"i":%d}`, sent+j))
		}
		if _, err := postForm("sqs", "SendMessageBatch", form); err != nil {
			return err
		}
	}

	var mapping struct{ UUID string }
	start := time.Now()
	if err := doJSON(http.MethodPost, "/2015-03-31/event-source-mappings", map[string]any{
		"EventSourceArn": fmt.Sprintf("arn:aws:sqs:%s:%s:%s", region, accountID, queue),
		"FunctionName":   fn,
		"BatchSize":      10,
	}, &mapping); err != nil {
		return err
	}
	defer func() { _ = doJSON(http.MethodDelete, "/2015-03-31/event-source-mappings/"+mapping.UUID, nil, nil) }()

	for deadline := start.Add(10 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
		visible, inFlight, err := queueDepth(queue)
		if err != nil {
			return err
		}
		if visible == 0 && inFlight == 0 {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("queue not drained after %s (%d visible, %d in flight)", time.Since(start).Round(time.Second), visible, inFlight)
		}
	}
	elapsed := time.Since(start)
	fmt.Printf("   drained %d messages in %s: %.1f msgs/sec\n", esmMessages, elapsed.Round(time.Millisecond), float64(esmMessages)/elapsed.Seconds())
	return nil
}

func runSNS() error {
	body, err := postForm("sns", "CreateTopic", url.Values{"Name": {prefix + "fanout"}})
	if err != nil {
		return err
	}
	m := regexp.MustCompile(`<TopicArn>([^<]+)</TopicArn>`).FindSubmatch(body)
	if m == nil {
		return fmt.Errorf("sns CreateTopic: no TopicArn in %s", truncate(body))
	}
	arn := string(m[1])
	defer func() { _, _ = postForm("sns", "DeleteTopic", url.Values{"TopicArn": {arn}}) }()

	for i := 1; i <= 3; i++ {
		fn := fmt.Sprintf("%ssub-%d", prefix, i)
		if err := createFunction(fn, `exports.handler = async () => { await new Promise(r => setTimeout(r, 200)); return {}; };`); err != nil {
			return err
		}
		defer deleteFunction(fn)
		if _, err := invoke(fn, `{}`); err != nil {
			return err
		}
		if _, err := postForm("sns", "Subscribe", url.Values{
			"TopicArn": {arn}, "Protocol": {"lambda"},
			"Endpoint": {fmt.Sprintf("arn:aws:lambda:%s:%s:function:%s", region, accountID, fn)},
		}); err != nil {
			return err
		}
	}

	var s stats
	for i := 0; i < snsPublish; i++ {
		start := time.Now()
		if _, err := postForm("sns", "Publish", url.Values{"TopicArn": {arn}, "Message": {fmt.Sprintf(`{"i":%d}`, i)}}); err != nil {
			s.errors++
			continue
		}
		d := time.Since(start)
		s.latencies = append(s.latencies, d)
		s.elapsed += d
	}
	s.print("publish")
	return nil
}

func runDynamoDB() error {
	table := prefix + "items"
	if err := dynamo("CreateTable", map[string]any{
		"TableName": table, "BillingMode": "PAY_PER_REQUEST",
		"AttributeDefinitions": []map[string]string{{"AttributeName": "pk", "AttributeType": "S"}, {"AttributeName": "sk", "AttributeType": "S"}},
		"KeySchema":            []map[string]string{{"AttributeName": "pk", "KeyType": "HASH"}, {"AttributeName": "sk", "KeyType": "RANGE"}},
	}); err != nil {
		return err
	}
	defer func() { _ = dynamo("DeleteTable", map[string]any{"TableName": table}) }()

	runFor(duration, concurrency, func(i int) error {
		pk, sk := fmt.Sprintf("p%d", i%64), fmt.Sprintf("%012d", i)
		if err := dynamo("PutItem", map[string]any{
			"TableName": table,
			"Item":      map[string]any{"pk": map[string]string{"S": pk}, "sk": map[string]string{"S": sk}, "v": map[string]string{"S": strings.Repeat("x", 256)}},
		}); err != nil {
			return err
		}
		return dynamo("Query", map[string]any{
			"TableName": table, "KeyConditionExpression": "pk = :pk",
			"ExpressionAttributeValues": map[string]any{":pk": map[string]string{"S": pk}}, "Limit": 10,
		})
	}).print("put+query")
	return nil
}

type stats struct {
	latencies []time.Duration
	errors    int
	firstErr  error
	elapsed   time.Duration
}

func runFor(d time.Duration, workers int, op func(int) error) stats {
	var (
		mu  sync.Mutex
		out stats
		n   int
		wg  sync.WaitGroup
	)
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	start := time.Now()
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				mu.Lock()
				i := n
				n++
				mu.Unlock()
				t := time.Now()
				err := op(i)
				lat := time.Since(t)
				mu.Lock()
				if err != nil {
					out.errors++
					if out.firstErr == nil {
						out.firstErr = err
					}
				} else {
					out.latencies = append(out.latencies, lat)
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	out.elapsed = time.Since(start)
	return out
}

func (s stats) print(label string) {
	sort.Slice(s.latencies, func(i, j int) bool { return s.latencies[i] < s.latencies[j] })
	ok := len(s.latencies)
	fmt.Printf("   %s: %d ok, %d errors in %s: %.1f ops/sec\n", label, ok, s.errors, s.elapsed.Round(time.Millisecond), float64(ok)/s.elapsed.Seconds())
	if ok > 0 {
		fmt.Printf("   latency p50 %s  p95 %s  p99 %s  max %s\n", pct(s.latencies, 50), pct(s.latencies, 95), pct(s.latencies, 99), s.latencies[ok-1].Round(time.Microsecond))
	}
	if s.firstErr != nil {
		fmt.Printf("   first error: %v\n", s.firstErr)
	}
}

func pct(sorted []time.Duration, p int) time.Duration {
	return sorted[max(0, (len(sorted)*p+99)/100-1)].Round(time.Microsecond)
}

func doReq(method, path string, body io.Reader, headers map[string]string) ([]byte, http.Header, int, error) {
	req, err := http.NewRequest(method, endpoint+path, body)
	if err != nil {
		return nil, nil, 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return b, resp.Header, resp.StatusCode, nil
}

func createFunction(name, code string) error {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("index.js")
	if err != nil {
		return err
	}
	if _, err = f.Write([]byte(code)); err != nil {
		return err
	}
	if err = zw.Close(); err != nil {
		return err
	}
	deleteFunction(name)
	return doJSON(http.MethodPost, "/2015-03-31/functions", map[string]any{
		"FunctionName": name, "Runtime": "nodejs20.x", "Handler": "index.handler",
		"Role": "arn:aws:iam::" + accountID + ":role/load", "Timeout": 30, "MemorySize": 128,
		"Code": map[string]string{"ZipFile": base64.StdEncoding.EncodeToString(buf.Bytes())},
	}, nil)
}

func deleteFunction(name string) {
	_ = doJSON(http.MethodDelete, "/2015-03-31/functions/"+name, nil, nil)
}

func invoke(name, payload string) ([]byte, error) {
	b, hdr, status, err := doReq(http.MethodPost, "/2015-03-31/functions/"+name+"/invocations", strings.NewReader(payload), nil)
	if err != nil {
		return nil, err
	}
	if status >= 300 || hdr.Get("X-Amz-Function-Error") != "" {
		return nil, fmt.Errorf("invoke %s: %d %s", name, status, truncate(b))
	}
	return b, nil
}

func queueURL(name string) string { return endpoint + "/" + accountID + "/" + name }

func postForm(svc, action string, form url.Values) ([]byte, error) {
	form.Set("Action", action)
	b, _, status, err := doReq(http.MethodPost, "/", strings.NewReader(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("%s %s: %d %s", svc, action, status, truncate(b))
	}
	return b, nil
}

func queueDepth(queue string) (visible, inFlight int, err error) {
	body, err := postForm("sqs", "GetQueueAttributes", url.Values{"QueueUrl": {queueURL(queue)}, "AttributeName.1": {"All"}})
	if err != nil {
		return 0, 0, err
	}
	for _, m := range attrRe.FindAllStringSubmatch(string(body), -1) {
		n, _ := strconv.Atoi(m[2])
		switch m[1] {
		case "ApproximateNumberOfMessages", "ApproximateNumberOfMessagesDelayed":
			visible += n
		case "ApproximateNumberOfMessagesNotVisible":
			inFlight += n
		}
	}
	return visible, inFlight, nil
}

func dynamo(action string, input any) error {
	raw, _ := json.Marshal(input)
	b, _, status, err := doReq(http.MethodPost, "/", bytes.NewReader(raw), map[string]string{
		"Content-Type": "application/x-amz-json-1.0",
		"X-Amz-Target": "DynamoDB_20120810." + action,
	})
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("dynamodb %s: %d %s", action, status, truncate(b))
	}
	return nil
}

func doJSON(method, path string, in, out any) error {
	var r io.Reader
	if in != nil {
		raw, _ := json.Marshal(in)
		r = bytes.NewReader(raw)
	}
	b, _, status, err := doReq(method, path, r, map[string]string{"Content-Type": "application/json"})
	if err != nil {
		return err
	}
	if status >= 300 {
		return fmt.Errorf("%s %s: %d %s", method, path, status, truncate(b))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func truncate(b []byte) string {
	if len(b) > 300 {
		return string(b[:300]) + "…"
	}
	return string(b)
}
