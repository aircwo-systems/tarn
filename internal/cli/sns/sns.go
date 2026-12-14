package sns

import (
	"fmt"
	"net/url"

	"github.com/aircwo-systems/tarn/internal/cli/common"
	"github.com/spf13/cobra"
)

// NewSNSCmd creates the `tarn sns` command group.
func NewSNSCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sns",
		Short: "Manage SNS topics and subscriptions",
		Long:  "Create, publish, subscribe, list, and delete SNS topics on your local Tarn instance.",
	}
	cmd.AddCommand(
		newCreateTopicCmd(), newDeleteTopicCmd(), newListTopicsCmd(),
		newPublishCmd(), newSubscribeCmd(), newUnsubscribeCmd(), newListSubscriptionsCmd(),
	)
	return cmd
}

func newCreateTopicCmd() *cobra.Command {
	var (
		name, tags string
		fifo       bool
	)
	cmd := &cobra.Command{
		Use:   "create-topic",
		Short: "Create an SNS topic",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			form := url.Values{"Action": {"CreateTopic"}, "Name": {name}}
			if fifo {
				form.Set("Attributes.entry.1.key", "FifoTopic")
				form.Set("Attributes.entry.1.value", "true")
			}
			if tags != "" {
				tagMap, err := common.ParseTagMap(tags)
				if err != nil {
					return err
				}
				for i, key := range common.SortedKeys(tagMap) {
					form.Set(fmt.Sprintf("Tags.member.%d.Key", i+1), key)
					form.Set(fmt.Sprintf("Tags.member.%d.Value", i+1), tagMap[key])
				}
			}
			var res struct {
				TopicArn string `xml:"CreateTopicResult>TopicArn"`
			}
			if err := common.PostFormXML(ep, ep, form, &res); err != nil {
				return err
			}
			fmt.Printf("Topic created: %s\n", res.TopicArn)
			return nil
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Topic name (required)")
	cmd.Flags().BoolVar(&fifo, "fifo", false, "Create a FIFO topic (name must end with .fifo)")
	cmd.Flags().StringVar(&tags, "tags", "", "Comma-separated tags in KEY=VALUE form")
	common.MarkRequired(cmd, "name")
	return cmd
}

func newDeleteTopicCmd() *cobra.Command {
	var topicArn string
	cmd := &cobra.Command{
		Use:   "delete-topic",
		Short: "Delete an SNS topic",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			if err := common.PostFormXML(ep, ep, url.Values{"Action": {"DeleteTopic"}, "TopicArn": {topicArn}}, nil); err != nil {
				return err
			}
			fmt.Printf("Topic deleted: %s\n", topicArn)
			return nil
		},
	}
	cmd.Flags().StringVar(&topicArn, "topic-arn", "", "Topic ARN (required)")
	common.MarkRequired(cmd, "topic-arn")
	return cmd
}

func newListTopicsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "list-topics",
		Aliases: []string{"ls"},
		Short:   "List SNS topics",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			var res struct {
				Topics []string `xml:"ListTopicsResult>Topics>member>TopicArn"`
			}
			if err := common.PostFormXML(ep, ep, url.Values{"Action": {"ListTopics"}}, &res); err != nil {
				return err
			}
			if len(res.Topics) == 0 {
				fmt.Println("No topics found.")
				return nil
			}
			for _, arn := range res.Topics {
				fmt.Println(arn)
			}
			return nil
		},
	}
}

func newPublishCmd() *cobra.Command {
	var topicArn, message, subject string
	cmd := &cobra.Command{
		Use:   "publish",
		Short: "Publish a message to an SNS topic",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			form := url.Values{"Action": {"Publish"}, "TopicArn": {topicArn}, "Message": {message}}
			if subject != "" {
				form.Set("Subject", subject)
			}
			var res struct {
				MessageID string `xml:"PublishResult>MessageId"`
			}
			if err := common.PostFormXML(ep, ep, form, &res); err != nil {
				return err
			}
			fmt.Printf("Message published: %s\n", res.MessageID)
			return nil
		},
	}
	cmd.Flags().StringVar(&topicArn, "topic-arn", "", "Topic ARN (required)")
	cmd.Flags().StringVar(&message, "message", "", "Message body (required)")
	cmd.Flags().StringVar(&subject, "subject", "", "Optional message subject")
	common.MarkRequired(cmd, "topic-arn", "message")
	return cmd
}

