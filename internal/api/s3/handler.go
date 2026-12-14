package s3

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
	"github.com/aircwo-systems/tarn/internal/cors"
	s3svc "github.com/aircwo-systems/tarn/internal/s3"
	"github.com/aircwo-systems/tarn/pkg/types"
)

const s3Namespace = "http://s3.amazonaws.com/doc/2006-03-01/"

type multipartUpload struct {
	bucket, key, contentType string
	parts                    map[int][]byte
}

// Handler serves the S3 REST XML API.
type Handler struct {
	svc       *s3svc.Service
	mu        sync.Mutex
	uploads   map[string]*multipartUpload
	uploadSeq int
}

// NewHandler creates a new S3 API handler.
func NewHandler(svc *s3svc.Service) *Handler {
	return &Handler{svc: svc, uploads: make(map[string]*multipartUpload)}
}

func virtualHostedBucket(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, ".")
	if host == "" || net.ParseIP(host) != nil || !strings.HasSuffix(host, ".localhost") {
		return ""
	}
	bucket, _, _ := strings.Cut(host, ".")
	return bucket
}

type bucketSubFn func(*Handler, http.ResponseWriter, *http.Request, string)

func putXMLSub[T any](strict bool, save func(*s3svc.Service, string, T) error) bucketSubFn {
	return func(h *Handler, w http.ResponseWriter, r *http.Request, bucket string) {
		var v T
		if !decodeXML(w, r, &v, strict) {
			return
		}
		if checkInternalErr(w, save(h.svc, bucket, v)) {
			w.WriteHeader(http.StatusOK)
		}
	}
}

func getXMLSub(notFoundCode, notFoundMsg string, build func(*s3svc.Service, string) (any, bool)) bucketSubFn {
	return func(h *Handler, w http.ResponseWriter, _ *http.Request, bucket string) {
		v, ok := build(h.svc, bucket)
		if !ok {
			writeS3Error(w, http.StatusNotFound, notFoundCode, notFoundMsg)
			return
		}
		writeXML(w, http.StatusOK, v)
	}
}

func putNoop(_ *Handler, w http.ResponseWriter, r *http.Request, _ string) {
	_, _ = io.Copy(io.Discard, r.Body)
	w.WriteHeader(http.StatusOK)
}

var bucketPutSubs = map[string]bucketSubFn{
	"notification": (*Handler).putBucketNotification,
	"policy": func(h *Handler, w http.ResponseWriter, r *http.Request, bucket string) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeS3Error(w, http.StatusBadRequest, "MalformedPolicy", "Unable to read policy body")
			return
		}
		if checkInternalErr(w, h.svc.PutBucketPolicy(bucket, string(body))) {
			w.WriteHeader(http.StatusNoContent)
		}
	},
	"versioning": putXMLSub(false, func(s *s3svc.Service, b string, v xmlVersioning) error {
		return s.PutBucketVersioning(b, &types.BucketVersioning{Status: v.Status, MFADelete: v.MFADelete})
	}),
	"encryption": putXMLSub(false, func(s *s3svc.Service, b string, enc xmlEncryption) error {
		cfg := &types.BucketEncryption{}
		for _, r := range enc.Rules {
			cfg.Rules = append(cfg.Rules, types.SSERule{Algorithm: r.ApplySSE.SSEAlgorithm, KMSMasterKeyID: r.ApplySSE.KMSMasterKeyID, BucketKeyEnabled: r.BucketKeyEnabled})
		}
		return s.PutBucketEncryption(b, cfg)
	}),
	"cors": putXMLSub(true, func(s *s3svc.Service, b string, cfg xmlCORSConfig) error {
		rules := make([]types.CORSRule, 0, len(cfg.Rules))
		for _, cr := range cfg.Rules {
			rules = append(rules, types.CORSRule{ID: cr.ID, AllowedHeaders: cr.AllowedHeaders, AllowedMethods: cr.AllowedMethods, AllowedOrigins: cr.AllowedOrigins, ExposeHeaders: cr.ExposeHeaders, MaxAgeSeconds: cr.MaxAgeSeconds})
		}
		return s.PutBucketCORS(b, rules)
	}),
	"lifecycle": putXMLSub(true, func(s *s3svc.Service, b string, cfg xmlLifecycle) error {
		rules := make([]types.LifecycleRule, 0, len(cfg.Rules))
		for _, xr := range cfg.Rules {
			rule := types.LifecycleRule{ID: xr.ID, Status: xr.Status, Prefix: xr.Prefix, NoncurrentVersionExpiration: xr.NoncurrentVersionExpiration, AbortIncompleteMultipartUpload: xr.AbortIncompleteMultipartUpload}
			if xr.Filter != nil && xr.Filter.Prefix != "" {
				rule.Prefix = xr.Filter.Prefix
			}
			if e := xr.Expiration; e != nil {
				rule.Expiration = &types.LifecycleExpiration{Days: e.Days, Date: e.Date, ExpiredObjectDeleteMarker: e.ExpiredObjectDeleteMarker}
			}
			rules = append(rules, rule)
		}
		return s.PutBucketLifecycle(b, rules)
	}),
	"tagging": putXMLSub(true, func(s *s3svc.Service, b string, t xmlTagging) error {
		tags := make(map[string]string, len(t.TagSet.Tags))
		for _, tag := range t.TagSet.Tags {
			tags[tag.Key] = tag.Value
		}
		return s.PutBucketTagging(b, tags)
	}),
	"publicAccessBlock": putXMLSub(false, func(s *s3svc.Service, b string, pab xmlPAB) error {
		cfg := pab.PublicAccessBlockConfig
		return s.PutPublicAccessBlock(b, &cfg)
	}),
	"ownershipControls": putXMLSub(false, func(s *s3svc.Service, b string, oc xmlOC) error {
		if oc.ObjectOwnership == "" {
			oc.ObjectOwnership = "BucketOwnerEnforced"
		}
		return s.PutBucketOwnershipControls(b, oc.ObjectOwnership)
	}),
	"object-lock": putXMLSub(false, func(s *s3svc.Service, b string, ol xmlObjectLock) error {
		cfg := &types.ObjectLockConfig{ObjectLockEnabled: ol.ObjectLockEnabled}
		if ol.Rule != nil && ol.Rule.DefaultRetention != nil {
			dr := ol.Rule.DefaultRetention
			cfg.Rule = &types.ObjectLockRule{DefaultRetention: types.ObjectLockRetention{Mode: dr.Mode, Days: dr.Days, Years: dr.Years}}
		}
		return s.PutBucketObjectLock(b, cfg)
	}),
	"acl": func(h *Handler, w http.ResponseWriter, r *http.Request, bucket string) {
		acl := r.Header.Get("x-amz-acl")
		if acl == "" {
			acl = "private"
		}
		_, _ = io.Copy(io.Discard, r.Body)
		if checkInternalErr(w, h.svc.PutBucketACL(bucket, acl)) {
			w.WriteHeader(http.StatusOK)
		}
	},
	"logging": putXMLSub(false, func(s *s3svc.Service, b string, l xmlLogging) error {
		var cfg *types.BucketLogging
		if l.LoggingEnabled != nil && l.LoggingEnabled.TargetBucket != "" {
			cfg = &types.BucketLogging{TargetBucket: l.LoggingEnabled.TargetBucket, TargetPrefix: l.LoggingEnabled.TargetPrefix}
		}
		return s.PutBucketLogging(b, cfg)
	}),
	"accelerate":     putNoop,
	"replication":    putNoop,
	"requestPayment": putNoop,
}

