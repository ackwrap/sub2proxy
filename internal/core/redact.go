package core

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

const redactedPlaceholder = "[REDACTED]"

var (
	rePEMPrivateKey = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	reJSONSecretKV  = regexp.MustCompile(`(?i)("(?:password|passwd|uuid|private_key|preshared_key|pre_shared_key|secret|token|auth|auth_str|obfs_password|passphrase|private_key_passphrase|access_token|api_key|short_id|credential|credentials)"\s*:\s*")([^"]+)(")`)
	reBearerHeader  = regexp.MustCompile(`(?i)(Authorization\s*:\s*Bearer\s+)([^\s,"'}\]]+)`)
	reBearerToken   = regexp.MustCompile(`\b(Bearer\s+)([A-Za-z0-9._\-+/=]{6,})`)
	reQuerySecret   = regexp.MustCompile(`(?i)([?&](?:token|secret|password|pass|pwd|key|auth|uuid|api_key|access_token)=)([^&\s"'<>]+)`)
	reURLUserPass   = regexp.MustCompile(`(?i)\b((?:https?|socks5h?|socks4a?|socks|ws|wss|ss|ssr|trojan|vless|vmess|hy2|hysteria2|hysteria|tuic|ssh)://)([^:@/\s]+):([^@/\s]+)(@)`)
	reProxyURIUser  = regexp.MustCompile(`(?i)\b((?:trojan|vless|ss|ssr|hy2|hysteria2)://)([^:@/\s]+)(@)`)
	rePlainSecretKV = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|private_key|preshared_key|pre_shared_key|obfs_password|auth_str|api_key|access_token|passphrase)(\s*[:=]\s*)([^\s,"'}\];]+)`)
	reUUID          = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	reANSI          = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
)

var sensitiveConfigKeys = map[string]struct{}{
	"password":               {},
	"passwd":                 {},
	"uuid":                   {},
	"private_key":            {},
	"preshared_key":          {},
	"pre_shared_key":         {},
	"secret":                 {},
	"token":                  {},
	"auth":                   {},
	"auth_str":               {},
	"obfs_password":          {},
	"passphrase":             {},
	"private_key_passphrase": {},
	"access_token":           {},
	"api_key":                {},
	"short_id":               {},
	"key":                    {},
}

// RedactMessage masks sensitive values (explicit secrets as well as common
// passwords, UUIDs, private keys, bearer tokens, and URL credentials) in msg.
func RedactMessage(msg string, secrets ...string) string {
	if msg == "" {
		return ""
	}
	out := msg

	if len(secrets) > 0 {
		unique := make([]string, 0, len(secrets))
		seen := make(map[string]struct{}, len(secrets))
		for _, s := range secrets {
			if s == "" {
				continue
			}
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			unique = append(unique, s)
		}
		sort.Slice(unique, func(i, j int) bool {
			return len(unique[i]) > len(unique[j])
		})
		for _, s := range unique {
			out = strings.ReplaceAll(out, s, redactedPlaceholder)
		}
	}

	out = rePEMPrivateKey.ReplaceAllString(out, "[REDACTED_PRIVATE_KEY]")
	out = reJSONSecretKV.ReplaceAllString(out, "${1}"+redactedPlaceholder+"${3}")
	out = reBearerHeader.ReplaceAllString(out, "${1}"+redactedPlaceholder)
	out = reBearerToken.ReplaceAllString(out, "${1}"+redactedPlaceholder)
	out = reQuerySecret.ReplaceAllString(out, "${1}"+redactedPlaceholder)
	out = reURLUserPass.ReplaceAllString(out, "${1}${2}:"+redactedPlaceholder+"${4}")
	out = reProxyURIUser.ReplaceAllString(out, "${1}"+redactedPlaceholder+"${3}")
	out = rePlainSecretKV.ReplaceAllString(out, "${1}${2}"+redactedPlaceholder)
	out = reUUID.ReplaceAllString(out, redactedPlaceholder)

	return out
}

// RedactConfigError extracts sensitive secret values from configJSON and masks
// them (plus standard secret patterns) inside errMsg.
func RedactConfigError(errMsg string, configJSON []byte) string {
	if errMsg == "" {
		return ""
	}
	var secrets []string
	if len(configJSON) > 0 {
		var parsed any
		if err := json.Unmarshal(configJSON, &parsed); err == nil {
			collectConfigSecrets(parsed, &secrets)
		}
	}
	return RedactMessage(errMsg, secrets...)
}

func collectConfigSecrets(v any, out *[]string) {
	switch val := v.(type) {
	case map[string]any:
		for k, child := range val {
			lk := strings.ToLower(strings.TrimSpace(k))
			if _, sensitive := sensitiveConfigKeys[lk]; sensitive {
				if s, ok := child.(string); ok && len(s) >= 3 {
					*out = append(*out, s)
				}
			}
			collectConfigSecrets(child, out)
		}
	case []any:
		for _, item := range val {
			collectConfigSecrets(item, out)
		}
	}
}

// StripANSI removes terminal ANSI CSI escape sequences (such as colors emitted by
// sing-box's platform log formatter) from msg.
func StripANSI(msg string) string {
	if msg == "" || !strings.Contains(msg, "\x1b") {
		return msg
	}
	return reANSI.ReplaceAllString(msg, "")
}

// IsBenignCoreStreamClose reports whether msg is a normal QUIC stream teardown
// notice (e.g. Hysteria2/TUIC remote STOP_SENDING with application error code 0)
// that stock sing-box logs at ERROR level.
func IsBenignCoreStreamClose(msg string) bool {
	return (strings.Contains(msg, "connection upload closed:") ||
		strings.Contains(msg, "connection download closed:")) &&
		strings.Contains(msg, "canceled by remote with error code 0")
}
