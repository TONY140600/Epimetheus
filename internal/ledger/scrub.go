package ledger

import (
	"bytes"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strings"
)

var secretPatterns = []struct {
	name string
	re   *regexp.Regexp
}{
	{"pem", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{"anthropic_key", regexp.MustCompile(`sk-ant-[A-Za-z0-9_\-]{20,}`)},
	{"api_key", regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{20,}`)},
	{"stripe_key", regexp.MustCompile(`\b(?:sk|rk|pk)_(?:live|test)_[A-Za-z0-9]{16,}`)},
	{"google_api_key", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}`)},
	{"github_token", regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`)},
	{"github_pat", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{40,}`)},
	{"aws_key", regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{"slack_token", regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9-]{10,}`)},
	{"jwt", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)},
	{"bearer", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/\-]{16,}=*`)},
}

var (
	emailRe     = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	cardRe      = regexp.MustCompile(`\b(?:\d[ -]?){13,19}\b`)
	sensitiveKV = regexp.MustCompile(`(?i)(password|passwd|secret|token|api[_-]?key|authorization|private[_-]?key|client_secret)`)
	// Percent-encoded emails, as found in application/x-www-form-urlencoded bodies and query strings.
	encEmailRe = regexp.MustCompile(`(?i)[A-Za-z0-9._+\-]+%40[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	// key=value pairs (form bodies, query strings) whose key looks like a credential.
	formKVRe = regexp.MustCompile(`(?i)\b((?:password|passwd|secret|token|api[_-]?key|private[_-]?key|client_secret|access[_-]?token|refresh[_-]?token)=)[^&\s"]+`)
)

// Scrubber redacts credentials (and optionally PII) before anything is persisted.
type Scrubber struct{ PII bool }

// Bytes scrubs an arbitrary payload (JSON payloads are walked structurally).
func (sc Scrubber) Bytes(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	t := bytes.TrimSpace(b)
	if len(t) > 0 && (t[0] == '{' || t[0] == '[') {
		var v any
		dec := json.NewDecoder(bytes.NewReader(t))
		dec.UseNumber()
		if dec.Decode(&v) == nil && !dec.More() {
			v = sc.walk("", v)
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			if enc.Encode(v) == nil {
				return []byte(sc.String(strings.TrimRight(buf.String(), "\n")))
			}
		}
	}
	return []byte(sc.String(string(b)))
}

func (sc Scrubber) walk(key string, v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = sc.walk(k, val)
		}
		return x
	case []any:
		for i := range x {
			x[i] = sc.walk(key, x[i])
		}
		return x
	case string:
		if key != "" && sensitiveKV.MatchString(key) && len(x) > 0 {
			return "[REDACTED:" + strings.ToLower(key) + "]"
		}
		if len(x) >= 32 && !strings.ContainsAny(x, " \n\t") && entropy(x) > 4.5 {
			return "[REDACTED:high-entropy]"
		}
		return x
	}
	return v
}

// String applies regex-based redaction.
func (sc Scrubber) String(s string) string {
	for _, p := range secretPatterns {
		s = p.re.ReplaceAllString(s, "[REDACTED:"+p.name+"]")
	}
	s = formKVRe.ReplaceAllString(s, "${1}[REDACTED:kv]")
	if sc.PII {
		s = encEmailRe.ReplaceAllString(s, "[REDACTED:email]")
		s = emailRe.ReplaceAllString(s, "[REDACTED:email]")
		s = cardRe.ReplaceAllStringFunc(s, func(m string) string {
			if luhn(m) {
				return "[REDACTED:card]"
			}
			return m
		})
	}
	return s
}

var sensitiveHeaders = map[string]bool{"authorization": true, "x-api-key": true, "proxy-authorization": true, "cookie": true, "set-cookie": true, "x-auth-token": true, "x-goog-api-key": true, "apikey": true}

// SensitiveHeader reports whether a header carries credentials.
func SensitiveHeader(name string) bool { return sensitiveHeaders[strings.ToLower(name)] }

// SplitHeaders separates credential headers (to be vaulted) from the others.
func SplitHeaders(h http.Header) (secret map[string]string, plain map[string][]string) {
	secret, plain = map[string]string{}, map[string][]string{}
	for k, v := range h {
		if SensitiveHeader(k) {
			secret[http.CanonicalHeaderKey(k)] = strings.Join(v, ", ")
		} else {
			plain[http.CanonicalHeaderKey(k)] = v
		}
	}
	return
}

func entropy(s string) float64 {
	freq := map[rune]float64{}
	n := 0.0
	for _, r := range s {
		freq[r]++
		n++
	}
	h := 0.0
	for _, c := range freq {
		p := c / n
		h -= p * math.Log2(p)
	}
	return h
}

func luhn(s string) bool {
	sum, alt, digits := 0, false, 0
	for i := len(s) - 1; i >= 0; i-- {
		c := s[i]
		if c < '0' || c > '9' {
			continue
		}
		d := int(c - '0')
		if alt {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		alt = !alt
		digits++
	}
	return digits >= 13 && sum%10 == 0
}
