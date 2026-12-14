package iam

import (
	"encoding/xml"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aircwo-systems/tarn/internal/api/awsproto"
)

const (
	iamVersion = "2010-05-08"
	iamXMLNS   = "https://iam.amazonaws.com/doc/2010-05-08/"
)

type role struct {
	Name, RoleID, ARN, Path, AssumeRolePolicyDocument, CreateDate string
	MaxSessionDuration                                            int
	Tags                                                          map[string]string
}

// Handler is the IAM stub handler with in-memory role state.
type Handler struct {
	accountID        string
	mu               sync.Mutex
	roles            map[string]*role
	attachedPolicies map[string]map[string]struct{}
	inlinePolicies   map[string]map[string]string
	seq              int
}

// NewHandler creates a new IAM stub handler.
func NewHandler(accountID string) *Handler {
	return &Handler{
		accountID:        accountID,
		roles:            make(map[string]*role),
		attachedPolicies: make(map[string]map[string]struct{}),
		inlinePolicies:   make(map[string]map[string]string),
	}
}

// IsIAMRequest reports whether r is an AWS IAM query-protocol call.
func IsIAMRequest(r *http.Request) bool { return r.FormValue("Version") == iamVersion }

// Dispatch handles IAM API calls.
func (h *Handler) Dispatch(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	action := r.FormValue("Action")
	log.Printf("[iam] action: %s", action)
	w.Header().Set("Content-Type", awsproto.ContentTextXML)

	var inner string
	switch action {
	case "CreateRole":
		name, path := r.FormValue("RoleName"), defaultPath(r.FormValue("Path"))
		h.mu.Lock()
		h.seq++
		ro := &role{
			Name: name, RoleID: fmt.Sprintf("AROAOPENSTACKSTUB%04d", h.seq),
			ARN: fmt.Sprintf("arn:aws:iam::%s:role%s%s", h.accountID, path, name), Path: path,
			AssumeRolePolicyDocument: r.FormValue("AssumeRolePolicyDocument"),
			CreateDate:               time.Now().UTC().Format(time.RFC3339), MaxSessionDuration: 3600,
			Tags: readRoleTags(r),
		}
		h.roles[name] = ro
		h.initRoleMapsLocked(name)
		h.mu.Unlock()
		inner = roleXML(ro)
	case "GetRole":
		h.mu.Lock()
		ro := h.ensureRoleLocked(r.FormValue("RoleName"))
		cp := *ro
		cp.Tags = maps.Clone(ro.Tags)
		h.mu.Unlock()
		inner = roleXML(&cp)
	case "DeleteRole":
		name := r.FormValue("RoleName")
		h.mu.Lock()
		delete(h.roles, name)
		delete(h.attachedPolicies, name)
		delete(h.inlinePolicies, name)
		h.mu.Unlock()
	case "TagRole", "UntagRole":
		if !h.updateRoleTags(r, action) {
			http.Error(w, "NoSuchEntity", http.StatusNotFound)
			return
		}
	case "ListRoleTags":
		h.mu.Lock()
		var tags map[string]string
		if ro := h.roles[r.FormValue("RoleName")]; ro != nil {
			tags = maps.Clone(ro.Tags)
		}
		h.mu.Unlock()
		inner = roleTagsXML(tags) + "<IsTruncated>false</IsTruncated>"
	case "AttachRolePolicy":
		rn, arn := r.FormValue("RoleName"), r.FormValue("PolicyArn")
		if strings.TrimSpace(rn) == "" || strings.TrimSpace(arn) == "" {
			noSuchEntity(w, "Role or policy not found.")
			return
		}
		h.mu.Lock()
		h.ensureRoleLocked(rn)
		h.attachedPolicies[rn][arn] = struct{}{}
		h.mu.Unlock()
	case "DetachRolePolicy":
		h.mu.Lock()
		delete(h.attachedPolicies[r.FormValue("RoleName")], r.FormValue("PolicyArn"))
		h.mu.Unlock()
	case "ListAttachedRolePolicies":
		h.mu.Lock()
		arns := sortedKeys(h.attachedPolicies[r.FormValue("RoleName")])
		h.mu.Unlock()
		var b strings.Builder
		for _, arn := range arns {
			fmt.Fprintf(&b, "<member><PolicyName>%s</PolicyName><PolicyArn>%s</PolicyArn></member>", policyNameFromARN(arn), arn)
		}
		inner = wrapList("AttachedPolicies", b.String()) + "<IsTruncated>false</IsTruncated>"
	case "PutRolePolicy":
		rn, pn := r.FormValue("RoleName"), r.FormValue("PolicyName")
		if rn == "" || pn == "" {
			noSuchEntity(w, "Role or policy not found.")
			return
		}
		h.mu.Lock()
		h.ensureRoleLocked(rn)
		h.inlinePolicies[rn][pn] = r.FormValue("PolicyDocument")
		h.mu.Unlock()
	case "DeleteRolePolicy":
		h.mu.Lock()
		delete(h.inlinePolicies[r.FormValue("RoleName")], r.FormValue("PolicyName"))
		h.mu.Unlock()
	case "GetRolePolicy":
		rn, pn := r.FormValue("RoleName"), r.FormValue("PolicyName")
		h.mu.Lock()
		doc, ok := h.inlinePolicies[rn][pn]
		h.mu.Unlock()
		if !ok {
			noSuchEntity(w, "The policy was not found.")
			return
		}
		inner = fmt.Sprintf("<RoleName>%s</RoleName><PolicyName>%s</PolicyName><PolicyDocument>%s</PolicyDocument>", rn, pn, url.QueryEscape(doc))
	case "ListRolePolicies":
		h.mu.Lock()
		names := sortedKeys(h.inlinePolicies[r.FormValue("RoleName")])
		h.mu.Unlock()
		var b strings.Builder
		for _, name := range names {
			fmt.Fprintf(&b, "<member>%s</member>", name)
		}
		inner = wrapList("PolicyNames", b.String()) + "<IsTruncated>false</IsTruncated>"
	case "ListInstanceProfilesForRole":
		inner = "<InstanceProfiles/><IsTruncated>false</IsTruncated>"
	case "CreateInstanceProfile", "GetInstanceProfile":
		name, path := r.FormValue("InstanceProfileName"), "/"
		if action == "CreateInstanceProfile" {
			path = defaultPath(r.FormValue("Path"))
		}
		arn := fmt.Sprintf("arn:aws:iam::%s:instance-profile%s%s", h.accountID, path, name)
		inner = fmt.Sprintf("<InstanceProfile><InstanceProfileName>%s</InstanceProfileName><InstanceProfileId>AIPAOPENSTACKSTUB0001</InstanceProfileId><Arn>%s</Arn><Path>%s</Path><Roles/><CreateDate>%s</CreateDate></InstanceProfile>",
			name, arn, path, time.Now().UTC().Format(time.RFC3339))
	case "UpdateRole", "UpdateRoleDescription", "UpdateAssumeRolePolicy",
		"DeleteInstanceProfile", "AddRoleToInstanceProfile", "RemoveRoleFromInstanceProfile", "PassRole":
	default:
		log.Printf("[iam] unhandled action (returning empty OK): %s", action)
	}
	writeResult(w, action, inner)
}

