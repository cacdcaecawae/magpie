package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGatewayCodexInstallationOptIn(t *testing.T) {
	sandbox(t)
	body := []byte(`{"model":"m","input":"private input"}`)
	info := GatewayContext{Protocol: "responses", Origin: "gateway-key", Key: &GatewayKey{ID: "caller", Name: "member"}, Query: "private query"}
	path := filepath.Join(t.TempDir(), "events")
	hook := `import fs from "node:fs"
export function onRequest(body, ctx) {
  this.options.observeCodexInstallation = true
  if(ctx.options.fail)throw Error("not accepted")
  if(ctx.key)ctx.key.id = "spoofed"
}
export function onCodexInstallation(ev, ctx) {
  fs.appendFileSync(ctx.options.path,JSON.stringify({label:ctx.options.label, ev, key:ctx.key, query:ctx.query})+"\n")
  ctx.key.id="other"; ev.inbound.transport="changed"
}`
	add := func(label string, optIn, fail bool) {
		t.Helper()
		spec := gatewayFixture(t, hook)
		if err := SetOptions(spec, map[string]any{"observeCodexInstallation": optIn, "path": path, "label": label, "fail": fail}); err != nil {
			t.Fatal(err)
		}
	}
	begin := func(want bool) *GatewayRun {
		t.Helper()
		run := GatewayBegin(t.Context(), body, info)
		if run == nil || !run.Quiet || (run.Codex != nil) != want {
			t.Fatalf("quiet run with observation %v: %+v", want, run)
		}
		return run
	}
	add("off", false, false)
	add("rolled back", true, true)
	begin(false).Close()
	add("one", true, false)
	add("two", true, false)
	info.Protocol = "chat"
	begin(false).Close()
	info.Protocol = "responses"
	run := begin(true)
	run.Codex.Inbound = CodexInstallation{Transport: "websocket"}
	for range 10 {
		run.Codex.Wrote(CodexInstallation{Transport: "http"})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	run.Finish(ctx, nil, false)
	run.Codex.Wrote(CodexInstallation{Transport: "late"})
	until := time.Now().Add(10 * time.Second)
	for {
		data, _ := os.ReadFile(path)
		if strings.Count(string(data), "\n") >= 2 {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 2 || strings.Contains(string(data), "private") {
				t.Fatalf("unexpected notifications: %s", data)
			}
			for i, line := range lines {
				var got struct {
					Label string
					Key   GatewayKey
					Ev    struct {
						Inbound  CodexInstallation
						Outbound []CodexInstallation
						More     int
					}
				}
				if json.Unmarshal([]byte(line), &got) != nil || got.Label != []string{"one", "two"}[i] || got.Key.ID != "caller" || got.Ev.Inbound.Transport != "websocket" || len(got.Ev.Outbound) != 8 || got.Ev.More != 2 {
					t.Errorf("unexpected notification %s", line)
				}
			}
			break
		}
		if time.Now().After(until) {
			t.Fatalf("missing observer: %s", data)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
