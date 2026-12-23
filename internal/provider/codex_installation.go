package provider

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const (
	// CodexInstallationHeader is the HTTP header carrying Codex's persistent installation UUID.
	CodexInstallationHeader = "X-Codex-Installation-Id"
	// CodexTurnMetadataHeader is the HTTP header carrying Codex's JSON turn metadata.
	CodexTurnMetadataHeader = "X-Codex-Turn-Metadata"
	codexInstallationEnv    = "MAGPIE_CODEX_ACCOUNT_UUID"
)

// codexAccountInstallationOff leaves installation UUIDs untouched in tests that
// assert exact byte-for-byte upstream passthrough of fixture turn metadata.
var codexAccountInstallationOff atomic.Bool

// CodexAccountInstallationForTests sets whether outbound Codex pool turns
// replace installation UUIDs per upstream account, returning a restore func.
func CodexAccountInstallationForTests(on bool) (restore func()) {
	was := codexAccountInstallationOff.Swap(!on)
	return func() { codexAccountInstallationOff.Store(was) }
}

// CodexAccountInstallationID returns a deterministic RFC 4122 UUIDv4 bound to
// one Codex upstream account key (such as "codex\x00user\x00account-id").
func CodexAccountInstallationID(accountKey string) string {
	accountKey = strings.TrimSpace(accountKey)
	if accountKey == "" {
		return ""
	}
	if _, rest, ok := strings.Cut(accountKey, "\x00"); ok && strings.Trim(rest, "\x00 ") == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("magpie.codex.installation.v1\x00" + accountKey))
	var raw [16]byte
	copy(raw[:], sum[:16])
	raw[6] = (raw[6] & 0x0f) | 0x40 // version 4
	raw[8] = (raw[8] & 0x3f) | 0x80 // RFC 4122 variant
	id, _ := uuid.FromBytes(raw[:])
	return id.String()
}

func codexAccountUUIDDisabled() bool {
	if codexAccountInstallationOff.Load() {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(codexInstallationEnv))) {
	case "0", "false", "off", "no":
		return true
	}
	return false
}

// CodexAccountInstallation rewrites Codex's per-device installation UUID in
// req headers and body client_metadata to one stable UUID bound to accountKey.
// Requests that do not already carry a non-empty installation UUID are left
// untouched so non-Codex agents never receive synthetic Codex metadata.
func CodexAccountInstallation(req *http.Request, body []byte, accountKey string) []byte {
	if req == nil || codexAccountUUIDDisabled() {
		return body
	}
	fixed := CodexAccountInstallationID(accountKey)
	if fixed == "" {
		return body
	}
	if v := strings.TrimSpace(req.Header.Get(CodexInstallationHeader)); v != "" && v != fixed {
		req.Header.Set(CodexInstallationHeader, fixed)
	}
	if meta := req.Header.Get(CodexTurnMetadataHeader); meta != "" {
		if updated, ok := rewriteTurnInstallationID(meta, fixed); ok {
			req.Header.Set(CodexTurnMetadataHeader, updated)
		}
	}
	updated, ok := rewriteBodyInstallationID(body, fixed)
	if !ok {
		return body
	}
	SetBody(req, updated)
	return updated
}

func rewriteBodyInstallationID(body []byte, fixed string) ([]byte, bool) {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return body, false
	}
	cm := gjson.GetBytes(body, "client_metadata")
	if !cm.IsObject() || cm.Index <= 0 || cm.Index+len(cm.Raw) > len(body) {
		return body, false
	}
	nextCM, ok := rewriteJSONObjectStrings(cm.Raw, func(k, v string) (string, bool) {
		switch strings.ToLower(k) {
		case "x-codex-installation-id", "installation_id":
			if strings.TrimSpace(v) == "" || v == fixed {
				return v, false
			}
			return fixed, true
		case "x-codex-turn-metadata":
			if v == "" {
				return v, false
			}
			return rewriteTurnInstallationID(v, fixed)
		default:
			return v, false
		}
	})
	if !ok {
		return body, false
	}
	out := make([]byte, 0, len(body)-len(cm.Raw)+len(nextCM))
	out = append(out, body[:cm.Index]...)
	out = append(out, nextCM...)
	out = append(out, body[cm.Index+len(cm.Raw):]...)
	return out, true
}

func rewriteTurnInstallationID(meta, fixed string) (string, bool) {
	if !strings.Contains(strings.ToLower(meta), "installation") {
		return meta, false
	}
	return rewriteJSONObjectStrings(meta, func(k, v string) (string, bool) {
		lower := strings.ToLower(k)
		if lower != "installation_id" && lower != "x-codex-installation-id" {
			return v, false
		}
		if strings.TrimSpace(v) == "" || v == fixed {
			return v, false
		}
		return fixed, true
	})
}

func rewriteJSONObjectStrings(raw string, rewrite func(key, val string) (string, bool)) (string, bool) {
	if !gjson.Valid(raw) {
		return raw, false
	}
	res := gjson.Parse(raw)
	if !res.IsObject() {
		return raw, false
	}
	type span struct {
		start int
		end   int
		raw   string
	}
	var edits []span
	res.ForEach(func(k, v gjson.Result) bool {
		if v.Type != gjson.String || v.Index <= 0 {
			return true
		}
		next, ok := rewrite(k.Str, v.Str)
		if !ok || next == v.Str {
			return true
		}
		quoted, err := marshalPlainJSON(next)
		if err != nil {
			return true
		}
		edits = append(edits, span{start: v.Index, end: v.Index + len(v.Raw), raw: string(quoted)})
		return true
	})
	if len(edits) == 0 {
		return raw, false
	}
	var b strings.Builder
	b.Grow(len(raw) + 64)
	pos := 0
	for _, e := range edits {
		if e.start < pos || e.end > len(raw) {
			return raw, false
		}
		b.WriteString(raw[pos:e.start])
		b.WriteString(e.raw)
		pos = e.end
	}
	b.WriteString(raw[pos:])
	return b.String(), true
}

func marshalPlainJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}
