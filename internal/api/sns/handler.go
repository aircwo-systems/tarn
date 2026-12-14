package sns

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	snssvc "github.com/aircwo-systems/tarn/internal/sns"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

const xmlNS = "http://sns.amazonaws.com/doc/2010-03-31/"

var xmlReplacer = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

type snsErr struct {
	status int
	code   string
	msg    string
}

func (e *snsErr) Error() string { return e.msg }

func invalidParam(msg string) error { return &snsErr{http.StatusBadRequest, "InvalidParameter", msg} }
func notFoundErr(err error) error   { return &snsErr{http.StatusNotFound, "NotFound", err.Error()} }

type snsOp func(*Handler, *http.Request) (string, error)

func withParam(name string, fn func(*Handler, *http.Request, string) (string, error)) snsOp {
	return func(h *Handler, r *http.Request) (string, error) {
		v := strings.TrimSpace(r.FormValue(name))
		if v == "" {
			return "", invalidParam(name + " is required")
		}
		return fn(h, r, v)
	}
}

func withResourceARN(fn func(*Handler, *http.Request, string) (string, error)) snsOp {
	return func(h *Handler, r *http.Request) (string, error) {
		arn := firstNonEmpty(strings.TrimSpace(r.FormValue("ResourceArn")), strings.TrimSpace(r.FormValue("TopicArn")))
		if arn == "" {
			return "", invalidParam("ResourceArn is required")
		}
		return fn(h, r, arn)
	}
}

func setAttrOp(param string, fn func(*snssvc.Service, string, string, string) error) snsOp {
	return func(h *Handler, r *http.Request) (string, error) {
		arn, name := strings.TrimSpace(r.FormValue(param)), strings.TrimSpace(r.FormValue("AttributeName"))
		if arn == "" || name == "" {
			return "", invalidParam(param + " and AttributeName are required")
		}
		return "", fn(h.svc, arn, name, r.FormValue("AttributeValue"))
	}
}

func getAttrOp(param string, fn func(*snssvc.Service, string) (map[string]string, error)) snsOp {
	return withParam(param, func(h *Handler, _ *http.Request, arn string) (string, error) {
		attrs, err := fn(h.svc, arn)
		if err != nil {
			return "", notFoundErr(err)
		}
		return "<Attributes>" + xmlAttributes(attrs) + "</Attributes>", nil
	})
}

var snsActions = map[string]snsOp{
	"CreateTopic": withParam("Name", func(h *Handler, r *http.Request, name string) (string, error) {
		t, err := h.svc.CreateTopic(name, parseAttrs(r), parseTags(r))
		if err != nil {
			return "", invalidParam(err.Error())
		}
		return "<TopicArn>" + xmlEscape(t.TopicArn) + "</TopicArn>", nil
	}),
	"DeleteTopic": withParam("TopicArn", func(h *Handler, _ *http.Request, arn string) (string, error) {
		return "", h.svc.DeleteTopic(arn)
	}),
	"ListTopics": func(h *Handler, _ *http.Request) (string, error) {
		topics := h.svc.ListTopics()
		var b strings.Builder
		for i, t := range topics {
			fmt.Fprintf(&b, "<member><TopicArn>%s</TopicArn></member>", xmlEscape(t.TopicArn))
			if i+1 < len(topics) {
				b.WriteByte('\n')
			}
		}
		return "<Topics>" + b.String() + "</Topics>", nil
	},
	"GetTopicAttributes": getAttrOp("TopicArn", (*snssvc.Service).GetTopicAttributes),
	"SetTopicAttributes": setAttrOp("TopicArn", (*snssvc.Service).SetTopicAttribute),
	"Subscribe": func(h *Handler, r *http.Request) (string, error) {
		arn, proto, ep := strings.TrimSpace(r.FormValue("TopicArn")), strings.TrimSpace(r.FormValue("Protocol")), strings.TrimSpace(r.FormValue("Endpoint"))
		if arn == "" || proto == "" || ep == "" {
			return "", invalidParam("TopicArn, Protocol and Endpoint are required")
		}
		sub, err := h.svc.Subscribe(arn, proto, ep, parseAttrs(r))
		if err != nil {
			return "", err
		}
		return "<SubscriptionArn>" + xmlEscape(sub.SubscriptionArn) + "</SubscriptionArn>", nil
	},
	"Unsubscribe": withParam("SubscriptionArn", func(h *Handler, _ *http.Request, arn string) (string, error) {
		return "", h.svc.Unsubscribe(arn)
	}),
	"ListSubscriptions": func(h *Handler, _ *http.Request) (string, error) {
		return "<Subscriptions>" + xmlSubscriptions(h.svc.ListSubscriptions()) + "</Subscriptions>", nil
	},
	"ListSubscriptionsByTopic": withParam("TopicArn", func(h *Handler, _ *http.Request, arn string) (string, error) {
		subs, err := h.svc.ListSubscriptionsByTopic(arn)
		if err != nil {
			return "", notFoundErr(err)
		}
		return "<Subscriptions>" + xmlSubscriptions(subs) + "</Subscriptions>", nil
	}),
	"GetSubscriptionAttributes": getAttrOp("SubscriptionArn", (*snssvc.Service).GetSubscriptionAttributes),
	"SetSubscriptionAttributes": setAttrOp("SubscriptionArn", (*snssvc.Service).SetSubscriptionAttribute),
	"Publish":                   (*Handler).publish,
	"PublishBatch":              (*Handler).publishBatch,
	"TagResource": withResourceARN(func(h *Handler, r *http.Request, arn string) (string, error) {
		return "", h.svc.TagTopic(arn, parseTags(r))
	}),
	"UntagResource": withResourceARN(func(h *Handler, r *http.Request, arn string) (string, error) {
		var keys []string
		for i := 1; i <= 100; i++ {
			if k := firstNonEmpty(strings.TrimSpace(r.FormValue(fmt.Sprintf("TagKeys.member.%d", i))), strings.TrimSpace(r.FormValue(fmt.Sprintf("TagKey.%d", i)))); k != "" {
				keys = append(keys, k)
			}
		}
		return "", h.svc.UntagTopic(arn, keys)
	}),
	"ListTagsForResource": withResourceARN(func(h *Handler, _ *http.Request, arn string) (string, error) {
		tags, err := h.svc.ListTopicTags(arn)
		if err != nil {
			return "", notFoundErr(err)
		}
		return "<Tags>" + xmlMap(tags, "member", "Key", "Value") + "</Tags>", nil
	}),
}

