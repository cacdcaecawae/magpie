package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/provider"
)

func TestCodexAccountInstallationPerAccountAcrossPathsAndFailover(t *testing.T) {
	t.Cleanup(provider.CodexAccountInstallationForTests(true))
	want1 := provider.CodexAccountInstallationID("codex\x00me@example.com\x00acct-1")
	want2 := provider.CodexAccountInstallationID("codex\x00spare@example.com\x00acct-2")
	if want1 == "" || want2 == "" || want1 == want2 {
		t.Fatalf("unexpected account UUIDs: %q, %q", want1, want2)
	}

	for _, path := range []string{"/v1/responses", CodexPath + "/responses"} {
		t.Run(path, func(t *testing.T) {
			codexSignedIn(t, "spare@example.com")
			type seen struct {
				account string
				header  http.Header
				body    []byte
			}
			var got []seen
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				acct := r.Header.Get("chatgpt-account-id")
				got = append(got, seen{account: acct, header: r.Header.Clone(), body: b})
				if acct == "acct-1" {
					w.WriteHeader(http.StatusTooManyRequests)
					io.WriteString(w, `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","resets_in_seconds":7200}}`)
					return
				}
				io.WriteString(w, sse(
					`data: {"type":"response.created","response":{"id":"r1","model":"gpt-5.5"}}`,
					`data: {"type":"response.output_text.delta","delta":"pong"}`,
					`data: {"type":"response.completed","response":{"id":"r1","usage":{"input_tokens":7,"output_tokens":1}}}`))
			}))
			t.Cleanup(up.Close)
			was := provider.CodexBase
			provider.CodexBase = up.URL + "/backend-api/codex"
			t.Cleanup(func() { provider.CodexBase = was })

			clientUUID := "11111111-2222-4333-8444-555555555555"
			turnMeta := `{"installation_id":"` + clientUUID + `","session_id":"s-1","turn_id":"t-1"}`
			body := `{"model":"codex/gpt-5.5","stream":true,"store":false,"input":[` + userPing + `],"client_metadata":{"x-codex-installation-id":"` + clientUUID + `","session_id":"s-1","x-codex-turn-metadata":` + string(mustJSON(turnMeta)) + `}}`
			if path == CodexPath+"/responses" {
				body = strings.Replace(body, `"codex/gpt-5.5"`, `"gpt-5.5"`, 1)
			}

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			if path == CodexPath+"/responses" {
				req.Header.Set("Authorization", "Bearer chatgpt-token")
				req.Header.Set("chatgpt-account-id", "acct-1")
				req.Header.Set("x-codex-installation-id", clientUUID)
				req.Header.Set("x-codex-turn-metadata", turnMeta)
			}
			New().Handler().ServeHTTP(rec, req)
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), "pong") {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			if len(got) != 2 {
				t.Fatalf("expected 2 upstream attempts (failover), got %d", len(got))
			}
			wants := []string{want1, want2}
			for i, attempt := range got {
				if id := gjson.GetBytes(attempt.body, "client_metadata.x-codex-installation-id").Str; id != wants[i] {
					t.Errorf("attempt %d (%s): body x-codex-installation-id = %q, want %q", i, attempt.account, id, wants[i])
				}
				inner := gjson.GetBytes(attempt.body, "client_metadata.x-codex-turn-metadata").Str
				if id := gjson.Get(inner, "installation_id").Str; id != wants[i] {
					t.Errorf("attempt %d (%s): turn metadata installation_id = %q, want %q", i, attempt.account, id, wants[i])
				}
				if path == CodexPath+"/responses" {
					if id := attempt.header.Get(provider.CodexInstallationHeader); id != wants[i] {
						t.Errorf("attempt %d (%s): header x-codex-installation-id = %q, want %q", i, attempt.account, id, wants[i])
					}
					if id := gjson.Get(attempt.header.Get(provider.CodexTurnMetadataHeader), "installation_id").Str; id != wants[i] {
						t.Errorf("attempt %d (%s): header turn metadata installation_id = %q, want %q", i, attempt.account, id, wants[i])
					}
				}
			}
		})
	}
}

func TestCodexAccountInstallationOverWebSocketAndZstd(t *testing.T) {
	t.Cleanup(provider.CodexAccountInstallationForTests(true))
	zstdTurns(t)
	socketOn(t)
	codexSignedIn(t)

	f := &fakeSocketBackend{frames: wholeReply, whole: true}
	up := httptest.NewServer(http.HandlerFunc(f.ServeHTTP))
	t.Cleanup(up.Close)
	was := provider.CodexBase
	provider.CodexBase = up.URL + "/backend-api/codex"
	t.Cleanup(func() { provider.CodexBase = was })

	clientUUID := "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	turnMeta := `{"installation_id":"` + clientUUID + `","session_id":"s-ws","turn_id":"t-ws"}`
	body := `{"model":"codex/gpt-5.5","stream":true,"store":false,"input":[` + userPing + `],"client_metadata":{"x-codex-installation-id":"` + clientUUID + `","session_id":"s-ws","x-codex-turn-metadata":` + string(mustJSON(turnMeta)) + `}}`

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	New().Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "pong") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	f.mu.Lock()
	turns := append([]socketTurn(nil), f.sockets...)
	f.mu.Unlock()
	if len(turns) != 1 {
		t.Fatalf("expected 1 upstream websocket turn, got %d", len(turns))
	}
	want := provider.CodexAccountInstallationID("codex\x00me@example.com\x00acct-1")
	if got := gjson.GetBytes(turns[0].msg, "client_metadata.x-codex-installation-id").Str; got != want {
		t.Fatalf("ws x-codex-installation-id = %q, want %q", got, want)
	}
	inner := gjson.GetBytes(turns[0].msg, "client_metadata.x-codex-turn-metadata").Str
	if got := gjson.Get(inner, "installation_id").Str; got != want {
		t.Fatalf("ws turn metadata installation_id = %q, want %q", got, want)
	}
}
