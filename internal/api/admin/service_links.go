package admin

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	infrasvc "github.com/aircwo-systems/tarn/internal/infrastructure"
)

type secretValueLookup func(ref string) (name, value string, ok bool)

var serviceURLPattern = regexp.MustCompile(`(?i)\b(?:https?|tcp)://[^\s"'<>\\,]+`)

func isUserServiceKind(kind string) bool {
	k := strings.ToLower(kind)
	return k == "http" || k == "https" || k == "tcp"
}

func isLinkableProbeKind(kind string) bool { return isDatabaseKind(kind) || isUserServiceKind(kind) }

func inferURLConnectionHints(value, source string) []connectionHint {
	matches := serviceURLPattern.FindAllString(value, -1)
	hints := make([]connectionHint, 0, len(matches))
	for _, raw := range matches {
		u, err := url.Parse(strings.TrimRight(raw, ".);]}"))
		if err != nil || u.Hostname() == "" {
			continue
		}
		port := parseConnectionPort(u.Port())
		if port == 0 {
			port = map[string]int{"https": 443, "http": 80}[strings.ToLower(u.Scheme)]
		}
		if port > 0 {
			hints = append(hints, connectionHint{kind: "http", host: u.Hostname(), port: port, source: source})
		}
	}
	return hints
}

func inferSecretConnectionHints(secretName, value string) []connectionHint {
	source := "secret:" + secretName
	hints := inferURLConnectionHints(value, source)
	var doc map[string]any
	if json.Unmarshal([]byte(value), &doc) != nil {
		return hints
	}
	var host string
	for _, key := range []string{"host", "hostname", "HOST", "Host"} {
		if host = strings.TrimSpace(stringField(doc, key)); host != "" {
			break
		}
	}
	if host == "" {
		return hints
	}
	var port int
	for _, key := range []string{"port", "PORT", "Port"} {
		switch v := doc[key].(type) {
		case float64:
			port = int(v)
		case string:
			port, _ = strconv.Atoi(strings.TrimSpace(v))
		}
		if port != 0 {
			break
		}
	}
	kind := normalizeDatabaseKind(stringField(doc, "engine"))
	if port == 0 {
		port = defaultPortForKind(kind)
	}
	if port > 0 {
		hints = append(hints, connectionHint{kind: kind, host: host, port: port, source: source})
	}
	return hints
}

func stringField(doc map[string]any, key string) string {
	v, _ := doc[key].(string)
	return v
}

func serviceHintMatches(probe infrasvc.ProbeResult, hint connectionHint) bool {
	if isUserServiceKind(probe.Kind) {
		return hint.port == probe.Port && connectionHostsMatch(probe.Host, hint.host)
	}
	return hint.kind != "http" && probeMatchesHint(probe, hint)
}

func preferLinkEvidence(evidence, source, currentEvidence, currentSource string) bool {
	if (evidence == "secret") != (currentEvidence == "secret") {
		return evidence == "secret"
	}
	return source < currentSource
}