var bucketGetSubs = map[string]bucketSubFn{
	"notification": (*Handler).getBucketNotification,
	"policy": func(h *Handler, w http.ResponseWriter, _ *http.Request, bucket string) {
		policy := h.svc.GetBucketPolicy(bucket)
		if policy == "" {
			writeS3Error(w, http.StatusNotFound, "NoSuchBucketPolicy", "The bucket policy does not exist")
			return
		}
		w.Header().Set("Content-Type", awsproto.ContentJSON)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(policy))
	},
	"location": getXMLSub("", "", func(s *s3svc.Service, b string) (any, bool) {
		region, _ := s.GetBucketRegion(b)
		return struct {
			XMLName  xml.Name `xml:"LocationConstraint"`
			Xmlns    string   `xml:"xmlns,attr"`
			Location string   `xml:",chardata"`
		}{Xmlns: s3Namespace, Location: region}, true
	}),
	"versioning": getXMLSub("", "", func(s *s3svc.Service, b string) (any, bool) {
		resp := xmlVersioning{Xmlns: s3Namespace}
		if v := s.GetBucketVersioning(b); v != nil {
			resp.Status, resp.MFADelete = v.Status, v.MFADelete
		}
		return resp, true
	}),
	"encryption": getXMLSub("ServerSideEncryptionConfigurationNotFoundError", "The server side encryption configuration was not found", func(s *s3svc.Service, b string) (any, bool) {
		enc := s.GetBucketEncryption(b)
		if enc == nil || len(enc.Rules) == 0 {
			return nil, false
		}
		resp := xmlEncryption{Xmlns: s3Namespace}
		for _, r := range enc.Rules {
			resp.Rules = append(resp.Rules, xmlSSERule{ApplySSE: xmlApplySSE{SSEAlgorithm: r.Algorithm, KMSMasterKeyID: r.KMSMasterKeyID}, BucketKeyEnabled: r.BucketKeyEnabled})
		}
		return resp, true
	}),
	"cors": getXMLSub("NoSuchCORSConfiguration", "The CORS configuration does not exist", func(s *s3svc.Service, b string) (any, bool) {
		rules := s.GetBucketCORS(b)
		if len(rules) == 0 {
			return nil, false
		}
		resp := xmlCORSConfig{Xmlns: s3Namespace}
		for _, cr := range rules {
			resp.Rules = append(resp.Rules, xmlCORSRule{ID: cr.ID, AllowedHeaders: cr.AllowedHeaders, AllowedMethods: cr.AllowedMethods, AllowedOrigins: cr.AllowedOrigins, ExposeHeaders: cr.ExposeHeaders, MaxAgeSeconds: cr.MaxAgeSeconds})
		}
		return resp, true
	}),
	"logging": getXMLSub("", "", func(s *s3svc.Service, b string) (any, bool) {
		resp := xmlLogging{Xmlns: s3Namespace}
		if l := s.GetBucketLogging(b); l != nil {
			resp.LoggingEnabled = &xmlLoggingEnabled{TargetBucket: l.TargetBucket, TargetPrefix: l.TargetPrefix}
		}
		return resp, true
	}),
	"acl": (*Handler).getBucketACL,
	"replication": getXMLSub("ReplicationConfigurationNotFoundError", "The replication configuration was not found", func(*s3svc.Service, string) (any, bool) {
		return nil, false
	}),
	"accelerate": getXMLSub("", "", func(*s3svc.Service, string) (any, bool) {
		return struct {
			XMLName xml.Name `xml:"AccelerateConfiguration"`
			Xmlns   string   `xml:"xmlns,attr"`
			Status  string   `xml:"Status"`
		}{Xmlns: s3Namespace, Status: "Suspended"}, true
	}),
	"request-payment": getXMLSub("", "", func(*s3svc.Service, string) (any, bool) {
		return struct {
			XMLName xml.Name `xml:"RequestPaymentConfiguration"`
			Xmlns   string   `xml:"xmlns,attr"`
			Payer   string   `xml:"Payer"`
		}{Xmlns: s3Namespace, Payer: "BucketOwner"}, true
	}),
	"object-lock": getXMLSub("ObjectLockConfigurationNotFoundError", "Object Lock configuration does not exist for this bucket", func(s *s3svc.Service, b string) (any, bool) {
		ol := s.GetBucketObjectLock(b)
		if ol == nil {
			return nil, false
		}
		resp := xmlObjectLock{Xmlns: s3Namespace, ObjectLockEnabled: ol.ObjectLockEnabled}
		if ol.Rule != nil {
			r := ol.Rule.DefaultRetention
			resp.Rule = &xmlOLRule{DefaultRetention: &xmlRetention{Mode: r.Mode, Days: r.Days, Years: r.Years}}
		}
		return resp, true
	}),
	"tagging": getXMLSub("NoSuchTagSet", "The TagSet does not exist", func(s *s3svc.Service, b string) (any, bool) {
		tags := s.GetBucketTagging(b)
		if len(tags) == 0 {
			return nil, false
		}
		keys := make([]string, 0, len(tags))
		for k := range tags {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		resp := xmlTagging{Xmlns: s3Namespace}
		for _, k := range keys {
			resp.TagSet.Tags = append(resp.TagSet.Tags, xmlTag{Key: k, Value: tags[k]})
		}
		return resp, true
	}),
	"lifecycle": getXMLSub("NoSuchLifecycleConfiguration", "The lifecycle configuration does not exist", func(s *s3svc.Service, b string) (any, bool) {
		rules := s.GetBucketLifecycle(b)
		if len(rules) == 0 {
			return nil, false
		}
		resp := xmlLifecycle{Xmlns: s3Namespace}
		for _, r := range rules {
			xr := xmlLCRule{ID: r.ID, Status: r.Status, NoncurrentVersionExpiration: r.NoncurrentVersionExpiration, AbortIncompleteMultipartUpload: r.AbortIncompleteMultipartUpload}
			if r.Prefix != "" {
				xr.Filter = &xmlFilter{Prefix: r.Prefix}
			}
			if e := r.Expiration; e != nil {
				xr.Expiration = &xmlExpiration{Days: e.Days, Date: e.Date, ExpiredObjectDeleteMarker: e.ExpiredObjectDeleteMarker}
			}
			resp.Rules = append(resp.Rules, xr)
		}
		return resp, true
	}),
	"publicAccessBlock": getXMLSub("NoSuchPublicAccessBlockConfiguration", "The public access block configuration was not found", func(s *s3svc.Service, b string) (any, bool) {
		pab := s.GetPublicAccessBlock(b)
		if pab == nil {
			return nil, false
		}
		return xmlPAB{Xmlns: s3Namespace, PublicAccessBlockConfig: *pab}, true
	}),
	"ownershipControls": getXMLSub("OwnershipControlsNotFoundError", "The bucket ownership controls were not found", func(s *s3svc.Service, b string) (any, bool) {
		oc := s.GetBucketOwnershipControls(b)
		if oc == "" {
			return nil, false
		}
		return xmlOC{Xmlns: s3Namespace, ObjectOwnership: oc}, true
	}),
}

