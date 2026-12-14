package sqs

import (
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	sqssvc "github.com/aircwo-systems/tarn/internal/sqs"
	"github.com/aircwo-systems/tarn/pkg/types"
	"github.com/google/uuid"
)

func isJSONProtocol(r *http.Request) bool {
	_, ok := awsproto.TargetAction(r, "AmazonSQS.")
	return ok
}

type jsonCtx struct {
	h *Handler
	r *http.Request
}

type sqsBatchEntry struct {
	Id, MessageBody, ReceiptHandle, MessageGroupId, MessageDeduplicationId string
	DelaySeconds                                                           int
	MessageAttributes                                                      map[string]*types.MessageAttribute
}

type sqsReq struct {
	QueueName, QueueNamePrefix, QueueUrl, MessageBody, ReceiptHandle string
	MessageGroupId, MessageDeduplicationId                           string
	Attributes                                                       map[string]string
	AttributeNames, TagKeys, MessageAttributeNames                   []string
	Tags                                                             map[string]string `json:"Tags"`
	CreateTags                                                       map[string]string `json:"tags"`
	DelaySeconds, MaxNumberOfMessages, VisibilityTimeout             int
	WaitTimeSeconds                                                  int
	MessageAttributes                                                map[string]*types.MessageAttribute
	Entries                                                          []sqsBatchEntry
}

func jop(fn func(*jsonCtx, *sqsReq) (any, error)) func(*jsonCtx, []byte) (any, error) {
	return awsproto.Op(fn, func(error) error { return &sqsErr{400, "InvalidRequest", "invalid JSON"} })
}

func qop(fn func(*jsonCtx, string, *sqsReq) (any, error)) func(*jsonCtx, []byte) (any, error) {
	return jop(func(c *jsonCtx, req *sqsReq) (any, error) {
		name := sqssvc.QueueNameFromUrl(req.QueueUrl)
		if name == "" {
			return nil, errMissing("QueueUrl")
		}
		return fn(c, name, req)
	})
}

func qEmpty(code string, fn func(*sqssvc.Service, string, *sqsReq) error) func(*jsonCtx, []byte) (any, error) {
	return qop(func(c *jsonCtx, name string, req *sqsReq) (any, error) {
		return map[string]any{}, wrapErr(code, fn(c.h.svc, name, req))
	})
}

type batchFail struct {
	Id, Code, Message string
	SenderFault       bool
}

