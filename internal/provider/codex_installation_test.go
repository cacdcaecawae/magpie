package provider

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

func TestCodexAccountInstallationID(t *testing.T) {
	id1 := CodexAccountInstallationID("codex\x00alice@example.com\x00acct-1")
	id1Again := CodexAccountInstallationID("codex\x00alice@example.com\x00acct-1")
	id2 := CodexAccountInstallationID("codex\x00bob@example.com\x00acct-2")
	seatA := CodexAccountInstallationID("codex\x00alice@lab · team · ws\x00ws-1")
	seatB := CodexAccountInstallationID("codex\x00bob@lab · team · ws\x00ws-1")

	for _, id := range []string{id1, id2, seatA, seatB} {
		parsed, err := uuid.Parse(id)
		if err != nil {
			t.Fatalf("invalid uuid %q: %v", id, err)
		}
		if parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 || id != strings.ToLower(id) {
			t.Fatalf("unexpected uuid shape %q (v=%d variant=%v)", id, parsed.Version(), parsed.Variant())
		}
	}
	if id1 != id1Again {
		t.Fatalf("not deterministic: %q != %q", id1, id1Again)
	}
	if id1 == id2 {
		t.Fatalf("distinct accounts collided on %q", id1)
	}
	if seatA == seatB {
		t.Fatalf("distinct team seats in same workspace collided on %q", seatA)
	}
	for _, blank := range []string{"", "   ", "codex\x00\x00"} {
		if got := CodexAccountInstallationID(blank); got != "" {
			t.Fatalf("expected empty id for %q, got %q", blank, got)
		}
	}
}

