package gateway

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"strings"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/provider"
)

type installationKey struct{}

// body is the agent's turn before any request hook, even when one returns
// a different body. Only the bounded UUID record follows a kept socket.
func observeInstallations(r *http.Request, body []byte, c *plugin.CodexInstallations) *http.Request {
	transport := "http"
	if r.Context().Value(reasonedTurnKey{}) != nil {
		transport = "websocket"
	}
	c.Inbound = installationIDs(transport, r.Header, body)
	return r.WithContext(context.WithValue(r.Context(), installationKey{}, c))
}

func installationObserverFor(r *http.Request) *plugin.CodexInstallations {
	c, _ := r.Context().Value(installationKey{}).(*plugin.CodexInstallations)
	if c == nil || r.Method != http.MethodPost || !provider.CodexTurnURL(r.URL) {
		return nil
	}
	return c
}

// Only the HTTP branch reaches this point. Read the transport's replay
// body, and count a send only when the write succeeds. A socket handshake
// is a GET and a socket turn records its actual frame in codexSocket.turn.
func observeInstallationWrite(r *http.Request) *http.Request {
	c := installationObserverFor(r)
	if c == nil {
		return r
	}
	body, ok := readTurn(r, 8<<20)
	sent := installationIDs("http", r.Header, body)
	sent.Incomplete = sent.Incomplete || !ok
	trace := &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) {
		if i.Err == nil {
			c.Wrote(sent)
		}
	}}
	return r.WithContext(httptrace.WithClientTrace(r.Context(), trace))
}

// Read actual fields independently of the account and the rewrite. Never
// copy arbitrary strings out of a header or a caller's metadata.
func installationIDs(transport string, h http.Header, body []byte) plugin.CodexInstallation {
	out := plugin.CodexInstallation{Transport: transport, IDs: []plugin.InstallationID{}}
	add := func(field, v string) {
		if strings.TrimSpace(v) == "" {
			return
		}
		if len(out.IDs) >= 16 || len(v) != 36 || uuid.Validate(v) != nil {
			out.Incomplete = true
			return
		}
		out.IDs = append(out.IDs, plugin.InstallationID{Field: field, UUID: strings.Clone(v)})
	}
	var read func(string, gjson.Result, bool)
	read = func(prefix string, obj gjson.Result, turn bool) {
		if len(obj.Raw) > 256<<10 {
			out.Incomplete = true
			return
		}
		if turn && obj.Type == gjson.String {
			if strings.TrimSpace(obj.Str) == "" {
				return
			}
			if !gjson.Valid(obj.Str) {
				out.Incomplete = true
				return
			}
			obj = gjson.Parse(obj.Str)
		}
		if !obj.IsObject() {
			out.Incomplete = true
			return
		}
		obj.ForEach(func(k, v gjson.Result) bool {
			switch name := strings.ToLower(k.Str); name {
			case "x-codex-installation-id", "installation_id":
				if v.Type == gjson.String {
					add(prefix+name, v.Str)
				} else if v.Type != gjson.Null {
					out.Incomplete = true
				}
			case "x-codex-turn-metadata":
				if !turn && v.Type != gjson.Null {
					read(prefix+name+".", v, true)
				}
			}
			return true
		})
	}
	for key, values := range h {
		switch strings.ToLower(key) {
		case "x-codex-installation-id":
			for _, v := range values {
				add("header.x-codex-installation-id", v)
			}
		case "x-codex-turn-metadata":
			for _, v := range values {
				read("header.x-codex-turn-metadata.", gjson.Result{Type: gjson.String, Raw: v, Str: v}, true)
			}
		}
	}
	if meta := topView(body, "client_metadata"); meta.Exists() && meta.Type != gjson.Null {
		read("client_metadata.", meta, false)
	}
	return out
}
