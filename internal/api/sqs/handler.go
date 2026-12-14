package sqs

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	sqssvc "github.com/aircwo-systems/tarn/internal/sqs"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

const xmlNS = "http://queue.amazonaws.com/doc/2012-11-05/"

var xmlReplacer = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// Handler implements HTTP handlers for the SQS query and JSON APIs.
type Handler struct{ svc *sqssvc.Service }

// NewHandler creates a new SQS API handler.
func NewHandler(svc *sqssvc.Service) *Handler { return &Handler{svc: svc} }

type sqsErr struct {
	status int
	code   string
	msg    string
}

func (e *sqsErr) Error() string { return e.msg }

func errMissing(field string) error { return &sqsErr{400, "MissingParameter", field + " is required"} }
func wrapErr(code string, err error) error {
	if err == nil {
		return nil
	}
	return &sqsErr{400, code, err.Error()}
}

func queueURLForRequest(r *http.Request, queueURL string) string {
	if r.Host == "" {
		return queueURL
	}
	u, err := url.Parse(queueURL)
	if err != nil {
		return queueURL
	}
	u.Host, u.Scheme = r.Host, "http"
	if r.TLS != nil {
		u.Scheme = "https"
	}
	return u.String()
}

type xmlOp func(*Handler, *http.Request) (string, error)

func withQueue(fn func(*Handler, *http.Request, string) (string, error)) xmlOp {
	return func(h *Handler, r *http.Request) (string, error) {
		if q := r.FormValue("QueueUrl"); q != "" {
			if name := sqssvc.QueueNameFromUrl(q); name != "" {
				return fn(h, r, name)
			}
		}
		if parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2); len(parts) == 2 && parts[1] != "" {
			return fn(h, r, parts[1])
		}
		return "", errMissing("QueueUrl")
	}
}

func withQueueEmpty(code string, fn func(*Handler, *http.Request, string) error) xmlOp {
	return withQueue(func(h *Handler, r *http.Request, q string) (string, error) {
		return "", wrapErr(code, fn(h, r, q))
	})
}

