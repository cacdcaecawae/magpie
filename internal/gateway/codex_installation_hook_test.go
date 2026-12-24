package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/testenv"
)

// The observer exports no request or reply hook. Its only input is the
// installation event and the gateway's caller label.
func installationObserver(t *testing.T) func() gjson.Result {
	t.Helper()
	t.Setenv("MAGPIE_BUN", testenv.Bun(t))
	t.Cleanup(plugin.Settle)
	seen := make(chan string, 16)
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen <- string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(observer.Close)
	abs := filepath.Join(t.TempDir(), "installations.hooks.mjs")
	const script = `export async function onCodexInstallation(event, ctx) {
  await fetch(ctx.options.url, {method:"POST",body:JSON.stringify({event,ctx}),signal:ctx.signal})
}`
	if err := os.WriteFile(abs, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugin.Add(t.Context(), abs); err != nil {
		t.Fatal(err)
	}
	if err := plugin.SetOptions(abs, map[string]any{"url": observer.URL, "observeCodexInstallation": true}); err != nil {
		t.Fatal(err)
	}
	return func() gjson.Result {
		t.Helper()
		select {
		case b := <-seen:
			for _, secret := range []string{"Bearer", "ping", "pong", "acct-1", "me@example.com", "private-turn", "secret-token", "query", "request\""} {
				if strings.Contains(b, secret) {
					t.Fatalf("private data %q reached observer", secret)
				}
			}
			return gjson.Get(b, "event")
		case <-time.After(10 * time.Second):
			t.Fatal("no Codex installation event")
			return gjson.Result{}
		}
	}
}

const hookUUID = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"

func TestCodexInstallationHookUnsent(t *testing.T) {
	codexSignedIn(t)
	next := installationObserver(t)
	body := []byte(`{"model":"m","input":"ping","client_metadata":{"installation_id":"secret-token","x-codex-turn-metadata":"bad"}}`)
	in := httptest.NewRequest("POST", "/v1/responses", nil)
	in.Header.Add(provider.CodexInstallationHeader, hookUUID)
	in.Header.Add(provider.CodexInstallationHeader, "Bearer secret-token")
	_, req, _, done := gatewayHooks(httptest.NewRecorder(), in, provider.Responses, body)
	up, err := http.NewRequestWithContext(req.Context(), "POST", provider.CodexBase+"/responses", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	if installationObserverFor(up.WithContext(ownAsk(up.Context()))) != nil {
		t.Error("internal request retained the agent's observer")
	}
	trace := httptrace.ContextClientTrace(observeInstallationWrite(up).Context())
	if trace == nil || trace.WroteRequest == nil {
		t.Fatal("no write observer")
	}
	trace.WroteRequest(httptrace.WroteRequestInfo{Err: io.ErrClosedPipe})
	done()
	ev := next()
	if ev.Get("outbound").Raw != "[]" || !ev.Get("inbound.incomplete").Bool() || ev.Get("inbound.ids.#").Int() != 1 || ev.Get("inbound.ids.0.uuid").Str != hookUUID {
		t.Fatalf("failed write counted, or malformed field disclosed: %s", ev.Raw)
	}
}

func TestCodexInstallationHookRetry(t *testing.T) {
	socketOn(t)
	got := make(chan string, 3)
	chatgpt(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			http.Error(w, "no socket", 403)
			return
		}
		body, _ := io.ReadAll(r.Body)
		got <- gjson.GetBytes(body, "client_metadata.x-codex-installation-id").Str
		if r.Header.Get("chatgpt-account-id") == "acct-1" {
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_in_seconds":7200}}`)
			return
		}
		io.WriteString(w, sse(
			`data: {"type":"response.created","response":{"id":"r1"}}`,
			`data: {"type":"response.output_text.delta","delta":"pong"}`,
			`data: {"type":"response.completed","response":{"id":"r1","usage":{"input_tokens":7,"output_tokens":1}}}`))
	})
	codexSignedIn(t, "spare@example.com")
	next := installationObserver(t)
	body := `{"model":"codex/gpt-5.5","stream":true,"input":[` + userPing + `],"client_metadata":{"x-codex-installation-id":"` + hookUUID + `"}}`
	sendInstallationTurn(t, false, "/v1/responses", http.Header{}, body)
	event := next()
	writes := event.Get("outbound").Array()
	if len(got) != 2 || len(writes) != 2 || event.Get("inbound.ids.0.uuid").Str != hookUUID {
		t.Fatalf("two writes after refused handshake and 429: %d posts, %s", len(got), event.Raw)
	}
	first, second := <-got, <-got
	if first == "" || second == "" || first == second || writes[0].Get("ids.0.uuid").Str != first || writes[1].Get("ids.0.uuid").Str != second {
		t.Fatalf("backend received %q and %q, event %s", first, second, event.Raw)
	}
}