func (h *Handler) updateRoleTags(r *http.Request, action string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	ro := h.roles[r.FormValue("RoleName")]
	if ro == nil {
		return false
	}
	if ro.Tags == nil {
		ro.Tags = map[string]string{}
	}
	if action == "TagRole" {
		maps.Copy(ro.Tags, readRoleTags(r))
		return true
	}
	for i := 1; ; i++ {
		key := r.FormValue(fmt.Sprintf("TagKeys.member.%d", i))
		if key == "" {
			return true
		}
		delete(ro.Tags, key)
	}
}

func (h *Handler) initRoleMapsLocked(name string) {
	if _, ok := h.attachedPolicies[name]; !ok {
		h.attachedPolicies[name] = make(map[string]struct{})
	}
	if _, ok := h.inlinePolicies[name]; !ok {
		h.inlinePolicies[name] = make(map[string]string)
	}
}

func (h *Handler) ensureRoleLocked(roleName string) *role {
	if ro, ok := h.roles[roleName]; ok {
		h.initRoleMapsLocked(roleName)
		return ro
	}
	h.seq++
	ro := &role{
		Name: roleName, RoleID: fmt.Sprintf("AROAOPENSTACKSTUB%04d", h.seq),
		ARN: fmt.Sprintf("arn:aws:iam::%s:role/%s", h.accountID, roleName), Path: "/",
		AssumeRolePolicyDocument: "{}", CreateDate: time.Now().UTC().Format(time.RFC3339), MaxSessionDuration: 3600,
	}
	h.roles[roleName] = ro
	h.initRoleMapsLocked(roleName)
	return ro
}

