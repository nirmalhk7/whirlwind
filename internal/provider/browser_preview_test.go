package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"whirlwind/internal/model"
)

func TestBrowserPreviewBrokerChecksScopeBeforeCallingRunner(t *testing.T) {
	calls := 0
	session := &providerSession{input: Input{Role: "code"}, hooks: Hooks{BrowserPreview: func(_ context.Context, request model.BrowserPreviewRequest) (model.BrowserPreviewResult, error) {
		calls++
		if request.Path != "/future" || request.Width != 390 || request.Height != 844 ||
			len(request.Actions) != 1 || request.Actions[0].Selector != "button" {
			t.Fatalf("incorrect accepted request: %+v", request)
		}
		return model.BrowserPreviewResult{Path: "/future", Snapshot: "heading Future discovery"}, nil
	}}}
	handler := checkMCPHandler(t.Context(), session, "fixture-token")
	send := func(body string) string {
		request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		request.Header.Set(fixtureMCPTokenHeader, "fixture-token")
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, request)
		if result.Code != http.StatusOK {
			t.Fatalf("unexpected status %d: %s", result.Code, result.Body.String())
		}
		return result.Body.String()
	}
	if result := send(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); !strings.Contains(result, `"name":"browser_preview"`) {
		t.Fatalf("missing preview tool: %s", result)
	}
	call := func(arguments string) string {
		return send(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"browser_preview","arguments":` + arguments + `}}`)
	}
	for _, arguments := range []string{
		`{"path":"https://example.invalid/"}`,
		`{"path":"//example.invalid/"}`,
		`{"path":"/future","command":["sh"]}`,
		`{"path":"/future","actions":[{"kind":"evaluate","selector":"body"}]}`,
	} {
		if result := call(arguments); !strings.Contains(result, `"isError":true`) {
			t.Fatalf("out-of-scope request accepted: %s", result)
		}
	}
	const valid = `{"path":"/future","actions":[{"kind":"click","selector":"button"}]}`
	if result := call(valid); calls != 1 || !strings.Contains(result, "heading Future discovery") {
		t.Fatalf("invalid result or unscoped call count %d: %s", calls, result)
	}
	session.input.Role, session.input.ReadOnly = "review", true
	if result := call(valid); calls != 1 || !strings.Contains(result, `"isError":true`) {
		t.Fatalf("reviewer reached Coding tool: %s", result)
	}
}
