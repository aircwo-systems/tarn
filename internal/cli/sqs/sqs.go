package sqs

import (
	"encoding/xml"
	"fmt"
	"net/url"
	"strconv"

	"github.com/aircwo-systems/tarn/internal/cli/common"
	"github.com/spf13/cobra"
)

// NewSQSCmd creates the `tarn sqs` command group.
func NewSQSCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sqs",
		Short: "Manage SQS queues",
		Long:  "Create, send, receive, list, and delete SQS queues on your local Tarn instance.",
	}
	cmd.AddCommand(newCreateQueueCmd(), newSendCmd(), newReceiveCmd(), newListCmd(), newDeleteQueueCmd(), newSetDLQCmd())
	return cmd
}

func queueURL(endpoint, name string) string {
	return fmt.Sprintf("%s/%s/%s", endpoint, common.AccountID(), name)
}

func redrivePolicyJSON(dlq string, maxReceiveCount int) string {
	if maxReceiveCount <= 0 {
		maxReceiveCount = 3
	}
	dlqArn := fmt.Sprintf("arn:aws:sqs:us-east-1:%s:%s", common.AccountID(), dlq)
	return fmt.Sprintf(`{"deadLetterTargetArn":"%s","maxReceiveCount":%d}`, dlqArn, maxReceiveCount)
}

func newCreateQueueCmd() *cobra.Command {
	var (
		name, tags, dlq string
		fifo            bool
		maxReceiveCount int
	)
	cmd := &cobra.Command{
		Use:   "create-queue",
		Short: "Create a new SQS queue",
		Example: `  tarn sqs create-queue --name my-queue
  tarn sqs create-queue --name my-queue.fifo --fifo
  tarn sqs create-queue --name my-queue --dlq my-queue-dlq --max-receive-count 3`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			form := url.Values{"Action": {"CreateQueue"}, "QueueName": {name}}
			attrIdx := 1
			if fifo {
				form.Set(fmt.Sprintf("Attribute.%d.Name", attrIdx), "FifoQueue")
				form.Set(fmt.Sprintf("Attribute.%d.Value", attrIdx), "true")
				attrIdx++
			}
			if dlq != "" {
				form.Set(fmt.Sprintf("Attribute.%d.Name", attrIdx), "RedrivePolicy")
				form.Set(fmt.Sprintf("Attribute.%d.Value", attrIdx), redrivePolicyJSON(dlq, maxReceiveCount))
			}
			if tags != "" {
				tagMap, err := common.ParseTagMap(tags)
				if err != nil {
					return err
				}
				for idx, key := range common.SortedKeys(tagMap) {
					form.Set(fmt.Sprintf("Tag.%d.Key", idx+1), key)
					form.Set(fmt.Sprintf("Tag.%d.Value", idx+1), tagMap[key])
				}
			}
			var res struct {
				XMLName  xml.Name `xml:"CreateQueueResponse"`
				QueueUrl string   `xml:"CreateQueueResult>QueueUrl"`
			}
			if err := common.PostFormXML(ep, ep, form, &res); err != nil {
				return err
			}
			fmt.Printf("Queue created: %s\n", res.QueueUrl)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&name, "name", "", "Queue name (required)")
	f.BoolVar(&fifo, "fifo", false, "Create a FIFO queue")
	f.StringVar(&tags, "tags", "", "Comma-separated tags in KEY=VALUE form")
	f.StringVar(&dlq, "dlq", "", "Dead-letter queue name to attach as redrive policy")
	f.IntVar(&maxReceiveCount, "max-receive-count", 3, "Number of receives before routing to DLQ (used with --dlq)")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newDeleteQueueCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{
		Use:     "delete-queue",
		Short:   "Delete an SQS queue",
		Example: `  tarn sqs delete-queue --name my-queue`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			qURL := queueURL(ep, name)
			if err := common.PostFormXML(ep, qURL, url.Values{"Action": {"DeleteQueue"}, "QueueUrl": {qURL}}, nil); err != nil {
				return err
			}
			fmt.Printf("Queue %s deleted\n", name)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Queue name (required)")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newListCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List all SQS queues",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			var res struct {
				XMLName xml.Name `xml:"ListQueuesResponse"`
				URLs    []string `xml:"ListQueuesResult>QueueUrl"`
			}
			if err := common.PostFormXML(ep, ep, url.Values{"Action": {"ListQueues"}}, &res); err != nil {
				return err
			}
			if len(res.URLs) == 0 {
				fmt.Println("No queues found.")
				return nil
			}
			for _, u := range res.URLs {
				fmt.Println(u)
			}
			return nil
		},
	}
}