// IsSNSAction reports whether an action should be routed to SNS query API.
func IsSNSAction(action string) bool {
	_, ok := snsActions[strings.TrimSpace(action)]
	return ok
}

// IsSNSRequest reports whether the request is an SNS query-protocol call.
func IsSNSRequest(r *http.Request) bool { return r.FormValue("Version") == "2010-03-31" }

// Handler implements HTTP handlers for SNS query API.
type Handler struct{ svc *snssvc.Service }

// NewHandler creates a new SNS API handler.
func NewHandler(svc *snssvc.Service) *Handler { return &Handler{svc: svc} }

// Dispatch routes SNS requests by Action parameter.
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeError(w, http.StatusBadRequest, "InvalidParameter", err.Error())
		return
	}
	action := strings.TrimSpace(r.FormValue("Action"))
	if action == "" {
		writeError(w, http.StatusBadRequest, "InvalidAction", "No Action parameter provided")
		return
	}
	fn, ok := snsActions[action]
	if !ok {
		log.Printf("[sns] unhandled action (returning empty OK): %s", action)
		writeResult(w, action, "")
		return
	}
	inner, err := fn(h, r)
	if err != nil {
		var se *snsErr
		if errors.As(err, &se) {
			writeError(w, se.status, se.code, se.msg)
		} else if strings.Contains(strings.ToLower(err.Error()), "not found") {
			writeError(w, http.StatusNotFound, "NotFound", err.Error())
		} else {
			writeError(w, http.StatusBadRequest, "InvalidParameter", err.Error())
		}
		return
	}
	writeResult(w, action, inner)
}

func (h *Handler) publish(r *http.Request) (string, error) {
	msg := r.FormValue("Message")
	if strings.TrimSpace(msg) == "" {
		return "", invalidParam("Message is required")
	}
	msgStruct := strings.TrimSpace(r.FormValue("MessageStructure"))
	if strings.EqualFold(msgStruct, "json") {
		var env map[string]string
		if err := json.Unmarshal([]byte(msg), &env); err != nil {
			return "", invalidParam("Message must be valid JSON when MessageStructure=json")
		}
		if def, ok := env["default"]; ok {
			msg = def
		}
	}
	out, err := h.svc.Publish(r.Context(), snssvc.PublishInput{
		TopicArn:               strings.TrimSpace(r.FormValue("TopicArn")),
		TargetArn:              strings.TrimSpace(r.FormValue("TargetArn")),
		Message:                msg,
		Subject:                r.FormValue("Subject"),
		MessageStructure:       msgStruct,
		MessageGroupID:         strings.TrimSpace(r.FormValue("MessageGroupId")),
		MessageDeduplicationID: strings.TrimSpace(r.FormValue("MessageDeduplicationId")),
		MessageAttributes:      parseMessageAttributes(r),
	})
	if err != nil {
		return "", err
	}
	return "<MessageId>" + xmlEscape(out.MessageID) + "</MessageId>", nil
}

