package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/provider"
)

func TestCodexAccountInstallationPerAccountAcrossPathsAndFailover(t *testing.T) {
	t.Setenv("MAGPIE_CODEX_ACCOUNT_UUID", "")
	want1 := provider.CodexAccountInstallationID("codex\x00me@example.com\x00acct-1")
	want2 := provider.CodexAccountInstallationID("codex\x00spare@example.com\x00acct-2")
	if want1 == "" || want2 == "" || want1 == want2 {
		t.Fatalf("unexpected account UUIDs: %q, %q", want1, want2)
	}

	for _, tc := range []struct {
		name, path   string
		overload, ws bool
	}{
		{"http-429", "/v1/responses", false, false},
		{"backend-429", CodexPath + "/responses", false, false},
		{"http-529", "/v1/responses", true, false},
		{"socket-529", "/v1/responses", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := tc.path
			codexSignedIn(t, "spare@example.com")
			type seen struct {
				account string
				header  http.Header
				body    []byte
			}
			var mu sync.Mutex
			var got []seen
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				acct := r.Header.Get("chatgpt-account-id")
				mu.Lock()
				got = append(got, seen{account: acct, header: r.Header.Clone(), body: b})
				mu.Unlock()
				if acct == "acct-1" {
					if tc.overload {
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(529)
						io.WriteString(w, overloadedStatus)
						return
					}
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

			h := http.Header{}
			if path == CodexPath+"/responses" {
				h.Set("Authorization", "Bearer chatgpt-token")
				h.Set("chatgpt-account-id", "acct-1")
				h.Set("x-codex-installation-id", clientUUID)
				h.Set("x-codex-turn-metadata", turnMeta)
			}
			sendInstallationTurn(t, tc.ws, path, h, body)
			mu.Lock()
			defer mu.Unlock()
			if len(got) != 2 {
				t.Fatalf("expected 2 upstream attempts (failover), got %d", len(got))
			}
			wants := []string{want1, want2}
			for i, attempt := range got {
				if attempt.account != []string{"acct-1", "acct-2"}[i] {
					t.Errorf("attempt %d signed with %q", i, attempt.account)
				}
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

func sendInstallationTurn(t *testing.T, ws bool, path string, h http.Header, body string) {
	t.Helper()
	if ws {
		_, server := sockServer(t)
		socket, _, err := dialSock(t, server, path, h)
		if err != nil {
			t.Fatal(err)
		}
		frames := socket.turn(`{"type":"response.create",` + body[1:])
		if len(frames) == 0 || last(frames).Get("type").Str != "response.completed" {
			t.Fatalf("incomplete response: %v", frames)
		}
		return
	}
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header = h
	rec := httptest.NewRecorder()
	New().Handler().ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "pong") {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCodexAccountInstallationDirect(t *testing.T) {
	t.Setenv("MAGPIE_CODEX_ACCOUNT_UUID", "")
	zstdTurns(t)
	codexSignedIn(t)
	heard := heardBackend(t, nil)
	want := provider.CodexAccountInstallationID("codex\x00me@example.com\x00acct-1")
	own := voiceSignIn(t)
	for _, tc := range []struct {
		name, account, auth, id string
		ws, off                 bool
	}{
		{"http", "acct-1", own, want, false, false},
		{"socket", "acct-1", own, want, true, false},
		{"implicit", "", own, want, false, false},
		{"unknown", "different", own, "client", false, false},
		{"other-seat", "acct-1", "Bearer other-seat", "client", false, false},
		{"other-implicit", "", "Bearer other-seat", "client", true, false},
		{"disabled", "acct-1", own, "client", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.off {
				t.Setenv("MAGPIE_CODEX_ACCOUNT_UUID", "0")
			}
			h := http.Header{}
			h.Set("Authorization", tc.auth)
			if tc.account != "" {
				h.Set("chatgpt-account-id", tc.account)
			}
			h.Set("X-Codex-Installation-Id", "client")
			h.Set("X-Codex-Turn-Metadata", `{"installation_id":"client"}`)
			body := `{"model":"gpt-5.5","stream":true,"store":false,"input":[` + userHi + `],"client_metadata":{"x-codex-installation-id":"client","x-codex-turn-metadata":{"installation_id":"client"}}}`
			sendInstallationTurn(t, tc.ws, CodexPath+"/responses", h, body)
			header, b := heard.last(t)
			if header.Get("Authorization") != tc.auth {
				t.Error("direct sign-in changed")
			}
			if header.Get("Chatgpt-Account-Id") != tc.account || header.Get("Content-Encoding") != "zstd" {
				t.Fatalf("wrong account or encoding: %s %s", header.Get("Chatgpt-Account-Id"), header.Get("Content-Encoding"))
			}
			for _, id := range []string{
				header.Get("X-Codex-Installation-Id"),
				gjson.Get(header.Get("X-Codex-Turn-Metadata"), "installation_id").Str,
				gjson.GetBytes(b, "client_metadata.x-codex-installation-id").Str,
				gjson.GetBytes(b, "client_metadata.x-codex-turn-metadata.installation_id").Str,
			} {
				if id != tc.id {
					t.Errorf("upstream installation = %q, want %q", id, tc.id)
				}
			}
		})
	}
}

func TestCodexAccountInstallationAmbiguousSignIn(t *testing.T) {
	codexSignedIn(t)
	for _, key := range []string{"Authorization", "Chatgpt-Account-Id"} {
		h := http.Header{}
		h.Set("Authorization", voiceSignIn(t))
		h.Set("Chatgpt-Account-Id", "acct-1")
		h.Add(key, "other")
		if _, installation := codexRelayKeys(provider.CodexBase, h, h, nil); installation != "" {
			t.Errorf("repeated %s identified a single installation", key)
		}
	}
}

func TestCodexAccountInstallationModelList(t *testing.T) {
	t.Setenv("MAGPIE_CODEX_ACCOUNT_UUID", "")
	want := provider.CodexAccountInstallationID("codex\x00me@example.com\x00acct-1")
	got := make(chan string, 1)
	chatgpt(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != CodexPath+"/models" {
			w.WriteHeader(404)
			return
		}
		select {
		case got <- gjson.Get(r.Header.Get("X-Codex-Turn-Metadata"), "installation_id").Str:
		default:
			t.Error("unexpected extra model list fetch")
		}
		io.WriteString(w, `{"models":[{"slug":"gpt-5.5"}]}`)
	})
	codexSignedIn(t)
	req := httptest.NewRequest("GET", CodexPath+"/models?client_version=0.155.1", nil)
	req.Header.Set("Authorization", voiceSignIn(t))
	req.Header.Set("Chatgpt-Account-Id", "acct-1")
	req.Header.Set("X-Codex-Turn-Metadata", `{"installation_id":"client"}`)
	rec := httptest.NewRecorder()
	New().Handler().ServeHTTP(rec, req)
	select {
	case id := <-got:
		if id != want || rec.Code != 200 {
			t.Errorf("model list status %d, installation %q, want %q", rec.Code, id, want)
		}
	default:
		t.Fatal("backend was not asked")
	}
}

func TestCodexAccountInstallationOverWebSocketAndZstd(t *testing.T) {
	t.Setenv("MAGPIE_CODEX_ACCOUNT_UUID", "")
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