func defaultPath(p string) string {
	if p == "" {
		return "/"
	}
	return p
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func wrapList(tag, body string) string {
	if body == "" {
		return "<" + tag + "/>"
	}
	return "<" + tag + ">" + body + "</" + tag + ">"
}

func roleXML(ro *role) string {
	return fmt.Sprintf("<Role><RoleName>%s</RoleName><RoleId>%s</RoleId><Arn>%s</Arn><Path>%s</Path><CreateDate>%s</CreateDate><AssumeRolePolicyDocument>%s</AssumeRolePolicyDocument><MaxSessionDuration>%d</MaxSessionDuration>%s</Role>",
		ro.Name, ro.RoleID, ro.ARN, ro.Path, ro.CreateDate, url.QueryEscape(ro.AssumeRolePolicyDocument), ro.MaxSessionDuration, roleTagsXML(ro.Tags))
}

func readRoleTags(r *http.Request) map[string]string {
	tags := map[string]string{}
	for i := 1; ; i++ {
		key := r.FormValue(fmt.Sprintf("Tags.member.%d.Key", i))
		if key == "" {
			return tags
		}
		tags[key] = r.FormValue(fmt.Sprintf("Tags.member.%d.Value", i))
	}
}

func roleTagsXML(tags map[string]string) string {
	type member struct {
		XMLName    xml.Name `xml:"member"`
		Key, Value string
	}
	var out strings.Builder
	out.WriteString("<Tags>")
	for _, key := range sortedKeys(tags) {
		data, _ := xml.Marshal(member{Key: key, Value: tags[key]})
		out.Write(data)
	}
	out.WriteString("</Tags>")
	return out.String()
}

func writeResult(w http.ResponseWriter, action, inner string) {
	w.WriteHeader(http.StatusOK)
	result := fmt.Sprintf("<%sResult/>", action)
	if inner != "" {
		result = fmt.Sprintf("<%sResult>%s</%sResult>", action, inner, action)
	}
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><%sResponse xmlns="%s">%s<ResponseMetadata><RequestId>tarn-iam-stub</RequestId></ResponseMetadata></%sResponse>`,
		action, iamXMLNS, result, action)
}

func noSuchEntity(w http.ResponseWriter, message string) {
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><ErrorResponse xmlns="%s"><Error><Type>Sender</Type><Code>NoSuchEntity</Code><Message>%s</Message></Error><RequestId>tarn-iam-stub</RequestId></ErrorResponse>`,
		iamXMLNS, message)
}

func policyNameFromARN(arn string) string {
	if idx := strings.LastIndexByte(arn, '/'); idx >= 0 && idx+1 < len(arn) {
		return arn[idx+1:]
	}
	return arn
}