var bucketDeleteSubs = map[string]func(*s3svc.Service, string){
	"policy":            (*s3svc.Service).DeleteBucketPolicy,
	"cors":              (*s3svc.Service).DeleteBucketCORS,
	"lifecycle":         (*s3svc.Service).DeleteBucketLifecycle,
	"tagging":           (*s3svc.Service).DeleteBucketTagging,
	"encryption":        (*s3svc.Service).DeleteBucketEncryption,
	"publicAccessBlock": (*s3svc.Service).DeletePublicAccessBlock,
	"ownershipControls": (*s3svc.Service).DeleteBucketOwnershipControls,
	"replication":       nil,
}

// Dispatch routes S3 API requests by method, bucket, key and query params.
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/_s3"), "/")
	bucket, key := virtualHostedBucket(r.Host), path
	if bucket == "" {
		bucket, key, _ = strings.Cut(path, "/")
	}

	if r.Method == http.MethodOptions {
		h.preflight(w, r, bucket)
		return
	}
	if req, ok := cors.FromHTTP(r.Method, r.Header); ok && bucket != "" {
		h.applyCORS(w, req, bucket)
	}

	q := r.URL.Query()
	switch {
	case bucket == "":
		if r.Method == http.MethodGet {
			h.listBuckets(w)
			return
		}
	case key == "":
		switch r.Method {
		case http.MethodPut:
			if h.dispatchBucketSub(w, r, bucket, q, bucketPutSubs) {
				return
			}
			h.createBucket(w, r, bucket)
			return
		case http.MethodHead:
			h.headBucket(w, bucket)
			return
		case http.MethodDelete:
			for param, fn := range bucketDeleteSubs {
				if q.Has(param) {
					if h.requireBucket(w, bucket) {
						if fn != nil {
							fn(h.svc, bucket)
						}
						w.WriteHeader(http.StatusNoContent)
					}
					return
				}
			}
			if err := h.svc.DeleteBucket(bucket); err != nil {
				writeSvcErr(w, err)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		case http.MethodGet:
			if h.dispatchBucketSub(w, r, bucket, q, bucketGetSubs) {
				return
			}
			h.listObjectsV2(w, r, bucket)
			return
		case http.MethodPost:
			if q.Has("delete") {
				h.deleteObjects(w, r, bucket)
				return
			}
		}
	default:
		switch r.Method {
		case http.MethodPut:
			switch {
			case q.Has("partNumber"):
				h.uploadPart(w, r, bucket, key)
			case q.Has("tagging"):
				h.putOrDeleteObjectTagging(w, bucket, key)
			case r.Header.Get("x-amz-copy-source") != "":
				h.copyObject(w, bucket, key, r.Header.Get("x-amz-copy-source"))
			default:
				h.putObject(w, r, bucket, key)
			}
			return
		case http.MethodPost:
			if q.Has("uploads") {
				h.createMultipartUpload(w, r, bucket, key)
				return
			}
			if q.Has("uploadId") {
				h.completeMultipartUpload(w, r, bucket, key)
				return
			}
		case http.MethodGet:
			if q.Has("tagging") {
				if h.requireObject(w, bucket, key) {
					writeXML(w, http.StatusOK, xmlTagging{Xmlns: s3Namespace})
				}
				return
			}
			h.getObject(w, bucket, key)
			return
		case http.MethodDelete:
			switch {
			case q.Has("uploadId"):
				h.abortMultipartUpload(w, r)
			case q.Has("tagging"):
				h.putOrDeleteObjectTagging(w, bucket, key)
			default:
				h.svc.DeleteObject(bucket, key)
				w.WriteHeader(http.StatusNoContent)
			}
			return
		case http.MethodHead:
			h.headObject(w, bucket, key)
			return
		}
	}
	writeS3Error(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "The specified method is not allowed against this resource.")
}

