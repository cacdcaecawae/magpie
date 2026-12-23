package provider

import (
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/jsonread"
)

const (
	// CodexInstallationHeader is the HTTP header carrying Codex's persistent installation UUID.
	CodexInstallationHeader = "X-Codex-Installation-Id"
	// CodexTurnMetadataHeader is the HTTP header carrying Codex's JSON turn metadata.
	CodexTurnMetadataHeader = "X-Codex-Turn-Metadata"
	codexInstallationEnv    = "MAGPIE_CODEX_ACCOUNT_UUID"
)

// CodexAccountInstallationID returns a stable UUID with v4 version and variant bits for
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
	switch strings.ToLower(strings.TrimSpace(os.Getenv(codexInstallationEnv))) {
	case "0", "false", "off", "no":
		return true
	}
	return false
}

// CodexAccountInstallation binds existing installation IDs to the account that
// signed this attempt. The original body and header slices belong to all retries.
func CodexAccountInstallation(req *http.Request, body []byte, accountKey string) []byte {
	if req == nil || accountKey == "" || codexAccountUUIDDisabled() {
		return body
	}
	fixed := CodexAccountInstallationID(accountKey)
	if fixed == "" {
		return body
	}
	codex := req.Header.Get("X-Codex-Window-Id") != ""
	for key, values := range req.Header {
		turn := strings.EqualFold(key, CodexTurnMetadataHeader)
		if !turn && !strings.EqualFold(key, CodexInstallationHeader) {
			continue
		}
		var out []string
		for i, v := range values {
			if strings.TrimSpace(v) == "" {
				continue
			}
			codex = true
			next := fixed
			if turn {
				edits := turnInstallations(v, fixed)
				if len(edits) == 0 {
					continue
				}
				next = string(edits.replace([]byte(v), fixed))
			}
			if v != next {
				if out == nil {
					out = slices.Clone(values)
				}
				out[i] = next
			}
		}
		if out != nil {
			req.Header[key] = out
		}
	}

	// Walk top-level members once. A map or a path lookup would leave one of
	// two client_metadata members unchanged. Never decode the conversation.
	r := jsonread.Reader{B: body}
	r.Space()
	if r.Peek() != '{' {
		return body
	}
	var edits installationSpans
	ok := r.Object(func(name []byte) bool {
		start := r.I
		if !r.Skip() {
			return false
		}
		if body[start] == '{' && jsonread.Text(name) == "client_metadata" {
			codex = edits.metadata(gjson.ParseBytes(body[start:r.I]), start, fixed) || codex
		}
		return true
	})
	r.Space()
	if !ok {
		// jsonread stops at MaxDepth. A deeper but valid input can still
		// have client_metadata after the conversation.
		if !json.Valid(body) {
			return body
		}
		edits = nil
		gjson.ParseBytes(body).ForEach(func(k, v gjson.Result) bool {
			if k.Str == "client_metadata" && v.IsObject() {
				codex = edits.metadata(v, 0, fixed) || codex
			}
			return true
		})
	} else if r.I != len(body) {
		return body
	}
	// A bare installation_id can be an unrelated client's business field.
	if !codex || len(edits) == 0 {
		return body
	}
	body = edits.replace(body, fixed)
	req.Header.Del("Content-Length")
	SetBody(req, body)
	return body
}

// installationSpans holds the contents of the string values, excluding the
// quotes. The spans are in wire order, even for repeated keys.
type installationSpan struct{ start, end int }
type installationSpans []installationSpan

func (s installationSpans) replace(raw []byte, fixed string) []byte {
	size := len(raw)
	for _, span := range s {
		size += len(fixed) - (span.end - span.start)
	}
	out := make([]byte, 0, size)
	pos := 0
	for _, span := range s {
		out = append(out, raw[pos:span.start]...)
		out = append(out, fixed...)
		pos = span.end
	}
	return append(out, raw[pos:]...)
}

func (s *installationSpans) add(v gjson.Result, base int, fixed string) {
	if v.Type == gjson.String && strings.TrimSpace(v.Str) != "" && v.Str != fixed {
		*s = append(*s, installationSpan{base + v.Index + 1, base + v.Index + len(v.Raw) - 1})
	}
}

func (s *installationSpans) metadata(meta gjson.Result, base int, fixed string) bool {
	var codex bool
	meta.ForEach(func(k, v gjson.Result) bool {
		switch strings.ToLower(k.Str) {
		case "x-codex-window-id":
			codex = true
		case "x-codex-installation-id":
			codex = true
			fallthrough
		case "installation_id":
			s.add(v, base, fixed)
		case "x-codex-turn-metadata":
			codex = true
			if v.IsObject() {
				s.turn(v, base, fixed)
			} else if v.Type == gjson.String {
				*s = append(*s, quotedInstallations(v, base, fixed)...)
			}
		}
		return true
	})
	return codex
}

func (s *installationSpans) turn(obj gjson.Result, base int, fixed string) {
	obj.ForEach(func(k, v gjson.Result) bool {
		switch strings.ToLower(k.Str) {
		case "installation_id", "x-codex-installation-id":
			s.add(v, base, fixed)
		}
		return true
	})
}

func turnInstallations(text, fixed string) installationSpans {
	var fields installationSpans
	if obj := gjson.Parse(text); obj.IsObject() && json.Valid([]byte(text)) {
		fields.turn(obj, 0, fixed)
	}
	return fields
}

// quotedInstallations maps offsets in decoded turn JSON back to the quoted
// string. Re-encoding it would change unrelated escapes such as \u003c or \/.
func quotedInstallations(v gjson.Result, base int, fixed string) installationSpans {
	// Decode lone surrogates as encoding/json does. Treating the following
	// \uXXXX as part of a pair would shift every later offset.
	text := jsonread.Text([]byte(v.Raw[1 : len(v.Raw)-1]))
	s := turnInstallations(text, fixed)
	decoded, raw := 0, 1
	offset := func(end int) int {
		for decoded < end {
			_, n := utf8.DecodeRuneInString(text[decoded:])
			if v.Raw[raw] != '\\' {
				_, width := utf8.DecodeRuneInString(v.Raw[raw:])
				raw += width
			} else if v.Raw[raw+1] != 'u' {
				raw += 2
			} else {
				raw += 6
				if n == 4 { // UTF-16 surrogate pair
					raw += 6
				}
			}
			decoded += n
		}
		return base + v.Index + raw
	}
	for i := range s {
		s[i].start = offset(s[i].start)
		s[i].end = offset(s[i].end)
	}
	return s
}