func newSubscribeCmd() *cobra.Command {
	var (
		topicArn, protocol, endpointValue, filterPolicy, filterPolicyScope string
		rawMessage                                                         bool
	)
	cmd := &cobra.Command{
		Use:   "subscribe",
		Short: "Subscribe an endpoint to an SNS topic",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			form := url.Values{
				"Action": {"Subscribe"}, "TopicArn": {topicArn},
				"Protocol": {protocol}, "Endpoint": {endpointValue},
			}
			attrIndex := 0
			addAttr := func(k, v string) {
				attrIndex++
				form.Set(fmt.Sprintf("Attributes.entry.%d.key", attrIndex), k)
				form.Set(fmt.Sprintf("Attributes.entry.%d.value", attrIndex), v)
			}
			if rawMessage {
				addAttr("RawMessageDelivery", "true")
			}
			if filterPolicy != "" {
				addAttr("FilterPolicy", filterPolicy)
			}
			if filterPolicyScope != "" {
				addAttr("FilterPolicyScope", filterPolicyScope)
			}
			var res struct {
				SubscriptionArn string `xml:"SubscribeResult>SubscriptionArn"`
			}
			if err := common.PostFormXML(ep, ep, form, &res); err != nil {
				return err
			}
			fmt.Printf("Subscription created: %s\n", res.SubscriptionArn)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&topicArn, "topic-arn", "", "Topic ARN (required)")
	f.StringVar(&protocol, "protocol", "", "Subscription protocol (required)")
	f.StringVar(&endpointValue, "endpoint", "", "Subscription endpoint ARN/name/url (required)")
	f.BoolVar(&rawMessage, "raw-message", false, "Set RawMessageDelivery=true")
	f.StringVar(&filterPolicy, "filter-policy", "", "Filter policy JSON")
	f.StringVar(&filterPolicyScope, "filter-policy-scope", "", "Filter scope: MessageAttributes or MessageBody")
	common.MarkRequired(cmd, "topic-arn", "protocol", "endpoint")
	return cmd
}

func newUnsubscribeCmd() *cobra.Command {
	var subscriptionArn string
	cmd := &cobra.Command{
		Use:   "unsubscribe",
		Short: "Delete an SNS subscription",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			if err := common.PostFormXML(ep, ep, url.Values{"Action": {"Unsubscribe"}, "SubscriptionArn": {subscriptionArn}}, nil); err != nil {
				return err
			}
			fmt.Printf("Subscription deleted: %s\n", subscriptionArn)
			return nil
		},
	}
	cmd.Flags().StringVar(&subscriptionArn, "subscription-arn", "", "Subscription ARN (required)")
	common.MarkRequired(cmd, "subscription-arn")
	return cmd
}

func newListSubscriptionsCmd() *cobra.Command {
	var topicArn string
	cmd := &cobra.Command{
		Use:   "list-subscriptions",
		Short: "List SNS subscriptions",
		RunE: func(cmd *cobra.Command, args []string) error {
			ep := common.Endpoint(cmd)
			type subItem struct {
				SubscriptionArn string `xml:"SubscriptionArn"`
				TopicArn        string `xml:"TopicArn"`
				Protocol        string `xml:"Protocol"`
				Endpoint        string `xml:"Endpoint"`
			}
			var subs []subItem
			if topicArn == "" {
				var res struct {
					Subscriptions []subItem `xml:"ListSubscriptionsResult>Subscriptions>member"`
				}
				if err := common.PostFormXML(ep, ep, url.Values{"Action": {"ListSubscriptions"}}, &res); err != nil {
					return err
				}
				subs = res.Subscriptions
			} else {
				var res struct {
					Subscriptions []subItem `xml:"ListSubscriptionsByTopicResult>Subscriptions>member"`
				}
				if err := common.PostFormXML(ep, ep, url.Values{"Action": {"ListSubscriptionsByTopic"}, "TopicArn": {topicArn}}, &res); err != nil {
					return err
				}
				subs = res.Subscriptions
			}
			if len(subs) == 0 {
				fmt.Println("No subscriptions found.")
				return nil
			}
			for _, sub := range subs {
				fmt.Printf("%s\t%s\t%s\n", sub.SubscriptionArn, sub.Protocol, sub.Endpoint)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&topicArn, "topic-arn", "", "Optional topic ARN filter")
	return cmd
}