func (h *Handler) dispatchBucketSub(w http.ResponseWriter, r *http.Request, bucket string, q url.Values, table map[string]bucketSubFn) bool {
	for param, fn := range table {
		if q.Has(param) {
			if h.requireBucket(w, bucket) {
				fn(h, w, r, bucket)
			}
			return true
		}
	}
	return false
}

// --- Shared XML shapes ---

type xmlOwner struct {
	ID, DisplayName string
}
type xmlTag struct {
	Key, Value string
}
type xmlTagging struct {
	XMLName xml.Name `xml:"Tagging"`
	Xmlns   string   `xml:"xmlns,attr,omitempty"`
	TagSet  struct {
		Tags []xmlTag `xml:"Tag"`
	} `xml:"TagSet"`
}
type xmlVersioning struct {
	XMLName   xml.Name `xml:"VersioningConfiguration"`
	Xmlns     string   `xml:"xmlns,attr,omitempty"`
	Status    string   `xml:"Status,omitempty"`
	MFADelete string   `xml:"MfaDelete,omitempty"`
}
type xmlApplySSE struct {
	SSEAlgorithm   string `xml:"SSEAlgorithm"`
	KMSMasterKeyID string `xml:"KMSMasterKeyID,omitempty"`
}
type xmlSSERule struct {
	ApplySSE         xmlApplySSE `xml:"ApplyServerSideEncryptionByDefault"`
	BucketKeyEnabled bool        `xml:"BucketKeyEnabled"`
}
type xmlEncryption struct {
	XMLName xml.Name     `xml:"ServerSideEncryptionConfiguration"`
	Xmlns   string       `xml:"xmlns,attr,omitempty"`
	Rules   []xmlSSERule `xml:"Rule"`
}
type xmlCORSRule struct {
	ID             string   `xml:"ID,omitempty"`
	AllowedHeaders []string `xml:"AllowedHeader,omitempty"`
	AllowedMethods []string `xml:"AllowedMethod"`
	AllowedOrigins []string `xml:"AllowedOrigin"`
	ExposeHeaders  []string `xml:"ExposeHeader,omitempty"`
	MaxAgeSeconds  int      `xml:"MaxAgeSeconds,omitempty"`
}
type xmlCORSConfig struct {
	XMLName xml.Name      `xml:"CORSConfiguration"`
	Xmlns   string        `xml:"xmlns,attr,omitempty"`
	Rules   []xmlCORSRule `xml:"CORSRule"`
}
type xmlLoggingEnabled struct {
	TargetBucket string `xml:"TargetBucket"`
	TargetPrefix string `xml:"TargetPrefix,omitempty"`
}
type xmlLogging struct {
	XMLName        xml.Name           `xml:"BucketLoggingStatus"`
	Xmlns          string             `xml:"xmlns,attr,omitempty"`
	LoggingEnabled *xmlLoggingEnabled `xml:"LoggingEnabled,omitempty"`
}
type xmlRetention struct {
	Mode  string `xml:"Mode"`
	Days  int    `xml:"Days,omitempty"`
	Years int    `xml:"Years,omitempty"`
}
type xmlOLRule struct {
	DefaultRetention *xmlRetention `xml:"DefaultRetention,omitempty"`
}
type xmlObjectLock struct {
	XMLName           xml.Name   `xml:"ObjectLockConfiguration"`
	Xmlns             string     `xml:"xmlns,attr,omitempty"`
	ObjectLockEnabled string     `xml:"ObjectLockEnabled"`
	Rule              *xmlOLRule `xml:"Rule,omitempty"`
}
type xmlExpiration struct {
	Days                      int    `xml:"Days,omitempty"`
	Date                      string `xml:"Date,omitempty"`
	ExpiredObjectDeleteMarker bool   `xml:"ExpiredObjectDeleteMarker,omitempty"`
}
type xmlFilter struct {
	Prefix string `xml:"Prefix,omitempty"`
}
type xmlLCRule struct {
	ID                             string                                `xml:"ID,omitempty"`
	Filter                         *xmlFilter                            `xml:"Filter,omitempty"`
	Prefix                         string                                `xml:"Prefix,omitempty"`
	Status                         string                                `xml:"Status"`
	Expiration                     *xmlExpiration                        `xml:"Expiration,omitempty"`
	NoncurrentVersionExpiration    *types.NoncurrentVersionExpiration    `xml:"NoncurrentVersionExpiration,omitempty"`
	AbortIncompleteMultipartUpload *types.AbortIncompleteMultipartUpload `xml:"AbortIncompleteMultipartUpload,omitempty"`
}
type xmlLifecycle struct {
	XMLName xml.Name    `xml:"LifecycleConfiguration"`
	Xmlns   string      `xml:"xmlns,attr,omitempty"`
	Rules   []xmlLCRule `xml:"Rule"`
}
type xmlPAB struct {
	XMLName xml.Name `xml:"PublicAccessBlockConfiguration"`
	Xmlns   string   `xml:"xmlns,attr,omitempty"`
	types.PublicAccessBlockConfig
}
type xmlOC struct {
	XMLName         xml.Name `xml:"OwnershipControls"`
	Xmlns           string   `xml:"xmlns,attr,omitempty"`
	ObjectOwnership string   `xml:"Rule>ObjectOwnership"`
}