func newSendCmd() *cobra.Command {
	var (
		queue, body, groupID, dedupID string
		delay                         int
	)
	cmd := &cobra.Command{
		Use:   "send",
		Short: "Send a message to an SQS queue",
		Example: `  tarn sqs send --queue my-queue --body "hello world"
  tarn sqs send --queue my-queue.fifo --body "hello" --group-id g1 --dedup-id d1`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			qURL := queueURL(ep, queue)
			form := url.Values{"Action": {"SendMessage"}, "QueueUrl": {qURL}, "MessageBody": {body}}
			if delay > 0 {
				form.Set("DelaySeconds", strconv.Itoa(delay))
			}
			if groupID != "" {
				form.Set("MessageGroupId", groupID)
			}
			if dedupID != "" {
				form.Set("MessageDeduplicationId", dedupID)
			}
			var res struct {
				XMLName   xml.Name `xml:"SendMessageResponse"`
				MessageId string   `xml:"SendMessageResult>MessageId"`
				MD5       string   `xml:"SendMessageResult>MD5OfMessageBody"`
			}
			if err := common.PostFormXML(ep, qURL, form, &res); err != nil {
				return err
			}
			fmt.Printf("MessageId: %s\nMD5:       %s\n", res.MessageId, res.MD5)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&queue, "queue", "", "Queue name (required)")
	f.StringVar(&body, "body", "", "Message body (required)")
	f.IntVar(&delay, "delay", 0, "Message delay in seconds")
	f.StringVar(&groupID, "group-id", "", "Message group ID (FIFO only)")
	f.StringVar(&dedupID, "dedup-id", "", "Message deduplication ID (FIFO only)")
	common.MarkRequired(cmd, "queue", "body")
	return cmd
}

func newReceiveCmd() *cobra.Command {
	var (
		queue     string
		max, wait int
	)
	cmd := &cobra.Command{
		Use:   "receive",
		Short: "Receive messages from an SQS queue",
		Example: `  tarn sqs receive --queue my-queue
  tarn sqs receive --queue my-queue --max 5 --wait 10`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			qURL := queueURL(ep, queue)
			form := url.Values{
				"Action": {"ReceiveMessage"}, "QueueUrl": {qURL},
				"MaxNumberOfMessages": {strconv.Itoa(max)},
			}
			if wait > 0 {
				form.Set("WaitTimeSeconds", strconv.Itoa(wait))
			}
			var res struct {
				XMLName  xml.Name `xml:"ReceiveMessageResponse"`
				Messages []struct {
					MessageId     string `xml:"MessageId"`
					ReceiptHandle string `xml:"ReceiptHandle"`
					Body          string `xml:"Body"`
					MD5           string `xml:"MD5OfBody"`
				} `xml:"ReceiveMessageResult>Message"`
			}
			if err := common.PostFormXML(ep, qURL, form, &res); err != nil {
				return err
			}
			if len(res.Messages) == 0 {
				fmt.Println("No messages available.")
				return nil
			}
			for i, msg := range res.Messages {
				if i > 0 {
					fmt.Println("---")
				}
				fmt.Printf("MessageId:     %s\nReceiptHandle: %s\nMD5:           %s\nBody:          %s\n",
					msg.MessageId, msg.ReceiptHandle, msg.MD5, msg.Body)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&queue, "queue", "", "Queue name (required)")
	cmd.Flags().IntVar(&max, "max", 1, "Maximum number of messages to receive (1-10)")
	cmd.Flags().IntVar(&wait, "wait", 0, "Long poll wait time in seconds (0-20)")
	common.MarkRequired(cmd, "queue")
	return cmd
}

func newSetDLQCmd() *cobra.Command {
	var (
		queue, dlq      string
		maxReceiveCount int
		remove          bool
	)
	cmd := &cobra.Command{
		Use:   "set-dlq",
		Short: "Configure a dead-letter queue (redrive policy) for an SQS queue",
		Example: `  # Attach a DLQ — move messages after 3 failed receives
  tarn sqs set-dlq --queue my-queue --dlq my-queue-dlq --max-receive-count 3

  # Remove the DLQ configuration from a queue
  tarn sqs set-dlq --queue my-queue --remove`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !remove && dlq == "" {
				return fmt.Errorf("either --dlq or --remove is required")
			}
			ep := common.Endpoint(cmd)
			qURL := queueURL(ep, queue)
			policy := ""
			if !remove {
				if maxReceiveCount <= 0 {
					maxReceiveCount = 3
				}
				policy = redrivePolicyJSON(dlq, maxReceiveCount)
			}
			form := url.Values{
				"Action": {"SetQueueAttributes"}, "QueueUrl": {qURL},
				"Attribute.1.Name": {"RedrivePolicy"}, "Attribute.1.Value": {policy},
			}
			var res struct {
				XMLName xml.Name `xml:"SetQueueAttributesResponse"`
			}
			if err := common.PostFormXML(ep, qURL, form, &res); err != nil {
				return err
			}
			if remove {
				fmt.Printf("DLQ configuration removed from queue: %s\n", queue)
			} else {
				fmt.Printf("DLQ configured: %s -> %s (maxReceiveCount=%d)\n", queue, dlq, maxReceiveCount)
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&queue, "queue", "", "Source queue name (required)")
	f.StringVar(&dlq, "dlq", "", "Dead-letter queue name")
	f.IntVar(&maxReceiveCount, "max-receive-count", 3, "Number of receives before routing to DLQ")
	f.BoolVar(&remove, "remove", false, "Remove the DLQ configuration from the queue")
	common.MarkRequired(cmd, "queue")
	return cmd
}