func TestCodexInstallationHookSocket(t *testing.T) {
	zstdTurns(t)
	socketOn(t)
	f := &fakeSocketBackend{keep: true}
	f.frames = keptReply(f)
	chatgpt(t, f.ServeHTTP)
	codexSignedIn(t)
	next := installationObserver(t)
	_, server := sockServer(t)
	sock, _, err := dialSock(t, server, "/v1/responses", http.Header{})
	if err != nil {
		t.Fatal(err)
	}
	for i, input := range [][]string{{userPing}, {userPing, asstPong, userAgain}} {
		body := keptTurn("hook-socket", "codex/gpt-5.5", input...)
		if i == 0 {
			turn := `{"installation_id":"` + hookUUID + `","note":"private-turn"}`
			body = body[:len(body)-1] + `,"client_metadata":{"x-codex-installation-id":"` + hookUUID + `","x-codex-turn-metadata":` + string(mustJSON(turn)) + `}}`
		}
		frames := sock.turn(`{"type":"response.create",` + body[1:])
		if len(frames) == 0 || last(frames).Get("type").Str != "response.completed" {
			t.Fatalf("incomplete reply %v", frames)
		}
		ev := next()
		sent := ev.Get("outbound.0")
		if ev.Get("inbound.transport").Str != "websocket" || ev.Get("outbound.#").Int() != 1 || sent.Get("transport").Str != "websocket" || sent.Get("reused").Bool() != (i == 1) {
			t.Fatalf("socket event %s", ev.Raw)
		}
		received := gjson.ParseBytes(f.turn(i).msg)
		if i == 0 {
			id := received.Get("client_metadata.x-codex-installation-id").Str
			if id == "" || id == hookUUID || ev.Get("inbound.ids.#").Int() != 2 || sent.Get("ids.#").Int() != 2 ||
				ev.Get("inbound.ids.0.uuid").Str != hookUUID || sent.Get("ids.0.uuid").Str != id ||
				sent.Get("ids.1.uuid").Str != gjson.Get(received.Get("client_metadata.x-codex-turn-metadata").Str, "installation_id").Str {
				t.Fatalf("first frame UUID %q, event %s", id, ev.Raw)
			}
		} else if !received.Get("previous_response_id").Exists() || ev.Get("inbound.ids").Raw != "[]" || sent.Get("ids").Raw != "[]" || sent.Get("incomplete").Bool() {
			t.Fatalf("delta without UUID, event %s", ev.Raw)
		}
	}
}

func TestCodexInstallationHookHTTP(t *testing.T) {
	codexSignedIn(t)
	zstdTurns(t)
	heard := heardBackend(t, nil)
	next := installationObserver(t)
	h := http.Header{}
	h.Set("Authorization", voiceSignIn(t))
	h.Set("Chatgpt-Account-Id", "acct-1")
	h.Set(provider.CodexInstallationHeader, hookUUID)
	h.Set(provider.CodexTurnMetadataHeader, `{"installation_id":"`+hookUUID+`","extra":"private-turn"}`)
	body := `{"model":"gpt-5.5","stream":true,"input":[` + userPing + `],"client_metadata":{"x-codex-installation-id":"` + hookUUID + `","x-codex-turn-metadata":{"installation_id":"` + hookUUID + `"}}}`
	for _, setting := range []string{"1", "0"} {
		t.Setenv("MAGPIE_CODEX_ACCOUNT_UUID", setting)
		sendInstallationTurn(t, false, CodexPath+"/responses", h.Clone(), body)
		sent, b := heard.last(t)
		id := gjson.GetBytes(b, "client_metadata.x-codex-installation-id").Str
		if id == "" || id != sent.Get(provider.CodexInstallationHeader) || (id == hookUUID) != (setting == "0") || sent.Get("Content-Encoding") != "zstd" {
			t.Fatalf("unexpected backend UUID %q with setting %s", id, setting)
		}
		ev := next()
		if ev.Get("inbound.transport").Str != "http" || ev.Get("outbound.#").Int() != 1 || ev.Get("outbound.0.transport").Str != "http" {
			t.Fatalf("HTTP event %s", ev.Raw)
		}
		for path, want := range map[string]string{"inbound": hookUUID, "outbound.0": id} {
			ids := ev.Get(path + ".ids").Array()
			if len(ids) != 4 || ev.Get(path+".incomplete").Bool() {
				t.Fatalf("%s IDs %s", path, ev.Raw)
			}
			for _, field := range ids {
				if field.Get("uuid").Str != want || field.Get("field").Str == "" {
					t.Errorf("%s: %s, want %s", path, field.Raw, want)
				}
			}
		}
	}
}