// --- Bucket CRUD ---

func (h *Handler) listBuckets(w http.ResponseWriter) {
	type xmlBucket struct{ Name, CreationDate string }
	resp := struct {
		XMLName xml.Name    `xml:"ListAllMyBucketsResult"`
		Xmlns   string      `xml:"xmlns,attr"`
		Owner   xmlOwner    `xml:"Owner"`
		Buckets []xmlBucket `xml:"Buckets>Bucket"`
	}{Xmlns: s3Namespace, Owner: defaultOwner(), Buckets: []xmlBucket{}}
	for _, b := range h.svc.ListBuckets() {
		resp.Buckets = append(resp.Buckets, xmlBucket{b.Name, b.CreationDate.Format(time.RFC3339)})
	}
	writeXML(w, http.StatusOK, resp)
}

func (h *Handler) createBucket(w http.ResponseWriter, r *http.Request, bucket string) {
	region := ""
	tags := map[string]string{}
	if body, _ := io.ReadAll(r.Body); len(body) > 0 {
		var cfg struct {
			XMLName            xml.Name `xml:"CreateBucketConfiguration"`
			LocationConstraint string   `xml:"LocationConstraint"`
			Tags               []xmlTag `xml:"Tags>Tag"`
			TagSet             []xmlTag `xml:"Tags>TagSet>Tag"`
		}
		if xml.Unmarshal(body, &cfg) == nil && cfg.LocationConstraint != "" {
			if cfg.LocationConstraint == "us-east-1" {
				writeS3Error(w, http.StatusBadRequest, "InvalidLocationConstraint", "The specified location-constraint is not valid")
				return
			}
			region = cfg.LocationConstraint
		}
		for _, tag := range append(cfg.Tags, cfg.TagSet...) {
			if tag.Key != "" {
				tags[tag.Key] = tag.Value
			}
		}
	}
	if region == "" {
		region = signingRegion(r)
	}
	if _, err := h.svc.CreateBucketInRegion(bucket, region); err != nil {
		msg := err.Error()
		switch {
		case strings.Contains(msg, "BucketAlreadyOwnedByYou"):
			w.Header().Set("Location", "/"+bucket)
			w.WriteHeader(http.StatusOK)
		case strings.Contains(msg, "InvalidBucketName"):
			writeS3Error(w, http.StatusBadRequest, "InvalidBucketName", msg)
		default:
			writeS3Error(w, http.StatusInternalServerError, "InternalError", msg)
		}
		return
	}
	if len(tags) > 0 && !checkInternalErr(w, h.svc.PutBucketTagging(bucket, tags)) {
		return
	}
	w.Header().Set("Location", "/"+bucket)
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) headBucket(w http.ResponseWriter, bucket string) {
	if h.svc.HeadBucket(bucket) != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if region, err := h.svc.GetBucketRegion(bucket); err == nil && region != "" {
		w.Header().Set("x-amz-bucket-region", region)
	}
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) getBucketACL(w http.ResponseWriter, _ *http.Request, _ string) {
	type grant struct {
		Grantee struct {
			XmlnsXSI string `xml:"xmlns:xsi,attr"`
			Type     string `xml:"xsi:type,attr"`
			ID       string `xml:"ID"`
		} `xml:"Grantee"`
		Permission string `xml:"Permission"`
	}
	g := grant{Permission: "FULL_CONTROL"}
	g.Grantee.XmlnsXSI = "http://www.w3.org/2001/XMLSchema-instance"
	g.Grantee.Type = "CanonicalUser"
	g.Grantee.ID = defaultOwner().ID
	writeXML(w, http.StatusOK, struct {
		XMLName           xml.Name `xml:"AccessControlPolicy"`
		Xmlns             string   `xml:"xmlns,attr"`
		Owner             xmlOwner `xml:"Owner"`
		AccessControlList []grant  `xml:"AccessControlList>Grant"`
	}{Xmlns: s3Namespace, Owner: defaultOwner(), AccessControlList: []grant{g}})
}