var jsonOps = map[string]func(*jsonCtx, []byte) (any, error){
	"CreateQueue": jop(func(c *jsonCtx, req *sqsReq) (any, error) {
		if req.QueueName == "" {
			return nil, errMissing("QueueName")
		}
		tags := req.CreateTags
		if tags == nil {
			tags = req.Tags
		}
		q, err := c.h.svc.CreateQueue(req.QueueName, req.Attributes, tags)
		if err != nil {
			return nil, wrapErr("InvalidParameterValue", err)
		}
		return map[string]string{"QueueUrl": queueURLForRequest(c.r, q.QueueUrl)}, nil
	}),
	"DeleteQueue": qop(func(c *jsonCtx, name string, _ *sqsReq) (any, error) {
		_ = c.h.svc.DeleteQueue(name)
		return map[string]any{}, nil
	}),
	"ListQueues": jop(func(c *jsonCtx, req *sqsReq) (any, error) {
		queues := c.h.svc.ListQueues(req.QueueNamePrefix)
		urls := make([]string, 0, len(queues))
		for _, q := range queues {
			urls = append(urls, queueURLForRequest(c.r, q.QueueUrl))
		}
		return map[string]any{"QueueUrls": urls}, nil
	}),
	"GetQueueUrl": jop(func(c *jsonCtx, req *sqsReq) (any, error) {
		if req.QueueName == "" {
			return nil, errMissing("QueueName")
		}
		u, err := c.h.svc.GetQueueUrl(req.QueueName)
		if err != nil {
			return nil, wrapErr("QueueDoesNotExist", err)
		}
		return map[string]string{"QueueUrl": queueURLForRequest(c.r, u)}, nil
	}),
	"GetQueueAttributes": qop(func(c *jsonCtx, name string, req *sqsReq) (any, error) {
		attrs, err := c.h.svc.GetQueueAttributes(name, req.AttributeNames)
		return map[string]any{"Attributes": attrs}, wrapErr("QueueDoesNotExist", err)
	}),
	"SetQueueAttributes": qEmpty("QueueDoesNotExist", func(s *sqssvc.Service, name string, r *sqsReq) error { return s.SetQueueAttributes(name, r.Attributes) }),
	"SendMessage": qop(func(c *jsonCtx, name string, req *sqsReq) (any, error) {
		if req.MessageBody == "" {
			return nil, errMissing("MessageBody")
		}
		msg, err := c.h.svc.SendMessage(name, req.MessageBody, req.DelaySeconds, req.MessageAttributes, req.MessageGroupId, req.MessageDeduplicationId)
		if err != nil {
			return nil, sendErr(err)
		}
		resp := map[string]string{"MessageId": msg.MessageId, "MD5OfMessageBody": msg.MD5OfBody}
		if d := attributeMD5(msg.MessageAttributes); d != "" {
			resp["MD5OfMessageAttributes"] = d
		}
		return resp, nil
	}),
	"SendMessageBatch": qop(func(c *jsonCtx, name string, req *sqsReq) (any, error) {
		type okEntry struct {
			MD5OfMessageAttributes          string `json:",omitempty"`
			Id, MessageId, MD5OfMessageBody string
		}
		var ok []okEntry
		var fail []batchFail
		for _, e := range req.Entries {
			msg, err := c.h.svc.SendMessage(name, e.MessageBody, e.DelaySeconds, e.MessageAttributes, e.MessageGroupId, e.MessageDeduplicationId)
			if err != nil {
				code, sf := batchErrorCode(err)
				fail = append(fail, batchFail{Id: e.Id, Code: code, Message: err.Error(), SenderFault: sf})
			} else {
				ok = append(ok, okEntry{Id: e.Id, MessageId: msg.MessageId, MD5OfMessageBody: msg.MD5OfBody, MD5OfMessageAttributes: attributeMD5(msg.MessageAttributes)})
			}
		}
		return map[string]any{"Successful": ok, "Failed": fail}, nil
	}),
	"ReceiveMessage": qop(func(c *jsonCtx, name string, req *sqsReq) (any, error) {
		maxCount, visTimeout := req.MaxNumberOfMessages, req.VisibilityTimeout
		if maxCount == 0 {
			maxCount = 1
		}
		if visTimeout == 0 {
			visTimeout = -1
		}
		msgs, err := c.h.svc.ReceiveMessageUntil(name, maxCount, visTimeout, req.WaitTimeSeconds, c.r.Context().Done())
		if err != nil {
			return nil, wrapErr("QueueDoesNotExist", err)
		}
		type jsonMessage struct {
			MD5OfMessageAttributes              string `json:",omitempty"`
			MessageId, ReceiptHandle, MD5OfBody string
			Body                                string
			Attributes                          map[string]string
			MessageAttributes                   map[string]*types.MessageAttribute `json:",omitempty"`
		}
		out := make([]jsonMessage, 0, len(msgs))
		for _, m := range msgs {
			sel := selectMessageAttributes(m.MessageAttributes, req.MessageAttributeNames)
			out = append(out, jsonMessage{
				MessageId: m.MessageId, ReceiptHandle: m.ReceiptHandle, MD5OfBody: m.MD5OfBody, Body: m.Body,
				Attributes: map[string]string{
					"SenderId":                         "000000000000",
					"SentTimestamp":                    strconv.FormatInt(m.SentTimestamp, 10),
					"ApproximateReceiveCount":          strconv.Itoa(m.ApproximateReceiveCount),
					"ApproximateFirstReceiveTimestamp": strconv.FormatInt(m.ApproximateFirstReceiveTimestamp, 10),
				},
				MessageAttributes: sel, MD5OfMessageAttributes: attributeMD5(sel),
			})
		}
		return map[string]any{"Messages": out}, nil
	}),
	"DeleteMessage": qop(func(c *jsonCtx, name string, req *sqsReq) (any, error) {
		if req.ReceiptHandle == "" {
			return nil, errMissing("ReceiptHandle")
		}
		return map[string]any{}, wrapErr("ReceiptHandleIsInvalid", c.h.svc.DeleteMessage(name, req.ReceiptHandle))
	}),
	"DeleteMessageBatch": qop(func(c *jsonCtx, name string, req *sqsReq) (any, error) {
		var ok []struct{ Id string }
		var fail []batchFail
		for _, e := range req.Entries {
			if err := c.h.svc.DeleteMessage(name, e.ReceiptHandle); err != nil {
				fail = append(fail, batchFail{Id: e.Id, Code: "ReceiptHandleIsInvalid", Message: err.Error(), SenderFault: true})
			} else {
				ok = append(ok, struct{ Id string }{Id: e.Id})
			}
		}
		return map[string]any{"Successful": ok, "Failed": fail}, nil
	}),
	"ChangeMessageVisibility": qEmpty("ReceiptHandleIsInvalid", func(s *sqssvc.Service, name string, r *sqsReq) error {
		return s.ChangeMessageVisibility(name, r.ReceiptHandle, r.VisibilityTimeout)
	}),
	"PurgeQueue": qEmpty("QueueDoesNotExist", func(s *sqssvc.Service, name string, _ *sqsReq) error { return s.PurgeQueue(name) }),
	"TagQueue":   qEmpty("QueueDoesNotExist", func(s *sqssvc.Service, name string, r *sqsReq) error { return s.TagQueue(name, r.Tags) }),
	"UntagQueue": qEmpty("QueueDoesNotExist", func(s *sqssvc.Service, name string, r *sqsReq) error { return s.UntagQueue(name, r.TagKeys) }),
	"ListQueueTags": qop(func(c *jsonCtx, name string, _ *sqsReq) (any, error) {
		tags, err := c.h.svc.ListQueueTags(name)
		return map[string]any{"Tags": tags}, wrapErr("QueueDoesNotExist", err)
	}),
}