func TestCodexAccountInstallationSplices(t *testing.T) {
	t.Setenv(codexInstallationEnv, "")
	const acct = "codex\x00me@example.com\x00acct-1"
	const old = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	fixed := CodexAccountInstallationID(acct)
	for _, tc := range []struct{ name, body string }{
		{"object", `{"input":"<environment_context>","client_metadata":{"x-codex-turn-metadata":{"installation_id" : "~","more":{"installation_id":"keep"}},"installation_id":"~"}}`},
		{"encoded", `{"client_metadata":{"x-codex-turn-metadata":"  { \"x\":\"\u003c\uD83D\uDE80\/\u0026\", \"installa\\u0074ion_id\":\u0022~\u0022, \"other\":\"<ok>\" } "}}`},
		{"repeated", `{"client_metadata":{"x-codex-turn-metadata":"{\"installation_id\":\"~\",\"installation_id\":\"~\"}"}}`},
		{"surrogate", `{"client_metadata":{"x-codex-turn-metadata":"{\"memo\":\"\ud800\u0041\",\"installation_id\":\"~\"}"}}`},
		{"deep", `{"input":` + strings.Repeat("[", 1010) + "0" + strings.Repeat("]", 1010) + `,"client_metadata":{"x-codex-installation-id":"~"}}`},
		{"projected", `{"client_metadata":{"installation_id":"~"},"client_metadata":{"x-codex-installation-id":"~"}}`},
		{"duplicates", ` {"client_metadata":{"x-codex-installation-id":"~"},"input":"<x>","client_\u006detadata":{"x-codex-installation-id":"~","turn_id":"untouched"}} `},
		{"unrelated", `{"client_metadata":{"installation_id":"inventory-33","source":"business"}}`},
		{"unrelated-uuid", `{"client_metadata":{"installation_id":"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"}}`},
		{"malformed", `{"client_metadata":{"x-codex-turn-metadata":"{\"installation_id\":\"keep\""}}`},
		{"whitespace", `{"client_metadata":{"x-codex-installation-id":" ","x-codex-turn-metadata":{"installation_id":""}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.ReplaceAll(tc.body, "~", old)
			want := strings.ReplaceAll(tc.body, "~", fixed)
			if !gjson.Valid(in) {
				t.Fatal("invalid fixture")
			}
			req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(in))
			b := []byte(in)
			out := CodexAccountInstallation(req, b, acct)
			if string(out) != want || string(b) != in {
				t.Fatalf("got %s, want %s, input %s", out, want, b)
			}
			if again := CodexAccountInstallation(req, out, acct); !bytes.Equal(again, out) {
				t.Fatal("a second rewrite changed the same account's turn")
			}
		})
	}
}

func TestCodexAccountInstallationKeepsRepeatedHeaders(t *testing.T) {
	t.Setenv(codexInstallationEnv, "")
	const acct = "codex\x00me@example.com\x00acct-1"
	fixed := CodexAccountInstallationID(acct)
	req := httptest.NewRequest("POST", "/v1/responses", nil)
	// copyHeaders shares value slices with the incoming request across retries.
	ids := []string{"", "old", "other"}
	turns := []string{`{"turn_id":"one"}`, `{"installation_id":"old"}`, `{"installa\u0074ion_id":"other"}`}
	req.Header[CodexInstallationHeader] = ids
	req.Header[CodexTurnMetadataHeader] = turns
	CodexAccountInstallation(req, nil, acct)
	if got := strings.Join(req.Header.Values(CodexInstallationHeader), ","); got != ","+fixed+","+fixed {
		t.Errorf("installation headers = %q", got)
	}
	meta := req.Header.Values(CodexTurnMetadataHeader)
	if len(meta) != 3 || meta[0] != turns[0] || gjson.Get(meta[1], "installation_id").Str != fixed || gjson.Get(meta[2], "installation_id").Str != fixed {
		t.Errorf("turn headers = %q", meta)
	}
	if ids[1] != "old" || turns[1] != `{"installation_id":"old"}` {
		t.Error("rewrote the inbound request")
	}
}

func TestCodexAccountInstallationRewritesAndPreservesBytes(t *testing.T) {
	t.Setenv(codexInstallationEnv, "")
	acctKey := "codex\x00alice@example.com\x00acct-1"
	want := CodexAccountInstallationID(acctKey)

	turnMeta := `{"installation_id":"11111111-2222-4333-8444-555555555555","session_id":"s-1","workspaces":{"/w/\u5de5 <a>&b":{"model":"kept"}}, "turn_id":"t-1"}`
	escapedTurnMeta := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(turnMeta)
	origBody := []byte(`{"model":"gpt-5.5","input":[{"role":"user","content":"<environment_context>ok</environment_context>"}],"client_metadata":{"x-codex-installation-id":"11111111-2222-4333-8444-555555555555","installation_id":"11111111-2222-4333-8444-555555555555","session_id":"s-1","x-codex-turn-metadata":"` + escapedTurnMeta + `","z":"<&>"}}`)

	req := httptest.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", bytes.NewReader(origBody))
	req.Header.Set(CodexInstallationHeader, "11111111-2222-4333-8444-555555555555")
	req.Header.Set(CodexTurnMetadataHeader, turnMeta)

	out := CodexAccountInstallation(req, origBody, acctKey)
	if bytes.Equal(out, origBody) {
		t.Fatalf("expected rewritten body")
	}
	if got := req.Header.Get(CodexInstallationHeader); got != want {
		t.Fatalf("header installation id = %q, want %q", got, want)
	}
	wantTurnMeta := strings.Replace(turnMeta, "11111111-2222-4333-8444-555555555555", want, 1)
	if got := req.Header.Get(CodexTurnMetadataHeader); got != wantTurnMeta {
		t.Fatalf("header turn metadata =\n%s\nwant\n%s", got, wantTurnMeta)
	}
	if got := gjson.GetBytes(out, "client_metadata.x-codex-installation-id").Str; got != want {
		t.Fatalf("body x-codex-installation-id = %q, want %q", got, want)
	}
	if got := gjson.GetBytes(out, "client_metadata.installation_id").Str; got != want {
		t.Fatalf("body installation_id = %q, want %q", got, want)
	}
	if got := gjson.GetBytes(out, "client_metadata.x-codex-turn-metadata").Str; got != wantTurnMeta {
		t.Fatalf("body turn metadata =\n%s\nwant\n%s", got, wantTurnMeta)
	}
	if !bytes.Contains(out, []byte(`<environment_context>ok</environment_context>`)) || !bytes.Contains(out, []byte(`"z":"<&>"`)) {
		t.Fatalf("unexpected escaping or mutation outside rewritten fields: %s", out)
	}
	rc, err := req.GetBody()
	if err != nil {
		t.Fatalf("GetBody: %v", err)
	}
	fromReq, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(fromReq, out) || req.ContentLength != int64(len(out)) {
		t.Fatalf("req body/length not updated")
	}

	// Non-Codex requests (without an installation ID, empty string, or non-JSON) stay untouched.
	for _, untouched := range [][]byte{
		[]byte(`{"model":"gpt-5.5","input":"hi"}`),
		[]byte(`{"model":"gpt-5.5","client_metadata":{"x-codex-installation-id":"","session_id":"s-1"}}`),
		[]byte(`{"model":"gpt-5.5","client_metadata":{"x-codex-turn-metadata":"not-json"}}`),
		[]byte(`not-json`),
	} {
		r := httptest.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", bytes.NewReader(untouched))
		got := CodexAccountInstallation(r, untouched, acctKey)
		if !bytes.Equal(got, untouched) {
			t.Fatalf("non-Codex body mutated:\ngot:  %s\nwant: %s", got, untouched)
		}
		if r.Header.Get(CodexInstallationHeader) != "" {
			t.Fatalf("unexpectedly injected header")
		}
	}

	// Opt-out via MAGPIE_CODEX_ACCOUNT_UUID=0 leaves headers and body unchanged.
	t.Setenv(codexInstallationEnv, "0")
	rOff := httptest.NewRequest(http.MethodPost, "https://chatgpt.com/backend-api/codex/responses", bytes.NewReader(origBody))
	rOff.Header.Set(CodexInstallationHeader, "11111111-2222-4333-8444-555555555555")
	if got := CodexAccountInstallation(rOff, origBody, acctKey); !bytes.Equal(got, origBody) {
		t.Fatalf("expected opt-out to keep body unchanged")
	}
	if got := rOff.Header.Get(CodexInstallationHeader); got != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("expected opt-out to keep header unchanged, got %q", got)
	}
}