func extractFunctionName(arnOrName string) string {
	if _, tail, ok := strings.Cut(arnOrName, ":function:"); ok {
		name, _, _ := strings.Cut(tail, ":")
		return name
	}
	return arnOrName
}

// --- Object operations ---

func (h *Handler) listObjectsV2(w http.ResponseWriter, r *http.Request, bucket string) {
	q := r.URL.Query()
	maxKeys := 1000
	if v := q.Get("max-keys"); v != "" {
		fmt.Sscanf(v, "%d", &maxKeys)
	}
	res, err := h.svc.ListObjects(bucket, q.Get("prefix"), q.Get("delimiter"), q.Get("continuation-token"), maxKeys)
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	type xmlObject struct {
		Key, LastModified, ETag string
		Size                    int64
		StorageClass            string
	}
	type xmlPrefix struct{ Prefix string }
	resp := struct {
		XMLName               xml.Name `xml:"ListBucketResult"`
		Xmlns                 string   `xml:"xmlns,attr"`
		Name, Prefix          string
		Delimiter             string      `xml:"Delimiter,omitempty"`
		MaxKeys               int         `xml:"MaxKeys"`
		IsTruncated           bool        `xml:"IsTruncated"`
		KeyCount              int         `xml:"KeyCount"`
		Contents              []xmlObject `xml:"Contents"`
		CommonPrefixes        []xmlPrefix `xml:"CommonPrefixes,omitempty"`
		NextContinuationToken string      `xml:"NextContinuationToken,omitempty"`
	}{
		Xmlns: s3Namespace, Name: res.Name, Prefix: res.Prefix, Delimiter: res.Delimiter,
		MaxKeys: res.MaxKeys, IsTruncated: res.IsTruncated, KeyCount: res.KeyCount, NextContinuationToken: res.NextContinuationToken,
	}
	for _, o := range res.Contents {
		resp.Contents = append(resp.Contents, xmlObject{o.Key, o.LastModified.Format(time.RFC3339), o.ETag, o.Size, "STANDARD"})
	}
	for _, cp := range res.CommonPrefixes {
		resp.CommonPrefixes = append(resp.CommonPrefixes, xmlPrefix{cp})
	}
	writeXML(w, http.StatusOK, resp)
}