func (h *Handler) dispatchJSON(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSONError(w, 400, "InvalidRequest", "failed to read request body")
		return
	}
	action, _ := awsproto.TargetAction(r, "AmazonSQS.")
	fn, ok := jsonOps[action]
	if !ok {
		log.Printf("[sqs] unhandled JSON action (returning empty OK): %s", action)
		writeJSON(w, 200, map[string]any{})
		return
	}
	out, err := fn(&jsonCtx{h: h, r: r}, body)
	if err != nil {
		var se *sqsErr
		if errors.As(err, &se) {
			writeJSONError(w, se.status, se.code, se.msg)
			return
		}
		writeJSONError(w, 500, "InternalError", err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("X-Amzn-RequestId", uuid.NewString())
	awsproto.WriteTypedJSON(w, awsproto.ContentAMZ10, status, v)
}

var sqsQueryErrorCodes = map[string]string{
	"QueueDoesNotExist":      "AWS.SimpleQueueService.NonExistentQueue",
	"ReceiptHandleIsInvalid": "ReceiptHandleIsInvalid",
	"InvalidParameterValue":  "InvalidParameterValue",
	"MissingParameter":       "MissingParameter",
}

func writeJSONError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("X-Amzn-RequestId", uuid.NewString())
	if queryCode, ok := sqsQueryErrorCodes[code]; ok {
		w.Header().Set("X-Amzn-Query-Error", queryCode+";Sender")
	}
	awsproto.WriteAMZError(w, awsproto.ContentAMZ10, status, code, message)
}