var xmlActions = map[string]xmlOp{
	"CreateQueue": func(h *Handler, r *http.Request) (string, error) {
		name := r.FormValue("QueueName")
		if name == "" {
			return "", errMissing("QueueName")
		}
		q, err := h.svc.CreateQueue(name, parseKV(r, "Attribute.%d.Name", "Attribute.%d.Value", 30), parseKV(r, "Tag.%d.Key", "Tag.%d.Value", 50))
		if err != nil {
			return "", wrapErr("InvalidParameterValue", err)
		}
		return "<QueueUrl>" + xmlEscape(queueURLForRequest(r, q.QueueUrl)) + "</QueueUrl>", nil
	},
	"DeleteQueue": withQueue(func(h *Handler, _ *http.Request, q string) (string, error) {
		_ = h.svc.DeleteQueue(q)
		return "", nil
	}),
	"ListQueues": func(h *Handler, r *http.Request) (string, error) {
		var b strings.Builder
		for _, q := range h.svc.ListQueues(r.FormValue("QueueNamePrefix")) {
			fmt.Fprintf(&b, "<QueueUrl>%s</QueueUrl>", xmlEscape(queueURLForRequest(r, q.QueueUrl)))
		}
		return b.String(), nil
	},
	"GetQueueUrl": func(h *Handler, r *http.Request) (string, error) {
		name := r.FormValue("QueueName")
		if name == "" {
			return "", errMissing("QueueName")
		}
		u, err := h.svc.GetQueueUrl(name)
		if err != nil {
			return "", wrapErr("AWS.SimpleQueueService.NonExistentQueue", err)
		}
		return "<QueueUrl>" + xmlEscape(queueURLForRequest(r, u)) + "</QueueUrl>", nil
	},
	"GetQueueAttributes": withQueue(func(h *Handler, r *http.Request, q string) (string, error) {
		attrs, err := h.svc.GetQueueAttributes(q, parseList(r, "AttributeName.%d", 30))
		if err != nil {
			return "", wrapErr("AWS.SimpleQueueService.NonExistentQueue", err)
		}
		var b strings.Builder
		for k, v := range attrs {
			fmt.Fprintf(&b, "<Attribute><Name>%s</Name><Value>%s</Value></Attribute>", xmlEscape(k), xmlEscape(v))
		}
		return b.String(), nil
	}),
	"SetQueueAttributes": withQueueEmpty("AWS.SimpleQueueService.NonExistentQueue", func(h *Handler, r *http.Request, q string) error {
		return h.svc.SetQueueAttributes(q, parseKV(r, "Attribute.%d.Name", "Attribute.%d.Value", 30))
	}),
	"SendMessage": withQueue(func(h *Handler, r *http.Request, q string) (string, error) {
		body := r.FormValue("MessageBody")
		if body == "" {
			return "", errMissing("MessageBody")
		}
		msg, err := h.svc.SendMessage(q, body, formInt(r, "DelaySeconds", 0), parseMessageAttributes(r, ""), r.FormValue("MessageGroupId"), r.FormValue("MessageDeduplicationId"))
		if err != nil {
			return "", sendErr(err)
		}
		return fmt.Sprintf("<MD5OfMessageBody>%s</MD5OfMessageBody><MessageId>%s</MessageId>%s", msg.MD5OfBody, msg.MessageId, attributeMD5XML(msg.MessageAttributes)), nil
	}),
	"SendMessageBatch": withQueue((*Handler).xmlSendBatch),
	"ReceiveMessage":   withQueue((*Handler).xmlReceive),
	"DeleteMessage": withQueue(func(h *Handler, r *http.Request, q string) (string, error) {
		handle := r.FormValue("ReceiptHandle")
		if handle == "" {
			return "", errMissing("ReceiptHandle")
		}
		return "", wrapErr("ReceiptHandleIsInvalid", h.svc.DeleteMessage(q, handle))
	}),
	"DeleteMessageBatch": withQueue(func(h *Handler, r *http.Request, q string) (string, error) {
		var ok, fail strings.Builder
		for i := 1; i <= 10; i++ {
			p := fmt.Sprintf("DeleteMessageBatchRequestEntry.%d.", i)
			id := r.FormValue(p + "Id")
			if id == "" {
				break
			}
			if err := h.svc.DeleteMessage(q, r.FormValue(p+"ReceiptHandle")); err != nil {
				fmt.Fprintf(&fail, "<BatchResultErrorEntry><Id>%s</Id><SenderFault>true</SenderFault><Code>ReceiptHandleIsInvalid</Code><Message>%s</Message></BatchResultErrorEntry>", id, err.Error())
			} else {
				fmt.Fprintf(&ok, "<DeleteMessageBatchResultEntry><Id>%s</Id></DeleteMessageBatchResultEntry>", id)
			}
		}
		return ok.String() + fail.String(), nil
	}),
	"ChangeMessageVisibility": withQueueEmpty("ReceiptHandleIsInvalid", func(h *Handler, r *http.Request, q string) error {
		return h.svc.ChangeMessageVisibility(q, r.FormValue("ReceiptHandle"), formInt(r, "VisibilityTimeout", 0))
	}),
	"PurgeQueue": withQueueEmpty("AWS.SimpleQueueService.NonExistentQueue", func(h *Handler, _ *http.Request, q string) error { return h.svc.PurgeQueue(q) }),
	"TagQueue": withQueueEmpty("AWS.SimpleQueueService.NonExistentQueue", func(h *Handler, r *http.Request, q string) error {
		return h.svc.TagQueue(q, parseKV(r, "Tag.%d.Key", "Tag.%d.Value", 50))
	}),
	"UntagQueue": withQueueEmpty("AWS.SimpleQueueService.NonExistentQueue", func(h *Handler, r *http.Request, q string) error {
		return h.svc.UntagQueue(q, parseList(r, "TagKey.%d", 50))
	}),
	"ListQueueTags": withQueue(func(h *Handler, _ *http.Request, q string) (string, error) {
		tags, err := h.svc.ListQueueTags(q)
		if err != nil {
			return "", wrapErr("AWS.SimpleQueueService.NonExistentQueue", err)
		}
		keys := make([]string, 0, len(tags))
		for k := range tags {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		var b strings.Builder
		for _, k := range keys {
			fmt.Fprintf(&b, "<Tag><Key>%s</Key><Value>%s</Value></Tag>", xmlEscape(k), xmlEscape(tags[k]))
		}
		return b.String(), nil
	}),
}

// Dispatch routes SQS requests by protocol (JSON 1.0 or Query/XML).
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	if isJSONProtocol(r) {
		h.dispatchJSON(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	action := r.FormValue("Action")
	if action == "" {
		writeXMLError(w, 400, "MissingAction", "No Action parameter provided")
		return
	}
	fn, ok := xmlActions[action]
	if !ok {
		log.Printf("[sqs] unhandled action (returning empty OK): %s", action)
		writeXMLResult(w, action, "")
		return
	}
	inner, err := fn(h, r)
	if err != nil {
		var se *sqsErr
		if errors.As(err, &se) {
			writeXMLError(w, se.status, se.code, se.msg)
			return
		}
		writeXMLError(w, 500, "InternalError", err.Error())
		return
	}
	writeXMLResult(w, action, inner)
}

func (h *Handler) xmlSendBatch(r *http.Request, q string) (string, error) {
	var ok, fail strings.Builder
	for i := 1; i <= 10; i++ {
		p := fmt.Sprintf("SendMessageBatchRequestEntry.%d.", i)
		id := r.FormValue(p + "Id")
		if id == "" {
			break
		}
		msg, err := h.svc.SendMessage(q, r.FormValue(p+"MessageBody"), formInt(r, p+"DelaySeconds", 0),
			parseMessageAttributes(r, p), r.FormValue(p+"MessageGroupId"), r.FormValue(p+"MessageDeduplicationId"))
		if err != nil {
			code, sf := batchErrorCode(err)
			fmt.Fprintf(&fail, "<BatchResultErrorEntry><Id>%s</Id><SenderFault>%t</SenderFault><Code>%s</Code><Message>%s</Message></BatchResultErrorEntry>", id, sf, code, xmlEscape(err.Error()))
		} else {
			fmt.Fprintf(&ok, "<SendMessageBatchResultEntry><Id>%s</Id><MessageId>%s</MessageId><MD5OfMessageBody>%s</MD5OfMessageBody>%s</SendMessageBatchResultEntry>", id, msg.MessageId, msg.MD5OfBody, attributeMD5XML(msg.MessageAttributes))
		}
	}
	return ok.String() + fail.String(), nil
}

func (h *Handler) xmlReceive(r *http.Request, q string) (string, error) {
	msgs, err := h.svc.ReceiveMessageUntil(q, formInt(r, "MaxNumberOfMessages", 1), formInt(r, "VisibilityTimeout", -1), formInt(r, "WaitTimeSeconds", 0), r.Context().Done())
	if err != nil {
		return "", wrapErr("AWS.SimpleQueueService.NonExistentQueue", err)
	}
	requested := parseList(r, "MessageAttributeName.%d", 0)
	var b strings.Builder
	for _, m := range msgs {
		var attrs strings.Builder
		fmt.Fprintf(&attrs, "<Attribute><Name>SenderId</Name><Value>000000000000</Value></Attribute>"+
			"<Attribute><Name>SentTimestamp</Name><Value>%d</Value></Attribute>"+
			"<Attribute><Name>ApproximateReceiveCount</Name><Value>%d</Value></Attribute>"+
			"<Attribute><Name>ApproximateFirstReceiveTimestamp</Name><Value>%d</Value></Attribute>",
			m.SentTimestamp, m.ApproximateReceiveCount, m.ApproximateFirstReceiveTimestamp)
		selected := selectMessageAttributes(m.MessageAttributes, requested)
		attrs.WriteString(attributeMD5XML(selected))
		for k, attr := range selected {
			val := "<StringValue>" + xmlEscape(attr.StringValue) + "</StringValue>"
			if strings.SplitN(attr.DataType, ".", 2)[0] == "Binary" {
				val = "<BinaryValue>" + base64.StdEncoding.EncodeToString(attr.BinaryValue) + "</BinaryValue>"
			}
			fmt.Fprintf(&attrs, "<MessageAttribute><Name>%s</Name><Value><DataType>%s</DataType>%s</Value></MessageAttribute>", xmlEscape(k), xmlEscape(attr.DataType), val)
		}
		fmt.Fprintf(&b, "<Message><MessageId>%s</MessageId><ReceiptHandle>%s</ReceiptHandle><MD5OfBody>%s</MD5OfBody><Body>%s</Body>%s</Message>",
			m.MessageId, m.ReceiptHandle, m.MD5OfBody, xmlEscape(m.Body), attrs.String())
	}
	return b.String(), nil
}

func formInt(r *http.Request, key string, def int) int {
	if v := r.FormValue(key); v != "" {
		n, _ := strconv.Atoi(v)
		return n
	}
	return def
}

func parseKV(r *http.Request, kFmt, vFmt string, max int) map[string]string {
	out := make(map[string]string)
	for i := 1; i <= max; i++ {
		k := r.FormValue(fmt.Sprintf(kFmt, i))
		if k == "" {
			break
		}
		out[k] = r.FormValue(fmt.Sprintf(vFmt, i))
	}
	return out
}

func parseList(r *http.Request, fmtStr string, max int) []string {
	var out []string
	for i := 1; max == 0 || i <= max; i++ {
		v := r.FormValue(fmt.Sprintf(fmtStr, i))
		if v == "" {
			break
		}
		out = append(out, v)
	}
	return out
}

func parseMessageAttributes(r *http.Request, prefix string) map[string]*types.MessageAttribute {
	attrs := make(map[string]*types.MessageAttribute)
	for i := 1; i <= 10; i++ {
		name := r.FormValue(fmt.Sprintf("%sMessageAttribute.%d.Name", prefix, i))
		if name == "" {
			break
		}
		var bin []byte
		if s := r.FormValue(fmt.Sprintf("%sMessageAttribute.%d.Value.BinaryValue", prefix, i)); s != "" {
			bin, _ = base64.StdEncoding.DecodeString(s)
		}
		attrs[name] = &types.MessageAttribute{
			DataType:    r.FormValue(fmt.Sprintf("%sMessageAttribute.%d.Value.DataType", prefix, i)),
			StringValue: r.FormValue(fmt.Sprintf("%sMessageAttribute.%d.Value.StringValue", prefix, i)),
			BinaryValue: bin,
		}
	}
	if len(attrs) == 0 {
		return nil
	}
	return attrs
}

func writeXMLResult(w http.ResponseWriter, action, inner string) {
	result := fmt.Sprintf("<%sResult/>", action)
	if inner != "" {
		result = fmt.Sprintf("<%sResult>%s</%sResult>", action, inner, action)
	}
	w.Header().Set("Content-Type", awsproto.ContentTextXML)
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<?xml version="1.0"?><%sResponse xmlns="%s">%s<ResponseMetadata><RequestId>%s</RequestId></ResponseMetadata></%sResponse>`,
		action, xmlNS, result, uuid.NewString(), action)
}

func writeXMLError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", awsproto.ContentTextXML)
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0"?><ErrorResponse xmlns="%s"><Error><Type>Sender</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>%s</RequestId></ErrorResponse>`,
		xmlNS, code, xmlEscape(message), uuid.NewString())
}

func sendErr(err error) error {
	var derr *sqssvc.DisruptError
	if errors.As(err, &derr) {
		return &sqsErr{derr.StatusCode, derr.Code, derr.Message}
	}
	return &sqsErr{400, "InvalidParameterValue", err.Error()}
}

func batchErrorCode(err error) (string, bool) {
	var derr *sqssvc.DisruptError
	if errors.As(err, &derr) {
		return derr.Code, derr.StatusCode < 500
	}
	return "InvalidParameterValue", true
}

func xmlEscape(s string) string { return xmlReplacer.Replace(s) }