func (h *Handler) putObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	obj, err := h.svc.PutObject(bucket, key, defaultContentType(r), r.Body, extractMetadata(r))
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	w.Header().Set("ETag", obj.ETag)
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) getObject(w http.ResponseWriter, bucket, key string) {
	obj, reader, err := h.svc.GetObject(bucket, key)
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	defer reader.Close()
	writeObjectHeaders(w, obj)
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, reader)
}

func (h *Handler) headObject(w http.ResponseWriter, bucket, key string) {
	obj, err := h.svc.HeadObject(bucket, key)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	writeObjectHeaders(w, obj)
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) putOrDeleteObjectTagging(w http.ResponseWriter, bucket, key string) {
	if h.requireObject(w, bucket, key) {
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Handler) deleteObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	var req struct {
		XMLName xml.Name `xml:"Delete"`
		Objects []struct {
			Key string `xml:"Key"`
		} `xml:"Object"`
	}
	if !decodeXML(w, r, &req, true) {
		return
	}
	keys := make([]string, len(req.Objects))
	for i, obj := range req.Objects {
		keys[i] = obj.Key
	}
	type xmlDeleted struct{ Key string }
	resp := struct {
		XMLName xml.Name            `xml:"DeleteResult"`
		Xmlns   string              `xml:"xmlns,attr"`
		Deleted []xmlDeleted        `xml:"Deleted"`
		Errors  []types.DeleteError `xml:"Error,omitempty"`
	}{Xmlns: s3Namespace}

	errKeys := make(map[string]bool)
	for _, e := range h.svc.DeleteObjects(bucket, keys) {
		errKeys[e.Key] = true
		resp.Errors = append(resp.Errors, e)
	}
	for _, key := range keys {
		if !errKeys[key] {
			resp.Deleted = append(resp.Deleted, xmlDeleted{key})
		}
	}
	writeXML(w, http.StatusOK, resp)
}

func (h *Handler) copyObject(w http.ResponseWriter, dstBucket, dstKey, copySource string) {
	srcBucket, srcKey, ok := strings.Cut(strings.TrimPrefix(copySource, "/"), "/")
	if !ok || srcBucket == "" || srcKey == "" {
		writeS3Error(w, http.StatusBadRequest, "InvalidArgument", "Invalid x-amz-copy-source header")
		return
	}
	if decoded, err := url.PathUnescape(srcKey); err == nil {
		srcKey = decoded
	}
	obj, err := h.svc.CopyObject(srcBucket, srcKey, dstBucket, dstKey)
	if err != nil {
		writeSvcErr(w, err)
		return
	}
	writeXML(w, http.StatusOK, struct {
		XMLName            xml.Name `xml:"CopyObjectResult"`
		ETag, LastModified string
	}{ETag: obj.ETag, LastModified: obj.LastModified.Format(time.RFC3339)})
}

// --- Multipart upload ---

func (h *Handler) createMultipartUpload(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if !h.requireBucket(w, bucket) {
		return
	}
	h.mu.Lock()
	h.uploadSeq++
	uploadID := fmt.Sprintf("tarn-mpu-%d", h.uploadSeq)
	h.uploads[uploadID] = &multipartUpload{bucket: bucket, key: key, contentType: defaultContentType(r), parts: make(map[int][]byte)}
	h.mu.Unlock()
	writeXML(w, http.StatusOK, struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		Xmlns    string   `xml:"xmlns,attr"`
		Bucket   string   `xml:"Bucket"`
		Key      string   `xml:"Key"`
		UploadID string   `xml:"UploadId"`
	}{Xmlns: s3Namespace, Bucket: bucket, Key: key, UploadID: uploadID})
}

func (h *Handler) lookupUpload(w http.ResponseWriter, r *http.Request, bucket, key string) (*multipartUpload, string) {
	uploadID := r.URL.Query().Get("uploadId")
	h.mu.Lock()
	upload := h.uploads[uploadID]
	h.mu.Unlock()
	if upload == nil || upload.bucket != bucket || upload.key != key {
		writeS3Error(w, http.StatusNotFound, "NoSuchUpload", "The specified upload does not exist")
		return nil, ""
	}
	return upload, uploadID
}