func (h *Handler) publishBatch(r *http.Request) (string, error) {
	topicArn := strings.TrimSpace(r.FormValue("TopicArn"))
	if topicArn == "" {
		return "", invalidParam("TopicArn is required")
	}
	var successful, failed strings.Builder
	count := 0
	for i := 1; i <= 100; i++ {
		prefix := fmt.Sprintf("PublishBatchRequestEntries.member.%d.", i)
		id := strings.TrimSpace(r.FormValue(prefix + "Id"))
		if id == "" {
			break
		}
		count++
		out, err := h.svc.Publish(r.Context(), snssvc.PublishInput{
			TopicArn:               topicArn,
			Message:                r.FormValue(prefix + "Message"),
			MessageGroupID:         strings.TrimSpace(r.FormValue(prefix + "MessageGroupId")),
			MessageDeduplicationID: strings.TrimSpace(r.FormValue(prefix + "MessageDeduplicationId")),
		})
		if err != nil {
			fmt.Fprintf(&failed, `<member><Id>%s</Id><Code>InternalError</Code><Message>%s</Message><SenderFault>false</SenderFault></member>`, xmlEscape(id), xmlEscape(err.Error()))
		} else {
			fmt.Fprintf(&successful, `<member><Id>%s</Id><MessageId>%s</MessageId></member>`, xmlEscape(id), xmlEscape(out.MessageID))
		}
	}
	if count == 0 {
		return "", invalidParam("At least one entry is required")
	}
	return "<Successful>" + successful.String() + "</Successful><Failed>" + failed.String() + "</Failed>", nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func parseAttrs(r *http.Request) map[string]string {
	return parseKV(r, "Attributes.entry.%d.key", "Attributes.entry.%d.value", "Attributes.entry.%d.Key", "Attributes.entry.%d.Value")
}

func parseTags(r *http.Request) map[string]string {
	return parseKV(r, "Tags.member.%d.Key", "Tags.member.%d.Value", "Tag.%d.Key", "Tag.%d.Value")
}

func parseKV(r *http.Request, k1, v1, k2, v2 string) map[string]string {
	out := make(map[string]string)
	for i := 1; i <= 100; i++ {
		if k := firstNonEmpty(strings.TrimSpace(r.FormValue(fmt.Sprintf(k1, i))), strings.TrimSpace(r.FormValue(fmt.Sprintf(k2, i)))); k != "" {
			out[k] = firstNonEmpty(r.FormValue(fmt.Sprintf(v1, i)), r.FormValue(fmt.Sprintf(v2, i)))
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseMessageAttributes(r *http.Request) map[string]types.SNSMessageAttribute {
	out := make(map[string]types.SNSMessageAttribute)
	for i := 1; i <= 100; i++ {
		name := strings.TrimSpace(r.FormValue(fmt.Sprintf("MessageAttributes.entry.%d.Name", i)))
		if name == "" {
			continue
		}
		out[name] = types.SNSMessageAttribute{
			DataType:    firstNonEmpty(strings.TrimSpace(r.FormValue(fmt.Sprintf("MessageAttributes.entry.%d.Value.DataType", i))), "String"),
			StringValue: r.FormValue(fmt.Sprintf("MessageAttributes.entry.%d.Value.StringValue", i)),
			BinaryValue: r.FormValue(fmt.Sprintf("MessageAttributes.entry.%d.Value.BinaryValue", i)),
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func xmlSubscriptions(subs []*types.SNSSubscription) string {
	var b strings.Builder
	for i, s := range subs {
		fmt.Fprintf(&b, "<member><SubscriptionArn>%s</SubscriptionArn><TopicArn>%s</TopicArn><Protocol>%s</Protocol><Endpoint>%s</Endpoint><Owner>%s</Owner></member>",
			xmlEscape(s.SubscriptionArn), xmlEscape(s.TopicArn), xmlEscape(s.Protocol), xmlEscape(s.Endpoint), xmlEscape(s.Owner))
		if i+1 < len(subs) {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func xmlAttributes(attrs map[string]string) string { return xmlMap(attrs, "entry", "key", "value") }

func xmlMap(m map[string]string, elem, kTag, vTag string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for i, k := range keys {
		fmt.Fprintf(&b, "<%s><%s>%s</%s><%s>%s</%s></%s>", elem, kTag, xmlEscape(k), kTag, vTag, xmlEscape(m[k]), vTag, elem)
		if i+1 < len(keys) {
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func writeResult(w http.ResponseWriter, action, inner string) {
	result := fmt.Sprintf("<%sResult/>", action)
	if inner != "" {
		result = fmt.Sprintf("<%sResult>%s</%sResult>", action, inner, action)
	}
	w.Header().Set("Content-Type", awsproto.ContentTextXML)
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<?xml version="1.0"?><%sResponse xmlns="%s">%s<ResponseMetadata><RequestId>%s</RequestId></ResponseMetadata></%sResponse>`,
		action, xmlNS, result, uuid.NewString(), action)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	if status < 400 {
		status = http.StatusBadRequest
	}
	w.Header().Set("Content-Type", awsproto.ContentTextXML)
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0"?><ErrorResponse xmlns="%s"><Error><Type>Sender</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>%s</RequestId></ErrorResponse>`,
		xmlNS, xmlEscape(code), xmlEscape(message), uuid.NewString())
}

func xmlEscape(s string) string { return xmlReplacer.Replace(s) }