func (h *Handler) uploadPart(w http.ResponseWriter, r *http.Request, bucket, key string) {
	upload, _ := h.lookupUpload(w, r, bucket, key)
	if upload == nil {
		return
	}
	partNum, _ := strconv.Atoi(r.URL.Query().Get("partNumber"))
	data, err := io.ReadAll(r.Body)
	if err != nil {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", "Failed to read part body")
		return
	}
	h.mu.Lock()
	upload.parts[partNum] = data
	h.mu.Unlock()
	w.Header().Set("ETag", fmt.Sprintf("\"part-%d-%d\"", partNum, len(data)))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) completeMultipartUpload(w http.ResponseWriter, r *http.Request, bucket, key string) {
	upload, uploadID := h.lookupUpload(w, r, bucket, key)
	if upload == nil {
		return
	}
	var req struct {
		XMLName xml.Name `xml:"CompleteMultipartUpload"`
		Parts   []struct {
			PartNumber int    `xml:"PartNumber"`
			ETag       string `xml:"ETag"`
		} `xml:"Part"`
	}
	decodeXML(w, r, &req, false)

	h.mu.Lock()
	var assembled bytes.Buffer
	for _, p := range req.Parts {
		assembled.Write(upload.parts[p.PartNumber])
	}
	delete(h.uploads, uploadID)
	h.mu.Unlock()

	obj, err := h.svc.PutObject(bucket, key, upload.contentType, bytes.NewReader(assembled.Bytes()), nil)
	if !checkInternalErr(w, err) {
		return
	}
	writeXML(w, http.StatusOK, struct {
		XMLName                     xml.Name `xml:"CompleteMultipartUploadResult"`
		Xmlns                       string   `xml:"xmlns,attr"`
		Location, Bucket, Key, ETag string
	}{Xmlns: s3Namespace, Location: fmt.Sprintf("/%s/%s", bucket, key), Bucket: bucket, Key: key, ETag: obj.ETag})
}

func (h *Handler) abortMultipartUpload(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	delete(h.uploads, r.URL.Query().Get("uploadId"))
	h.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// --- Helpers ---

func defaultOwner() xmlOwner { return xmlOwner{ID: "tarn", DisplayName: "Tarn"} }

func defaultContentType(r *http.Request) string {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

func (h *Handler) requireBucket(w http.ResponseWriter, bucket string) bool {
	if h.svc.HeadBucket(bucket) != nil {
		writeS3Error(w, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
		return false
	}
	return true
}

func (h *Handler) requireObject(w http.ResponseWriter, bucket, key string) bool {
	if _, err := h.svc.HeadObject(bucket, key); err != nil {
		writeS3Error(w, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
		return false
	}
	return true
}

func checkInternalErr(w http.ResponseWriter, err error) bool {
	if err != nil {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return false
	}
	return true
}

func writeSvcErr(w http.ResponseWriter, err error) {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "NoSuchBucket"):
		writeS3Error(w, http.StatusNotFound, "NoSuchBucket", "The specified bucket does not exist")
	case strings.Contains(msg, "NoSuchKey"):
		writeS3Error(w, http.StatusNotFound, "NoSuchKey", "The specified key does not exist.")
	case strings.Contains(msg, "BucketNotEmpty"):
		writeS3Error(w, http.StatusConflict, "BucketNotEmpty", "The bucket you tried to delete is not empty")
	default:
		writeS3Error(w, http.StatusInternalServerError, "InternalError", msg)
	}
}

func writeObjectHeaders(w http.ResponseWriter, obj *types.Object) {
	w.Header().Set("Content-Type", obj.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(obj.Size, 10))
	w.Header().Set("ETag", obj.ETag)
	w.Header().Set("Last-Modified", obj.LastModified.UTC().Format(http.TimeFormat))
	for k, v := range obj.Metadata {
		w.Header().Set("x-amz-meta-"+k, v)
	}
}

func decodeXML(w http.ResponseWriter, r *http.Request, dst any, strict bool) bool {
	body, err := io.ReadAll(r.Body)
	if (err != nil || xml.Unmarshal(body, dst) != nil) && strict {
		writeS3Error(w, http.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed")
		return false
	}
	return true
}

func extractMetadata(r *http.Request) map[string]string {
	meta := make(map[string]string)
	for key, vals := range r.Header {
		if suffix, ok := strings.CutPrefix(strings.ToLower(key), "x-amz-meta-"); ok && len(vals) > 0 {
			meta[suffix] = vals[0]
		}
	}
	if len(meta) == 0 {
		return nil
	}
	return meta
}

func signingRegion(r *http.Request) string {
	if _, cred, ok := strings.Cut(r.Header.Get("Authorization"), "Credential="); ok {
		cred, _, _ = strings.Cut(cred, ",")
		if parts := strings.Split(cred, "/"); len(parts) >= 3 {
			return parts[2]
		}
	}
	return ""
}

func writeXML(w http.ResponseWriter, status int, v any) {
	awsproto.WriteXML(w, awsproto.ContentXML, status, v)
}

func writeS3Error(w http.ResponseWriter, status int, code, message string) {
	writeXML(w, status, struct {
		XMLName       xml.Name `xml:"Error"`
		Code, Message string
	}{Code: code, Message: message})
}
